package acpbackend

import (
	"context"
	"os"
	"testing"

	"github.com/bberka/agentpassage/internal/backend"
	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/descriptors"
)

// Complete must keep the usage Stream reports, not drop it: the gateway records
// real prompt, completion and prompt-cache tokens from it instead of estimates.
func TestACPCompleteKeepsReportedUsage(t *testing.T) {
	dataDir := t.TempDir()
	reg, _ := descriptors.LoadRegistry(dataDir)
	mgr := NewManager(dataDir, reg, nil, config.ToolActivityDrop)
	defer mgr.Close()

	acct := config.AccountConfig{
		ID: "usage-acp", Name: "usage", Kind: config.KindACP, Backend: "custom-acp", Enabled: true,
		CustomCommand: []string{os.Args[0], "-test.run=TestHelperACPProcess"},
		CustomEnv:     map[string]string{"APX_TEST_ACP_HELPER": "1"},
	}
	req := backend.ChatRequest{
		Messages:   []backend.Message{{Role: "user", Content: "REPORT_USAGE"}},
		SessionKey: "conv-usage",
	}
	want := backend.Usage{PromptTokens: 95, CompletionTokens: 20, TotalTokens: 115, CacheReadTokens: 80, CacheWriteTokens: 5}

	var streamed *backend.Usage
	err := mgr.Stream(context.Background(), acct, req, func(ch backend.StreamChunk) error {
		if ch.Usage != nil {
			streamed = ch.Usage
		}
		return nil
	})
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	if streamed == nil || *streamed != want {
		t.Fatalf("Stream usage = %+v, want %+v", streamed, want)
	}

	resp, err := mgr.Complete(context.Background(), acct, req)
	if err != nil {
		t.Fatalf("Complete: %v", err)
	}
	if resp.Content != "usage reply" {
		t.Fatalf("Complete content = %q, want usage reply", resp.Content)
	}
	if resp.Usage != want {
		t.Fatalf("Complete usage = %+v, want %+v", resp.Usage, want)
	}
}
