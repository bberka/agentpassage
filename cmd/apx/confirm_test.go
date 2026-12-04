package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bberka/agentpassage/internal/config"
)

func withStdin(t *testing.T, input string, fn func()) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.WriteString(input); err != nil {
		t.Fatal(err)
	}
	_ = w.Close()

	orig := os.Stdin
	os.Stdin = r
	defer func() {
		os.Stdin = orig
		_ = r.Close()
	}()
	fn()
}

func TestCmdKeysRevokeConfirmation(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("APX_HOME", dir)

	cfg := config.Default()
	if _, err := cfg.AddAPIKey("laptop", config.KeyRoleClient, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := cfg.AddAPIKey("phone", config.KeyRoleClient, nil); err != nil {
		t.Fatal(err)
	}
	if err := config.Save(dir, cfg); err != nil {
		t.Fatal(err)
	}

	// Declining confirmation keeps the key.
	out := captureStdout(t, func() {
		withStdin(t, "n\n", func() {
			if err := cmdKeys([]string{"revoke", "laptop"}); err != nil {
				t.Fatalf("cmdKeys(revoke laptop): %v", err)
			}
		})
	})
	if !strings.Contains(out, "Cancelled.") {
		t.Errorf("expected Cancelled output, got:\n%s", out)
	}
	saved, _, err := config.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if saved.FindAPIKey("laptop") == nil {
		t.Fatal("laptop key should remain after declining confirmation")
	}

	// Confirming with 'y' revokes the key.
	out = captureStdout(t, func() {
		withStdin(t, "y\n", func() {
			if err := cmdKeys([]string{"revoke", "laptop"}); err != nil {
				t.Fatalf("cmdKeys(revoke laptop) y: %v", err)
			}
		})
	})
	if !strings.Contains(out, `Revoked API key "laptop"`) {
		t.Errorf("expected Revoked output, got:\n%s", out)
	}
	saved, _, err = config.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if saved.FindAPIKey("laptop") != nil {
		t.Fatal("laptop key should be removed after confirming")
	}

	// --yes skips prompt and revokes immediately.
	out = captureStdout(t, func() {
		withStdin(t, "", func() {
			if err := cmdKeys([]string{"revoke", "phone", "--yes"}); err != nil {
				t.Fatalf("cmdKeys(revoke phone --yes): %v", err)
			}
		})
	})
	if !strings.Contains(out, `Revoked API key "phone"`) {
		t.Errorf("expected Revoked output, got:\n%s", out)
	}
	saved, _, err = config.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if saved.FindAPIKey("phone") != nil {
		t.Fatal("phone key should be removed with --yes")
	}
}

func TestCmdRoutingRemoveConfirmation(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("APX_HOME", dir)

	cfg := config.Default()
	cfg.Routing = []config.RoutingRule{
		{Pattern: "agy/*", Strategy: config.StrategyFailover},
		{Pattern: "deepseek/*", Strategy: config.StrategyFailover},
	}
	if err := config.Save(dir, cfg); err != nil {
		t.Fatal(err)
	}

	// Declining confirmation keeps the rule.
	out := captureStdout(t, func() {
		withStdin(t, "n\n", func() {
			if err := cmdRouting([]string{"remove", "agy/*"}); err != nil {
				t.Fatalf("cmdRouting(remove agy/*): %v", err)
			}
		})
	})
	if !strings.Contains(out, "Cancelled.") {
		t.Errorf("expected Cancelled output, got:\n%s", out)
	}
	saved, _, err := config.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(saved.Routing) != 2 {
		t.Fatalf("expected 2 routing rules after cancel, got %d", len(saved.Routing))
	}

	// Confirming with 'y' removes the rule.
	out = captureStdout(t, func() {
		withStdin(t, "y\n", func() {
			if err := cmdRouting([]string{"remove", "agy/*"}); err != nil {
				t.Fatalf("cmdRouting(remove agy/*) y: %v", err)
			}
		})
	})
	if !strings.Contains(out, `Removed 1 routing rule(s) matching "agy/*"`) {
		t.Errorf("unexpected output:\n%s", out)
	}

	// --yes skips prompt.
	out = captureStdout(t, func() {
		withStdin(t, "", func() {
			if err := cmdRouting([]string{"remove", "deepseek/*", "--yes"}); err != nil {
				t.Fatalf("cmdRouting(remove deepseek/* --yes): %v", err)
			}
		})
	})
	if !strings.Contains(out, `Removed 1 routing rule(s) matching "deepseek/*"`) {
		t.Errorf("unexpected output:\n%s", out)
	}
	saved, _, err = config.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(saved.Routing) != 0 {
		t.Fatalf("expected 0 routing rules, got %d", len(saved.Routing))
	}
}

func TestCmdImportConfigReplaceConfirmation(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("APX_HOME", dir)

	cfg := config.Default()
	cfg.Accounts = []config.AccountConfig{
		{ID: "keep-me", Name: "keep-me", Kind: config.KindAPIKey, Backend: "deepseek", Enabled: true},
	}
	if err := config.Save(dir, cfg); err != nil {
		t.Fatal(err)
	}

	inFile := filepath.Join(t.TempDir(), "incoming.toml")
	if err := os.WriteFile(inFile, []byte("[server]\nport = 9999\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Declining confirmation preserves existing config.
	out := captureStdout(t, func() {
		withStdin(t, "n\n", func() {
			if err := cmdImportConfig([]string{inFile}); err != nil {
				t.Fatalf("cmdImportConfig decline: %v", err)
			}
		})
	})
	if !strings.Contains(out, "Cancelled.") {
		t.Errorf("expected Cancelled output, got:\n%s", out)
	}
	saved, _, err := config.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if saved.FindAccount("keep-me") == nil {
		t.Fatal("existing account should be preserved after cancel")
	}

	// Confirming with --yes replaces config.
	out = captureStdout(t, func() {
		withStdin(t, "", func() {
			if err := cmdImportConfig([]string{inFile, "--yes"}); err != nil {
				t.Fatalf("cmdImportConfig --yes: %v", err)
			}
		})
	})
	if !strings.Contains(out, "Imported config") {
		t.Errorf("expected Imported output, got:\n%s", out)
	}
	saved, _, err = config.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if saved.FindAccount("keep-me") != nil {
		t.Fatal("existing account should be replaced after --yes")
	}
	if saved.Server.Port != 9999 {
		t.Errorf("expected imported port 9999, got %d", saved.Server.Port)
	}
}

func TestCmdServiceUninstallDecline(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("APX_HOME", dir)

	out := captureStdout(t, func() {
		withStdin(t, "n\n", func() {
			if err := cmdService([]string{"uninstall"}); err != nil {
				t.Fatalf("cmdService(uninstall) decline: %v", err)
			}
		})
	})
	if !strings.Contains(out, "Cancelled.") {
		t.Errorf("expected Cancelled output, got:\n%s", out)
	}
}
