package main

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"time"
	"unicode"

	kit "github.com/TogetherWeOwn/cliproxy-provider-kit"
	"github.com/kexue-z/cpa-qwen-plan/internal/plan"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	api "github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

type recordInfo struct {
	Index        string `json:"auth_index"`
	Name         string `json:"name"`
	Platform     string `json:"platform"`
	Label        string `json:"label"`
	HasKey       bool   `json:"has_key"`
	QuotaExpired bool   `json:"quota_expired,omitempty"`
	HasOAuth     bool   `json:"has_oauth"`
	Disabled     bool   `json:"disabled"`
}

func recordCall(ctx context.Context, host kit.Caller, method string, request, result any) error {
	if host == nil {
		return failure(503, "宿主认证服务不可用")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	body, err := json.Marshal(request)
	if err != nil {
		return failure(400, "认证请求格式错误")
	}
	resp, err := host.Call(ctx, method, body)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	var env pluginabi.Envelope
	if err != nil || json.Unmarshal(resp, &env) != nil || !env.OK || env.Error != nil || json.Unmarshal(env.Result, result) != nil {
		return failure(502, "宿主认证请求失败，请稍后重试")
	}
	return nil
}

func validRecordName(name string) bool {
	return name == strings.TrimSpace(name) && filepath.IsLocal(name) &&
		!strings.ContainsAny(name, `/\:`) && strings.IndexFunc(name, unicode.IsControl) < 0 &&
		len(name) > len(".json") && strings.EqualFold(filepath.Ext(name), ".json")
}

func recordFiles(ctx context.Context, host kit.Caller) ([]api.HostAuthFileEntry, error) {
	var result struct {
		Files []api.HostAuthFileEntry `json:"files"`
	}
	if err := recordCall(ctx, host, pluginabi.MethodHostAuthList, struct{}{}, &result); err != nil {
		return nil, err
	}
	if result.Files == nil {
		return nil, failure(502, "宿主认证列表格式错误")
	}
	// get resolves the first matching index across all providers.
	counts := make(map[string]int, len(result.Files))
	for _, f := range result.Files {
		counts[f.AuthIndex]++
	}
	files := result.Files[:0]
	for _, f := range result.Files {
		provider := f.Provider
		if provider == "" {
			provider = f.Type
		}
		if provider != id || (f.Type != "" && f.Type != id) || f.RuntimeOnly || (f.Source != "" && f.Source != "file") {
			continue
		}
		if f.AuthIndex == "" || strings.TrimSpace(f.AuthIndex) != f.AuthIndex || counts[f.AuthIndex] != 1 || !validRecordName(f.Name) {
			continue
		}
		files = append(files, f)
	}
	return files, nil
}

func readRecord(ctx context.Context, host kit.Caller, f api.HostAuthFileEntry) (recordInfo, []byte, error) {
	var got api.HostAuthGetResponse
	req := api.HostAuthGetRequest{AuthIndex: f.AuthIndex}
	if err := recordCall(ctx, host, pluginabi.MethodHostAuthGet, req, &got); err != nil {
		return recordInfo{}, nil, err
	}
	if got.AuthIndex != f.AuthIndex || got.Name != f.Name || (f.Path != "" && got.Path != f.Path) {
		return recordInfo{}, nil, failure(409, "认证记录已变更，请刷新列表")
	}
	a, err := decode(got.JSON)
	if err != nil {
		return recordInfo{}, nil, err
	}
	info := recordInfo{
		Index: f.AuthIndex, Name: f.Name, Platform: a.Platform, Label: a.Label,
		QuotaExpired: a.Token.Access != "" && !a.Token.Expiry.IsZero() && !a.Token.Expiry.After(time.Now()),
		HasKey:       a.Key != "", HasOAuth: a.Token.Access != "", Disabled: a.Disabled || f.Disabled,
	}
	if a.containsSecret(info.Name) || a.containsSecret(info.Index) {
		return recordInfo{}, nil, failure(400, "认证记录包含敏感展示字段")
	}
	return info, got.JSON, nil
}

func listRecords(ctx context.Context, host kit.Caller) ([]recordInfo, error) {
	files, err := recordFiles(ctx, host)
	if err != nil {
		return nil, err
	}
	out := make([]recordInfo, 0, len(files))
	for _, f := range files {
		info, _, err := readRecord(ctx, host, f)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			continue
		}
		out = append(out, info)
	}
	return out, nil
}

func loadRecord(ctx context.Context, host kit.Caller, index string) (recordInfo, []byte, error) {
	files, err := recordFiles(ctx, host)
	if err != nil {
		return recordInfo{}, nil, err
	}
	for _, f := range files {
		if f.AuthIndex == index {
			return readRecord(ctx, host, f)
		}
	}
	return recordInfo{}, nil, failure(404, "未找到对应的千问认证记录，请刷新列表")
}

func mergeRecord(info recordInfo, raw []byte, key string, token *plan.Token) (api.AuthData, error) {
	a, err := decode(raw)
	if err != nil {
		return api.AuthData{}, err
	}
	if !validRecordName(info.Name) || a.Platform != info.Platform || (info.Disabled && !a.Disabled) {
		return api.AuthData{}, failure(409, "认证记录已变更，请刷新列表")
	}
	if msg := keyError(key); msg != "" {
		return api.AuthData{}, failure(400, msg)
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		return api.AuthData{}, failure(400, "认证文件格式错误")
	}
	// encoding/json matches struct fields case-insensitively, but maps and CPA do not.
	for name := range fields {
		switch strings.ToLower(name) {
		case "type", "platform", "label", "disabled", "api_key", "oauth":
			if name != strings.ToLower(name) {
				return api.AuthData{}, failure(400, "认证文件字段名不规范")
			}
		}
	}
	if key != "" {
		fields["api_key"], _ = json.Marshal(key)
	}
	if token != nil {
		if strings.TrimSpace(token.Access) == "" {
			return api.AuthData{}, failure(400, "授权凭据为空，请重新授权")
		}
		fields["oauth"], err = recordOAuth(fields["oauth"], token)
		if err != nil {
			return api.AuthData{}, failure(400, "授权凭据格式错误，请重新授权")
		}
	}
	merged, err := json.Marshal(fields)
	if err != nil {
		return api.AuthData{}, failure(400, "认证文件格式错误")
	}
	return parse(merged, info.Name)
}

func recordOAuth(old json.RawMessage, token *plan.Token) (json.RawMessage, error) {
	fresh, err := json.Marshal(token)
	if err != nil || len(old) == 0 {
		return fresh, err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(old, &fields); err != nil {
		return nil, err
	}
	// Preserve extensions, but never inherit omitted credentials from a previous grant.
	for k := range fields {
		switch strings.ToLower(k) {
		case "access_token", "refresh_token", "expires_at", "client_id":
			delete(fields, k)
		}
	}
	if err := json.Unmarshal(fresh, &fields); err != nil {
		return nil, err
	}
	return json.Marshal(fields)
}
