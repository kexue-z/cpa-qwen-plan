package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"strings"
	"time"

	"github.com/kexue-z/cpa-qwen-plan/internal/plan"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	api "github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

func (s *session) resetFlow() {
	s.source, s.flowIndex = "", ""
	s.next, s.flow, s.token = time.Time{}, plan.Flow{}, plan.Token{}
}

func (p *provider) accountsForSession(ctx context.Context, s *session) api.ManagementResponse {
	s.resetFlow()
	s.accounts = nil
	if p.host == nil {
		return problem(503, "无法访问 CPA 认证文件")
	}
	records, err := listRecords(ctx, p.host)
	if err != nil {
		return problem(502, "读取认证文件失败，请重新加载")
	}
	s.accounts = make(map[string]recordInfo, len(records))
	for _, r := range records {
		s.accounts[r.Index] = r
	}
	return reply(200, map[string]any{"accounts": records})
}

func (p *provider) prepareSave(ctx context.Context, s *session, c command) api.ManagementResponse {
	key := strings.TrimSpace(c.Key)
	if names[c.Platform] == "" {
		return problem(400, "请选择密钥所属平台")
	}
	if msg := keyError(key); msg != "" {
		return problem(400, msg)
	}
	var token *plan.Token
	if c.IncludeOAuth {
		if s.token.Access == "" || s.source != c.Platform || s.flowIndex != c.Index {
			return problem(409, "请先完成所选账号的额度授权")
		}
		if !s.token.Expiry.IsZero() && !time.Now().Before(s.token.Expiry) {
			return problem(409, "授权已过期，请重新授权")
		}
		token = &s.token
	}
	var auth api.AuthData
	var err error
	if c.Index == "" {
		if key == "" {
			return problem(400, "请填写 Token Plan 专用 API Key")
		}
		a := account{Type: id, Platform: c.Platform, Label: strings.TrimSpace(c.Label), Key: key}
		if token != nil {
			a.Token = *token
		}
		raw, marshalErr := json.Marshal(a)
		if marshalErr != nil {
			return problem(400, "账号数据无效")
		}
		auth, err = parse(raw, id+"-"+a.Platform+"-"+strings.ToLower(rand.Text()[:16])+".json")
	} else {
		if key == "" && token == nil {
			return problem(400, "请补充授权或输入新的专用 Key")
		}
		selected, ok := s.accounts[c.Index]
		if !ok || p.host == nil {
			return problem(409, "请先加载已有账号")
		}
		current, raw, loadErr := loadRecord(ctx, p.host, c.Index)
		if loadErr != nil || current.Index != c.Index || current.Name != selected.Name || current.Platform != c.Platform {
			return problem(409, "账号已变化，请重新加载并确认")
		}
		auth, err = mergeRecord(current, raw, key, token)
	}
	if err != nil {
		return problem(400, "无法保存，请检查账号状态、备注和专用 Key")
	}
	// The login callback alone may skip a write when has_oauth stays true.
	if c.Index != "" {
		var updated api.HostAuthSaveResponse
		req := api.HostAuthSaveRequest{Name: auth.FileName, JSON: auth.StorageJSON}
		if err := recordCall(ctx, p.host, pluginabi.MethodHostAuthSave, req, &updated); err != nil || updated.Name != auth.FileName {
			return problem(502, "无法更新 CPA 认证文件")
		}
		info, stored, readErr := loadRecord(ctx, p.host, c.Index)
		actual, decodeErr := decode(stored)
		expected, expectedErr := decode(auth.StorageJSON)
		if readErr != nil || decodeErr != nil || expectedErr != nil || info.Name != auth.FileName ||
			actual.Key != expected.Key || actual.Platform != expected.Platform || actual.Disabled != expected.Disabled ||
			actual.Token.Access != expected.Token.Access || actual.Token.Refresh != expected.Token.Refresh ||
			actual.Token.ClientID != expected.Token.ClientID || !actual.Token.Expiry.Equal(expected.Token.Expiry) {
			return problem(502, "未能确认新凭据已写入，请重新加载账号")
		}
	}
	s.saved = &auth
	s.resetFlow()
	return reply(200, map[string]any{"submitted": true, "auth_index": c.Index})
}
