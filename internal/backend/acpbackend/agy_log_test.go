package acpbackend

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bberka/agentpassage/internal/backend"
	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/descriptors"
)

func TestAgyQuotaRetryLine(t *testing.T) {
	for line, want := range map[string]bool{
		`I1210 18:34:01.068822 432 machine_generate.go:597] Run: attempt 2 failed (request failed: transport error (ResourceExhausted, HTTP 429): Individual quota reached. Resets in 1h35m11s.), retrying in 6s`:                                                                 true,
		`I1210 18:34:01.068822 432 machine_generate.go:597] Run: attempt 1 failed (request failed: NON_RETRYABLE_QUOTA_EXCEEDED), retrying in 4s`:                                                                                                                                 true,
		`I1210 18:33:59.381760 1432 machine_generate.go:597] Run: attempt 1 failed (request failed: Post "https://daily-cloudcode-pa.googleapis.com/v1internal:streamGenerateContent?alt=sse": dial tcp: lookup daily-cloudcode-pa.googleapis.com: no such host), retrying in 4s`: false,
		`I1210 18:33:59.381760 1432 machine_generate.go:597] Run: attempt 1 failed (request failed: write tcp 192.168.0.13:57261: wsasend: An existing connection was forcibly closed by the remote host.), retrying in 4s`:                                                       false,
		`I1211 13:37:41.110965 69 server.go:227] ACP Request received: session/prompt`:                                                                                                false,
		`E1210 01:18:18.130504 57712 errorreport.go:282] agent executor error: transport error (ResourceExhausted, HTTP 429): quota reached`:                                          false,
		`I1210 18:33:59.381760 429 machine_generate.go:597] Run: attempt 1 failed (request failed: dial tcp: lookup daily-cloudcode-pa.googleapis.com: no such host), retrying in 4s`: false,
	} {
		if got := agyQuotaRetryLine(line); got != want {
			t.Errorf("agyQuotaRetryLine(%q) = %v, want %v", line, got, want)
		}
	}
}

// A 429 retry in agy's log must end the turn before agy's backoff finishes.
// Other retries, such as a dropped connection, must leave the turn alone.
func TestAgyQuotaRetryLogCancelsTurn(t *testing.T) {
	dataDir := t.TempDir()
	reg, _ := descriptors.LoadRegistry(dataDir)
	mgr := NewManager(dataDir, reg, nil, config.ToolActivityDrop)
	defer mgr.Close()

	acct := config.AccountConfig{
		ID:            "agy-work",
		Name:          "work",
		Kind:          config.KindACP,
		Backend:       "agy",
		Enabled:       true,
		CustomCommand: []string{os.Args[0], "-test.run=TestHelperACPProcess"},
		CustomEnv:     map[string]string{"APX_TEST_ACP_HELPER": "1"},
	}

	done := make(chan error, 1)
	promptStarted := make(chan struct{}, 1)
	go func() {
		done <- mgr.Stream(context.Background(), acct, backend.ChatRequest{
			Messages:   []backend.Message{{Role: "user", Content: "HOLD_FOR_CANCEL"}},
			SessionKey: "conv-1",
		}, func(ch backend.StreamChunk) error {
			if strings.Contains(ch.Delta, "holding") {
				select {
				case promptStarted <- struct{}{}:
				default:
				}
			}
			return nil
		})
	}()

	var pid int
	deadline := time.Now().Add(5 * time.Second)
	for pid == 0 && time.Now().Before(deadline) {
		mgr.mu.Lock()
		w := mgr.workers[acct.ID]
		mgr.mu.Unlock()
		if w != nil && w.cmd.Process != nil {
			pid = w.cmd.Process.Pid
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if pid == 0 {
		t.Fatal("worker did not start")
	}
	select {
	case <-promptStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("prompt did not start")
	}

	profileDir, err := config.EnsureProfileDir(dataDir, acct.Backend, acct.Name)
	if err != nil {
		t.Fatal(err)
	}
	logDir := agyLogDir(acct, profileDir)
	if err := os.MkdirAll(logDir, 0o700); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(filepath.Join(logDir, fmt.Sprintf("acp-server-20261211_000000-%d.log", pid)))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	networkRetry := `I1210 18:33:59.381760 1432 machine_generate.go:597] Run: attempt 1 failed (request failed: Post "https://daily-cloudcode-pa.googleapis.com/v1internal:streamGenerateContent?alt=sse": dial tcp: lookup daily-cloudcode-pa.googleapis.com: no such host), retrying in 4s`
	if _, err := fmt.Fprintln(f, networkRetry); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		t.Fatalf("network retry cancelled the turn: %v", err)
	case <-time.After(700 * time.Millisecond):
	}

	quotaRetry := `I1210 18:34:01.068822 432 machine_generate.go:597] Run: attempt 2 failed (request failed: transport error (ResourceExhausted, HTTP 429): Individual quota reached. Resets in 1h35m11s.), retrying in 6s`
	if _, err := fmt.Fprintln(f, quotaRetry); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		be, ok := backend.AsBackendError(err)
		if !ok || be.Kind != backend.ErrKindRateLimit {
			t.Fatalf("want a rate limit error, got %#v", err)
		}
		if want := 3600 + 35*60 + 11; be.RetryAfter != want {
			t.Fatalf("RetryAfter = %d, want %d", be.RetryAfter, want)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("quota retry did not cancel the turn")
	}
}
