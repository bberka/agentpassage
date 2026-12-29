package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bberka/agentpassage/internal/bundle"
	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/descriptors"
	"github.com/bberka/agentpassage/internal/gateway"
	"github.com/bberka/agentpassage/internal/logbuf"
	"github.com/bberka/agentpassage/internal/profilesync"
	"github.com/bberka/agentpassage/internal/secrets"
	"github.com/bberka/agentpassage/internal/setup"
)

func startBundlePullSourceAPX(t *testing.T, home string) (string, string, string, string) {
	t.Helper()
	dir := t.TempDir()
	store := secrets.NewFileOnly(dir)
	if err := store.Set("deepseek-main", testBundleSecret); err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.Server.LocalKey = "pull-admin-key"
	cfg.Server.APIKeys = []config.ClientKey{
		{ID: "laptop", Name: "laptop", Key: "pull-client-key", Role: config.KeyRoleClient},
		{ID: "dash", Name: "dash", Key: "pull-dashboard-key", Role: config.KeyRoleDashboard},
	}
	cfg.Accounts = []config.AccountConfig{
		{ID: "deepseek-main", Name: "main", Kind: config.KindAPIKey, Backend: "deepseek", Enabled: true, Models: []string{"deepseek-chat"}},
		{ID: "claude-main", Name: "main", Kind: config.KindACP, Backend: "claude", Enabled: true, Models: []string{"claude-sonnet-4-6"}},
	}
	cfg.Normalize()
	writeBundleFixtureFile(t, home, ".agents/AGENTS.md", "# shared rules\n")
	writeBundleFixtureFile(t, home, ".claude/CLAUDE.md", "# claude rules\n")
	writeBundleFixtureFile(t, home, ".codex/skills/beta/SKILL.md", "beta skill\n")
	writeBundleFixtureFile(t, dir, "tools.json", `{"enabled":["demo"]}`)
	writeBundleMCPBundle(t, home, dir)
	writeBundleFixtureFile(t, dir, "sessions/s1.json", `{"id":"s1"}`)
	writeBundleFixtureFile(t, dir, "usage.jsonl", `{"model":"deepseek-chat"}`+"\n")
	writeBundleFixtureFile(t, dir, "limits.json", `{"limits":{}}`)
	writeBundleFixtureFile(t, dir, "profiles/claude/main/.credentials.json", `{"token":"claude-file-login"}`)
	origHome := gateway.BundleExportHomeDir
	gateway.BundleExportHomeDir = func() (string, error) { return home, nil }
	t.Cleanup(func() { gateway.BundleExportHomeDir = origHome })
	reg, _ := descriptors.LoadRegistry(dir)
	logs := logbuf.New(64, dir, nil)
	t.Cleanup(func() { _ = logs.Close() })
	srv := gateway.New(dir, cfg, store, reg, logs)
	t.Cleanup(func() { _ = srv.Usage().Close() })
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return ts.URL, "pull-admin-key", "pull-client-key", dir
}

func assertBundlePullNoLeak(t *testing.T, out, errBuf *bytes.Buffer, err error, extra ...string) {
	t.Helper()
	text := out.String() + "\n" + errBuf.String()
	if err != nil {
		text += "\n" + err.Error()
	}
	for _, s := range extra {
		text += "\n" + s
	}
	for _, secret := range []string{testBundlePassphrase, testBundleSecret, testBundleMCPToken, testBundleMCPEnv, "pull-admin-key"} {
		if strings.Contains(text, secret) {
			t.Fatalf("secret %q leaked into output/error:\n%s", secret, text)
		}
	}
}

func TestBundlePullRejectsPassphraseArgvAndInsecureURL(t *testing.T) {
	srcURL, adminKey, _, _ := startBundlePullSourceAPX(t, t.TempDir())
	t.Setenv("APX_BUNDLE_TEST_KEY", adminKey)
	t.Setenv("APX_BUNDLE_TEST_PASSPHRASE", testBundlePassphrase)
	deps, out, errBuf := newBundleTestDeps("", "")

	cases := []struct {
		name    string
		args    []string
		wantSub string
	}{
		{
			name:    "passphrase argv rejected",
			args:    []string{"pull", srcURL, "--key-env", "APX_BUNDLE_TEST_KEY", "--out", filepath.Join(t.TempDir(), "x.apxbundle"), "--passphrase", "argv-secret-pass"},
			wantSub: "--passphrase is not supported",
		},
		{
			name:    "insecure remote http rejected",
			args:    []string{"pull", "http://192.168.1.20:8787", "--key-env", "APX_BUNDLE_TEST_KEY", "--out", filepath.Join(t.TempDir(), "x.apxbundle"), "--passphrase-env", "APX_BUNDLE_TEST_PASSPHRASE"},
			wantSub: "https://",
		},
		{
			name:    "missing output mode rejected",
			args:    []string{"pull", srcURL, "--key-env", "APX_BUNDLE_TEST_KEY", "--passphrase-env", "APX_BUNDLE_TEST_PASSPHRASE"},
			wantSub: "needs --out",
		},
		{
			name:    "missing admin key rejected",
			args:    []string{"pull", srcURL, "--out", filepath.Join(t.TempDir(), "x.apxbundle"), "--passphrase-env", "APX_BUNDLE_TEST_PASSPHRASE"},
			wantSub: "admin API key is required",
		},
		{
			name:    "conflicting key sources rejected",
			args:    []string{"pull", srcURL, "--key", "a", "--key-env", "APX_BUNDLE_TEST_KEY", "--out", filepath.Join(t.TempDir(), "x.apxbundle"), "--passphrase-env", "APX_BUNDLE_TEST_PASSPHRASE"},
			wantSub: "only one admin key source",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out.Reset()
			errBuf.Reset()
			err := runBundleCommand(tc.args, deps)
			assertBundlePullNoLeak(t, out, errBuf, err, "argv-secret-pass")
			if err == nil {
				t.Fatal("expected error")
			}
			if !strings.Contains(err.Error(), tc.wantSub) {
				t.Fatalf("error = %q, want substring %q", err.Error(), tc.wantSub)
			}
			if strings.Contains(err.Error(), "argv-secret-pass") {
				t.Fatalf("rejected passphrase echoed in error: %v", err)
			}
		})
	}
}

func TestBundlePullSaveAndImportWithMCPAndProfileSync(t *testing.T) {
	t.Setenv("APX_HOME", t.TempDir())
	t.Setenv("APX_NO_KEYRING", "1")
	srcHome := t.TempDir()
	srcURL, adminKey, _, _ := startBundlePullSourceAPX(t, srcHome)
	keyFile := filepath.Join(t.TempDir(), "admin-key.txt")
	if err := os.WriteFile(keyFile, []byte(adminKey+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("APX_BUNDLE_TEST_PASSPHRASE", testBundlePassphrase)
	deps, out, errBuf := newBundleTestDeps("", "")

	// Save-to-disk path keeps the bundle encrypted and excludes logins by default.
	outPath := filepath.Join(t.TempDir(), "pulled.apxbundle")
	if err := runBundleCommand([]string{
		"pull", srcURL, "--key-file", keyFile, "--out", outPath,
		"--passphrase-env", "APX_BUNDLE_TEST_PASSPHRASE",
	}, deps); err != nil {
		t.Fatalf("pull --out: %v", err)
	}
	assertBundlePullNoLeak(t, out, errBuf, nil)
	if !strings.Contains(out.String(), "Saved encrypted bundle to") {
		t.Fatalf("pull output missing saved summary:\n%s", out.String())
	}
	b, err := bundle.ReadFile(outPath, testBundlePassphrase)
	if err != nil {
		t.Fatalf("read pulled bundle: %v", err)
	}
	if bundleHasSection(b.Manifest.Sections, "logins") {
		t.Fatalf("pull included logins by default: %v", b.Manifest.Sections)
	}
	for _, f := range b.Manifest.Files {
		if f.Section == "logins" {
			t.Fatalf("pull included login file %q", f.Path)
		}
	}

	// Preview+import with --apply-mcp and --sync-profiles parity.
	dstHome, dstData := t.TempDir(), t.TempDir()
	var syncCalls int
	deps.syncProfiles = func(opts profilesync.Options) (*profilesync.Result, error) {
		syncCalls++
		if opts.DataDir != dstData || opts.Home != dstHome {
			t.Fatalf("sync options = %+v", opts)
		}
		return &profilesync.Result{Actions: []profilesync.Action{{Status: profilesync.StatusLinked}}}, nil
	}
	out.Reset()
	errBuf.Reset()
	if err := runBundleCommand([]string{
		"pull", srcURL, "--key-env", "APX_BUNDLE_TEST_KEY_UNSET", "--out", outPath,
		"--passphrase-env", "APX_BUNDLE_TEST_PASSPHRASE",
	}, deps); err == nil {
		t.Fatal("expected missing key env to fail")
	}
	t.Setenv("APX_BUNDLE_TEST_KEY", adminKey)
	out.Reset()
	errBuf.Reset()
	if err := runBundleCommand([]string{
		"pull", srcURL, "--key-env", "APX_BUNDLE_TEST_KEY",
		"--import", "--sections", "docs,skills,mcp,config,secrets",
		"--conflict", "overwrite", "--apply-mcp", "--sync-profiles",
		"--config-dir", dstHome, "--data-dir", dstData,
		"--passphrase-env", "APX_BUNDLE_TEST_PASSPHRASE",
	}, deps); err != nil {
		t.Fatalf("pull --import: %v", err)
	}
	assertBundlePullNoLeak(t, out, errBuf, nil)
	assertBundleMCPNoLeak(t, errBuf)
	importOut := out.String()
	for _, want := range []string{
		"Import preview:",
		"MCP config apply: on",
		"opencode: create " + filepath.Join(dstHome, ".config", "opencode", "opencode.json"),
		"codex: create " + filepath.Join(dstHome, ".codex", "config.toml"),
		"servers: add: local, remote",
		"Profile sync after import: on",
		"Cancelled.",
	} {
		if !strings.Contains(importOut, want) {
			t.Fatalf("pull import preview missing %q:\n%s", want, importOut)
		}
	}
	if syncCalls != 0 {
		t.Fatal("declined pull import ran profile sync")
	}
	if bundleFixtureExists(dstHome, ".config/opencode/opencode.json") || bundleFixtureExists(dstHome, ".agents/AGENTS.md") {
		t.Fatal("declined pull import wrote files")
	}

	// Confirm and apply with --yes.
	out.Reset()
	errBuf.Reset()
	if err := runBundleCommand([]string{
		"pull", srcURL, "--key-file", keyFile,
		"--import", "--sections", "docs,skills,mcp,config,secrets",
		"--conflict", "overwrite", "--apply-mcp", "--sync-profiles", "--yes",
		"--config-dir", dstHome, "--data-dir", dstData,
		"--passphrase-env", "APX_BUNDLE_TEST_PASSPHRASE",
	}, deps); err != nil {
		t.Fatalf("pull --import --yes: %v", err)
	}
	assertBundlePullNoLeak(t, out, errBuf, nil)
	assertBundleMCPNoLeak(t, errBuf)
	applyOut := out.String()
	for _, want := range []string{
		"Import complete.",
		"MCP configs updated: 2 file(s)",
		"Profile sync: linked",
	} {
		if !strings.Contains(applyOut, want) {
			t.Fatalf("pull import result missing %q:\n%s", want, applyOut)
		}
	}
	if syncCalls != 1 {
		t.Fatalf("sync calls = %d, want 1", syncCalls)
	}
	if !bundleFixtureExists(dstHome, ".config/opencode/opencode.json") || !bundleFixtureExists(dstHome, ".codex/config.toml") {
		t.Fatal("pull import did not write MCP configs")
	}
	if got, err := secrets.NewFileOnly(dstData).Get("deepseek-main"); err != nil || got != testBundleSecret {
		t.Fatalf("pulled secret = %q, %v", got, err)
	}

	// --include-logins opts in.
	loginOut := filepath.Join(t.TempDir(), "logins.apxbundle")
	out.Reset()
	errBuf.Reset()
	if err := runBundleCommand([]string{
		"pull", srcURL, "--key-file", keyFile, "--out", loginOut, "--include-logins",
		"--passphrase-env", "APX_BUNDLE_TEST_PASSPHRASE",
	}, deps); err != nil {
		t.Fatalf("pull --include-logins: %v", err)
	}
	assertBundlePullNoLeak(t, out, errBuf, nil)
	loginBundle, err := bundle.ReadFile(loginOut, testBundlePassphrase)
	if err != nil {
		t.Fatal(err)
	}
	if !bundleHasSection(loginBundle.Manifest.Sections, "logins") {
		t.Fatalf("--include-logins did not include logins: %v", loginBundle.Manifest.Sections)
	}
}

func TestBundlePullEndpointRejectsUnauthAndNeverLogsSecrets(t *testing.T) {
	srcHome := t.TempDir()
	srcURL, adminKey, clientKey, srcData := startBundlePullSourceAPX(t, srcHome)
	pass := testBundlePassphrase
	body, _ := json.Marshal(setup.BundleExportRequest{Passphrase: pass})
	do := func(url, key string, body []byte) *http.Response {
		req, err := http.NewRequest(http.MethodPost, url+"/admin/bundle", bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		if key != "" {
			req.Header.Set("Authorization", "Bearer "+key)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}
	defer func() {
		// Re-hit the endpoint below through the test server's logs check.
	}()

	for name, tc := range map[string]struct {
		key  string
		code int
	}{
		"unauthenticated": {"", http.StatusUnauthorized},
		"client":          {clientKey, http.StatusForbidden},
		"dashboard":       {"pull-dashboard-key", http.StatusForbidden},
	} {
		resp := do(srcURL, tc.key, body)
		_ = resp.Body.Close()
		if resp.StatusCode != tc.code {
			t.Fatalf("%s: status = %d, want %d", name, resp.StatusCode, tc.code)
		}
	}

	// Passphrase in query string is rejected and never echoed.
	req, err := http.NewRequest(http.MethodPost, srcURL+"/admin/bundle?passphrase=query-secret", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+adminKey)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	rawErr, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("query passphrase status = %d, want 400", resp.StatusCode)
	}
	if strings.Contains(string(rawErr), "query-secret") {
		t.Fatalf("query passphrase echoed in response: %s", rawErr)
	}

	// Successful pull via FetchEncryptedBundle decrypts with the same passphrase.
	raw, err := setup.FetchEncryptedBundle(context.Background(), http.DefaultClient, srcURL, adminKey, setup.BundleExportRequest{Passphrase: pass})
	if err != nil {
		t.Fatalf("FetchEncryptedBundle: %v", err)
	}
	b, err := bundle.Decode(raw, pass)
	if err != nil {
		t.Fatalf("decode pulled bundle: %v", err)
	}
	if len(b.Manifest.Files) == 0 {
		t.Fatal("pulled bundle has no files")
	}
	if bytes.Contains(raw, []byte(pass)) || bytes.Contains(raw, []byte(testBundleSecret)) {
		t.Fatal("encrypted bundle leaked passphrase or secret")
	}
	if errors.Is(err, bundle.ErrWrongPassphrase) {
		t.Fatal("unexpected wrong passphrase")
	}

	// The endpoint must not write the passphrase, admin key, or secrets to logs.
	logPath := filepath.Join(srcData, "logs", "apx.log")
	if rawLog, err := os.ReadFile(logPath); err == nil {
		for _, secret := range []string{pass, adminKey, "pull-client-key", "pull-dashboard-key", "query-secret", testBundleSecret} {
			if strings.Contains(string(rawLog), secret) {
				t.Fatalf("secret %q leaked into %s", secret, logPath)
			}
		}
	} else if !os.IsNotExist(err) {
		t.Fatalf("read log: %v", err)
	}
}
