package plan

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"strings"
	"testing"
	"time"
)

type qwTransport func(*http.Request) (*http.Response, error)

func (fn qwTransport) RoundTrip(req *http.Request) (*http.Response, error) { return fn(req) }

func qwMock(fn qwTransport) Platform {
	c := NewQianwen().(*qwClient)
	c.qwHTTP.Transport = fn
	return c
}

func qwReply(code int, body string) (*http.Response, error) {
	return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader(body))}, nil
}

func TestQWDevice(t *testing.T) {
	var id, challenge string
	var polls int
	p := qwMock(func(r *http.Request) (*http.Response, error) {
		q := r.URL.Query()
		if r.Method != "POST" || r.URL.Scheme != "https" || r.Host != "t.qianwenai.com" || r.Header.Get("Authorization") != "" || r.UserAgent() != "qianwen-cli/1.15.0" {
			t.Fatal("unexpected auth request")
		}
		if r.URL.Path == "/cli/device/code" {
			id, challenge = q.Get("client_id"), q.Get("code_challenge")
			if !regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`).MatchString(id) || q.Get("code_challenge_method") != "S256" || q.Has("code_verifier") {
				t.Fatal("invalid client id or PKCE request")
			}
			return qwReply(200, `{"Success":true,"Data":{"VerificationUrl":"https://account.qianwenai.com/verify?test=1","Token":"mock+/&","ExpiresIn":600,"Interval":4}}`)
		}
		v := q.Get("code_verifier")
		sum := sha256.Sum256([]byte(v))
		if r.URL.Path != "/cli/device/token" || q.Get("client_id") != id || q.Get("token") != "mock+/&" || len(v) != 43 || base64.RawURLEncoding.EncodeToString(sum[:]) != challenge {
			t.Fatal("unexpected device poll or PKCE mismatch")
		}
		polls++
		if polls == 1 {
			return qwReply(200, `{"Success":true,"Data":{"Status":"authorization_pending"}}`)
		}
		return qwReply(200, `{"Success":true,"Data":{"Status":"COMPLETE","Credentials":{"AccessToken":"mock-login","ExpireTime":"2031-01-01T08:00:00+08:00"}}}`)
	})
	f, err := p.Start(t.Context())
	if err != nil || f.URL != "https://account.qianwenai.com/verify?test=1" || f.Interval != 4*time.Second || f.ClientID != id {
		t.Fatal("bad device flow")
	}
	if tok, err := p.Complete(t.Context(), f, ""); err != nil || tok != (Token{}) {
		t.Fatal("expected pending")
	}
	tok, err := p.Complete(t.Context(), f, "")
	if err != nil || tok.ClientID != id || tok.Access != "mock-login" || !tok.Expiry.Equal(time.Date(2031, 1, 1, 0, 0, 0, 0, time.UTC)) {
		t.Fatal("invalid login result")
	}
}

func TestQWDeviceErrors(t *testing.T) {
	f := Flow{ClientID: "mock", DeviceToken: "private-device", Verifier: "private-verifier"}
	for _, tc := range []struct {
		qwCode int
		qwBody string
	}{
		{400, `{"error":"expired_token"}`}, {200, `{"Data":{"Status":"access_denied"}}`},
		{200, `{"Data":{"Status":"complete"}}`}, {500, `private-error`}, {200, `private-malformed`},
	} {
		p := qwMock(func(*http.Request) (*http.Response, error) { return qwReply(tc.qwCode, tc.qwBody) })
		if tok, err := p.Complete(t.Context(), f, ""); err == nil || strings.Contains(err.Error(), "private") || tok != (Token{}) {
			t.Fatal("expected sanitized error")
		}
	}
	p := qwMock(func(r *http.Request) (*http.Response, error) { return nil, errors.New(r.URL.String()) })
	if _, err := p.Complete(t.Context(), f, ""); err == nil || strings.Contains(err.Error(), "private") {
		t.Fatal("transport error exposed URL")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := p.Complete(ctx, f, ""); !errors.Is(err, context.Canceled) {
		t.Fatal("missing cancellation")
	}
	p = qwMock(func(*http.Request) (*http.Response, error) {
		return qwReply(200, `{"Success":true,"Data":{"Token":"mock","VerificationUrl":"https://account.qianwenai.com.invalid/"}}`)
	})
	if _, err := p.Start(t.Context()); err == nil {
		t.Fatal("accepted wrong authorization host")
	}
}

func qwEnvelope(data string) string {
	return `{"code":"200","successResponse":true,"data":{"success":true,"DataV2":{"ret":["SUCCESS::OK"],"data":{"success":true,"code":"SUCCESS","data":` + data + `}}}}`
}

const qwIssued = `{"code":"200","data":{"cliAccessToken":"mock-console"}}`
const qwActive = `{"status":"VALID","specCode":"pro","commodityCode":"sfm_tokenplansolo_public_cn"}`

func TestQWUsage(t *testing.T) {
	calls := 0
	p := qwMock(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.Method != "POST" || r.URL.Scheme != "https" {
			t.Fatal("wrong method or scheme")
		}
		if calls == 1 {
			if r.URL.String() != "https://cli.qianwenai.com/data/v2/api.json" || r.Header.Get("Authorization") != "Bearer mock-login" || r.Header.Get("Content-Type") != "application/json" {
				t.Fatal("wrong exchange request")
			}
			var req struct {
				Product, Action, Version, Region string
				Params                           map[string]any
			}
			if json.NewDecoder(r.Body).Decode(&req) != nil || req.Product != "ModelStudioRegional" || req.Action != "GenerateCLIAccessToken" || req.Version != "2026-02-10" || req.Region != "cn-beijing" || req.Params == nil || len(req.Params) != 0 {
				t.Fatal("wrong exchange payload")
			}
			return qwReply(200, qwIssued)
		}
		q := r.URL.Query()
		if r.Host != "cs-data.qianwenai.com" || r.URL.Path != "/cli/api.json" || q.Get("action") != "BroadScopeAspnGateway" || q.Get("product") != "sfm_bailian" || r.Header.Get("Authorization") != "Bearer mock-console" || r.PostFormValue("region") != "cn-beijing" {
			t.Fatal("wrong domestic gateway request")
		}
		var params struct {
			Api, V string
			Data   struct {
				CommodityCode    string
				CornerstoneParam struct {
					Protocol, Console, ProductCode, ConsoleSite string
					SwitchUserType                              int
				}
			}
		}
		if json.Unmarshal([]byte(r.PostFormValue("params")), &params) != nil || params.Api != q.Get("api") || params.V != "1.0" {
			t.Fatal("invalid form params")
		}
		cp := params.Data.CornerstoneParam
		if cp.Protocol != "V2" || cp.Console != "ONE_CONSOLE" || cp.ProductCode != "p_efm" || cp.ConsoleSite != "QIANWENAI" || cp.SwitchUserType != 3 {
			t.Fatal("wrong console metadata")
		}
		if calls == 2 && params.Api == "zeldaHttp.apikeyMgr./tokenplan/personal/api/v2/subscription" && params.Data.CommodityCode == "sfm_tokenplansolo_public_cn" {
			return qwReply(200, qwEnvelope(qwActive))
		}
		if calls != 3 || params.Api != "zeldaHttp.apikeyMgr./tokenplan/personal/api/v2/usage" || params.Data.CommodityCode != "" {
			t.Fatal("wrong usage query")
		}
		return qwReply(200, qwEnvelope(`{"per1WeekPercentage":0.25,"per1WeekResetTime":1900000000123,"per1MonthPercentage":0}`))
	})
	q, err := p.Usage(t.Context(), Token{Access: "mock-login"})
	if err != nil || q.Tier != "Pro" || len(q.Windows) != 2 || calls != 3 {
		t.Fatal("wrong personal subscription result")
	}
	w, m := q.Windows[0], q.Windows[1]
	if w.Remaining != 0.75 || w.Reset.UnixMilli() != 1900000000123 || m.Remaining != 1 || !m.Reset.IsZero() || w.Label == m.Label {
		t.Fatal("wrong usage windows")
	}
}

func TestQWUsageRejectsInvalidData(t *testing.T) {
	for _, responses := range [][]string{
		{`{"code":"200","data":{"cliAccessToken":"mock-login"}}`},
		{qwIssued, qwEnvelope(`null`)},
		{qwIssued, qwEnvelope(`{"status":"EXPIRED","specCode":"pro"}`)},
		{qwIssued, strings.Replace(qwEnvelope(qwActive), "SUCCESS::", "FAIL::", 1)},
		{qwIssued, qwEnvelope(qwActive), qwEnvelope(`{}`)},
		{qwIssued, qwEnvelope(qwActive), qwEnvelope(`{"hasQuotaData":false,"per1MonthPercentage":0}`)},
		{qwIssued, qwEnvelope(qwActive), qwEnvelope(`{"per1WeekPercentage":3}`)},
	} {
		p := qwMock(func(*http.Request) (*http.Response, error) {
			if len(responses) == 0 {
				t.Fatal("unexpected extra request")
			}
			response := responses[0]
			responses = responses[1:]
			return qwReply(200, response)
		})
		if q, err := p.Usage(t.Context(), Token{Access: "mock-login"}); err == nil || len(q.Windows) != 0 || len(responses) != 0 {
			t.Fatal("invalid response handling")
		}
	}
}
