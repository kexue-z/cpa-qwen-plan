package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"net/http"
	"regexp"
	"strings"
	"time"

	kit "github.com/TogetherWeOwn/cliproxy-provider-kit"
	api "github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

const namespace = "qplan"

var endpoints = map[string]string{
	"qianwen": "https://token-plan.maas.qianwenaiapi.com/compatible-mode/v1",
	"aliyun":  "https://token-plan.cn-beijing.maas.aliyuncs.com/compatible-mode/v1",
}
var modelID = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._:-]{0,127}$`)

func headers(key string) http.Header {
	return http.Header{"Authorization": {"Bearer " + key}, "Content-Type": {"application/json"}}
}

func (*provider) StaticModels(context.Context, api.StaticModelRequest) (api.ModelResponse, error) {
	return api.ModelResponse{Provider: id}, nil
}

type directoryEntry struct {
	models []string
	until  time.Time
}

// Only use a previously verified directory for the same account, endpoint and key.
func (p *provider) directory(ctx context.Context, r api.AuthModelRequest, a account) []string {
	key := sha256.Sum256([]byte(r.AuthID + "\x00" + a.Platform + "\x00" + a.Key))
	ctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	for attempt := 0; attempt < 2 && r.HTTPClient != nil && ctx.Err() == nil; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				break
			case <-time.After(250 * time.Millisecond):
			}
			if ctx.Err() != nil {
				break
			}
		}
		call, stop := context.WithTimeout(ctx, 3*time.Second)
		res, err := r.HTTPClient.Do(call, api.HTTPRequest{Method: "GET", URL: endpoints[a.Platform] + "/models", Headers: headers(a.Key)})
		stop()
		if err != nil {
			continue
		}
		if res.StatusCode == 401 || res.StatusCode == 403 {
			p.mu.Lock()
			delete(p.directories, key)
			p.mu.Unlock()
			return nil
		}
		if res.StatusCode >= 500 || res.StatusCode == 408 {
			continue
		}
		if res.StatusCode != 200 {
			break
		}
		var directory struct{ Data []struct{ ID string } }
		if json.Unmarshal(res.Body, &directory) != nil {
			continue
		}
		var models []string
		for _, m := range directory.Data {
			if modelID.MatchString(m.ID) {
				models = append(models, m.ID)
			}
		}
		if len(models) == 0 {
			continue
		}
		if r.AuthID != "" {
			p.mu.Lock()
			if p.directories == nil {
				p.directories = make(map[[32]byte]directoryEntry)
			}
			for k, v := range p.directories {
				if !time.Now().Before(v.until) {
					delete(p.directories, k)
				}
			}
			p.directories[key] = directoryEntry{models, time.Now().Add(30 * time.Minute)}
			p.mu.Unlock()
		}
		return models
	}
	p.mu.Lock()
	entry := p.directories[key]
	p.mu.Unlock()
	if time.Now().Before(entry.until) {
		return entry.models
	}
	return []string{"auto"}
}

func (p *provider) ModelsForAuth(ctx context.Context, r api.AuthModelRequest) (api.ModelResponse, error) {
	out := api.ModelResponse{Provider: id}
	a, err := decode(r.StorageJSON)
	if err != nil || a.Disabled || a.Key == "" {
		return out, err
	}
	models := p.directory(ctx, r, a)
	seen := map[string]bool{}
	for _, model := range models {
		if !seen[model] {
			out.Models = append(out.Models, api.ModelInfo{ID: namespace + "/" + model, Name: model, DisplayName: model, Object: "model", OwnedBy: id, Type: id})
			seen[model] = true
		}
	}
	return out, nil
}

func executor() kit.Passthrough {
	return kit.Passthrough{Provider: id, BuildRequest: build, PrepareHTTP: func(context.Context, api.ExecutorHTTPRequest) (api.HTTPRequest, error) {
		return api.HTTPRequest{}, failure(403, "仅限套餐推理端点")
	}}
}

// build forwards native OpenAI Responses payloads straight to the upstream
// Responses endpoint, keeping chat-completions input on Chat Completions.
func build(_ context.Context, r api.ExecutorRequest) (api.HTTPRequest, error) {
	var req api.HTTPRequest
	a, err := decode(r.StorageJSON)
	if err != nil || a.Disabled || a.Key == "" {
		return req, failure(403, "需启用账号并填写套餐专用 Key")
	}
	var body map[string]json.RawMessage
	model := strings.TrimPrefix(r.Model, namespace+"/")
	if !modelID.MatchString(model) || json.Unmarshal(r.Payload, &body) != nil || body == nil {
		return req, failure(400, "无效的模型或请求体")
	}
	body["model"], _ = json.Marshal(model)
	body["stream"], _ = json.Marshal(r.Stream)
	path := "/chat/completions"
	if r.SourceFormat == "openai-response" || (r.SourceFormat == "" && r.Format == "openai-response") {
		path = "/responses"
	}
	req = api.HTTPRequest{Method: "POST", URL: endpoints[a.Platform] + path, Headers: headers(a.Key)}
	if r.Stream {
		req.Headers.Set("Accept", "text/event-stream")
	}
	req.Body, err = json.Marshal(body)
	return req, err
}
