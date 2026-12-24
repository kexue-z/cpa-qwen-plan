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
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	qwDevice    = "https://t.qianwenai.com/cli/device/"
	qwIssuer    = "https://cli.qianwenai.com/data/v2/api.json"
	qwGateway   = "https://cs-data.qianwenai.com/cli/api.json"
	qwPersonal  = "zeldaHttp.apikeyMgr./tokenplan/personal/api/v2/"
	qwCommodity = "sfm_tokenplansolo_public_cn"
	qwRegion    = "cn-beijing"
)

type qwClient struct {
	qwHTTP *http.Client
}

func NewQianwen() Platform {
	return &qwClient{qwHTTP: &http.Client{
		Timeout:       30 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

// Device polling sends secrets in the query, so never propagate URLs, transport errors or response text.
func (c *qwClient) qwPost(ctx context.Context, endpoint, bearer, contentType, body string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(body))
	if err != nil {
		return errors.New("qianwen: invalid request")
	}
	req.Header.Set("User-Agent", "qianwen-cli/1.15.0")
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	resp, err := c.qwHTTP.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errors.New("qianwen: request failed")
	}
	defer resp.Body.Close()
	const qwLimit = 2 << 20
	raw, err := io.ReadAll(io.LimitReader(resp.Body, qwLimit+1))
	if err != nil || len(raw) > qwLimit {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errors.New("qianwen: could not read response")
	}
	if resp.StatusCode != http.StatusOK {
		if poll, ok := out.(*qwPoll); ok && resp.StatusCode >= 400 && resp.StatusCode < 500 {
			msg := strings.ToLower(string(raw))
			for _, status := range []string{"expired", "access_denied", "slow_down", "authorization_pending"} {
				if strings.Contains(msg, status) {
					poll.Status = status
					return nil
				}
			}
		}
		return fmt.Errorf("qianwen: HTTP %d", resp.StatusCode)
	}
	if json.Unmarshal(raw, out) != nil {
		return errors.New("qianwen: invalid JSON response")
	}
	return nil
}

func (c *qwClient) Start(ctx context.Context) (Flow, error) {
	var id [16]byte
	var secret [32]byte
	rand.Read(id[:])
	rand.Read(secret[:])
	id[6] = id[6]&0x0f | 0x40
	id[8] = id[8]&0x3f | 0x80
	clientID := fmt.Sprintf("%x-%x-%x-%x-%x", id[:4], id[4:6], id[6:8], id[8:10], id[10:])
	verifier := base64.RawURLEncoding.EncodeToString(secret[:])
	sum := sha256.Sum256([]byte(verifier))
	query := url.Values{
		"client_id":             {clientID},
		"code_challenge":        {base64.RawURLEncoding.EncodeToString(sum[:])},
		"code_challenge_method": {"S256"},
	}
	var result struct {
		Success bool
		Data    struct {
			Token           string
			VerificationURL string `json:"VerificationUrl"`
			Interval        int
		}
	}
	if err := c.qwPost(ctx, qwDevice+"code?"+query.Encode(), "", "", "", &result); err != nil {
		return Flow{}, err
	}
	d := result.Data
	u, err := url.Parse(d.VerificationURL)
	if !result.Success || strings.TrimSpace(d.Token) == "" || err != nil || u.Scheme != "https" ||
		u.User != nil || !strings.EqualFold(u.Host, "account.qianwenai.com") {
		return Flow{}, errors.New("qianwen: invalid device authorization response")
	}
	if d.Interval <= 0 {
		d.Interval = 3
	}
	return Flow{URL: d.VerificationURL, ClientID: clientID, Verifier: verifier, DeviceToken: d.Token, Interval: time.Duration(d.Interval) * time.Second}, nil
}

type qwPoll struct {
	Success     *bool
	Status      string
	Credentials struct {
		Access string          `json:"access_token"`
		Expiry json.RawMessage `json:"expire_time"`
	}
	Data struct {
		Status      string
		Credentials struct {
			AccessToken string
			ExpireTime  json.RawMessage
		}
	}
}

func qwExpiry(raw json.RawMessage) (time.Time, error) {
	s := strings.Trim(string(raw), `"`)
	if s == "" || s == "null" {
		return time.Time{}, nil
	}
	if n, err := strconv.ParseInt(s, 10, 64); err == nil {
		if n >= 1e12 {
			return time.UnixMilli(n).UTC(), nil
		}
		return time.Unix(n, 0).UTC(), nil
	}
	for _, layout := range []string{time.RFC3339, "2006-01-02 15:04:05", "2006-01-02T15:04:05"} {
		if t, err := time.ParseInLocation(layout, s, time.FixedZone("CST", 8*3600)); err == nil {
			return t.UTC(), nil
		}
	}
	return time.Time{}, errors.New("qianwen: invalid credential expiry")
}

func (c *qwClient) Complete(ctx context.Context, flow Flow, _ string) (Token, error) {
	if flow.DeviceToken == "" || flow.Verifier == "" || flow.ClientID == "" {
		return Token{}, errors.New("qianwen: incomplete device flow")
	}
	query := url.Values{"client_id": {flow.ClientID}, "token": {flow.DeviceToken}, "code_verifier": {flow.Verifier}}
	var poll qwPoll
	if err := c.qwPost(ctx, qwDevice+"token?"+query.Encode(), "", "", "", &poll); err != nil {
		return Token{}, err
	}
	status := poll.Data.Status
	if status == "" {
		status = poll.Status
	}
	if status == "" && poll.Success != nil && *poll.Success {
		return Token{}, nil
	}
	switch strings.ToLower(status) {
	case "authorization_pending", "pending":
		return Token{}, nil
	case "slow_down":
		select {
		case <-ctx.Done():
			return Token{}, ctx.Err()
		case <-time.After(5 * time.Second):
			return Token{}, nil
		}
	case "expired_token", "expired":
		return Token{}, errors.New("qianwen: device code expired")
	case "access_denied":
		return Token{}, errors.New("qianwen: authorization denied")
	case "complete":
	default:
		return Token{}, errors.New("qianwen: unexpected authorization status")
	}
	access, raw := poll.Data.Credentials.AccessToken, poll.Data.Credentials.ExpireTime
	if access == "" {
		access, raw = poll.Credentials.Access, poll.Credentials.Expiry
	}
	if poll.Success != nil && !*poll.Success || strings.TrimSpace(access) == "" {
		return Token{}, errors.New("qianwen: missing or rejected credentials")
	}
	expiry, err := qwExpiry(raw)
	if err != nil {
		return Token{}, err
	}
	return Token{Access: access, Expiry: expiry, ClientID: flow.ClientID}, nil
}

// The console credential is scoped to one Usage call; only the issuer receives the login credential.
func (c *qwClient) qwExchange(ctx context.Context, access string) (string, error) {
	const qwPayload = `{"product":"ModelStudioRegional","action":"GenerateCLIAccessToken","version":"2026-02-10","region":"` + qwRegion + `","params":{}}`
	var result struct {
		Code string
		Data struct {
			CLI string `json:"cliAccessToken"`
		}
	}
	if err := c.qwPost(ctx, qwIssuer, access, "application/json", qwPayload, &result); err != nil {
		return "", fmt.Errorf("credential exchange: %w", err)
	}
	derived := result.Data.CLI
	if result.Code != "200" || strings.TrimSpace(derived) == "" || derived == access {
		return "", errors.New("qianwen: credential exchange rejected")
	}
	return derived, nil
}

func (c *qwClient) qwPlan(ctx context.Context, bearer, action string, out any) error {
	api := qwPersonal + action
	query := url.Values{"action": {"BroadScopeAspnGateway"}, "product": {"sfm_bailian"}, "api": {api}}
	data := map[string]any{"cornerstoneParam": map[string]any{
		"protocol": "V2", "console": "ONE_CONSOLE", "productCode": "p_efm", "switchUserType": 3, "consoleSite": "QIANWENAI",
	}}
	if action == "subscription" {
		data["commodityCode"] = qwCommodity
	}
	params, err := json.Marshal(map[string]any{"Api": api, "V": "1.0", "Data": data})
	if err != nil {
		return err
	}
	form := url.Values{"region": {qwRegion}, "params": {string(params)}}
	var result struct {
		Code            string
		SuccessResponse bool
		Data            struct {
			Success   bool
			ErrorCode string
			DataV2    struct {
				Ret  []string
				Data struct {
					Code    string
					Success bool
					Data    json.RawMessage
				}
			}
		}
	}
	if err := c.qwPost(ctx, qwGateway+"?"+query.Encode(), bearer, "application/x-www-form-urlencoded", form.Encode(), &result); err != nil {
		return fmt.Errorf("%s: %w", action, err)
	}
	v2 := result.Data.DataV2
	if result.Code != "200" || !result.SuccessResponse || !result.Data.Success || result.Data.ErrorCode != "" ||
		len(v2.Ret) == 0 || !strings.HasPrefix(v2.Ret[0], "SUCCESS::") || !v2.Data.Success || v2.Data.Code != "SUCCESS" {
		return fmt.Errorf("qianwen: %s rejected", action)
	}
	if len(v2.Data.Data) == 0 && action == "subscription" {
		return errors.New("qianwen: no personal Token Plan subscription")
	}
	if json.Unmarshal(v2.Data.Data, out) != nil {
		return fmt.Errorf("qianwen: invalid %s response", action)
	}
	return nil
}

func (c *qwClient) Usage(ctx context.Context, token Token) (Quota, error) {
	if strings.TrimSpace(token.Access) == "" || !token.Expiry.IsZero() && !time.Now().Before(token.Expiry) {
		return Quota{}, errors.New("qianwen: login required")
	}
	derived, err := c.qwExchange(ctx, token.Access)
	if err != nil {
		return Quota{}, err
	}
	var sub struct {
		Status, SpecCode, CommodityCode string
		StartTime, EndTime              int64
	}
	if err := c.qwPlan(ctx, derived, "subscription", &sub); err != nil {
		return Quota{}, err
	}
	now := time.Now().UnixMilli()
	if sub.Status != "VALID" || sub.StartTime > now || sub.EndTime != 0 && sub.EndTime <= now ||
		sub.CommodityCode != "" && sub.CommodityCode != qwCommodity {
		return Quota{}, errors.New("qianwen: no active personal Token Plan")
	}
	tier := strings.TrimSpace(sub.SpecCode)
	if tier == "" {
		return Quota{}, errors.New("qianwen: missing personal Token Plan tier")
	}
	var usage struct {
		HasQuotaData                                                *bool
		Per5HourPercentage, Per1WeekPercentage, Per1MonthPercentage *float64
		Per5HourResetTime, Per1WeekResetTime, Per1MonthResetTime    int64
	}
	if err := c.qwPlan(ctx, derived, "usage", &usage); err != nil {
		return Quota{}, err
	}
	if usage.HasQuotaData != nil && !*usage.HasQuotaData {
		return Quota{}, errors.New("qianwen: personal Token Plan usage unavailable")
	}
	q := Quota{Tier: strings.ToUpper(tier[:1]) + tier[1:]}
	for _, w := range []struct {
		qwLabel string
		qwUsed  *float64
		qwReset int64
	}{
		{"5小时", usage.Per5HourPercentage, usage.Per5HourResetTime},
		{"每周", usage.Per1WeekPercentage, usage.Per1WeekResetTime},
		{"每月", usage.Per1MonthPercentage, usage.Per1MonthResetTime},
	} {
		if w.qwUsed == nil {
			continue
		}
		if *w.qwUsed < 0 || *w.qwUsed > 1 || w.qwReset < 0 {
			return Quota{}, errors.New("qianwen: invalid usage window")
		}
		window := Window{Label: w.qwLabel, Remaining: 1 - *w.qwUsed}
		if w.qwReset > 0 {
			window.Reset = time.UnixMilli(w.qwReset).UTC()
		}
		q.Windows = append(q.Windows, window)
	}
	if len(q.Windows) == 0 {
		return Quota{}, errors.New("qianwen: personal Token Plan usage unavailable")
	}
	return q, nil
}
