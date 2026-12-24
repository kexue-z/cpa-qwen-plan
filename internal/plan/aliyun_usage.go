package plan

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	aliModelHost   = "modelstudio.cn-beijing.aliyuncs.com"
	aliModelPath   = "/modelstudio/cli/generateAccessToken"
	aliConsole     = "https://bailian-cs.console.aliyun.com/cli/api.json?action=BroadScopeAspnGateway&product=sfm_bailian"
	aliUsageAPI    = "zeldaHttp.apikeyMgr./tokenplan/personal/api/v2/usage"
	aliUsageParams = `{"Api":"` + aliUsageAPI + `","V":"1.0","Data":{"cornerstoneParam":{"protocol":"V2","console":"ONE_CONSOLE","productCode":"p_efm","switchUserType":3,"consoleSite":"BAILIAN_ALIYUN"}}}`
)

type aliSTS struct {
	aliResult
	AccessKeyID     string `json:"AccessKeyId"`
	AccessKeySecret string
	SecurityToken   string
	Expiration      time.Time
}

func aliHash(value string) string {
	h := sha256.Sum256([]byte(value))
	return hex.EncodeToString(h[:])
}

func aliSign(sts aliSTS, now time.Time, nonce string) http.Header {
	emptyHash := aliHash("")
	headers := http.Header{}
	headers.Set("Content-Type", "application/json")
	headers.Set("X-Acs-Action", "GenerateCLIAccessToken")
	headers.Set("X-Acs-Version", "2026-02-10")
	headers.Set("X-Acs-Date", now.UTC().Format(time.RFC3339))
	headers.Set("X-Acs-Signature-Nonce", nonce)
	headers.Set("X-Acs-Content-Sha256", emptyHash)
	headers.Set("X-Acs-Security-Token", sts.SecurityToken)

	// Go sends Host from the URL; ACS3 includes it in the canonical headers.
	names := []string{"host"}
	for name := range headers {
		names = append(names, strings.ToLower(name))
	}
	sort.Strings(names)
	signed := strings.Join(names, ";")
	var canonical strings.Builder
	canonical.WriteString("POST\n" + aliModelPath + "\n\n")
	for _, name := range names {
		value := headers.Get(name)
		if name == "host" {
			value = aliModelHost
		}
		canonical.WriteString(name + ":" + value + "\n")
	}
	canonical.WriteString("\n" + signed + "\n" + emptyHash)
	mac := hmac.New(sha256.New, []byte(sts.AccessKeySecret))
	mac.Write([]byte("ACS3-HMAC-SHA256\n" + aliHash(canonical.String())))
	headers.Set("Authorization", fmt.Sprintf("ACS3-HMAC-SHA256 Credential=%s,SignedHeaders=%s,Signature=%x", sts.AccessKeyID, signed, mac.Sum(nil)))
	return headers
}

func (p *aliPlatform) aliConsoleToken(ctx context.Context, access string) (string, error) {
	var sts aliSTS
	headers := http.Header{"Authorization": {"Bearer " + access}, "Content-Type": {"application/json"}}
	if err := p.aliPost(ctx, "STS exchange", aliOAuth+"exchange", headers, "", &sts); err != nil {
		return "", err
	}
	now := time.Now()
	if sts.aliRejected() || strings.TrimSpace(sts.AccessKeyID) == "" || strings.TrimSpace(sts.AccessKeySecret) == "" ||
		strings.TrimSpace(sts.SecurityToken) == "" || !sts.Expiration.After(now) {
		return "", errors.New("aliyun: invalid or expired STS response")
	}
	var result struct {
		aliResult
		Code           any
		CLIAccessToken string `json:"cliAccessToken"`
	}
	headers = aliSign(sts, now, rand.Text())
	if err := p.aliPost(ctx, "CLI token", "https://"+aliModelHost+aliModelPath, headers, "", &result); err != nil {
		return "", err
	}
	code := fmt.Sprint(result.Code)
	if result.aliRejected() || (result.Code != nil && code != "" && code != "200" && !strings.EqualFold(code, "success")) || strings.TrimSpace(result.CLIAccessToken) == "" {
		return "", errors.New("aliyun: invalid CLI token response")
	}
	return strings.TrimSpace(result.CLIAccessToken), nil
}

func (p *aliPlatform) Usage(ctx context.Context, token Token) (Quota, error) {
	if strings.TrimSpace(token.Access) == "" || (token.ClientID != "" && token.ClientID != aliClientID) {
		return Quota{}, errors.New("aliyun: missing access token or invalid client")
	}
	cli, err := p.aliConsoleToken(ctx, token.Access)
	if err != nil {
		return Quota{}, err
	}
	form := url.Values{"params": {aliUsageParams}, "region": {"cn-beijing"}}
	headers := http.Header{"Authorization": {"Bearer " + cli}, "Accept": {"*/*"}, "Content-Type": {aliForm}}
	var root map[string]any
	if err := p.aliPost(ctx, "Token Plan", aliConsole+"&api="+url.QueryEscape(aliUsageAPI), headers, form.Encode(), &root); err != nil {
		return Quota{}, err
	}
	return aliQuota(root)
}

func aliQuota(layer map[string]any) (Quota, error) {
	for depth := 0; layer != nil; depth++ {
		if depth > 6 {
			return Quota{}, errors.New("aliyun: invalid console envelope")
		}
		if layer["hasQuotaData"] == false || layer["success"] == false || layer["successResponse"] == false || layer["failed"] == true ||
			(layer["error"] != nil && layer["error"] != "" && layer["error"] != false) {
			return Quota{}, errors.New("aliyun: Token Plan request rejected")
		}
		if layer["success"] != true && layer["successResponse"] != true && layer["errorCode"] != nil {
			switch fmt.Sprint(layer["errorCode"]) {
			case "", "0", "200":
			default:
				return Quota{}, errors.New("aliyun: console service error")
			}
		}
		ret, _ := layer["ret"].([]any)
		for _, item := range ret {
			if s, ok := item.(string); ok && !strings.HasPrefix(s, "SUCCESS::") {
				return Quota{}, errors.New("aliyun: console gateway rejected request")
			}
		}
		if _, ok := layer["DataV2"]; ok {
			layer, _ = layer["DataV2"].(map[string]any)
		} else if child, ok := layer["data"].(map[string]any); ok {
			layer = child
		} else {
			break
		}
	}
	windows := aliWindows(layer)
	if len(windows) == 0 {
		return Quota{}, errors.New("aliyun: no Token Plan quota windows")
	}
	return Quota{Tier: "Token Plan", Windows: windows}, nil
}

var aliPercentage = regexp.MustCompile(`^per([1-9][0-9]*)(Hour|Day|Week|Month)Percentage$`)

func aliWindows(data map[string]any) []Window {
	units := map[string]struct {
		hours int
		label string
	}{
		"Hour": {1, "小时"}, "Day": {24, "天"}, "Week": {168, "周"}, "Month": {720, "个月"},
	}
	var windows []Window
	hours := make(map[string]int)
	for key, value := range data {
		m := aliPercentage.FindStringSubmatch(key)
		if m == nil {
			continue
		}
		count, err := strconv.Atoi(m[1])
		unit := units[m[2]]
		if err != nil || count > math.MaxInt/unit.hours {
			continue
		}
		used, err := strconv.ParseFloat(fmt.Sprint(value), 64)
		if err != nil || math.IsNaN(used) || used < 0 || used > 1 {
			continue
		}
		w := Window{Label: m[1] + unit.label, Remaining: 1 - used}
		reset := data[strings.TrimSuffix(key, "Percentage")+"ResetTime"]
		if ms, err := strconv.ParseFloat(fmt.Sprint(reset), 64); err == nil && ms > 0 && ms < 253402300800000 {
			w.Reset = time.UnixMilli(int64(ms)).UTC()
		}
		hours[w.Label] = count * unit.hours
		windows = append(windows, w)
	}
	sort.Slice(windows, func(i, j int) bool {
		a, b := windows[i].Label, windows[j].Label
		if hours[a] == hours[b] {
			return a < b
		}
		return hours[a] < hours[b]
	})
	return windows
}
