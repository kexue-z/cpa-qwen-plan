// Package main exports the Qwen Token Plan provider as a CLIProxyAPI shared library.
package main

import (
	_ "embed"
	"strings"

	kit "github.com/TogetherWeOwn/cliproxy-provider-kit"
	"github.com/TogetherWeOwn/cliproxy-provider-kit/cabi"
	"github.com/kexue-z/cpa-qwen-plan/internal/plan"
	api "github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

//go:embed VERSION
var version string

func main() {}

func init() {
	if err := cabi.Export(plugin); err != nil {
		panic(err)
	}
}

func plugin(host kit.Caller) (*kit.Runtime, error) {
	p := newProvider(plan.NewQianwen(), plan.NewAliyun())
	p.host = host
	return kit.New(kit.Definition{
		Metadata: api.Metadata{
			Name: "千问 Token Plan", Version: strings.TrimSpace(version),
			Author: "kexue-z", GitHubRepository: "https://github.com/kexue-z/cpa-qwen-plan",
		},
		ModelNamespace: namespace,
		OnShutdown:     p.close,
		OnQuiesce:      p.close,
		Capabilities: api.Capabilities{
			AuthProvider: p, QuotaProvider: p, ModelProvider: p, ManagementAPI: p,
			Executor: executor(), ExecutorModelScope: api.ExecutorModelScopeBoth,
			ExecutorInputFormats: []string{"openai", "openai-response"}, ExecutorOutputFormats: []string{"openai", "openai-response"},
		},
	}, host)
}
