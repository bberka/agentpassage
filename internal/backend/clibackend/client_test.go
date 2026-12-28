package clibackend

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/bberka/agentpassage/internal/backend"
	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/descriptors"
)

// TestHelperCLIProcess emulates a streaming NDJSON coding CLI (stream-json / codex-jsonl / opencode-json).
func TestHelperCLIProcess(t *testing.T) {
	mode := os.Getenv("APX_TEST_CLI_MODE")
	if mode == "" {
		return
	}
	args := os.Args
	prompt := args[len(args)-1]

	switch mode {
	case "resume":
		if strings.HasSuffix(prompt, "FAIL") {
			fmt.Println(`{"type":"system","session_id":"broken"}`)
			os.Exit(1)
		}
		fmt.Println(`{"type":"system","session_id":"sid-1"}`)
		fmt.Printf(`{"type":"result","result":%q}`+"\n", "resumed="+args[len(args)-2]+";"+prompt)
	case "claude":
		fmt.Println(`{"type":"system","session_id":"cl-sess-42"}`)
		fmt.Printf(`{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"Hello from Claude CLI: "}}}` + "\n")
		fmt.Printf(`{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":%q}}}`+"\n", prompt)
		fmt.Printf(`{"type":"result","session_id":"cl-sess-42","result":"duplicate summary ignored"}` + "\n")
	case "codex":
		fmt.Println(`{"type":"thread.started","thread_id":"cx-thread-99"}`)
		fmt.Printf(`{"type":"item.completed","item":{"type":"agent_message","text":"Codex reply: %s"}}`+"\n", prompt)
	case "opencode":
		fmt.Printf(`{"type":"text","sessionID":"oc-sess-7","part":{"type":"text","text":"OpenCode reply: %s"}}`+"\n", prompt)
	case "silent":
		time.Sleep(time.Hour)
	case "chunks":
		for range 100 {
			fmt.Printf(`{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"tick"}}}` + "\n")
			time.Sleep(10 * time.Millisecond)
		}
	case "toolong":
		fmt.Println(strings.Repeat("a", 9*1024*1024))
	}
	os.Exit(0)
}

func TestDirectCLIStreamingAndParsers(t *testing.T) {
	dir := t.TempDir()
	reg, _ := descriptors.LoadRegistry(dir)
	mgr := NewManager(dir, reg, nil)

	tests := []struct {
		name      string
		backendID string
		envMode   string
		wantText  string
		wantSID   string
	}{
		{"claude stream-json", "claude", "claude", "Hello from Claude CLI: ping", "cl-sess-42"},
		{"codex jsonl", "codex", "codex", "Codex reply: ping", "cx-thread-99"},
		{"opencode json", "opencode", "opencode", "OpenCode reply: ping", "oc-sess-7"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			acct := config.AccountConfig{
				ID:             tc.backendID + "-test",
				Name:           "test",
				Kind:           config.KindCLI,
				Backend:        tc.backendID,
				Enabled:        true,
				UseHostProfile: true,
				CustomCommand:  []string{os.Args[0], "-test.run=TestHelperCLIProcess", "--", "{prompt}"},
				CustomEnv:      map[string]string{"APX_TEST_CLI_MODE": tc.envMode},
			}
			var chunks []string
			var gotSID string
			err := mgr.Stream(context.Background(), acct, backend.ChatRequest{
				Model:         tc.backendID + "/default",
				UpstreamModel: "default",
				Messages:      []backend.Message{{Role: "user", Content: "ping"}},
				SessionKey:    "conv-1",
			}, func(ch backend.StreamChunk) error {
				if ch.Delta != "" {
					chunks = append(chunks, ch.Delta)
				}
				if ch.SessionID != "" {
					gotSID = ch.SessionID
				}
				return nil
			})
			if err != nil {
				t.Fatalf("Stream failed: %v", err)
			}
			got := strings.Join(chunks, "")
			if got != tc.wantText {
				t.Fatalf("got %q, want %q", got, tc.wantText)
			}
			if gotSID != tc.wantSID {
				t.Fatalf("got sessionID %q, want %q", gotSID, tc.wantSID)
			}
		})
	}
}

func TestBuildCLIArgsAndModelsParsing(t *testing.T) {
	reg, _ := descriptors.LoadRegistry(t.TempDir())
	codex, _ := reg.GetCLI("codex")
	acct := config.AccountConfig{Kind: config.KindCLI, Backend: "codex", PermissionMode: config.PermAutoApprove}

	args1, err := buildCLIArgs(codex, acct, "o4-mini", "", "hello", "", "/repo", "", "")
	if err != nil {
		t.Fatal(err)
	}
	joined1 := strings.Join(args1, " ")
	if !strings.Contains(joined1, "codex exec --json --skip-git-repo-check --model o4-mini --full-auto hello") {
		t.Fatalf("unexpected codex args: %s", joined1)
	}

	args2, err := buildCLIArgs(codex, acct, "o4-mini", "", "followup", "cx-thread-99", "/repo", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(strings.Join(args2, " "), "codex exec resume cx-thread-99") {
		t.Fatalf("expected codex exec resume, got: %v", args2)
	}

	agy, _ := reg.GetCLI("agy")
	args3, err := buildCLIArgs(agy, config.AccountConfig{Kind: config.KindCLI, Backend: "agy"}, "gemini-4-neon", "high", "think", "", "/repo", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(args3, " "), "--effort high") {
		t.Fatalf("expected --effort high in agy CLI args, got: %v", args3)
	}

	models := parseModelsCLIOutput("Fetching available models...\n  gemini-4-neon  (default)\n• gemini-3.1-pro\n")
	if len(models) != 2 || models[0] != "gemini-4-neon" || models[1] != "gemini-3.1-pro" {
		t.Fatalf("unexpected parsed models: %v", models)
	}
}

func TestBuildCLIArgsPermissionModes(t *testing.T) {
	reg, _ := descriptors.LoadRegistry(t.TempDir())
	claude, _ := reg.GetCLI("claude")
	codex, _ := reg.GetCLI("codex")
	autoAcct := config.AccountConfig{Kind: config.KindCLI, Backend: "claude", PermissionMode: config.PermAutoApprove, PermissionModeExplicit: true}
	askAcct := config.AccountConfig{Kind: config.KindCLI, Backend: "claude", PermissionMode: config.PermAsk}

	// Plan mode uses PlanArgs and never attaches AutoApproveArgs.
	planArgs, err := buildCLIArgs(claude, autoAcct, "sonnet", "", "hi", "", "/repo", "", "plan")
	if err != nil {
		t.Fatal(err)
	}
	planJoined := strings.Join(planArgs, " ")
	if !strings.Contains(planJoined, "--permission-mode plan") || strings.Contains(planJoined, "--dangerously-skip-permissions") {
		t.Fatalf("claude plan args = %q", planJoined)
	}

	// AcceptEdits uses AcceptEditsArgs and never attaches AutoApproveArgs.
	editArgs, err := buildCLIArgs(claude, autoAcct, "sonnet", "", "hi", "", "/repo", "", "acceptEdits")
	if err != nil {
		t.Fatal(err)
	}
	editJoined := strings.Join(editArgs, " ")
	if !strings.Contains(editJoined, "--permission-mode acceptEdits") || strings.Contains(editJoined, "--dangerously-skip-permissions") {
		t.Fatalf("claude acceptEdits args = %q", editJoined)
	}

	// Default / ask mode never attaches AutoApproveArgs.
	defArgs, err := buildCLIArgs(claude, askAcct, "sonnet", "", "hi", "", "/repo", "", "default")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(strings.Join(defArgs, " "), "--dangerously-skip-permissions") {
		t.Fatalf("default mode attached auto-approve flag: %v", defArgs)
	}

	// Codex plan mode passes --sandbox read-only and omits --full-auto.
	codexPlan, err := buildCLIArgs(codex, config.AccountConfig{Kind: config.KindCLI, Backend: "codex", PermissionMode: config.PermAutoApprove}, "o4-mini", "", "hi", "", "/repo", "", "plan")
	if err != nil {
		t.Fatal(err)
	}
	codexPlanJoined := strings.Join(codexPlan, " ")
	if !strings.Contains(codexPlanJoined, "--sandbox read-only") || strings.Contains(codexPlanJoined, "--full-auto") {
		t.Fatalf("codex plan args = %q", codexPlanJoined)
	}
}

func TestResumeIsDroppedAfterAnotherAccountOrFailure(t *testing.T) {
	dir := t.TempDir()
	reg, _ := descriptors.LoadRegistry(dir)
	mgr := NewManager(dir, reg, nil)

	history := []backend.Message{{Role: "user", Content: "earlier"}, {Role: "assistant", Content: "ok"}}
	send := func(id, text string) (string, error) {
		turn := append(history, backend.Message{Role: "user", Content: text})
		resp, err := mgr.Complete(context.Background(), config.AccountConfig{
			ID:             id,
			Name:           id,
			Kind:           config.KindCLI,
			Backend:        "claude",
			UseHostProfile: true,
			CustomCommand:  []string{os.Args[0], "-test.run=TestHelperCLIProcess", "--", "{session}", "{prompt}"},
			CustomEnv:      map[string]string{"APX_TEST_CLI_MODE": "resume"},
		}, backend.ChatRequest{
			SessionKey: "conv-switch",
			Messages:   turn,
		})
		if err != nil {
			return "", err
		}
		history = append(turn, backend.Message{Role: "assistant", Content: "ok"})
		return resp.Content, nil
	}
	expect := func(id, text string, resumed bool) {
		t.Helper()
		got, err := send(id, text)
		if err != nil {
			t.Fatalf("%s: %v", text, err)
		}
		if strings.HasPrefix(got, "resumed=sid-1;") != resumed || strings.Contains(got, "earlier") == resumed {
			t.Fatalf("%s: resumed want %v, got %q", text, resumed, got)
		}
	}

	expect("cli-a", "one", false)
	expect("cli-a", "two", true)
	expect("cli-b", "three", false)
	// Switching back resumes cli-a's session and sends only the missed turns.
	got, err := send("cli-a", "four")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got, "resumed=sid-1;") || strings.Contains(got, "earlier") || strings.Contains(got, "three") && strings.Contains(got, "[User]\ntwo") || !strings.Contains(got, "[User]\nthree") || !strings.Contains(got, "[User]\nfour") {
		t.Fatalf("switch-back delta = %q, want only missed turns three and four", got)
	}
	if strings.Contains(got, "[User]\none") || strings.Contains(got, "[User]\ntwo") {
		t.Fatalf("switch-back delta replayed old turns: %q", got)
	}
	expect("cli-a", "five", true)
	if _, err := send("cli-a", "FAIL"); err == nil {
		t.Fatal("expected failure")
	}
	expect("cli-a", "six", false)
}

func TestCappedBufferAndScannerErr(t *testing.T) {
	b := &cappedBuffer{limit: 8}
	n, err := b.Write([]byte("0123456789abcdef"))
	if err != nil || n != 16 {
		t.Fatalf("Write = %d, %v; want 16, nil", n, err)
	}
	if _, err := b.Write([]byte("more")); err != nil {
		t.Fatalf("second Write error: %v", err)
	}
	got := b.String()
	if !strings.HasPrefix(got, "01234567") || !strings.Contains(got, "stderr truncated") {
		t.Fatalf("unexpected cappedBuffer output: %q", got)
	}

	dir := t.TempDir()
	reg, _ := descriptors.LoadRegistry(dir)
	mgr := NewManager(dir, reg, nil)
	err = mgr.Stream(context.Background(), config.AccountConfig{
		ID:             "cli-toolong",
		Name:           "toolong",
		Kind:           config.KindCLI,
		Backend:        "claude",
		UseHostProfile: true,
		CustomCommand:  []string{os.Args[0], "-test.run=TestHelperCLIProcess", "--", "{prompt}"},
		CustomEnv:      map[string]string{"APX_TEST_CLI_MODE": "toolong"},
	}, backend.ChatRequest{
		Messages: []backend.Message{{Role: "user", Content: "hi"}},
	}, func(backend.StreamChunk) error { return nil })
	if err == nil || !strings.Contains(err.Error(), "token too long") {
		t.Fatalf("expected scanner token too long error, got %v", err)
	}
}
