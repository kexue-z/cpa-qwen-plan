package main

import (
	"bytes"
	"context"
	_ "embed"
	"net/http"

	api "github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

//go:embed login.html
var html []byte

func (p *provider) RegisterManagement(context.Context, api.ManagementRegistrationRequest) (api.ManagementRegistrationResponse, error) {
	return api.ManagementRegistrationResponse{
		Resources: []api.ResourceRoute{{Path: "/login", Description: "Token Plan OAuth", Handler: p}},
		Routes:    []api.ManagementRoute{{Method: "POST", Path: sessionPath, Description: "Token Plan OAuth", Handler: p}},
	}, nil
}

func (p *provider) page(r api.ManagementRequest) api.ManagementResponse {
	if p.lookup(r.Query.Get("state")) == nil {
		return problem(410, "请从 CPA 的 OAuth 登录页重新发起授权。 / Start again from the OAuth login page in CPA.")
	}
	return api.ManagementResponse{
		StatusCode: http.StatusOK,
		Headers: http.Header{
			"Content-Type":            {"text/html; charset=utf-8"},
			"Cache-Control":           {"no-store"},
			"Referrer-Policy":         {"no-referrer"},
			"X-Frame-Options":         {"SAMEORIGIN"},
			"Content-Security-Policy": {"default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; connect-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'self'"},
		},
		Body: bytes.Replace(html, []byte("__KEY_PATTERN__"), []byte(keyPattern.String()), 1),
	}
}
