package clibackend

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/bberka/agentpassage/internal/backend"
	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/descriptors"
)

func silenceCLI(t *testing.T, mode string) (*Manager, config.AccountConfig) {
	t.Helper()
	dir := t.TempDir()
	reg, _ := descriptors.LoadRegistry(dir)
	mgr := NewManager(dir, reg, nil)
	return mgr, config.AccountConfig{
		ID:             "cli-" + mode,
		Name:           "test",
		Kind:           config.KindCLI,
		Backend:        "claude",
		Enabled:        true,
		UseHostProfile: true,
		CustomCommand:  []string{os.Args[0], "-test.run=TestHelperCLIProcess", "--", "{prompt}"},
		CustomEnv:      map[string]string{"APX_TEST_CLI_MODE": mode},
	}
}

func TestCLISilenceTimeoutFailsStuckAgent(t *testing.T) {
	mgr, acct := silenceCLI(t, "silent")
	mgr.SetSilenceTimeout(100 * time.Millisecond)

	start := time.Now()
	err := mgr.Stream(context.Background(), acct, backend.ChatRequest{
		Model:    "claude/default",
		Messages: []backend.Message{{Role: "user", Content: "hello"}},
	}, func(backend.StreamChunk) error { return nil })
	if !errors.Is(err, backend.ErrSilent) {
		t.Fatalf("silent CLI agent error = %v, want ErrSilent", err)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("silent agent took %s to fail", elapsed)
	}
}

func TestCLISilenceTimeoutResetsOnChunks(t *testing.T) {
	mgr, acct := silenceCLI(t, "chunks")
	mgr.SetSilenceTimeout(100 * time.Millisecond)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	chunks := 0
	err := mgr.Stream(ctx, acct, backend.ChatRequest{
		Model:    "claude/default",
		Messages: []backend.Message{{Role: "user", Content: "hello"}},
	}, func(ch backend.StreamChunk) error {
		if ch.Delta != "" {
			chunks++
		}
		if chunks >= 12 {
			cancel()
		}
		return nil
	})
	if errors.Is(err, backend.ErrSilent) {
		t.Fatalf("streaming CLI agent timed out: %v", err)
	}
	if chunks < 12 {
		t.Fatalf("got %d chunks before cancel, want at least 12", chunks)
	}
}
