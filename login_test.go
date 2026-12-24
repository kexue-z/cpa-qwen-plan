package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/kexue-z/cpa-qwen-plan/internal/plan"
	api "github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

type device struct{}

func (device) Start(context.Context) (plan.Flow, error) {
	return plan.Flow{URL: "https://account.qianwenai.com/authorize"}, nil
}

func (device) Complete(context.Context, plan.Flow, string) (plan.Token, error) {
	return plan.Token{Access: "test-private-token"}, nil
}

func (device) Usage(context.Context, plan.Token) (plan.Quota, error) {
	return plan.Quota{Tier: "Pro", Windows: []plan.Window{{Label: "月", Remaining: 0.4}}}, nil
}

func TestRejectCredentialsInDisplayFields(t *testing.T) {
	a := account{Type: id, Platform: "qianwen", Key: "sk-sp-fixture.example", Token: plan.Token{Access: "test-access", Refresh: "test-refresh"}}
	for _, secret := range []string{a.Key, a.Token.Access, a.Token.Refresh} {
		a.Label = "Pro " + secret
		raw, _ := json.Marshal(a)
		if _, err := parse(raw, "test.json"); err == nil || strings.Contains(err.Error(), secret) {
			t.Fatal("credential in label accepted or disclosed")
		}
		a.Label = "Pro"
		raw, _ = json.Marshal(a)
		if _, err := parse(raw, secret+".json"); err == nil || strings.Contains(err.Error(), secret) {
			t.Fatal("credential in filename accepted or disclosed")
		}
	}
}

func TestSaveDottedPlanKey(t *testing.T) {
	ctx := t.Context()
	p := newProvider(device{}, nil)
	login, err := p.StartLogin(ctx, api.AuthLoginStartRequest{})
	if err != nil {
		t.Fatal(err)
	}
	submit := func(action, key string) api.ManagementResponse {
		t.Helper()
		body, _ := json.Marshal(map[string]any{"action": action, "platform": "qianwen", "state": login.State, "key": key, "include_oauth": true})
		res, err := p.HandleManagement(ctx, api.ManagementRequest{Method: "POST", Path: "/qwen-plan/session", Body: body})
		if err != nil || strings.Contains(string(res.Body), "fixture") {
			t.Fatal("unsafe response or request error")
		}
		return res
	}
	if submit("start", "").StatusCode != 200 || submit("complete", "").StatusCode != 200 {
		t.Fatal("login failed")
	}
	for _, bad := range []string{"sk-fixture.key.example", "sk-sp-fixture key.example", "sk-sp-fixture\r\nkey.example", "sk-sp-fixture.****.example"} {
		res := submit("save", bad)
		if res.StatusCode != 400 {
			t.Error("invalid key accepted")
		}
		if strings.Contains(bad, "*") && !strings.Contains(string(res.Body), "脱敏") {
			t.Error("missing masked-key hint")
		}
	}
	const valid = "sk-sp-fixture.a_b-c.example"
	if submit("save", "  "+valid+"\r\n").StatusCode != 200 {
		t.Fatal("dotted key rejected")
	}
	result, err := p.PollLogin(ctx, api.AuthLoginPollRequest{State: login.State})
	if err != nil || result.Status != api.AuthLoginStatusSuccess {
		t.Fatal("not persisted")
	}
	var stored struct {
		Key string `json:"api_key"`
	}
	if json.Unmarshal(result.Auth.StorageJSON, &stored) != nil || stored.Key != valid {
		t.Fatal("unexpected stored key")
	}
	restored, err := p.ParseAuth(ctx, api.AuthParseRequest{RawJSON: result.Auth.StorageJSON, FileName: strings.ToLower(result.Auth.FileName)})
	safe, _ := json.Marshal(restored.Auth.Metadata)
	if strings.Contains(string(safe), "test-private-token") || strings.Contains(string(safe), valid) {
		t.Fatal("credential leaked into metadata")
	}
	if err != nil || !restored.Handled || restored.Auth.ID != result.Auth.ID || restored.Auth.Metadata["has_oauth"] != true || restored.Auth.Metadata["has_key"] != true {
		t.Fatal("cannot reload dotted key")
	}
}

func TestKeyWithoutOAuth(t *testing.T) {
	p := newProvider(nil, nil)
	ctx := t.Context()
	login, err := p.StartLogin(ctx, api.AuthLoginStartRequest{})
	if err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal(map[string]string{"action": "save", "platform": "qianwen", "state": login.State, "key": "sk-sp-fixture.a.bcd"})
	res, err := p.HandleManagement(ctx, api.ManagementRequest{Method: "POST", Path: "/qwen-plan/session", Body: body})
	if err != nil || res.StatusCode != 200 {
		t.Fatal("cannot save key without oauth")
	}
	result, err := p.PollLogin(ctx, api.AuthLoginPollRequest{State: login.State})
	if err != nil || result.Status != api.AuthLoginStatusSuccess || result.Auth.Metadata["has_oauth"] != false || result.Auth.Metadata["has_key"] != true {
		t.Fatal("invalid key-only account")
	}
	if strings.Contains(string(result.Auth.StorageJSON), `"oauth"`) {
		t.Fatal("unexpected OAuth data")
	}
	if q, err := p.FetchQuota(ctx, api.QuotaFetchRequest{StorageJSON: result.Auth.StorageJSON}); err != nil || q.Subscription == nil || len(q.Groups) != 0 {
		t.Fatal("key-only must not invent quota")
	}
}

func TestHostMetadataRoundTrip(t *testing.T) {
	p := newProvider(device{}, nil)
	raw := []byte(`{"type":"qwen-plan","label":"测试账号","platform":"qianwen","api_key":"sk-sp-fixture.example"}`)
	var previous string
	for i := 0; i < 6; i++ {
		result, err := p.ParseAuth(t.Context(), api.AuthParseRequest{RawJSON: raw, FileName: "qwen-plan-fixture.json"})
		if err != nil || !result.Handled || i > 0 && result.Auth.Label != previous {
			t.Fatal("display label changed on reload")
		}
		previous = result.Auth.Label
		var merged map[string]any
		if json.Unmarshal(raw, &merged) != nil {
			t.Fatal("invalid record")
		}
		for k, v := range result.Auth.Metadata {
			merged[k] = v
		}
		raw, err = json.Marshal(merged)
		if err != nil {
			t.Fatal(err)
		}
	}
}

func TestRequireKeyOnNewAccount(t *testing.T) {
	ctx := t.Context()
	p := newProvider(device{}, nil)
	login, err := p.StartLogin(ctx, api.AuthLoginStartRequest{})
	if err != nil || login.State == "" {
		t.Fatal("start")
	}
	poll := func() api.AuthLoginPollResponse {
		r, err := p.PollLogin(ctx, api.AuthLoginPollRequest{State: login.State})
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	send := func(action string) int {
		b, _ := json.Marshal(map[string]string{"state": login.State, "action": action, "platform": "qianwen"})
		r, err := p.HandleManagement(ctx, api.ManagementRequest{Method: "POST", Path: "/qwen-plan/session", Body: b})
		if err != nil || strings.Contains(string(r.Body), "test-private-token") {
			t.Fatal("unsafe response")
		}
		return r.StatusCode
	}
	if send("save") == 200 || send("start") != 200 || send("complete") != 200 || poll().Status != api.AuthLoginStatusPending {
		t.Fatal("unexpected transition")
	}
	if send("save") != 400 || poll().Status != api.AuthLoginStatusPending {
		t.Fatal("OAuth must not replace the API key")
	}
}

func TestRejectUnknownEditTarget(t *testing.T) {
	ctx := t.Context()
	p := newProvider(device{}, nil)
	login, err := p.StartLogin(ctx, api.AuthLoginStartRequest{})
	if err != nil {
		t.Fatal(err)
	}
	for _, action := range []string{"start", "complete", "save"} {
		body, _ := json.Marshal(map[string]string{"state": login.State, "platform": "qianwen", "action": action, "auth_index": "other", "key": "sk-sp-test-placeholder"})
		r, err := p.HandleManagement(ctx, api.ManagementRequest{Method: "POST", Path: sessionPath, Body: body})
		if err != nil || r.StatusCode < 400 {
			t.Fatalf("unknown edit target accepted during %s", action)
		}
	}
	polled, err := p.PollLogin(ctx, api.AuthLoginPollRequest{State: login.State})
	if err != nil || polled.Status != api.AuthLoginStatusPending {
		t.Fatal("unexpected write after edit rejection")
	}
}
