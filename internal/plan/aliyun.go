package plan

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
)

const (
	aliClientID  = "4001958595402383681"
	aliScope     = "openid /internal/bailian/cli"
	aliRedirect  = "http://127.0.0.1:12345/oauth/callback"
	aliAuthorize = "https://signin.aliyun.com/oauth2/v1/auth"
	aliOAuth     = "https://oauth.aliyun.com/v1/"
	aliForm      = "application/x-www-form-urlencoded"
)

type aliPlatform struct {
	client *http.Client
}

func NewAliyun() Platform {
	return &aliPlatform{client: &http.Client{
		Timeout:       25 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

func aliRandom() string {
	var b [32]byte
	rand.Read(b[:])
	return base64.RawURLEncoding.EncodeToString(b[:])
}

func (p *aliPlatform) Start(ctx context.Context) (Flow, error) {
	if err := ctx.Err(); err != nil {
		return Flow{}, err
	}
	flow := Flow{State: aliRandom(), Verifier: aliRandom(), ClientID: aliClientID}
	sum := sha256.Sum256([]byte(flow.Verifier))
	flow.URL = aliAuthorize + "?" + url.Values{
		"response_type": {"code"}, "client_id": {aliClientID},
		"redirect_uri": {aliRedirect}, "scope": {aliScope}, "state": {flow.State},
		"code_challenge":        {base64.RawURLEncoding.EncodeToString(sum[:])},
		"code_challenge_method": {"S256"},
	}.Encode()
	return flow, nil
}

func (p *aliPlatform) Complete(ctx context.Context, flow Flow, callback string) (Token, error) {
	if flow.State == "" || flow.Verifier == "" || flow.ClientID != aliClientID {
		return Token{}, errors.New("aliyun: invalid OAuth flow")
	}
	base, raw, ok := strings.Cut(strings.TrimSpace(callback), "?")
	if !ok || base != aliRedirect || strings.ContainsAny(raw, "#\r\n\t ") {
		return Token{}, errors.New("aliyun: invalid OAuth callback URL")
	}
	q, err := url.ParseQuery(raw)
	if err != nil || len(q["state"]) != 1 || q.Get("state") != flow.State {
		return Token{}, errors.New("aliyun: invalid OAuth state or query")
	}
	if q.Has("error") {
		return Token{}, errors.New("aliyun: authorization denied")
	}
	if len(q["code"]) != 1 || strings.TrimSpace(q.Get("code")) == "" {
		return Token{}, errors.New("aliyun: missing or duplicate OAuth code")
	}
	return p.aliToken(ctx, url.Values{
		"grant_type": {"authorization_code"}, "code": {q.Get("code")},
		"redirect_uri": {aliRedirect}, "code_verifier": {flow.Verifier},
	})
}

func (p *aliPlatform) Refresh(ctx context.Context, token Token) (Token, error) {
	if strings.TrimSpace(token.Refresh) == "" || (token.ClientID != "" && token.ClientID != aliClientID) {
		return Token{}, errors.New("aliyun: missing refresh token or invalid client")
	}
	return p.aliToken(ctx, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {token.Refresh}})
}

type aliResult struct {
	Error   string `json:"error"`
	Success *bool  `json:"success"`
}

func (r aliResult) aliRejected() bool {
	return r.Error != "" || (r.Success != nil && !*r.Success)
}

func (p *aliPlatform) aliToken(ctx context.Context, form url.Values) (Token, error) {
	form.Set("client_id", aliClientID)
	var result struct {
		aliResult
		Access  string      `json:"access_token"`
		Refresh *string     `json:"refresh_token"`
		Expires json.Number `json:"expires_in"`
		Type    *string     `json:"token_type"`
		Scope   *string     `json:"scope"`
	}
	headers := http.Header{"Content-Type": {aliForm}}
	if err := p.aliPost(ctx, "OAuth token", aliOAuth+"token", headers, form.Encode(), &result); err != nil {
		return Token{}, err
	}
	seconds, err := result.Expires.Float64()
	if result.aliRejected() || strings.TrimSpace(result.Access) == "" ||
		(result.Type != nil && !strings.EqualFold(*result.Type, "Bearer")) ||
		err != nil || seconds < 0.001 || seconds >= float64(math.MaxInt64)/float64(time.Second) {
		return Token{}, errors.New("aliyun: invalid OAuth token response")
	}
	if result.Scope != nil {
		granted := strings.Fields(*result.Scope)
		for _, scope := range strings.Fields(aliScope) {
			if !slices.Contains(granted, scope) {
				return Token{}, errors.New("aliyun: insufficient OAuth scope")
			}
		}
	}
	refresh := form.Get("refresh_token")
	if result.Refresh != nil {
		refresh = *result.Refresh
	}
	if strings.TrimSpace(refresh) == "" {
		return Token{}, errors.New("aliyun: missing OAuth refresh token")
	}
	return Token{Access: result.Access, Refresh: refresh, ClientID: aliClientID,
		Expiry: time.Now().UTC().Add(time.Duration(seconds * float64(time.Second)))}, nil
}

func (p *aliPlatform) aliPost(ctx context.Context, stage, endpoint string, headers http.Header, body string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(body))
	if err != nil {
		return err
	}
	req.Header = headers
	resp, err := p.client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("aliyun: %s request failed", stage)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("aliyun: %s HTTP %d", stage, resp.StatusCode)
	}
	const limit = 4 << 20
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil || len(data) > limit || json.Unmarshal(data, out) != nil {
		return fmt.Errorf("aliyun: invalid %s response", stage)
	}
	return nil
}
