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
		return out, failure(409, "额度授权已过期，请从千问 Token Plan 的已有账号重新授权")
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
