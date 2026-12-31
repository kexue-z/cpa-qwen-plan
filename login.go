package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"time"

	kit "github.com/TogetherWeOwn/cliproxy-provider-kit"
	"github.com/kexue-z/cpa-qwen-plan/internal/plan"
	api "github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

const id = "qwen-plan"
const base = "/v0/resource/plugins/" + id
const sessionPath = "/" + id + "/session"

type provider struct {
	host        kit.Caller
	clients     map[string]plan.Platform
	mu          sync.Mutex
	directories map[[32]byte]directoryEntry
	sessions    map[string]*session
}

func newProvider(q, a plan.Platform) *provider {
	return &provider{clients: map[string]plan.Platform{"qianwen": q, "aliyun": a}, sessions: make(map[string]*session)}
}

func (*provider) Identifier() string { return id }

type session struct {
	mu            sync.Mutex
	expires, next time.Time
	flow          plan.Flow
	source        string
	flowIndex     string
	accounts      map[string]recordInfo
	token         plan.Token
	saved         *api.AuthData
}

func (p *provider) close(context.Context) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	clear(p.sessions)
	clear(p.directories)
	return nil
}

func (p *provider) StartLogin(context.Context, api.AuthLoginStartRequest) (api.AuthLoginStartResponse, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.sessions) >= 64 {
		return api.AuthLoginStartResponse{}, failure(429, "授权会话过多，请稍后重试")
	}
	state := rand.Text()
	const ttl = 30 * time.Minute
	expires := time.Now().Add(ttl)
	p.sessions[state] = &session{expires: expires}
	time.AfterFunc(ttl, func() { p.mu.Lock(); delete(p.sessions, state); p.mu.Unlock() })
	return api.AuthLoginStartResponse{Provider: id, URL: base + "/login?state=" + state, State: state, ExpiresAt: expires}, nil
}

func (p *provider) lookup(state string) *session {
	p.mu.Lock()
	defer p.mu.Unlock()
	s := p.sessions[state]
	if s != nil && time.Now().Before(s.expires) {
		return s
	}
	return nil
}

func (p *provider) PollLogin(_ context.Context, r api.AuthLoginPollRequest) (api.AuthLoginPollResponse, error) {
	s := p.lookup(r.State)
	if s == nil {
		return api.AuthLoginPollResponse{Status: api.AuthLoginStatusError, Message: "请重新开始授权"}, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if p.lookup(r.State) != s {
		return api.AuthLoginPollResponse{Status: api.AuthLoginStatusError, Message: "会话已结束"}, nil
	}
	if s.saved == nil {
		return api.AuthLoginPollResponse{Status: api.AuthLoginStatusPending}, nil
	}
	p.mu.Lock()
	delete(p.sessions, r.State)
	p.mu.Unlock()
	return api.AuthLoginPollResponse{Status: api.AuthLoginStatusSuccess, Auth: *s.saved}, nil
}

type command struct {
	State, Action, Platform, Callback, Key, Label string
	IncludeOAuth                                  bool   `json:"include_oauth"`
	Index                                         string `json:"auth_index"`
}

func reply(status int, data any) api.ManagementResponse {
	b, _ := json.Marshal(data)
	return api.ManagementResponse{StatusCode: status, Body: b, Headers: http.Header{"Content-Type": {"application/json"}, "Cache-Control": {"no-store"}}}
}

func problem(code int, text string) api.ManagementResponse {
	return reply(code, map[string]string{"error": text})
}

func (p *provider) HandleManagement(ctx context.Context, r api.ManagementRequest) (api.ManagementResponse, error) {
	if r.Method == "GET" && strings.HasSuffix(r.Path, "/login") {
		return p.page(r), nil
	}
	if r.Method != "POST" || !strings.HasSuffix(r.Path, sessionPath) {
		return problem(404, "未知操作"), nil
	}
	var c command
	if len(r.Body) > 16384 || json.Unmarshal(r.Body, &c) != nil {
		return problem(400, "请求格式错误"), nil
	}
	s := p.lookup(c.State)
	if s == nil {
		return problem(410, "会话已过期，请从 CPA 重新登录"), nil
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.saved != nil || !time.Now().Before(s.expires) {
		return problem(409, "会话已结束"), nil
	}
	if c.Action == "accounts" {
		return p.accountsForSession(ctx, s), nil
	}
	if c.Index != "" {
		selected, ok := s.accounts[c.Index]
		if !ok || selected.Platform != c.Platform {
			return problem(409, "请重新加载并选择对应平台的账号"), nil
		}
	}
	switch c.Action {
	case "start":
		s.resetFlow()
		client := p.clients[c.Platform]
		if client == nil {
			return problem(400, "请选择国内站平台"), nil
		}
		flow, err := client.Start(ctx)
		if err != nil || flow.URL == "" {
			return problem(502, "无法连接授权服务器，请检查网络后重试"), nil
		}
		s.source, s.flowIndex, s.flow = c.Platform, c.Index, flow
		s.next = time.Now().Add(flow.Interval)
		return reply(200, map[string]any{"url": flow.URL, "delay": max(2000, flow.Interval.Milliseconds())}), nil
	case "complete":
		if s.source == "" || s.source != c.Platform || s.flowIndex != c.Index {
			return problem(409, "请先选择平台并发起授权"), nil
		}
		if s.token.Access == "" {
			if time.Now().Before(s.next) && s.source == "qianwen" {
				return reply(200, map[string]bool{"pending": true}), nil
			}
			tok, err := p.clients[s.source].Complete(ctx, s.flow, strings.TrimSpace(c.Callback))
			if err != nil {
				if s.source == "aliyun" {
					return problem(400, "回调无效或已过期，请粘贴本次授权的完整地址"), nil
				}
				return problem(502, "未能确认授权，请重新发起"), nil
			}
			if tok.Access == "" {
				s.next = time.Now().Add(max(2*time.Second, s.flow.Interval))
				return reply(200, map[string]bool{"pending": true}), nil
			}
			s.token = tok
			s.flow = plan.Flow{}
		}
		return reply(200, map[string]bool{"authorized": true}), nil
	case "save":
		return p.prepareSave(ctx, s, c), nil
	default:
		return problem(400, "未知操作"), nil
	}
}
