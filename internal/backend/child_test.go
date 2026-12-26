package backend

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/descriptors"
)

func envLookup(env []string, key string) (string, bool) {
	prefix := key + "="
	for _, kv := range env {
		if after, ok := strings.CutPrefix(kv, prefix); ok {
			return after, true
		}
	}
	return "", false
}

func TestSanitizeChildEnvPreservesHostGHConfigDir(t *testing.T) {
	home := filepath.Join(string(filepath.Separator), "home", "alice")
	xdg := filepath.Join(string(filepath.Separator), "home", "alice", ".xdg")
	profile := filepath.Join(string(filepath.Separator), "tmp", "apx", "profiles", "agy", "main")
	acct := config.AccountConfig{ID: "agy-main", Backend: "agy"}

	cases := []struct {
		name     string
		baseEnv  []string
		extraEnv []string
		acct     config.AccountConfig
		wantVal  string
		wantSet  bool
	}{
		{
			name:     "derives from host HOME when HOME is overridden",
			baseEnv:  []string{"HOME=" + home},
			extraEnv: []string{"HOME=" + profile, "XDG_CONFIG_HOME=" + filepath.Join(profile, ".config")},
			acct:     acct,
			wantVal:  filepath.Join(home, ".config", "gh"),
			wantSet:  true,
		},
		{
			name:     "prefers host XDG_CONFIG_HOME when XDG_CONFIG_HOME is overridden",
			baseEnv:  []string{"HOME=" + home, "XDG_CONFIG_HOME=" + xdg},
			extraEnv: []string{"XDG_CONFIG_HOME=" + filepath.Join(profile, ".config")},
			acct:     config.AccountConfig{ID: "opencode-default", Backend: "opencode"},
			wantVal:  filepath.Join(xdg, "gh"),
			wantSet:  true,
		},
		{
			name:     "does not set GH_CONFIG_DIR when neither HOME nor XDG_CONFIG_HOME is overridden",
			baseEnv:  []string{"HOME=" + home},
			extraEnv: []string{"CLAUDE_CONFIG_DIR=" + profile},
			acct:     config.AccountConfig{ID: "claude-main", Backend: "claude"},
			wantSet:  false,
		},
		{
			name:     "respects existing GH_CONFIG_DIR in baseEnv",
			baseEnv:  []string{"HOME=" + home, "GH_CONFIG_DIR=/custom/gh"},
			extraEnv: []string{"HOME=" + profile},
			acct:     acct,
			wantVal:  "/custom/gh",
			wantSet:  true,
		},
		{
			name:     "respects explicit GH_CONFIG_DIR in extraEnv",
			baseEnv:  []string{"HOME=" + home},
			extraEnv: []string{"HOME=" + profile, "GH_CONFIG_DIR=/override/gh"},
			acct:     acct,
			wantVal:  "/override/gh",
			wantSet:  true,
		},
		{
			name:     "respects explicit empty GH_CONFIG_DIR opt-out in extraEnv",
			baseEnv:  []string{"HOME=" + home},
			extraEnv: []string{"HOME=" + profile, "GH_CONFIG_DIR="},
			acct:     acct,
			wantVal:  "",
			wantSet:  true,
		},
		{
			name:     "omits GH_CONFIG_DIR for sandboxed accounts",
			baseEnv:  []string{"HOME=" + home, "XDG_CONFIG_HOME=" + xdg},
			extraEnv: []string{"HOME=" + profile, "XDG_CONFIG_HOME=" + filepath.Join(profile, ".config")},
			acct:     config.AccountConfig{ID: "agy-sandbox", Backend: "agy", Sandbox: config.SandboxMode("landlock")},
			wantSet:  false,
		},
		{
			name:     "omits GH_CONFIG_DIR when baseEnv has neither HOME nor XDG_CONFIG_HOME",
			baseEnv:  []string{"PATH=/usr/bin"},
			extraEnv: []string{"HOME=" + profile},
			acct:     acct,
			wantSet:  false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := SanitizeChildEnv(tc.baseEnv, tc.extraEnv, tc.acct)
			val, ok := envLookup(got, "GH_CONFIG_DIR")
			if ok != tc.wantSet {
				t.Fatalf("GH_CONFIG_DIR present = %v (val=%q), want present = %v", ok, val, tc.wantSet)
			}
			if tc.wantSet && val != tc.wantVal {
				t.Fatalf("GH_CONFIG_DIR = %q, want %q", val, tc.wantVal)
			}
		})
	}
}

func TestSanitizeChildEnvPreservesHostGitConfigGlobal(t *testing.T) {
	hostHome := t.TempDir()
	profile := t.TempDir()
	acct := config.AccountConfig{ID: "agy-main", Backend: "agy"}

	// Without a host .gitconfig, GIT_CONFIG_GLOBAL is not set.
	got := SanitizeChildEnv([]string{"HOME=" + hostHome}, []string{"HOME=" + profile}, acct)
	if val, ok := envLookup(got, "GIT_CONFIG_GLOBAL"); ok {
		t.Fatalf("expected no GIT_CONFIG_GLOBAL when host config is absent, got %q", val)
	}

	// With a host ~/.gitconfig, GIT_CONFIG_GLOBAL points to it for unsandboxed accounts.
	gitCfg := filepath.Join(hostHome, ".gitconfig")
	if err := os.WriteFile(gitCfg, []byte("[user]\n\tname = Test\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got = SanitizeChildEnv([]string{"HOME=" + hostHome}, []string{"HOME=" + profile}, acct)
	if val, ok := envLookup(got, "GIT_CONFIG_GLOBAL"); !ok || val != gitCfg {
		t.Fatalf("GIT_CONFIG_GLOBAL = %q (present=%v), want %q", val, ok, gitCfg)
	}

	// Sandboxed accounts must never receive host GIT_CONFIG_GLOBAL.
	sandboxAcct := config.AccountConfig{ID: "agy-sb", Backend: "agy", Sandbox: config.SandboxMode("landlock")}
	got = SanitizeChildEnv([]string{"HOME=" + hostHome}, []string{"HOME=" + profile}, sandboxAcct)
	if val, ok := envLookup(got, "GIT_CONFIG_GLOBAL"); ok {
		t.Fatalf("sandboxed account should not inherit GIT_CONFIG_GLOBAL, got %q", val)
	}
}

// An isolated CLI profile on Windows moves the agent's home with USERPROFILE,
// and the host's git config still has to stay reachable.
func TestSanitizeChildEnvPreservesHostGitConfigWhenWindowsHomeIsIsolated(t *testing.T) {
	hostProfile := t.TempDir()
	profile := t.TempDir()
	gitCfg := filepath.Join(hostProfile, ".gitconfig")
	if err := os.WriteFile(gitCfg, []byte("[user]\n\tname = Test\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	acct := config.AccountConfig{ID: "agy-cli", Backend: "agy"}

	got := SanitizeChildEnv(
		[]string{"USERPROFILE=" + hostProfile, "APPDATA=" + filepath.Join(hostProfile, "AppData")},
		[]string{"USERPROFILE=" + profile},
		acct,
	)
	if val, _ := envLookup(got, "USERPROFILE"); val != profile {
		t.Fatalf("USERPROFILE = %q, want the profile %q", val, profile)
	}
	if val, ok := envLookup(got, "GIT_CONFIG_GLOBAL"); !ok || val != gitCfg {
		t.Fatalf("GIT_CONFIG_GLOBAL = %q (present=%v), want %q", val, ok, gitCfg)
	}
	if gh, ok := envLookup(got, "GH_CONFIG_DIR"); ok && strings.HasPrefix(gh, profile) {
		t.Fatalf("GH_CONFIG_DIR points into the profile: %q", gh)
	}
}

func TestSanitizeChildEnvPreservesHostToolCaches(t *testing.T) {
	hostHome := t.TempDir()
	profile := t.TempDir()
	acct := config.AccountConfig{ID: "agy-cli", Backend: "agy"}

	// Explicit overrides or existing baseEnv values are preserved untouched.
	customCargo := filepath.Join(t.TempDir(), "custom-cargo")
	got := SanitizeChildEnv(
		[]string{"HOME=" + hostHome, "USERPROFILE=" + hostHome, "CARGO_HOME=" + customCargo},
		[]string{"HOME=" + profile, "USERPROFILE=" + profile},
		acct,
	)
	for _, key := range []string{
		"GOPATH", "GOMODCACHE", "GOCACHE",
		"RUSTUP_HOME", "npm_config_cache", "PNPM_HOME", "PNPM_STORE_DIR",
		"YARN_CACHE_FOLDER", "BUN_INSTALL_CACHE_DIR", "DENO_DIR", "VP_HOME",
		"PIP_CACHE_DIR", "UV_CACHE_DIR", "UV_PYTHON_INSTALL_DIR", "UV_TOOL_DIR",
		"GRADLE_USER_HOME", "NUGET_PACKAGES", "XDG_CACHE_HOME", "HF_HOME",
		"PLAYWRIGHT_BROWSERS_PATH",
	} {
		val, ok := envLookup(got, key)
		if !ok || val == "" {
			t.Errorf("expected %s to be set for isolated unsandboxed profile", key)
			continue
		}
		if strings.HasPrefix(val, profile) {
			t.Errorf("%s points into isolated profile: %q", key, val)
		}
	}
	if val, _ := envLookup(got, "CARGO_HOME"); val != customCargo {
		t.Errorf("CARGO_HOME = %q, want existing %q", val, customCargo)
	}

	// Sandboxed accounts must not receive host tool caches.
	sbAcct := config.AccountConfig{ID: "agy-sb", Backend: "agy", Sandbox: config.SandboxMode("landlock")}
	sbGot := SanitizeChildEnv(
		[]string{"HOME=" + hostHome, "USERPROFILE=" + hostHome},
		[]string{"HOME=" + profile, "USERPROFILE=" + profile},
		sbAcct,
	)
	for _, key := range []string{"GOPATH", "CARGO_HOME", "RUSTUP_HOME", "PNPM_STORE_DIR", "UV_CACHE_DIR"} {
		if val, ok := envLookup(sbGot, key); ok {
			t.Errorf("sandboxed account should not inherit %s=%q", key, val)
		}
	}
}

func TestSanitizeChildEnvPreservesGHKeyringShim(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell shim not used on Windows")
	}
	hostHome := t.TempDir()
	binDir := t.TempDir()
	fakeGH := filepath.Join(binDir, "gh")
	if err := os.WriteFile(fakeGH, []byte("#!/bin/sh\nprintf '%s|%s' \"$DBUS_SESSION_BUS_ADDRESS\" \"$*\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	fakeGit := filepath.Join(binDir, "git")
	if err := os.WriteFile(fakeGit, []byte("#!/bin/sh\nprintf '%s|%s' \"$DBUS_SESSION_BUS_ADDRESS\" \"$*\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	acct := config.AccountConfig{ID: "agy-main", Backend: "agy"}
	baseEnv := []string{
		"HOME=" + hostHome,
		"PATH=" + binDir + ":/usr/bin:/bin",
		"DBUS_SESSION_BUS_ADDRESS=unix:path=/run/user/1000/bus",
	}
	// agy ACP disables D-Bus without overriding HOME.
	extraEnv := []string{
		"AGY_ACP_FORCE_FILE_STORAGE=1",
		"DBUS_SESSION_BUS_ADDRESS=disabled:",
	}

	got := SanitizeChildEnv(baseEnv, extraEnv, acct)
	if dbus, _ := envLookup(got, "DBUS_SESSION_BUS_ADDRESS"); dbus != "disabled:" {
		t.Fatalf("child env DBUS_SESSION_BUS_ADDRESS = %q, want disabled:", dbus)
	}
	if home, _ := envLookup(got, "HOME"); home != hostHome {
		t.Fatalf("child env HOME = %q, want %q", home, hostHome)
	}
	shimDir := filepath.Join(hostHome, ".cache", "apx", "bin")
	pathVal, _ := envLookup(got, "PATH")
	if !strings.HasPrefix(pathVal, shimDir+string(os.PathListSeparator)) {
		t.Fatalf("PATH = %q, want prefix %q", pathVal, shimDir)
	}

	cmd := exec.Command(filepath.Join(shimDir, "gh"), "auth", "status")
	cmd.Env = got
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("run gh shim: %v", err)
	}
	if string(out) != "unix:path=/run/user/1000/bus|auth status" {
		t.Fatalf("gh shim output = %q, want %q", string(out), "unix:path=/run/user/1000/bus|auth status")
	}

	gitCmd := exec.Command(filepath.Join(shimDir, "git"), "push", "origin", "HEAD")
	gitCmd.Env = got
	gitOut, err := gitCmd.Output()
	if err != nil {
		t.Fatalf("run git shim: %v", err)
	}
	if string(gitOut) != "unix:path=/run/user/1000/bus|push origin HEAD" {
		t.Fatalf("git shim output = %q, want %q", string(gitOut), "unix:path=/run/user/1000/bus|push origin HEAD")
	}

	// Falls back to XDG_RUNTIME_DIR/bus when DBUS_SESSION_BUS_ADDRESS is unset.
	rtDir := t.TempDir()
	busFile := filepath.Join(rtDir, "bus")
	if err := os.WriteFile(busFile, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	hostHome2 := t.TempDir()
	got2 := SanitizeChildEnv(
		[]string{"HOME=" + hostHome2, "PATH=" + binDir + ":/usr/bin:/bin", "XDG_RUNTIME_DIR=" + rtDir},
		[]string{"DBUS_SESSION_BUS_ADDRESS=disabled:"},
		acct,
	)
	cmd2 := exec.Command(filepath.Join(hostHome2, ".cache", "apx", "bin", "gh"), "pr", "list")
	cmd2.Env = got2
	out2, err := cmd2.Output()
	if err != nil {
		t.Fatalf("run fallback gh shim: %v", err)
	}
	if want := "unix:path=" + busFile + "|pr list"; string(out2) != want {
		t.Fatalf("fallback gh shim output = %q, want %q", string(out2), want)
	}

	// Sandboxed accounts must not get a D-Bus shim.
	hostHomeSB := t.TempDir()
	sandboxAcct := config.AccountConfig{ID: "agy-sb", Backend: "agy", Sandbox: config.SandboxMode("landlock")}
	gotSB := SanitizeChildEnv(
		[]string{"HOME=" + hostHomeSB, "PATH=" + binDir + ":/usr/bin:/bin", "DBUS_SESSION_BUS_ADDRESS=unix:path=/run/user/1000/bus"},
		[]string{"DBUS_SESSION_BUS_ADDRESS=disabled:"},
		sandboxAcct,
	)
	if _, err := os.Stat(filepath.Join(hostHomeSB, ".cache", "apx", "bin", "gh")); !os.IsNotExist(err) {
		t.Fatalf("sandboxed account should not get gh shim")
	}
	if p, _ := envLookup(gotSB, "PATH"); strings.Contains(p, filepath.Join("apx", "bin")) {
		t.Fatalf("sandboxed PATH should not contain apx/bin: %q", p)
	}
}

// TestAllAgentsPreserveHostCLIAuth guards every registered ACP agent and CLI
// preset against breaking host CLI auth (gh, git, wrangler, aws, etc.) when
// apx builds its unsandboxed child environment.
func TestAllAgentsPreserveHostCLIAuth(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell execution test")
	}
	reg, err := descriptors.LoadRegistry(t.TempDir())
	if err != nil {
		t.Fatalf("LoadRegistry: %v", err)
	}

	hostHome := t.TempDir()
	gitCfg := filepath.Join(hostHome, ".gitconfig")
	if err := os.WriteFile(gitCfg, []byte("[user]\n\tname = Test\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	binDir := t.TempDir()
	for _, bin := range []string{"gh", "git"} {
		script := "#!/bin/sh\nprintf '%s|%s' \"$DBUS_SESSION_BUS_ADDRESS\" \"$GH_CONFIG_DIR\"\n"
		if err := os.WriteFile(filepath.Join(binDir, bin), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	const hostDBus = "unix:path=/run/user/1000/bus"
	baseEnv := []string{
		"HOME=" + hostHome,
		"PATH=" + binDir + ":/usr/bin:/bin",
		"DBUS_SESSION_BUS_ADDRESS=" + hostDBus,
	}

	// ACP agents that support native profile isolation must never override HOME
	// or XDG_CONFIG_HOME (otherwise CLIs like wrangler, aws, ssh, docker break).
	mustKeepHostHome := map[string]bool{
		"agy":    true,
		"claude": true,
		"codex":  true,
		"pi":     true,
		"hermes": true,
	}

	checkEnv := func(t *testing.T, label, backendID string, extraEnv []string, isACP bool) {
		t.Helper()
		acct := config.AccountConfig{ID: backendID + "-test", Backend: backendID}
		got := SanitizeChildEnv(baseEnv, extraEnv, acct)

		gotHome, _ := envLookup(got, "HOME")
		gotXDG, hasXDG := envLookup(got, "XDG_CONFIG_HOME")
		if isACP && mustKeepHostHome[backendID] {
			if gotHome != hostHome {
				t.Errorf("%s: HOME overridden to %q, want host %q (breaks wrangler/aws/ssh/etc.)", label, gotHome, hostHome)
			}
			if hasXDG && gotXDG != "" {
				t.Errorf("%s: XDG_CONFIG_HOME overridden to %q (breaks wrangler/gcloud/gh/etc.)", label, gotXDG)
			}
		}

		// If HOME or XDG_CONFIG_HOME is overridden, GH_CONFIG_DIR and GIT_CONFIG_GLOBAL must preserve host configs.
		if gotHome != hostHome || hasXDG {
			wantGH := filepath.Join(hostHome, ".config", "gh")
			if ghDir, _ := envLookup(got, "GH_CONFIG_DIR"); ghDir != wantGH {
				t.Errorf("%s: GH_CONFIG_DIR = %q, want %q", label, ghDir, wantGH)
			}
			if gitGlobal, _ := envLookup(got, "GIT_CONFIG_GLOBAL"); gitGlobal != gitCfg {
				t.Errorf("%s: GIT_CONFIG_GLOBAL = %q, want %q", label, gitGlobal, gitCfg)
			}
		}

		// Running gh and git through the child's PATH must always reach the host D-Bus keyring.
		for _, bin := range []string{"gh", "git"} {
			cmd := exec.Command("/bin/sh", "-c", bin+" --version")
			cmd.Env = got
			out, err := cmd.Output()
			if err != nil {
				t.Fatalf("%s: run %s: %v", label, bin, err)
			}
			dbusGot, _, _ := strings.Cut(string(out), "|")
			if dbusGot != hostDBus {
				t.Errorf("%s: %s saw DBUS_SESSION_BUS_ADDRESS=%q, want %q", label, bin, dbusGot, hostDBus)
			}
		}
	}

	profile := t.TempDir()
	for _, d := range reg.ListACP() {
		checkEnv(t, "ACP/"+d.ID, d.ID, d.ExpandEnv(profile, nil), true)
	}
	for _, d := range descriptors.BuiltInCLI() {
		checkEnv(t, "CLI/"+d.ID, d.ID, d.ExpandEnv(profile, "test", nil), false)
	}
}

func TestFormatPromptCapsLongHistoryAndPreservesLatestUserTurn(t *testing.T) {
	msgs := []Message{
		{Role: "system", Content: "Follow repo rules."},
		{Role: "user", Content: "OLDEST_TURN_1 " + strings.Repeat("a", 25000)},
		{Role: "assistant", Content: "OLDEST_REPLY_1 " + strings.Repeat("b", 25000)},
		{Role: "user", Content: "MIDDLE_TURN_2 " + strings.Repeat("c", 25000)},
		{Role: "assistant", Content: "Want to add any of those 5, or call the component set done?"},
		{Role: "user", Content: "yes and we are done"},
	}

	got := FormatPrompt(msgs, false)
	if len(got) > MaxReplayPromptBytes {
		t.Fatalf("FormatPrompt len = %d, want <= %d", len(got), MaxReplayPromptBytes)
	}
	if !strings.Contains(got, "Follow repo rules.") {
		t.Fatalf("missing system message in replayed prompt")
	}
	if !strings.Contains(got, "Earlier conversation truncated:") {
		t.Fatalf("expected truncation notice when old messages are omitted")
	}
	if strings.Contains(got, "OLDEST_TURN_1") {
		t.Fatalf("expected oldest turn to be omitted, still present")
	}
	if !strings.Contains(got, "Want to add any of those 5") {
		t.Fatalf("expected immediately preceding assistant message to be preserved")
	}
	if !strings.HasSuffix(got, "[User]\nyes and we are done") {
		t.Fatalf("expected latest user message intact at end, got tail: %q", got[max(0, len(got)-80):])
	}
}

func TestFormatPromptKeepsTailOfHugePrecedingAssistantTurn(t *testing.T) {
	hugeAssistant := strings.Repeat("audit detail line\n", 3000) + "FINAL_QUESTION: Ready to ship?"
	msgs := []Message{
		{Role: "user", Content: "run audit"},
		{Role: "assistant", Content: hugeAssistant},
		{Role: "user", Content: "yes ship it"},
	}

	got := FormatPrompt(msgs, false)
	if len(got) > MaxReplayPromptBytes {
		t.Fatalf("FormatPrompt len = %d, want <= %d", len(got), MaxReplayPromptBytes)
	}
	if !strings.Contains(got, "FINAL_QUESTION: Ready to ship?") {
		t.Fatalf("expected tail of huge preceding assistant turn to be preserved")
	}
	if !strings.HasSuffix(got, "[User]\nyes ship it") {
		t.Fatalf("expected latest user message intact at end")
	}
}

func TestAppendContinuationCapsHugePartialReply(t *testing.T) {
	partial := strings.Repeat("x", 30000) + "LAST_LINE_BEFORE_LIMIT"
	got := AppendContinuation("prompt", partial)
	if !strings.Contains(got, "LAST_LINE_BEFORE_LIMIT") {
		t.Fatalf("expected tail of partial reply to be preserved")
	}
	if !strings.Contains(got, MidTurnContinuePrompt) {
		t.Fatalf("expected MidTurnContinuePrompt to be preserved")
	}
	if len(got) > maxContinuationBytes+1024 {
		t.Fatalf("AppendContinuation len = %d, expected capped partial reply", len(got))
	}
}

func TestSanitizeChildEnvDisablesAgyAutoUpdate(t *testing.T) {
	acct := config.AccountConfig{ID: "agy-host", Backend: "agy", UseHostProfile: true}
	got := SanitizeChildEnv([]string{"PATH=/usr/bin", "agy_cli_disable_auto_update=false"}, nil, acct)
	if v, ok := envLookup(got, "AGY_CLI_DISABLE_AUTO_UPDATE"); !ok || v != "true" {
		t.Fatalf("AGY_CLI_DISABLE_AUTO_UPDATE = %q (ok=%v), want true", v, ok)
	}
	if _, dup := envLookup(got, "agy_cli_disable_auto_update"); dup {
		t.Fatalf("expected case-variant agy_cli_disable_auto_update to be dropped: %v", got)
	}

	// Explicit override in extraEnv (e.g. CustomEnv) is respected.
	overridden := SanitizeChildEnv([]string{"PATH=/usr/bin"}, []string{"AGY_CLI_DISABLE_AUTO_UPDATE=false"}, acct)
	if v, ok := envLookup(overridden, "AGY_CLI_DISABLE_AUTO_UPDATE"); !ok || v != "false" {
		t.Fatalf("explicit override AGY_CLI_DISABLE_AUTO_UPDATE = %q (ok=%v), want false", v, ok)
	}

	// Non-agy backends are untouched.
	other := SanitizeChildEnv([]string{"PATH=/usr/bin"}, nil, config.AccountConfig{ID: "codex-1", Backend: "codex"})
	if _, ok := envLookup(other, "AGY_CLI_DISABLE_AUTO_UPDATE"); ok {
		t.Fatalf("did not expect AGY_CLI_DISABLE_AUTO_UPDATE for non-agy backend")
	}
}
