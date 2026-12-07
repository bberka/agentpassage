package acpbackend

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/bberka/agentpassage/internal/backend"
	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/descriptors"
)

func silenceACP(t *testing.T, mode string) (*Manager, config.AccountConfig) {
	t.Helper()
	dataDir := t.TempDir()
	reg, _ := descriptors.LoadRegistry(dataDir)
	mgr := NewManager(dataDir, reg, nil, config.ToolActivityDrop)
	t.Cleanup(mgr.Close)
	return mgr, config.AccountConfig{
		ID:             "acp-" + mode,
		Name:           "test",
		Kind:           config.KindACP,
		Backend:        "custom-acp",
		Enabled:        true,
		PermissionMode: mode,
		CustomCommand:  []string{os.Args[0], "-test.run=TestHelperACPProcess"},
		CustomEnv:      map[string]string{"APX_TEST_ACP_HELPER": "1"},
	}
}

func silenceRequest(text string) backend.ChatRequest {
	return backend.ChatRequest{
		Model:         "custom-acp/test/default",
		UpstreamModel: "default",
		Messages:      []backend.Message{{Role: "user", Content: text}},
	}
}

func TestACPSilenceTimeoutFailsStuckAgent(t *testing.T) {
	shortCancelWait(t, 50*time.Millisecond)
	mgr, acct := silenceACP(t, config.PermDeny)
	mgr.SetSilenceTimeout(100 * time.Millisecond)

	start := time.Now()
	err := mgr.Stream(context.Background(), acct, silenceRequest("SILENT_STUCK"), func(backend.StreamChunk) error {
		return nil
	})
	if !errors.Is(err, backend.ErrSilent) {
		t.Fatalf("silent ACP agent error = %v, want ErrSilent", err)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("silent agent took %s to fail", elapsed)
	}
}

func TestACPSilenceTimeoutResetsOnUpdates(t *testing.T) {
	shortCancelWait(t, 50*time.Millisecond)
	mgr, acct := silenceACP(t, config.PermDeny)
	mgr.SetSilenceTimeout(100 * time.Millisecond)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	updates := 0
	err := mgr.Stream(ctx, acct, silenceRequest("CHUNK_FOREVER"), func(ch backend.StreamChunk) error {
		if ch.Delta != "" {
			updates++
		}
		if updates >= 12 {
			cancel()
		}
		return nil
	})
	if errors.Is(err, backend.ErrSilent) {
		t.Fatalf("streaming ACP agent timed out: %v", err)
	}
	if updates < 12 {
		t.Fatalf("got %d updates before cancel, want at least 12", updates)
	}
}

func TestACPSilenceTimeoutPausesForPermission(t *testing.T) {
	mgr, acct := silenceACP(t, config.PermAsk)
	mgr.SetSilenceTimeout(50 * time.Millisecond)
	mgr.SetPermissionHandler(func(context.Context, backend.PermissionRequest) backend.PermissionDecision {
		time.Sleep(250 * time.Millisecond)
		return backend.PermissionDecision{Approved: true}
	})

	var reply strings.Builder
	err := mgr.Stream(context.Background(), acct, silenceRequest("NEED_PERM"), func(ch backend.StreamChunk) error {
		reply.WriteString(ch.Delta)
		return nil
	})
	if err != nil {
		t.Fatalf("permission wait failed: %v", err)
	}
	if !strings.Contains(reply.String(), "perm=allow_once") {
		t.Fatalf("reply = %q, want an approved permission", reply.String())
	}
}

func TestACPSilenceTimeoutPausesWhileToolRuns(t *testing.T) {
	mgr, acct := silenceACP(t, config.PermDeny)
	mgr.SetSilenceTimeout(100 * time.Millisecond)

	var reply strings.Builder
	err := mgr.Stream(context.Background(), acct, silenceRequest("LONG_TOOL"), func(ch backend.StreamChunk) error {
		reply.WriteString(ch.Delta)
		return nil
	})
	if err != nil {
		t.Fatalf("turn with a long tool call failed: %v", err)
	}
	if !strings.Contains(reply.String(), "tool done") {
		t.Fatalf("reply = %q, want the turn to finish", reply.String())
	}
}

func TestACPSilenceTimeoutResumesAfterTool(t *testing.T) {
	shortCancelWait(t, 50*time.Millisecond)
	mgr, acct := silenceACP(t, config.PermDeny)
	mgr.SetSilenceTimeout(100 * time.Millisecond)

	err := mgr.Stream(context.Background(), acct, silenceRequest("LONG_TOOL_THEN_SILENT"), func(backend.StreamChunk) error {
		return nil
	})
	if !errors.Is(err, backend.ErrSilent) {
		t.Fatalf("silent after tool error = %v, want ErrSilent", err)
	}
}

// An account left on deny must not refuse in silence when the host can answer:
// the host's own choice (Full access approves, Manual prompts) applies.
func TestACPDeniedAccountAsksTheHostWhenItSetNoMode(t *testing.T) {
	mgr, acct := silenceACP(t, config.PermDeny)
	acct.PermissionModeExplicit = true

	var asked int
	req := silenceRequest("NEED_PERM")
	req.HostDecidesPermissions = true
	req.PermissionHandler = func(context.Context, backend.PermissionRequest) backend.PermissionDecision {
		asked++
		return backend.PermissionDecision{Approved: true}
	}
	var reply strings.Builder
	err := mgr.Stream(context.Background(), acct, req, func(ch backend.StreamChunk) error {
		reply.WriteString(ch.Delta)
		return nil
	})
	if err != nil {
		t.Fatalf("stream: %v", err)
	}
	if asked != 1 || !strings.Contains(reply.String(), "perm=allow_once") {
		t.Fatalf("asked=%d reply=%q, want the host asked once and approving", asked, reply.String())
	}
}
