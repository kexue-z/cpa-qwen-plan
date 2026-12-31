package main

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/kexue-z/cpa-qwen-plan/internal/plan"
	api "github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

const fixture = `{"type":"qwen-plan","platform":"qianwen","oauth":{"access_token":"test"}}`

func TestReadOnlyPlan(t *testing.T) {
	p := newProvider(device{}, nil)
	ctx := t.Context()
	raw := []byte(fixture)
	q, err := p.FetchQuota(ctx, api.QuotaFetchRequest{StorageJSON: raw})
	if err != nil || q.Subscription.TierName != "Pro" || len(q.Groups) != 1 || len(q.Groups[0].Buckets) != 1 {
		t.Fatal("missing quota")
	}
	models, err := p.ModelsForAuth(ctx, api.AuthModelRequest{StorageJSON: raw})
	if err != nil || len(models.Models) != 0 {
		t.Fatal("quota-only account has models")
	}
	if _, err := executor().Execute(ctx, api.ExecutorRequest{StorageJSON: raw, HTTPClient: fakeHost{t: t}}); err == nil {
		t.Fatal("expected rejection")
	}
}

type modelDirectory struct {
	api.HostHTTPClient
	status int
	body   string
}

func (d modelDirectory) Do(context.Context, api.HTTPRequest) (api.HTTPResponse, error) {
	return api.HTTPResponse{StatusCode: d.status, Body: []byte(d.body)}, nil
}

func TestModelDirectory(t *testing.T) {
	p := newProvider(nil, nil)
	raw := []byte(`{"type":"qwen-plan","platform":"qianwen","api_key":"sk-sp-test-placeholder"}`)
	for _, tc := range []struct {
		status int
		body   string
		want   string
	}{
		{200, `{"data":[{"id":"sample"},{"id":"sample"},{"id":"invalid/id"}]}`, "qplan/sample"},
		{200, `{"data":[]}`, "qplan/auto"},
		{503, "", "qplan/auto"},
		{401, "", ""},
		{403, "", ""},
	} {
		dir := modelDirectory{status: tc.status, body: tc.body}
		got, err := p.ModelsForAuth(t.Context(), api.AuthModelRequest{StorageJSON: raw, HTTPClient: dir})
		if err != nil {
			t.Fatal(err)
		}
		if tc.want == "" {
			if len(got.Models) != 0 {
				t.Errorf("HTTP %d: published models for a rejected key", tc.status)
			}
		} else if len(got.Models) != 1 || got.Models[0].ID != tc.want {
			t.Errorf("HTTP %d: want only %s, got %v", tc.status, tc.want, got.Models)
		}
	}
}

type fakeHost struct {
	api.HostHTTPClient
	t *testing.T
}

func (h fakeHost) Do(_ context.Context, r api.HTTPRequest) (api.HTTPResponse, error) {
	var b struct{ Model string }
	if json.Unmarshal(r.Body, &b) != nil || b.Model != "test-model" || r.URL != "https://token-plan.maas.qianwenaiapi.com/compatible-mode/v1/chat/completions" || r.Headers.Get("Authorization") != "Bearer sk-sp-test-placeholder" {
		h.t.Fatal("incorrect upstream request")
	}
	return api.HTTPResponse{StatusCode: 200, Body: []byte(`{"choices":[]}`)}, nil
}

func TestChatWithPlanKey(t *testing.T) {
	raw := []byte(`{"type":"qwen-plan","platform":"qianwen","api_key":"sk-sp-test-placeholder"}`)
	resp, err := executor().Execute(t.Context(), api.ExecutorRequest{StorageJSON: raw, Model: "qplan/test-model", Payload: []byte(`{"model":"qplan/test-model"}`), HTTPClient: fakeHost{t: t}})
	if err != nil || string(resp.Payload) != `{"choices":[]}` {
		t.Fatal("chat failed")
	}
}

type fakeRespHost struct {
	api.HostHTTPClient
	t *testing.T
}

func (h fakeRespHost) Do(_ context.Context, r api.HTTPRequest) (api.HTTPResponse, error) {
	var b map[string]json.RawMessage
	if json.Unmarshal(r.Body, &b) != nil || string(b["model"]) != `"test-model"` ||
		string(b["stream"]) != `true` || b["input"] == nil || b["tools"] == nil ||
		!strings.HasSuffix(r.URL, "/compatible-mode/v1/responses") ||
		r.Headers.Get("Authorization") != "Bearer sk-sp-test-placeholder" ||
		r.Headers.Get("Accept") != "text/event-stream" {
		h.t.Fatalf("incorrect upstream responses request: %s %s", r.Method, r.URL)
	}
	return api.HTTPResponse{StatusCode: 200, Headers: map[string][]string{"Content-Type": {"application/json"}}, Body: []byte(`{"object":"response"}`)}, nil
}

func TestResponsesWithPlanKey(t *testing.T) {
	raw := []byte(`{"type":"qwen-plan","platform":"qianwen","api_key":"sk-sp-test-placeholder"}`)
	payload := []byte(`{"model":"qplan/test-model","input":[{"type":"message","role":"developer","content":[{"type":"input_text","text":"sys"}]}],"tools":[{"type":"function","name":"f"}]}`)
	resp, err := executor().Execute(t.Context(), api.ExecutorRequest{
		StorageJSON: raw, Model: "qplan/test-model", Payload: payload,
		SourceFormat: "openai-response", Format: "openai-response", Stream: true,
		HTTPClient: fakeRespHost{t: t},
	})
	if err != nil || string(resp.Payload) != `{"object":"response"}` {
		t.Fatalf("responses failed: %v %s", err, resp.Payload)
	}
}

func TestOAuthFailureDoesNotDisableKey(t *testing.T) {
	ctx := t.Context()
	p := newProvider(nil, failingRefresh{})
	raw := []byte(`{"type":"qwen-plan","platform":"aliyun","api_key":"sk-sp-test-placeholder","oauth":{"access_token":"test","refresh_token":"fixture","expires_at":"2000-01-01T00:00:00Z"}}`)
	result, err := p.RefreshAuth(ctx, api.AuthRefreshRequest{AuthID: "existing.json", StorageJSON: raw})
	if err != nil || result.Auth.Disabled || string(result.Auth.StorageJSON) != string(raw) || !result.NextRefreshAfter.After(time.Now()) {
		t.Fatal("quota refresh broke working API credential")
	}
}

func TestRefreshPreservesExtensions(t *testing.T) {
	p := newProvider(nil, rotatingRefresh{})
	raw := []byte(`{"type":"qwen-plan","platform":"aliyun","oauth":{"access_token":"old","refresh_token":"old-refresh","extension":123},"extra":true}`)
	result, err := p.RefreshAuth(t.Context(), api.AuthRefreshRequest{AuthID: "existing.json", StorageJSON: raw})
	stored := string(result.Auth.StorageJSON)
	if err != nil || !strings.Contains(stored, `"extension":123`) || !strings.Contains(stored, `"extra":true`) ||
		!strings.Contains(stored, `"access_token":"new"`) || strings.Contains(stored, "old") {
		t.Fatal("refresh lost extensions or retained stale credentials")
	}
}

type rotatingRefresh struct{ device }

func (rotatingRefresh) Refresh(context.Context, plan.Token) (plan.Token, error) {
	return plan.Token{Access: "new", Refresh: "rotated"}, nil
}

type failingRefresh struct{ device }

func (failingRefresh) Refresh(context.Context, plan.Token) (plan.Token, error) {
	return plan.Token{}, errors.New("expired")
}

type intermittentDirectory struct {
	api.HostHTTPClient
	calls  int
	status int
}

func (d *intermittentDirectory) Do(context.Context, api.HTTPRequest) (api.HTTPResponse, error) {
	d.calls++
	if d.calls == 2 {
		return api.HTTPResponse{StatusCode: 200, Body: []byte(`{"data":[{"id":"qwen4-max"}]}`)}, nil
	}
	return api.HTTPResponse{StatusCode: d.status}, nil
}
func TestDirectoryRecovery(t *testing.T) {
	p := newProvider(nil, nil)
	dir := &intermittentDirectory{status: 503}
	req := api.AuthModelRequest{AuthID: "a.json", StorageJSON: []byte(`{"type":"qwen-plan","platform":"qianwen","api_key":"sk-sp-test-placeholder","excluded_models":["qplan/auto"],"oauth":{"access_token":"test","expires_at":"2026-12-26T09:26:14Z"}}`), HTTPClient: dir}
	check := func(want string) {
		t.Helper()
		got, err := p.ModelsForAuth(t.Context(), req)
		if err != nil || (want == "" && len(got.Models) != 0) || (want != "" && (len(got.Models) != 1 || got.Models[0].ID != want)) {
			t.Fatalf("want %q got %v %v", want, got.Models, err)
		}
	}
	check("qplan/qwen4-max")
	check("qplan/qwen4-max")
	old := req.StorageJSON
	req.StorageJSON = []byte(strings.Replace(string(old), "placeholder", "replacement", 1))
	check("qplan/auto")
	req.StorageJSON = old
	dir.status = 403
	check("")
	dir.status = 503
	check("qplan/auto")
	_, err := p.FetchQuota(t.Context(), api.QuotaFetchRequest{StorageJSON: old})
	if err == nil || !strings.Contains(err.Error(), "2026-12-26 17:26") || !strings.Contains(err.Error(), "留空") {
		t.Fatalf("missing renewal guidance: %v", err)
	}
}
