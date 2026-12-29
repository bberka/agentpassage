package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bberka/agentpassage/internal/profilesync"
)

const (
	testBundleMCPToken = "bundle-mcp-bearer-secret"
	testBundleMCPEnv   = "bundle-mcp-env-secret"
)

func writeBundleMCPBundle(t *testing.T, srcHome, srcData string) {
	t.Helper()
	writeBundleFixtureFile(t, srcHome, ".config/opencode/opencode.json", `{
  "theme": "dark",
  "mcp": {
    "local": {
      "type": "local",
      "command": ["/bin/bundle-mcp", "serve"],
      "environment": {"API_TOKEN": "`+testBundleMCPEnv+`"}
    },
    "remote": {
      "type": "remote",
      "url": "https://mcp.example.test/mcp",
      "headers": {"Authorization": "Bearer `+testBundleMCPToken+`"}
    }
  }
}`)
	writeBundleFixtureFile(t, srcHome, ".codex/config.toml", "[mcp_servers.demo]\ncommand = \"/bin/demo-mcp\"\n")
	writeBundleFixtureFile(t, srcData, "tools.json", `{"mcp":{}}`)
}

func assertBundleMCPNoLeak(t *testing.T, b *bytes.Buffer, extra ...string) {
	t.Helper()
	text := b.String()
	for _, s := range extra {
		text += "\n" + s
	}
	for _, secret := range []string{testBundleMCPToken, testBundleMCPEnv} {
		if strings.Contains(text, secret) {
			t.Fatalf("MCP secret value %q leaked:\n%s", secret, text)
		}
	}
}

func TestBundleImportMCPPreviewAndApply(t *testing.T) {
	t.Setenv("APX_HOME", t.TempDir())
	t.Setenv("APX_NO_KEYRING", "1")
	srcHome, srcData := writeBundleSourceFixture(t)
	writeBundleMCPBundle(t, srcHome, srcData)
	t.Setenv("APX_BUNDLE_TEST_PASSPHRASE", testBundlePassphrase)
	bundlePath := filepath.Join(t.TempDir(), "mcp.apxbundle")
	deps, out, errBuf := newBundleTestDeps("", "")
	if err := runBundleCommand([]string{
		"export", "-o", bundlePath,
		"--data-dir", srcData, "--home-dir", srcHome,
		"--passphrase-env", "APX_BUNDLE_TEST_PASSPHRASE",
	}, deps); err != nil {
		t.Fatalf("export: %v", err)
	}
	assertBundleNoLeak(t, out, errBuf, nil)
	assertBundleMCPNoLeak(t, out)

	// Dry-run previews MCP targets without touching any file.
	dstHome, dstData := t.TempDir(), t.TempDir()
	out.Reset()
	errBuf.Reset()
	if err := runBundleCommand([]string{
		"import", bundlePath, "--dry-run",
		"--passphrase-env", "APX_BUNDLE_TEST_PASSPHRASE",
		"--config-dir", dstHome, "--data-dir", dstData,
		"--apply-mcp",
	}, deps); err != nil {
		t.Fatalf("dry-run: %v", err)
	}
	assertBundleNoLeak(t, out, errBuf, nil)
	assertBundleMCPNoLeak(t, out, errBuf.String())
	preview := out.String()
	for _, want := range []string{
		"MCP config apply: on",
		"opencode: create " + filepath.Join(dstHome, ".config", "opencode", "opencode.json"),
		"codex: create " + filepath.Join(dstHome, ".codex", "config.toml"),
		"servers: add: local, remote",
		"Dry run: no files changed.",
	} {
		if !strings.Contains(preview, want) {
			t.Errorf("dry-run preview missing %q:\n%s", want, preview)
		}
	}
	if bundleFixtureExists(dstHome, ".config/opencode/opencode.json") || bundleFixtureExists(dstHome, ".codex/config.toml") {
		t.Fatal("dry-run wrote an MCP config")
	}

	// Existing config keeps unrelated keys and gets an .apx.bak backup.
	writeBundleFixtureFile(t, dstHome, ".config/opencode/opencode.json", `{"theme":"solarized","mcp":{"keep":{"type":"local","command":["/bin/keep"]}}}`)
	out.Reset()
	errBuf.Reset()
	if err := runBundleCommand([]string{
		"import", bundlePath, "--yes",
		"--passphrase-env", "APX_BUNDLE_TEST_PASSPHRASE",
		"--config-dir", dstHome, "--data-dir", dstData,
		"--apply-mcp", "--conflict", "overwrite",
	}, deps); err != nil {
		t.Fatalf("apply mcp: %v", err)
	}
	assertBundleNoLeak(t, out, errBuf, nil)
	assertBundleMCPNoLeak(t, out, errBuf.String())
	if !strings.Contains(out.String(), ".apx.bak") || !strings.Contains(out.String(), "MCP servers: added 3, updated 0, skipped 0") {
		t.Fatalf("apply summary missing MCP details:\n%s", out.String())
	}
	ocPath := filepath.Join(dstHome, ".config", "opencode", "opencode.json")
	oc := readFileString(t, ocPath)
	for _, want := range []string{`"theme": "solarized"`, `"keep"`, `"local"`, `"remote"`, "/bin/bundle-mcp", testBundleMCPEnv, testBundleMCPToken} {
		if !strings.Contains(oc, want) {
			t.Errorf("opencode config missing %q:\n%s", want, oc)
		}
	}
	if got := readFileString(t, ocPath+".apx.bak"); !strings.Contains(got, "solarized") {
		t.Fatalf("backup content = %q", got)
	}
	codex := readFileString(t, filepath.Join(dstHome, ".codex", "config.toml"))
	if !strings.Contains(codex, "[mcp_servers.demo]") {
		t.Fatalf("codex config missing demo server:\n%s", codex)
	}
	if runtimeIsWindows() {
		return
	}
	info, err := os.Stat(ocPath + ".apx.bak")
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Errorf("backup mode = %#o, want 0600", perm)
	}
}

func TestBundleImportSyncProfilesAfterImport(t *testing.T) {
	t.Setenv("APX_HOME", t.TempDir())
	t.Setenv("APX_NO_KEYRING", "1")
	srcHome, srcData := writeBundleSourceFixture(t)
	t.Setenv("APX_BUNDLE_TEST_PASSPHRASE", testBundlePassphrase)
	bundlePath := filepath.Join(t.TempDir(), "sync.apxbundle")
	deps, out, errBuf := newBundleTestDeps("", "")
	if err := runBundleCommand([]string{
		"export", "-o", bundlePath,
		"--data-dir", srcData, "--home-dir", srcHome,
		"--passphrase-env", "APX_BUNDLE_TEST_PASSPHRASE",
	}, deps); err != nil {
		t.Fatalf("export: %v", err)
	}
	assertBundleNoLeak(t, out, errBuf, nil)

	// Without --sync-profiles there is no profile sync line.
	dstHome, dstData := t.TempDir(), t.TempDir()
	out.Reset()
	errBuf.Reset()
	if err := runBundleCommand([]string{
		"import", bundlePath, "--yes",
		"--passphrase-env", "APX_BUNDLE_TEST_PASSPHRASE",
		"--config-dir", dstHome, "--data-dir", dstData,
	}, deps); err != nil {
		t.Fatalf("import: %v", err)
	}
	if strings.Contains(out.String(), "Profile sync:") {
		t.Fatalf("profile sync ran without opt-in:\n%s", out.String())
	}

	// Preview mentions the opt-in and dry-run does not sync.
	previewHome, previewData := t.TempDir(), t.TempDir()
	out.Reset()
	if err := runBundleCommand([]string{
		"import", bundlePath, "--dry-run", "--sync-profiles",
		"--passphrase-env", "APX_BUNDLE_TEST_PASSPHRASE",
		"--config-dir", previewHome, "--data-dir", previewData,
	}, deps); err != nil {
		t.Fatalf("preview sync: %v", err)
	}
	if !strings.Contains(out.String(), "Profile sync after import: on") {
		t.Fatalf("preview missing profile sync opt-in:\n%s", out.String())
	}
	if bundleFixtureExists(previewData, "profiles/claude/main/CLAUDE.md") {
		t.Fatal("dry-run ran profile sync")
	}

	// A controlled sync callback proves wiring and summary counts.
	syncHome, syncData := t.TempDir(), t.TempDir()
	writeBundleFixtureFile(t, syncHome, ".agents/AGENTS.md", "# rules\n")
	var gotOpts profilesync.Options
	deps.syncProfiles = func(opts profilesync.Options) (*profilesync.Result, error) {
		gotOpts = opts
		return &profilesync.Result{Actions: []profilesync.Action{
			{Status: profilesync.StatusLinked},
			{Status: profilesync.StatusOK},
			{Status: profilesync.StatusSkipped},
			{Status: profilesync.StatusDrift},
		}}, nil
	}
	out.Reset()
	errBuf.Reset()
	if err := runBundleCommand([]string{
		"import", bundlePath, "--yes", "--sync-profiles",
		"--passphrase-env", "APX_BUNDLE_TEST_PASSPHRASE",
		"--config-dir", syncHome, "--data-dir", syncData,
	}, deps); err != nil {
		t.Fatalf("import sync: %v", err)
	}
	assertBundleNoLeak(t, out, errBuf, nil)
	if gotOpts.DataDir != syncData || gotOpts.Home != syncHome {
		t.Fatalf("sync options = %+v", gotOpts)
	}
	if !strings.Contains(out.String(), "Profile sync: linked 2, updated 0, skipped 1, errors 1") {
		t.Fatalf("sync summary missing counts:\n%s", out.String())
	}
}

func runtimeIsWindows() bool {
	return os.PathSeparator == '\\'
}
