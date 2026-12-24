package main

import (
	"context"
	"encoding/json"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/kexue-z/cpa-qwen-plan/internal/plan"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	api "github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

func failure(code int, msg string) error {
	return &pluginabi.Error{Code: "qwen_plan_error", Message: msg, HTTPStatus: code}
}

var keyPattern = regexp.MustCompile(`^sk-sp-[a-zA-Z0-9._~-]{12,1000}$`)

func keyError(key string) string {
	if strings.ContainsAny(key, "*•…") {
		return "这是脱敏的 Key，请使用完整的 Token Plan 专用 Key"
	}
	if key != "" && !keyPattern.MatchString(key) {
		return "请填写以 sk-sp- 开头的完整专用 Key，检查是否包含空格或换行"
	}
	return ""
}

var names = map[string]string{"qianwen": "千问 AI", "aliyun": "阿里云百炼"}

type account struct {
	Type     string     `json:"type"`
	Platform string     `json:"platform"`
	Label    string     `json:"label,omitempty"`
	Disabled bool       `json:"disabled,omitempty"`
	Token    plan.Token `json:"oauth,omitzero"`
	Key      string     `json:"api_key,omitempty"`
}

func (a account) containsSecret(display string) bool {
	for _, secret := range []string{a.Key, a.Token.Access, a.Token.Refresh} {
		if secret != "" && (display == secret || len(secret) >= 8 && strings.Contains(display, secret)) {
			return true
		}
	}
	return false
}

func decode(raw []byte) (account, error) {
	var a account
	if json.Unmarshal(raw, &a) != nil || a.Type != id || names[a.Platform] == "" ||
		(a.Token.Access == "" && a.Key == "") || keyError(a.Key) != "" ||
		len([]rune(a.Label)) > 40 || strings.ContainsAny(a.Label, "\r\n") || a.containsSecret(a.Label) {
		return account{}, failure(400, "认证文件格式错误，请重新授权")
	}
	return a, nil
}

func parse(raw []byte, filename string) (api.AuthData, error) {
	a, err := decode(raw)
	if err != nil {
		return api.AuthData{}, err
	}
	filename = filepath.Base(filename)
	if !validRecordName(filename) || a.containsSecret(filename) {
		return api.AuthData{}, failure(400, "认证文件名无效")
	}
	label := a.Label
	if label == "" {
		label = names[a.Platform]
	}
	kind := "apikey"
	if a.Key == "" {
		kind = "oauth"
		label += " · 仅查额度"
	} else if a.Token.Access == "" {
		label += " · API Key"
	}
	next := time.Now().Add(12 * time.Hour)
	if !a.Token.Expiry.IsZero() && a.Token.Refresh != "" {
		next = a.Token.Expiry.Add(-3 * time.Minute)
	}
	return api.AuthData{
		ID: filename, FileName: filename, Provider: id, Label: label,
		Disabled: a.Disabled, StorageJSON: raw, NextRefreshAfter: next,
		Attributes: map[string]string{"auth_provider": id, "plan_type": "token_plan"},
		Metadata: map[string]any{
			"type": id, "auth_kind": kind, "plan_type": "token_plan", "has_oauth": a.Token.Access != "",
			"platform": a.Platform, "label": a.Label, "has_key": a.Key != "", "disabled": a.Disabled,
		},
	}, nil
}

func (*provider) ParseAuth(_ context.Context, r api.AuthParseRequest) (api.AuthParseResponse, error) {
	var probe struct{ Type string }
	if json.Unmarshal(r.RawJSON, &probe) != nil || probe.Type != id {
		return api.AuthParseResponse{}, nil
	}
	filename := r.FileName
	if filename == "" {
		filename = r.Path
	}
	a, err := parse(r.RawJSON, filename)
	return api.AuthParseResponse{Handled: err == nil, Auth: a}, err
}

func (p *provider) RefreshAuth(ctx context.Context, r api.AuthRefreshRequest) (api.AuthRefreshResponse, error) {
	raw := r.StorageJSON
	a, err := decode(raw)
	if err != nil {
		return api.AuthRefreshResponse{}, err
	}
	if refresh, ok := p.clients[a.Platform].(interface {
		Refresh(context.Context, plan.Token) (plan.Token, error)
	}); ok && a.Token.Refresh != "" {
		token, err := refresh.Refresh(ctx, a.Token)
		if err != nil || token.Access == "" {
			if a.Key == "" {
				return api.AuthRefreshResponse{}, failure(502, "续期失败，请重新授权")
			}
			// A quota-only grant must not put a working inference key into cooldown.
			data, parseErr := parse(raw, r.AuthID)
			data.NextRefreshAfter = time.Now().Add(30 * time.Minute)
			return api.AuthRefreshResponse{Auth: data, NextRefreshAfter: data.NextRefreshAfter}, parseErr
		}
		info := recordInfo{Name: filepath.Base(r.AuthID), Platform: a.Platform}
		data, err := mergeRecord(info, raw, "", &token)
		return api.AuthRefreshResponse{Auth: data, NextRefreshAfter: data.NextRefreshAfter}, err
	}
	data, err := parse(raw, r.AuthID)
	return api.AuthRefreshResponse{Auth: data, NextRefreshAfter: data.NextRefreshAfter}, err
}
