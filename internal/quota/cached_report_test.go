package quota

import (
	"sync/atomic"
	"testing"

	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/usage"
)

func TestCachedReportSkipsUsageSummary(t *testing.T) {
	var usageCalls atomic.Int64
	f := New(
		t.TempDir(),
		func() []config.AccountConfig {
			return []config.AccountConfig{{ID: "a", Name: "a", Backend: "openai", Kind: config.KindAPIKey, Enabled: true}}
		},
		func() usage.Summary {
			usageCalls.Add(1)
			return usage.Summary{}
		},
		nil,
	)

	_ = f.CachedReport()
	if got := usageCalls.Load(); got != 0 {
		t.Fatalf("CachedReport called getUsage %d times, want 0", got)
	}

	_ = f.Report()
	if got := usageCalls.Load(); got != 1 {
		t.Fatalf("Report called getUsage %d times, want 1", got)
	}
}
