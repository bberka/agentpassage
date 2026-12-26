package main

import (
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/descriptors"
	"github.com/bberka/agentpassage/internal/gateway"
	"github.com/bberka/agentpassage/internal/secrets"
)

func startSourceAPX(t *testing.T) (string, string, string) {
	t.Helper()
	srcDir := t.TempDir()
	srcStore := secrets.NewFileOnly(srcDir)
	if err := srcStore.Set("openai-main", "sk-source-openai"); err != nil {
		t.Fatal(err)
	}
	srcCfg := config.Default()
	srcCfg.Server.LocalKey = "src-admin-key"
	srcCfg.Server.APIKeys = []config.ClientKey{
		{ID: "laptop", Name: "laptop", Key: "src-client-key", Role: config.KeyRoleClient},
	}
	srcCfg.Accounts = []config.AccountConfig{
		{
			ID:           "openai-main",
			Name:         "main",
			Kind:         config.KindAPIKey,
			Backend:      "openai",
			Enabled:      true,
			Models:       []string{"gpt-4o"},
			StartCommand: []string{"echo", "start"},
		},
		{
			ID:             "claude-main",
			Name:           "main",
			Kind:           config.KindACP,
			Backend:        "claude-acp",
			Enabled:        true,
			UseHostProfile: true,
			DefaultCwd:     "/nonexistent/path/on/new/device",
			Models:         []string{"claude-sonnet-4-6"},
		},
	}
	srcCfg.Normalize()
	reg, _ := descriptors.LoadRegistry(srcDir)
	srv := gateway.New(srcDir, srcCfg, srcStore, reg, nil)
	t.Cleanup(func() { _ = srv.Usage().Close() })
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return ts.URL, "src-admin-key", "src-client-key"
}

func TestCmdSetupCopyInteractive(t *testing.T) {
	srcURL, adminKey, _ := startSourceAPX(t)

	dstDir := t.TempDir()
	t.Setenv("APX_HOME", dstDir)
	t.Setenv("APX_NO_KEYRING", "1")

	// Interactive answers:
	// enable subscriptions? n
	// keep start/custom commands? n
	// copy API keys? y
	// apply? y
	out := captureStdout(t, func() {
		withStdin(t, "n\nn\ny\ny\n", func() {
			if err := cmdSetup([]string{"copy", "--url", srcURL, "--key", adminKey}); err != nil {
				t.Fatalf("cmdSetup(copy) error: %v", err)
			}
		})
	})

	if !strings.Contains(out, "account sharing") {
		t.Errorf("expected subscription account-sharing warning in output:\n%s", out)
	}
	if !strings.Contains(out, "echo start") {
		t.Errorf("expected start command preview in output:\n%s", out)
	}
	if !strings.Contains(out, "/nonexistent/path/on/new/device") {
		t.Errorf("expected missing folder path warning in output:\n%s", out)
	}
	if strings.Contains(out, "sk-source-openai") {
		t.Fatalf("API key must never be printed to stdout")
	}

	saved, _, err := config.Load(dstDir)
	if err != nil {
		t.Fatal(err)
	}
	if saved.FindAccount("openai-main") == nil || saved.FindAccount("claude-main") == nil {
		t.Fatalf("expected both accounts imported: %+v", saved.Accounts)
	}
	if len(saved.FindAccount("openai-main").StartCommand) != 0 {
		t.Fatalf("expected start command stripped when declined")
	}
	if saved.FindAccount("claude-main").Enabled {
		t.Fatalf("expected subscription account disabled when declined")
	}

	dstStore := secrets.NewFileOnly(dstDir)
	if got, err := dstStore.Get("openai-main"); err != nil || got != "sk-source-openai" {
		t.Fatalf("expected API key copied to destination store, got %q err=%v", got, err)
	}
}

func TestCmdSetupCopyRejectsPlainRemoteHTTP(t *testing.T) {
	dstDir := t.TempDir()
	t.Setenv("APX_HOME", dstDir)
	t.Setenv("APX_NO_KEYRING", "1")

	err := cmdSetup([]string{"copy", "--url", "http://192.168.1.50:8787", "--key", "secret", "--yes"})
	if err == nil || !strings.Contains(err.Error(), "https://") {
		t.Fatalf("expected https error for plain remote HTTP, got: %v", err)
	}
}

func TestCmdSetupRemote(t *testing.T) {
	srcURL, _, clientKey := startSourceAPX(t)

	dstDir := t.TempDir()
	t.Setenv("APX_HOME", dstDir)
	t.Setenv("APX_NO_KEYRING", "1")

	out := captureStdout(t, func() {
		if err := cmdSetup([]string{"remote", "--url", srcURL, "--key", clientKey, "--name", "home"}); err != nil {
			t.Fatalf("cmdSetup(remote) error: %v", err)
		}
	})
	if !strings.Contains(out, "Added remote apx account") {
		t.Errorf("unexpected output:\n%s", out)
	}
	if !strings.Contains(out, "tool calls pass through") {
		t.Errorf("expected tool-call passthrough note in output:\n%s", out)
	}

	saved, _, err := config.Load(dstDir)
	if err != nil {
		t.Fatal(err)
	}
	acct := saved.FindAccount("custom-home")
	if acct == nil {
		t.Fatalf("expected custom-home account in saved config: %+v", saved.Accounts)
	}
	if acct.BaseURL != srcURL+"/v1" || len(acct.Models) == 0 {
		t.Fatalf("unexpected remote account: %+v", acct)
	}
	dstStore := secrets.NewFileOnly(dstDir)
	if got, err := dstStore.Get(acct.ID); err != nil || got != clientKey {
		t.Fatalf("expected remote API key stored, got %q err=%v", got, err)
	}
	if _, err := os.Stat(dstDir); err != nil {
		t.Fatal(err)
	}
}
