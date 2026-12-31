package main

import (
	"context"
	"math"
	"time"

	kit "github.com/TogetherWeOwn/cliproxy-provider-kit"
	api "github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

func (*provider) DescribeQuota(context.Context, api.QuotaDescribeRequest) (api.QuotaDescribeResponse, error) {
	return api.QuotaDescribeResponse{SupportedProviders: []string{id}, DisplayName: "千问 Token Plan"}, nil
}

func (*provider) ResetQuota(context.Context, api.QuotaResetRequest) (api.QuotaResetResponse, error) {
	return api.QuotaResetResponse{}, failure(400, "平台按订阅周期重置额度")
}

func (p *provider) FetchQuota(ctx context.Context, r api.QuotaFetchRequest) (api.QuotaFetchResponse, error) {
	var out api.QuotaFetchResponse
	a, err := decode(r.StorageJSON)
	if err != nil {
		return out, err
	}
	if a.Token.Access == "" {
		out.Subscription = &api.QuotaSubscription{Plan: "Token Plan", TierName: "仅 API Key · 查额度需授权"}
		return out, nil
	}
	if !a.Token.Expiry.IsZero() && !a.Token.Expiry.After(time.Now()) {
		when := a.Token.Expiry.In(time.FixedZone("CST", 8*3600)).Format("2006-01-02 15:04")
		hint := ""
		if a.Key != "" {
			hint = "。已有套餐 Key，Key 栏留空即可，推理无需额度授权"
		}
		return out, failure(409, "额度授权已过期（北京时间 "+when+"）。请打开 OAuth 登录 → 千问 Token Plan → 已有账号，加载原账号，重新授权查询额度并保存"+hint)
	}
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	q, err := p.clients[a.Platform].Usage(ctx, a.Token)
	if err != nil || len(q.Windows) == 0 {
		return out, failure(502, "未获取到套餐额度，请检查订阅与授权状态")
	}
	group := api.QuotaGroup{DisplayName: names[a.Platform]}
	for _, w := range q.Windows {
		if w.Remaining < 0 || w.Remaining > 1 || math.IsNaN(w.Remaining) {
			return out, failure(502, "额度比例无效")
		}
		reset := ""
		if !w.Reset.IsZero() {
			reset = w.Reset.UTC().Format(time.RFC3339)
		}
		group.Buckets = append(group.Buckets, kit.NewQuotaBucket(w.Label, w.Remaining, reset))
	}
	out.Subscription = &api.QuotaSubscription{Plan: "Token Plan", TierName: q.Tier}
	out.Groups = []api.QuotaGroup{group}
	return out, nil
}
