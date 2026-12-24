// Package plan handles personal Token Plan authorization and quota queries in China.
package plan

import (
	"context"
	"time"
)

type Flow struct {
	URL         string
	State       string
	Verifier    string
	ClientID    string
	DeviceToken string
	Interval    time.Duration
}

type Token struct {
	Access   string    `json:"access_token"`
	Refresh  string    `json:"refresh_token,omitempty"`
	Expiry   time.Time `json:"expires_at,omitempty"`
	ClientID string    `json:"client_id,omitempty"`
}

type Window struct {
	Label     string
	Remaining float64 // fraction [0,1]
	Reset     time.Time
}

type Quota struct {
	Tier    string
	Windows []Window
}

type Platform interface {
	Start(context.Context) (Flow, error)
	// Complete returns an empty token and nil while the device flow is pending.
	Complete(ctx context.Context, flow Flow, callback string) (Token, error)
	Usage(context.Context, Token) (Quota, error)
}
