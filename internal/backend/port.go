package backend

import (
	"context"

	"github.com/bberka/agentpassage/internal/config"
)

// DiscoverOptions controls account discovery behavior across backend adapters.
type DiscoverOptions struct {
	// APIKey overrides the stored secret for HTTP API-key accounts (used when
	// testing a draft account whose key has not been persisted yet).
	APIKey string
	// ShouldProbe decides whether an ACP account should probe per-model effort
	// options after listing models. When nil, all models are probed.
	ShouldProbe func(models []string) bool
}

// Backend is the uniform execution and discovery port implemented by every
// upstream transport adapter (HTTP API-key, ACP agent, and CLI agent).
type Backend interface {
	Discover(ctx context.Context, acct config.AccountConfig, opts DiscoverOptions) (DiscoveryResult, error)
	Test(ctx context.Context, acct config.AccountConfig) ([]string, error)
	Complete(ctx context.Context, acct config.AccountConfig, req ChatRequest) (*ChatResponse, error)
	Stream(ctx context.Context, acct config.AccountConfig, req ChatRequest, cb StreamCallback) error
}
