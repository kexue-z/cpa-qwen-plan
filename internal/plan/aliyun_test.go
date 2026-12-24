package plan

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

type aliTransport func(*http.Request) *http.Response

func (f aliTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r), nil }

func aliResponse(body string) *http.Response {
	return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}
}

func TestAliyunOAuth(t *testing.T) {
	ctx := t.Context()
	p := NewAliyun().(*aliPlatform)
	flow, err := p.Start(ctx)
	if err != nil {
		t.Fatal(err)
	}
	other, err := p.Start(ctx)
	if err != nil || len(flow.State) != 43 || len(flow.Verifier) != 43 || flow.State == other.State || flow.Verifier == other.Verifier || strings.Contains(flow.URL, flow.Verifier) {
		t.Fatal("invalid PKCE randomness or verifier exposure")
	}
	u, err := url.Parse(flow.URL)
	if err != nil {
		t.Fatal("invalid authorization URL")
	}
	q := u.Query()
	digest := sha256.Sum256([]byte(flow.Verifier))
	if u.Scheme != "https" || u.Host != "signin.aliyun.com" || u.Path != "/oauth2/v1/auth" ||
		q.Get("state") != flow.State || q.Get("client_id") != "4001958595402383681" || q.Get("client_id") != flow.ClientID ||
		q.Get("scope") != "openid /internal/bailian/cli" || q.Get("redirect_uri") != "http://127.0.0.1:12345/oauth/callback" ||
		q.Get("response_type") != "code" || q.Get("code_challenge_method") != "S256" || q.Get("code_challenge") != base64.RawURLEncoding.EncodeToString(digest[:]) {
		t.Fatal("unexpected authorization parameters")
	}
	calls := 0
	p.client.Transport = aliTransport(func(r *http.Request) *http.Response {
		calls++
		if r.URL.String() != "https://oauth.aliyun.com/v1/token" || r.Method != "POST" || r.Header.Get("Content-Type") != aliForm || r.ParseForm() != nil || r.PostForm.Get("client_id") != flow.ClientID {
			t.Fatal("unexpected token request")
		}
		f := r.PostForm
		if calls == 1 {
			if len(f) != 5 || f.Get("grant_type") != "authorization_code" || f.Get("code_verifier") != flow.Verifier || f.Get("code") != "a+b&c" || f.Get("redirect_uri") != aliRedirect {
				t.Fatal("unexpected authorization code exchange")
			}
			return aliResponse(`{"access_token":"a","refresh_token":"r","token_type":"Bearer","expires_in":"3600","scope":"/internal/bailian/cli openid"}`)
		}
		if len(f) != 3 || f.Get("grant_type") != "refresh_token" || f.Get("refresh_token") != "r" {
			t.Fatal("unexpected refresh request")
		}
		if calls == 2 {
			return aliResponse(`{"access_token":"b","expires_in":3600}`)
		}
		return aliResponse(`{"access_token":"c","refresh_token":"rotated","expires_in":7200}`)
	})
	before := time.Now()
	token, err := p.Complete(ctx, flow, aliRedirect+"?code=a%2Bb%26c&state="+flow.State)
	if err != nil || token.Access != "a" || token.Refresh != "r" || token.ClientID != flow.ClientID || token.Expiry.Before(before.Add(time.Hour)) || token.Expiry.After(time.Now().Add(time.Hour)) {
		t.Fatalf("token exchange failed: %v", err)
	}
	token, err = p.Refresh(ctx, token)
	if err != nil || token.Access != "b" || token.Refresh != "r" {
		t.Fatalf("refresh failed: %v", err)
	}
	token, err = p.Refresh(ctx, token)
	if err != nil || token.Access != "c" || token.Refresh != "rotated" || token.Expiry.Before(before.Add(2*time.Hour)) {
		t.Fatalf("rotation failed: %v", err)
	}
}

func TestAliyunInvalidCallback(t *testing.T) {
	p := NewAliyun().(*aliPlatform)
	p.client.Transport = aliTransport(func(*http.Request) *http.Response { t.Fatal("unexpected request"); return nil })
	flow, err := p.Start(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	query := "?code=example&state=" + flow.State
	for i, cb := range []string{
		query, "https://127.0.0.1:12345/oauth/callback" + query, "http://localhost:12345/oauth/callback" + query,
		"http://127.0.0.1:23456/oauth/callback" + query, "http://u@127.0.0.1:12345/oauth/callback" + query,
		aliRedirect + "/" + query, aliRedirect + query + "#fragment", aliRedirect + query + "&state=" + flow.State,
		aliRedirect + query + "&code=duplicate", aliRedirect + query + "&error=denied", aliRedirect + query + "&x=%ZZ",
		aliRedirect + "?code=example", aliRedirect + "?code=example&state=wrong", aliRedirect + "?state=" + flow.State,
		aliRedirect + "?code=%20&state=" + flow.State,
	} {
		if _, err := p.Complete(t.Context(), flow, cb); err == nil || strings.Contains(err.Error(), "example") || strings.Contains(err.Error(), flow.State) {
			t.Errorf("invalid callback case %d accepted or leaked", i)
		}
	}
	if _, err := p.Refresh(t.Context(), Token{}); err == nil {
		t.Fatal("accepted empty refresh token")
	}
}

func TestAliyunSignature(t *testing.T) {
	sts := aliSTS{AccessKeyID: "id", AccessKeySecret: "fixture", SecurityToken: "fixture-session"}
	h := aliSign(sts, time.Date(2026, 1, 1, 8, 0, 0, 0, time.FixedZone("CST", 8*3600)), "fixture-nonce")
	const want = "ACS3-HMAC-SHA256 Credential=id,SignedHeaders=content-type;host;x-acs-action;x-acs-content-sha256;x-acs-date;x-acs-security-token;x-acs-signature-nonce;x-acs-version,Signature=dc689ed54afef43ecd3715b2762c72ac93f9af127bb5d4e85c615bf6786f8ee4"
	if h.Get("Authorization") != want {
		t.Fatal("ACS3 signature mismatch")
	}
}

func TestAliyunUsage(t *testing.T) {
	p := NewAliyun().(*aliPlatform)
	calls := 0
	p.client.Transport = aliTransport(func(r *http.Request) *http.Response {
		calls++
		if r.Method != "POST" || r.URL.Scheme != "https" {
			t.Fatal("expected HTTPS POST")
		}
		auth := r.Header.Get("Authorization")
		switch calls {
		case 1:
			if r.URL.String() != "https://oauth.aliyun.com/v1/exchange" || auth != "Bearer access" || r.ContentLength != 0 || r.Header.Get("Content-Type") != "application/json" {
				t.Fatal("bad STS request")
			}
			return aliResponse(`{"AccessKeyId":"id","AccessKeySecret":"fixture","SecurityToken":"session","Expiration":"2099-01-01T00:00:00Z"}`)
		case 2:
			if r.URL.String() != "https://modelstudio.cn-beijing.aliyuncs.com/modelstudio/cli/generateAccessToken" || r.ContentLength != 0 ||
				!strings.HasPrefix(auth, "ACS3-HMAC-SHA256 Credential=id,") || r.Header.Get("X-Acs-Security-Token") != "session" || r.Header.Get("X-Acs-Signature-Nonce") == "" ||
				r.Header.Get("X-Acs-Action") != "GenerateCLIAccessToken" || r.Header.Get("X-Acs-Version") != "2026-02-10" {
				t.Fatal("bad signed request")
			}
			return aliResponse(`{"Success":true,"Code":200,"cliAccessToken":"cli"}`)
		case 3:
			q := r.URL.Query()
			if r.URL.Host != "bailian-cs.console.aliyun.com" || r.URL.Path != "/cli/api.json" || q.Get("action") != "BroadScopeAspnGateway" ||
				q.Get("product") != "sfm_bailian" || q.Get("api") != "zeldaHttp.apikeyMgr./tokenplan/personal/api/v2/usage" || auth != "Bearer cli" || r.Header.Get("X-Acs-Security-Token") != "" ||
				r.ParseForm() != nil || r.PostForm.Get("region") != "cn-beijing" {
				t.Fatal("bad console request")
			}
			var params struct {
				Api, V string
				Data   struct {
					CornerstoneParam struct {
						Protocol, Console, ProductCode, ConsoleSite string
						SwitchUserType                              int
					}
				}
			}
			if json.Unmarshal([]byte(r.PostForm.Get("params")), &params) != nil {
				t.Fatal("invalid console params")
			}
			c := params.Data.CornerstoneParam
			if params.Api != q.Get("api") || params.V != "1.0" || c.Protocol != "V2" || c.Console != "ONE_CONSOLE" || c.ProductCode != "p_efm" || c.ConsoleSite != "BAILIAN_ALIYUN" || c.SwitchUserType != 3 {
				t.Fatal("incorrect console params")
			}
			return aliResponse(`{"code":"200","successResponse":true,"data":{"success":true,"DataV2":{"ret":["SUCCESS::ok"],"data":{"code":"SUCCESS","success":true,"data":{"per5HourPercentage":0.25,"per5HourResetTime":1798070400000,"per1WeekPercentage":"0.5","per1MonthPercentage":1,"per2DayPercentage":0,"per1DayResetTime":1}}}}}`)
		default:
			t.Fatal("unexpected request")
			return nil
		}
	})
	quota, err := p.Usage(t.Context(), Token{Access: "access"})
	if err != nil || quota.Tier != "Token Plan" || len(quota.Windows) != 4 || calls != 3 {
		t.Fatalf("quota query failed: %v", err)
	}
	want := []Window{{Label: "5小时", Remaining: 0.75, Reset: time.UnixMilli(1798070400000).UTC()}, {Label: "2天", Remaining: 1}, {Label: "1周", Remaining: 0.5}, {Label: "1个月", Remaining: 0}}
	for i, w := range quota.Windows {
		if w != want[i] {
			t.Errorf("incorrect window %d: %v", i, w)
		}
	}
}

func TestAliyunErrors(t *testing.T) {
	p := NewAliyun().(*aliPlatform)
	for _, body := range []string{
		`{"error":"sensitive"}`, `{"access_token":"sensitive","expires_in":0}`, `{"access_token":"sensitive","expires_in":10,"scope":"openid"}`,
		`{"access_token":"sensitive","expires_in":10,"token_type":"other"}`, `{"access_token":"sensitive","expires_in":10,"refresh_token":""}`,
		`{"access_token":"sensitive","expires_in":10,"Success":false}`, `sensitive`,
	} {
		p.client.Transport = aliTransport(func(*http.Request) *http.Response { return aliResponse(body) })
		if _, err := p.Refresh(t.Context(), Token{Refresh: "sensitive"}); err == nil || strings.Contains(err.Error(), "sensitive") {
			t.Fatal("accepted or exposed invalid OAuth response")
		}
	}
	for _, body := range []string{
		`{"data":{"hasQuotaData":false,"per1MonthPercentage":0}}`,
		`{"data":{"per1MonthPercentage":-1}}`, `{"data":{"per1MonthPercentage":25}}`,
		`{"data":{"success":false,"data":{"per1WeekPercentage":1}}}`,
		`{"data":{"DataV2":{"ret":["FAIL::sensitive"],"data":{"per1WeekPercentage":1}}}}`,
		`{"data":{"DataV2":{"data":{"failed":true,"data":{"per1WeekPercentage":1}}}}}`,
		`{"data":{"errorCode":"NotLogined","per1WeekPercentage":1}}`, `{"data":{"per1WeekPercentage":"NaN"}}`, `{"data":{}}`,
	} {
		var root map[string]any
		if err := json.Unmarshal([]byte(body), &root); err != nil {
			t.Fatal(err)
		}
		if _, err := aliQuota(root); err == nil || strings.Contains(err.Error(), "sensitive") {
			t.Fatal("accepted or exposed invalid gateway response")
		}
	}
	calls := 0
	p.client.Transport = aliTransport(func(*http.Request) *http.Response {
		calls++
		if calls > 1 {
			t.Fatal("redirect followed")
		}
		r := aliResponse("sensitive")
		r.StatusCode = 307
		r.Header.Set("Location", "https://example.org/")
		return r
	})
	if _, err := p.Usage(t.Context(), Token{Access: "sensitive"}); err == nil || strings.Contains(err.Error(), "sensitive") || calls != 1 {
		t.Fatal("failed redirect protection")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := p.Start(ctx); !errors.Is(err, context.Canceled) {
		t.Fatal("ignored cancellation")
	}
}
