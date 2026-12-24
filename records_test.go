package main

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	kit "github.com/TogetherWeOwn/cliproxy-provider-kit"
	"github.com/kexue-z/cpa-qwen-plan/internal/plan"
	api "github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

const recordFixture = `{"type":"qwen-plan","platform":"aliyun","label":"测试","disabled":true,"api_key":"sk-sp-mock-old-key-123","extra":{"n":9007199254740993}}`

func recordMock(t *testing.T, files []api.HostAuthFileEntry, replies map[string]api.HostAuthGetResponse) kit.Caller {
	t.Helper()
	return kit.CallerFunc(func(ctx context.Context, method string, body []byte) ([]byte, error) {
		var result any
		switch method {
		case "host.auth.list":
			if string(body) != "{}" {
				t.Fatal("unexpected list request")
			}
			result = map[string]any{"files": files}
		case "host.auth.get":
			var req map[string]string
			if json.Unmarshal(body, &req) != nil || len(req) != 1 {
				t.Fatal("unexpected get request")
			}
			got, ok := replies[req["auth_index"]]
			if !ok {
				t.Fatal("attempted get for an unapproved index")
			}
			result = got
		default:
			t.Fatalf("unexpected host method %s", method)
		}
		return json.Marshal(map[string]any{"ok": true, "result": result})
	})
}

func TestRecordListAndLoad(t *testing.T) {
	files := []api.HostAuthFileEntry{
		{AuthIndex: "foreign", Provider: "other", Type: id, Name: "qwen-plan.json"},
		{AuthIndex: "mixed", Provider: id, Type: "other", Name: "mixed.json"},
		{AuthIndex: "runtime", Provider: id, RuntimeOnly: true, Name: "virtual.json"},
		{AuthIndex: "mem", Provider: id, Source: "memory", Name: "missing.json"},
		{AuthIndex: "dup", Provider: id, Name: "first.json"},
		{AuthIndex: "dup", Provider: "other", Name: "second.json"},
		{AuthIndex: "traversal", Provider: id, Name: `..\other.json`},
		{Type: id, Name: "disk.json"},
		{AuthIndex: "one", Provider: id, Type: id, Name: "MyFile.json", Source: "file", Path: "/private/MyFile.json", Label: "host-only", Disabled: true},
		{AuthIndex: "two", Type: id, Name: "two.json"},
	}
	host := recordMock(t, files, map[string]api.HostAuthGetResponse{
		"one": {AuthIndex: "one", Name: "MyFile.json", Path: "/private/MyFile.json", JSON: []byte(recordFixture)},
		"two": {AuthIndex: "two", Name: "two.json", JSON: []byte(`{"type":"qwen-plan","platform":"qianwen","oauth":{"access_token":"mock-access","refresh_token":"mock-refresh"}}`)},
	})
	ctx := t.Context()
	list, err := listRecords(ctx, host)
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(list)
	if err != nil || string(b) != `[{"auth_index":"one","name":"MyFile.json","platform":"aliyun","label":"测试","has_key":true,"has_oauth":false,"disabled":true},{"auth_index":"two","name":"two.json","platform":"qianwen","label":"","has_key":false,"has_oauth":true,"disabled":false}]` {
		t.Fatal("unexpected browser fields or record selection")
	}
	for _, index := range []string{"foreign", "mixed", "runtime", "mem", "dup", "traversal", "", "missing"} {
		if _, raw, err := loadRecord(ctx, host, index); err == nil || raw != nil {
			t.Fatal("untrusted record returned")
		}
	}
	info, raw, err := loadRecord(ctx, host, "one")
	if err != nil || info != list[0] || string(raw) != recordFixture {
		t.Fatal("physical JSON with api_key was not retained")
	}
	data, err := mergeRecord(info, raw, "", &plan.Token{Access: "mock-access", Refresh: "mock-refresh"})
	if err != nil {
		t.Fatal(err)
	}
	a, err := decode(data.StorageJSON)
	if err != nil || a.Key != "sk-sp-mock-old-key-123" || a.Token.Access != "mock-access" || a.Token.Refresh != "mock-refresh" || !a.Disabled || a.Label != "测试" || !strings.Contains(string(data.StorageJSON), `"extra":{"n":9007199254740993}`) {
		t.Fatal("OAuth update lost existing fields")
	}
	if data.ID != info.Name || data.FileName != info.Name || !data.Disabled || data.Metadata["has_oauth"] != true || data.Metadata["has_key"] != true {
		t.Fatal("incorrect parsed identity or metadata")
	}
	metadata, _ := json.Marshal(data.Metadata)
	if strings.Contains(string(metadata), "mock-") {
		t.Fatal("credential leaked into metadata")
	}
}

func TestRecordMergeKeyAndOAuth(t *testing.T) {
	info := recordInfo{Name: "existing.json", Platform: "qianwen"}
	raw := []byte(`{"type":"qwen-plan","platform":"qianwen","api_key":"sk-sp-mock-old-key-123","oauth":{"access_token":"mock-access","refresh_token":"mock-refresh","extension":123}}`)
	data, err := mergeRecord(info, raw, "sk-sp-mock-new-key-456", nil)
	if err != nil {
		t.Fatal(err)
	}
	a, err := decode(data.StorageJSON)
	if err != nil || a.Key != "sk-sp-mock-new-key-456" || a.Token.Access != "mock-access" || a.Token.Refresh != "mock-refresh" || !strings.Contains(string(data.StorageJSON), `"extension":123`) {
		t.Fatal("key replacement did not preserve OAuth")
	}
	data, err = mergeRecord(info, raw, "sk-sp-mock-new-key-456", &plan.Token{Access: "mock-next"})
	if err != nil {
		t.Fatal(err)
	}
	a, err = decode(data.StorageJSON)
	if err != nil || a.Key != "sk-sp-mock-new-key-456" || a.Token.Access != "mock-next" || a.Token.Refresh != "" || !strings.Contains(string(data.StorageJSON), `"extension":123`) {
		t.Fatal("new authorization retained stale refresh token or lost extensions")
	}
}

func TestRecordRejectUnsafeInput(t *testing.T) {
	for _, name := range []string{"", "..", "no-extension", "../bad.json", `/bad.json`, `C:bad.json`, `dir\bad.json`, " bad.json", "bad\x00.json"} {
		if _, err := mergeRecord(recordInfo{Name: name, Platform: "aliyun"}, []byte(recordFixture), "", nil); err == nil {
			t.Fatalf("accepted unsafe file name %q", name)
		}
	}
	info := recordInfo{Name: "existing.json", Platform: "aliyun"}
	for _, key := range []string{"sk-sp-************", "mock-invalid"} {
		if _, err := mergeRecord(info, []byte(recordFixture), key, nil); err == nil || strings.Contains(err.Error(), key) {
			t.Fatal("invalid key accepted or disclosed")
		}
	}
	if _, err := mergeRecord(info, []byte(recordFixture), "", &plan.Token{}); err == nil {
		t.Fatal("empty grant accepted")
	}
	info.Platform = "qianwen"
	if _, err := mergeRecord(info, []byte(recordFixture), "", nil); err == nil {
		t.Fatal("mismatched platform accepted")
	}
}

func TestRecordRejectSubstitution(t *testing.T) {
	files := []api.HostAuthFileEntry{{AuthIndex: "one", Provider: id, Name: "one.json"}}
	for _, got := range []api.HostAuthGetResponse{
		{AuthIndex: "two", Name: "one.json", JSON: []byte(recordFixture)},
		{AuthIndex: "one", Name: "../one.json", JSON: []byte(recordFixture)},
		{AuthIndex: "one", Name: "other.json", JSON: []byte(recordFixture)},
		{AuthIndex: "one", Name: "one.json", JSON: []byte(strings.Replace(recordFixture, id, "other", 1))},
		{AuthIndex: "one", Name: "one.json", JSON: []byte(strings.Replace(recordFixture, "测试", "sk-sp-mock-old-key-123", 1))},
	} {
		host := recordMock(t, files, map[string]api.HostAuthGetResponse{"one": got})
		if info, raw, err := loadRecord(t.Context(), host, "one"); err == nil || raw != nil || info != (recordInfo{}) || strings.Contains(err.Error(), "mock-") {
			t.Fatal("accepted or exposed an invalid record")
		}
		if list, err := listRecords(t.Context(), host); err != nil || len(list) != 0 {
			t.Fatal("invalid record was listed")
		}
	}
}

func TestRecordHostErrors(t *testing.T) {
	for _, body := range []string{"", `{"ok":false,"error":{"message":"mock-secret"}}`, `{"ok":true,"result":{"files":"mock-secret"}}`, `{"result":{"files":[]}}`} {
		host := kit.CallerFunc(func(context.Context, string, []byte) ([]byte, error) {
			if body == "" {
				return nil, errors.New("mock-secret")
			}
			return []byte(body), nil
		})
		if _, err := listRecords(t.Context(), host); err == nil || strings.Contains(err.Error(), "mock-secret") {
			t.Fatal("host error ignored or leaked")
		}
	}
}
