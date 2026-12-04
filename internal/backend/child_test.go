package backend

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/bberka/agentpassage/internal/config"
)

func envLookup(env []string, key string) (string, bool) {
	prefix := key + "="
	for _, kv := range env {
		if strings.HasPrefix(kv, prefix) {
			return strings.TrimPrefix(kv, prefix), true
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
