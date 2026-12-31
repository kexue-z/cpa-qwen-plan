package main

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	api "github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

const cpaDeviceSource = `package main

import (
	"context"
	"errors"
	"github.com/kexue-z/cpa-qwen-plan/internal/plan"
)

type cpaDevice struct{}

func (cpaDevice) Start(context.Context) (plan.Flow, error) {
	return plan.Flow{URL: "https://fixture.invalid/authorize", DeviceToken: "fixture-device"}, nil
}
func (cpaDevice) Complete(_ context.Context, flow plan.Flow, _ string) (plan.Token, error) {
	if flow.DeviceToken != "fixture-device" {
		return plan.Token{}, errors.New("unexpected device flow")
	}
	return plan.Token{Access: "fixture-cpa-oauth"}, nil
}
func (cpaDevice) Usage(_ context.Context, token plan.Token) (plan.Quota, error) {
	if token.Access != "fixture-cpa-oauth" {
		return plan.Quota{}, errors.New("unexpected quota token")
	}
	return plan.Quota{Tier: "Pro", Windows: []plan.Window{{Label: "月", Remaining: 0.4}}}, nil
}
`

// CPA_TEST_EXE enables a disposable real host with mock OAuth, quota and inference.
func TestCPA(t *testing.T) {
	exe := os.Getenv("CPA_TEST_EXE")
	if exe == "" {
		t.Skip("set CPA_TEST_EXE to enable host integration")
	}
	root := t.TempDir()
	admin, client := rand.Text(), rand.Text()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	temp := func(name string, content []byte) string {
		path := filepath.Join(root, name)
		must(os.WriteFile(path, content, 0600))
		return path
	}
	const planKey = "sk-sp-fixture.cpa.example"
	const replacementKey = "sk-sp-fixture.replacement.example"
	const model = "fixture-cpa-chat"
	var rotated atomic.Bool
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key, phase := planKey, "original"
		if rotated.Load() {
			key, phase = replacementKey, "replacement"
		}
		if r.Header.Get("Authorization") != "Bearer "+key {
			t.Errorf("%s: expected %s plan key", r.URL.Path, phase)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.Method + " " + r.URL.Path {
		case "GET /models":
			fmt.Fprintf(w, `{"object":"list","data":[{"id":%q,"object":"model"}]}`, model)
		case "POST /chat/completions":
			var chat struct {
				Model    string
				Stream   bool
				Messages []struct{ Role, Content string }
			}
			if json.NewDecoder(r.Body).Decode(&chat) != nil || chat.Model != model ||
				len(chat.Messages) != 1 || chat.Messages[0].Role != "user" || chat.Messages[0].Content != "ping" {
				t.Error("unexpected upstream chat request")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if chat.Stream {
				if r.Header.Get("Accept") != "text/event-stream" {
					t.Error("missing event stream request header")
				}
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprintf(w, `data: {"id":"chatcmpl-fixture","object":"chat.completion.chunk","model":%q,"choices":[{"index":0,"delta":{"content":"fixture-stream"}}]}`+"\n\n", model)
				w.(http.Flusher).Flush()
				fmt.Fprintf(w, `data: {"id":"chatcmpl-fixture","object":"chat.completion.chunk","model":%q,"choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`+"\n\ndata: [DONE]\n\n", model)
				return
			}
			fmt.Fprintf(w, `{"id":"chatcmpl-fixture","object":"chat.completion","model":%q,"choices":[{"index":0,"message":{"role":"assistant","content":"fixture-pong"},"finish_reason":"stop"}]}`, model)
		case "POST /responses":
			var rr struct {
				Model  string           `json:"model"`
				Stream bool             `json:"stream"`
				Input  []map[string]any `json:"input"`
				Tools  []map[string]any `json:"tools"`
			}
			if json.NewDecoder(r.Body).Decode(&rr) != nil || rr.Model != model ||
				len(rr.Input) != 2 || rr.Input[0]["role"] != "developer" || len(rr.Tools) != 1 {
				t.Error("unexpected upstream responses request")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if rr.Stream {
				if r.Header.Get("Accept") != "text/event-stream" {
					t.Error("missing event stream header on responses")
				}
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprintf(w, "event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_fixture\",\"object\":\"response\",\"model\":%q}}\n\n", model)
				w.(http.Flusher).Flush()
				fmt.Fprintf(w, "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"item_id\":\"msg_fixture\",\"delta\":\"fixture-resp-stream\"}\n\n")
				fmt.Fprintf(w, "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_fixture\",\"object\":\"response\",\"model\":%q,\"status\":\"completed\",\"output\":[]}}\n\n", model)
				return
			}
			fmt.Fprintf(w, `{"id":"resp_fixture","object":"response","model":%q,"status":"completed","output":[{"id":"msg_fixture","type":"message","role":"assistant","content":[{"type":"output_text","text":"fixture-resp-pong","annotations":[]}]}]}`, model)
		default:
			t.Errorf("unexpected upstream request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(upstream.Close)
	if !upstream.Listener.Addr().(*net.TCPAddr).IP.IsLoopback() {
		t.Fatal("refusing non-loopback upstream")
	}
	dir, err := os.Getwd()
	must(err)
	replace := map[string]string{filepath.Join(dir, "cpa_device.go"): temp("cpa_device.go", []byte(cpaDeviceSource))}
	patch := func(name, old, replacement string) {
		t.Helper()
		path := filepath.Join(dir, name)
		source, err := os.ReadFile(path)
		must(err)
		if old == "" || bytes.Count(source, []byte(old)) != 1 {
			t.Fatalf("cannot safely mock Qianwen in %s: expected exactly one replacement", name)
		}
		replace[path] = temp(name, bytes.Replace(source, []byte(old), []byte(replacement), 1))
	}
	patch("models.go", endpoints["qianwen"], upstream.URL)
	patch("main.go", "plan.NewQianwen()", "cpaDevice{}")
	overlay, err := json.Marshal(map[string]any{"Replace": replace})
	must(err)
	ext := map[string]string{"windows": "dll", "linux": "so"}[runtime.GOOS]
	lib := filepath.Join(root, "plugins", runtime.GOOS, runtime.GOARCH, "qwen-plan."+ext)
	must(os.MkdirAll(filepath.Dir(lib), 0700))
	must(os.Mkdir(filepath.Join(root, "auth"), 0700))
	build := exec.Command("go", "build", "-trimpath", "-overlay", temp("overlay.json", overlay), "-buildmode=c-shared", "-o", lib, ".")
	build.Stderr = os.Stderr
	must(build.Run())
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	must(err)
	port := listener.Addr().(*net.TCPAddr).Port
	must(listener.Close())
	temp("config.yaml", []byte(fmt.Sprintf(`config-version: 8
server: {host: 127.0.0.1, port: %d}
management: {secret-key: '%s', disable-control-panel: true}
access: {api-keys: ['%s']}
oauth: {auth-dir: './auth'}
plugins:
  enabled: true
  dir: plugins
  configs:
    qwen-plan: {enabled: true}
`, port, admin, client)))
	baseURL := fmt.Sprintf("http://127.0.0.1:%d", port)
	start := func() func() {
		cmd := exec.Command(exe, "-config", "config.yaml", "-local-model")
		cmd.Dir = root
		// Isolate credential stores and send any non-loopback proxy traffic to a closed port.
		cmd.Env = []string{
			"HOME=" + root, "USERPROFILE=" + root, "TEMP=" + root, "TMP=" + root,
			"HTTP_PROXY=http://127.0.0.1:1", "HTTPS_PROXY=http://127.0.0.1:1", "NO_PROXY=127.0.0.1,::1",
		}
		must(cmd.Start())
		stop := func() {
			if cmd.ProcessState == nil {
				_ = cmd.Process.Kill()
				_ = cmd.Wait()
			}
		}
		t.Cleanup(stop)
		for range 150 {
			conn, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), time.Second)
			if err == nil {
				conn.Close()
				return stop
			}
			time.Sleep(100 * time.Millisecond)
		}
		t.Fatal("host not listening")
		return stop
	}
	host := &http.Client{
		Timeout:       10 * time.Second,
		Transport:     &http.Transport{DisableKeepAlives: true},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	redact := strings.NewReplacer(planKey, "[key]", replacementKey, "[key]", "fixture-cpa-oauth", "[token]", client, "[client]", admin, "[admin]")
	call := func(path, key string, body any, status int, out any) {
		t.Helper()
		operation, _, _ := strings.Cut(path, "?")
		if fields, ok := body.(map[string]any); ok && fields["action"] != nil {
			operation += fmt.Sprintf(" action=%s", fields["action"])
		}
		verb := "GET"
		var b bytes.Buffer
		if body != nil {
			verb = "POST"
			must(json.NewEncoder(&b).Encode(body))
		}
		req, err := http.NewRequest(verb, baseURL+path, &b)
		must(err)
		req.Header.Set("Content-Type", "application/json")
		if key != "" {
			req.Header.Set("Authorization", "Bearer "+key)
		}
		deadline := time.Now().Add(5 * time.Second)
		for {
			resp, err := host.Do(req)
			if err != nil {
				t.Fatalf("%s: host unavailable", operation)
			}
			if resp.StatusCode == status {
				defer resp.Body.Close()
				if out != nil {
					raw, readErr := io.ReadAll(resp.Body)
					if readErr != nil || json.Unmarshal(raw, out) != nil {
						t.Fatalf("%s: decode response (len=%d, err=%v): %s", operation, len(raw), readErr, redact.Replace(string(raw)))
					}
				}
				return
			}
			var problem struct{ Error json.RawMessage }
			_ = json.NewDecoder(resp.Body).Decode(&problem)
			resp.Body.Close()
			var detail struct{ Message string }
			if json.Unmarshal(problem.Error, &detail) != nil {
				_ = json.Unmarshal(problem.Error, &detail.Message)
			}
			// CPA can publish the model before its scheduler sees the credential.
			if (path == "/v1/chat/completions" || path == "/v1/responses") && resp.StatusCode == 503 &&
				strings.HasPrefix(detail.Message, "auth_not_found:") && time.Now().Before(deadline) {
				time.Sleep(100 * time.Millisecond)
				req.Body, err = req.GetBody()
				must(err)
				continue
			}
			t.Fatalf("%s got %d, want %d: %s", operation, resp.StatusCode, status, redact.Replace(detail.Message))
		}
	}
	stop := start()
	const path = "/v0/management/qwen-plan/session"
	const label = "集成测试 Pro"
	call(path, "", map[string]string{}, 401, nil)
	newState := func() string {
		t.Helper()
		var session struct{ State string }
		call("/v8/management/oauth/auth-url?provider=qwen-plan", admin, nil, 200, &session)
		if session.State == "" {
			t.Fatal("missing login state")
		}
		return session.State
	}
	checkStatus := func(state string) {
		t.Helper()
		var result struct{ Status string }
		call("/v8/management/oauth/status?state="+state, admin, nil, 200, &result)
		if result.Status != "ok" {
			t.Fatalf("oauth/status: got %q, want ok", redact.Replace(result.Status))
		}
	}
	// CPA uses its local login state to persist even a key-only credential.
	state := newState()
	call(path, admin, map[string]any{
		"state": state, "action": "save", "platform": "qianwen", "key": planKey, "label": label,
	}, 200, nil)
	checkStatus(state)
	var index, filename string
	verify := func() {
		t.Helper()
		var credentials struct {
			Files []struct {
				Provider, Name, Label string
				Index                 string `json:"auth_index"`
			}
		}
		call("/v8/management/credentials", admin, nil, 200, &credentials)
		if len(credentials.Files) != 1 {
			t.Fatalf("credentials: got %d files, want 1", len(credentials.Files))
		}
		file := credentials.Files[0]
		if file.Provider != "qwen-plan" || file.Index == "" || file.Name == "" {
			t.Fatal("credentials: expected a named, indexed qwen-plan credential")
		}
		if !strings.Contains(file.Label, label) {
			t.Fatal("credentials: missing account remark in display label")
		}
		if index == "" {
			index, filename = file.Index, file.Name
		}
		if file.Index != index || file.Name != filename {
			t.Fatalf("credentials: auth_index changed=%t, filename changed=%t", file.Index != index, file.Name != filename)
		}
		entries, err := os.ReadDir(filepath.Join(root, "auth"))
		must(err)
		var persisted []string
		for _, entry := range entries {
			if !entry.IsDir() && strings.EqualFold(filepath.Ext(entry.Name()), ".json") {
				persisted = append(persisted, entry.Name())
			}
		}
		if len(persisted) != 1 || persisted[0] != filename {
			t.Fatalf("auth directory: got %d JSON files, want only the original filename", len(persisted))
		}
		const publicModel = "qplan/" + model
		// The host can start listening before it registers models for restored credentials.
		type entry struct{ ID string }
		deadline := time.Now().Add(10 * time.Second)
		for {
			var models struct{ Data []entry }
			call("/v1/models", client, nil, 200, &models)
			if slices.Contains(models.Data, entry{ID: publicModel}) {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("/v1/models missing %s (got %d models)", publicModel, len(models.Data))
			}
			time.Sleep(100 * time.Millisecond)
		}
		var reply struct {
			Choices []struct {
				Message struct{ Role, Content string }
			}
		}
		call("/v1/chat/completions", client, map[string]any{
			"model": publicModel, "messages": []map[string]string{{"role": "user", "content": "ping"}},
		}, 200, &reply)
		if len(reply.Choices) != 1 || reply.Choices[0].Message.Role != "assistant" || reply.Choices[0].Message.Content != "fixture-pong" {
			t.Fatal("missing simulated chat response")
		}
	}
	verifyResponses := func() {
		t.Helper()
		var rreply struct {
			Object string `json:"object"`
			Model  string `json:"model"`
			Output []struct {
				Content []struct{ Text string } `json:"content"`
			} `json:"output"`
		}
		call("/v1/responses", client, map[string]any{
			"model": "qplan/" + model,
			"input": []map[string]any{
				{"type": "message", "role": "developer", "content": []map[string]string{{"type": "input_text", "text": "sys"}}},
				{"type": "message", "role": "user", "content": []map[string]string{{"type": "input_text", "text": "ping"}}},
			},
			"tools": []map[string]any{{"type": "function", "name": "echo", "parameters": map[string]any{"type": "object"}}},
		}, 200, &rreply)
		if rreply.Object != "response" || rreply.Model != model || len(rreply.Output) != 1 ||
			len(rreply.Output[0].Content) == 0 || rreply.Output[0].Content[0].Text != "fixture-resp-pong" {
			t.Fatalf("missing simulated native responses reply: %+v", rreply)
		}
	}
	verify()
	verifyResponses()
	respStreamBody := fmt.Sprintf(`{"model":"qplan/%s","stream":true,"input":[{"type":"message","role":"developer","content":[{"type":"input_text","text":"sys"}]},{"type":"message","role":"user","content":[{"type":"input_text","text":"ping"}]}],"tools":[{"type":"function","name":"echo"}]}`, model)
	respReq, err := http.NewRequest(http.MethodPost, baseURL+"/v1/responses", strings.NewReader(respStreamBody))
	must(err)
	respReq.Header = headers(client)
	respResp, err := host.Do(respReq)
	must(err)
	respBytes, err := io.ReadAll(io.LimitReader(respResp.Body, 256<<10))
	respResp.Body.Close()
	must(err)
	if respResp.StatusCode != 200 || !strings.HasPrefix(respResp.Header.Get("Content-Type"), "text/event-stream") ||
		!bytes.Contains(respBytes, []byte("fixture-resp-stream")) || !bytes.Contains(respBytes, []byte("response.completed")) {
		t.Fatalf("incomplete native responses stream (HTTP %d): %s", respResp.StatusCode, redact.Replace(string(respBytes[:min(len(respBytes), 2000)])))
	}
	stream := fmt.Sprintf(`{"model":"qplan/%s","stream":true,"messages":[{"role":"user","content":"ping"}]}`, model)
	req, err := http.NewRequest(http.MethodPost, baseURL+"/v1/chat/completions", strings.NewReader(stream))
	must(err)
	req.Header = headers(client)
	resp, err := host.Do(req)
	must(err)
	body, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	resp.Body.Close()
	must(err)
	if resp.StatusCode != 200 || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") ||
		!bytes.Contains(body, []byte("fixture-stream")) || !bytes.Contains(body, []byte(`"finish_reason":"stop"`)) ||
		!bytes.Contains(body, []byte("data: [DONE]")) {
		t.Fatalf("incomplete streaming chat response (HTTP %d)", resp.StatusCode)
	}
	stop()
	stop = start()
	verify()

	selectAccount := func(hasOAuth bool) string {
		t.Helper()
		state := newState()
		var result struct{ Accounts []map[string]any }
		call(path, admin, map[string]any{"action": "accounts", "state": state}, 200, &result)
		if len(result.Accounts) != 1 {
			t.Fatalf("accounts: got %d records, want 1", len(result.Accounts))
		}
		account := result.Accounts[0]
		want := map[string]any{
			"auth_index": index, "name": filename, "platform": "qianwen",
			"has_key": true, "has_oauth": hasOAuth, "disabled": false,
		}
		for field, value := range want {
			if account[field] != value {
				t.Fatalf("accounts: missing or incorrect %s (expected has_oauth=%t)", field, hasOAuth)
			}
		}
		if remark, _ := account["label"].(string); !strings.Contains(remark, label) {
			t.Fatal("accounts: missing account remark")
		}
		return state
	}
	verifyOAuth := func() {
		t.Helper()
		verify()
		var quota api.QuotaFetchResponse
		call("/v8/management/plugins/qwen-plan/quota", admin, map[string]string{"auth_index": index}, 200, &quota)
		if quota.Subscription == nil || quota.Subscription.TierName != "Pro" || len(quota.Groups) != 1 {
			t.Fatalf("quota: expected Pro with one group, got %d groups", len(quota.Groups))
		}
		group := quota.Groups[0]
		if group.DisplayName != "千问 AI" || len(group.Buckets) != 1 ||
			group.Buckets[0].Window != "月" || group.Buckets[0].RemainingFraction != 0.4 {
			t.Fatal("quota: expected 千问 AI monthly bucket with 40% remaining")
		}
	}

	// Add quota access without resubmitting the inference key or remark.
	state = selectAccount(false)
	update := map[string]any{"action": "start", "state": state, "auth_index": index, "platform": "qianwen"}
	var flow struct{ URL string }
	call(path, admin, update, 200, &flow)
	if flow.URL != "https://fixture.invalid/authorize" {
		t.Fatal("start: expected the mock device authorization URL")
	}
	update["action"] = "complete"
	var completed struct{ Authorized bool }
	call(path, admin, update, 200, &completed)
	if !completed.Authorized {
		t.Fatal("complete: expected mock device authorization")
	}
	update["action"], update["include_oauth"] = "save", true
	call(path, admin, update, 200, nil)
	checkStatus(state)
	verifyOAuth()
	stop()
	stop = start()
	verifyOAuth()

	// Renew an existing expired grant without entering a new API key.
	stop()
	authPath := filepath.Join(root, "auth", filename)
	raw, err := os.ReadFile(authPath)
	must(err)
	var data map[string]any
	must(json.Unmarshal(raw, &data))
	data["oauth"] = map[string]any{"access_token": "expired-fixture", "expires_at": "2001-01-01T00:00:00Z"}
	data["excluded_models"] = []string{"qplan/auto"}
	raw, err = json.Marshal(data)
	must(err)
	must(os.WriteFile(authPath, raw, 0600))
	stop = start()
	state = selectAccount(true)
	update = map[string]any{"action": "start", "state": state, "auth_index": index, "platform": "qianwen"}
	call(path, admin, update, 200, &flow)
	update["action"] = "complete"
	call(path, admin, update, 200, &completed)
	update["action"], update["include_oauth"] = "save", true
	call(path, admin, update, 200, nil)
	checkStatus(state)
	raw, err = os.ReadFile(authPath)
	must(err)
	if !bytes.Contains(raw, []byte("fixture-cpa-oauth")) || !bytes.Contains(raw, []byte("qplan/auto")) {
		t.Fatal("renewed OAuth or exclusions missing on disk")
	}
	verifyOAuth()
	stop()
	stop = start()
	verifyOAuth()

	// Replace only the key in a fresh session, with no device flow.
	state = selectAccount(true)
	rotated.Store(true)
	call(path, admin, map[string]any{
		"action": "save", "state": state, "auth_index": index, "platform": "qianwen", "key": replacementKey,
	}, 200, nil)
	checkStatus(state)
	verifyOAuth()
	stop()
	start()
	verifyOAuth()
	selectAccount(true)
}
