package clibackend

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/bberka/agentpassage/internal/backend"
	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/descriptors"
)

// init makes the test binary act as a fake `claude` when it is started under
// that name with APX_TEST_FAKE_CLAUDE set, before the test flags are parsed.
func init() {
	logFile := os.Getenv("APX_TEST_FAKE_CLAUDE")
	if logFile == "" {
		return
	}
	prompt := os.Args[len(os.Args)-1]
	if f, err := os.OpenFile(logFile, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
		_, _ = f.WriteString("prompt " + prompt + "\n")
		_ = f.Close()
	}
	if prompt != "/compact" {
		fmt.Println(`{"type":"system","session_id":"s1"}`)
		fmt.Println(`{"type":"assistant","session_id":"s1","message":{"content":[{"type":"text","text":"reply"}],"usage":{"input_tokens":2,"cache_creation_input_tokens":8,"cache_read_input_tokens":80}}}`)
		fmt.Println(`{"type":"result","session_id":"s1","result":"reply","modelUsage":{"m":{"contextWindow":100}}}`)
	}
	os.Exit(0)
}

func TestParseContextLine(t *testing.T) {
	used, window := parseContextLine(`{"type":"assistant","message":{"usage":{"input_tokens":2,"cache_creation_input_tokens":8,"cache_read_input_tokens":80}}}`)
	if used != 90 || window != 0 {
		t.Fatalf("assistant: used %d window %d", used, window)
	}
	used, _ = parseContextLine(`{"type":"assistant","parent_tool_use_id":"t","message":{"usage":{"input_tokens":500}}}`)
	if used != 0 {
		t.Fatalf("a sub-agent call counted: %d", used)
	}
	if _, window = parseContextLine(`{"type":"result","modelUsage":{"a":{"contextWindow":200},"b":{"contextWindow":1000}}}`); window != 1000 {
		t.Fatalf("window = %d", window)
	}
}

func TestNeedsCompact(t *testing.T) {
	for _, tc := range []struct {
		c       cliContext
		pct, tk int
		want    bool
	}{
		{cliContext{90, 100}, 90, 0, true},
		{cliContext{89, 100}, 90, 0, false},
		{cliContext{90, 0}, 90, 0, false}, // window unknown: percent can't apply
		{cliContext{90, 0}, 0, 90, true},
		{cliContext{0, 100}, 50, 1, false}, // nothing reported yet
		{cliContext{90, 100}, 0, 0, false},
	} {
		if got := needsCompact(tc.c, tc.pct, tc.tk); got != tc.want {
			t.Errorf("%+v pct %d tokens %d = %v, want %v", tc.c, tc.pct, tc.tk, got, tc.want)
		}
	}
}

func fakeClaudeLog(t *testing.T, pct, tokens int) string {
	t.Helper()
	bin := t.TempDir()
	name := "claude"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	src, err := os.ReadFile(os.Args[0])
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, name), src, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	logFile := filepath.Join(t.TempDir(), "claude.log")

	dir := t.TempDir()
	reg, _ := descriptors.LoadRegistry(dir)
	mgr := NewManager(dir, reg, nil)
	mgr.SetAutoCompact(pct, tokens)
	acct := config.AccountConfig{
		ID: "c", Name: "c", Kind: config.KindCLI, Backend: "claude", UseHostProfile: true,
		CustomEnv: map[string]string{"APX_TEST_FAKE_CLAUDE": logFile},
	}
	turn := func(msgs ...backend.Message) {
		t.Helper()
		resp, err := mgr.Complete(context.Background(), acct, backend.ChatRequest{SessionKey: "conv", Cwd: dir, Messages: msgs})
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(resp.Content, "compact") {
			t.Fatalf("compact output reached the caller: %q", resp.Content)
		}
	}
	first := backend.Message{Role: "user", Content: "first"}
	turn(first)
	turn(first, backend.Message{Role: "assistant", Content: "reply"}, backend.Message{Role: "user", Content: "second"})
	b, _ := os.ReadFile(logFile)
	return string(b)
}

func TestClaudeCLICompactsBeforeTheTurnNearTheLimit(t *testing.T) {
	log := fakeClaudeLog(t, 90, 0)
	i1, ic, i2 := strings.Index(log, "prompt first"), strings.Index(log, "prompt /compact"), strings.Index(log, "prompt second")
	if i1 < 0 || ic < i1 || i2 < ic {
		t.Fatalf("prompt order wrong:\n%s", log)
	}
	if !strings.Contains(fakeClaudeLog(t, 0, 90), "prompt /compact") {
		t.Fatal("no compact at the token count")
	}
}

func TestClaudeCLIDoesNotCompactWhenOff(t *testing.T) {
	if log := fakeClaudeLog(t, 0, 0); strings.Contains(log, "/compact") {
		t.Fatalf("compacted with the setting off:\n%s", log)
	}
}

func TestClaudeCLIIdleCompactsBeforeNextTurn(t *testing.T) {
	bin := t.TempDir()
	name := "claude"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	src, err := os.ReadFile(os.Args[0])
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, name), src, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	logFile := filepath.Join(t.TempDir(), "claude.log")

	dir := t.TempDir()
	reg, _ := descriptors.LoadRegistry(dir)
	mgr := NewManager(dir, reg, nil)
	t.Cleanup(mgr.Close)
	mgr.SetAutoCompact(0, 50)
	mgr.SetAutoCompactIdle(40 * time.Millisecond)

	acct := config.AccountConfig{
		ID: "c", Name: "c", Kind: config.KindCLI, Backend: "claude", UseHostProfile: true,
		CustomEnv: map[string]string{"APX_TEST_FAKE_CLAUDE": logFile},
	}
	first := backend.Message{Role: "user", Content: "first"}
	if _, err := mgr.Complete(context.Background(), acct, backend.ChatRequest{SessionKey: "conv", Cwd: dir, Messages: []backend.Message{first}}); err != nil {
		t.Fatal(err)
	}

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		b, _ := os.ReadFile(logFile)
		if strings.Contains(string(b), "prompt /compact") {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	b, _ := os.ReadFile(logFile)
	if !strings.Contains(string(b), "prompt /compact") {
		t.Fatalf("expected idle /compact before second turn:\n%s", string(b))
	}

	// Next turn should not double-compact immediately.
	mgr.SetAutoCompactIdle(0)
	resp, err := mgr.Complete(context.Background(), acct, backend.ChatRequest{
		SessionKey: "conv", Cwd: dir,
		Messages: []backend.Message{first, {Role: "assistant", Content: "reply"}, {Role: "user", Content: "second"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(resp.Content, "compact") {
		t.Fatalf("compact output reached caller: %q", resp.Content)
	}
	b, _ = os.ReadFile(logFile)
	if count := strings.Count(string(b), "prompt /compact"); count != 1 {
		t.Fatalf("expected 1 /compact, got %d:\n%s", count, string(b))
	}
}
