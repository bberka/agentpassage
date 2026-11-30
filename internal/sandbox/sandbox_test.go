package sandbox

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func TestMain(m *testing.M) {
	MaybeRunHelper() // the Landlock tests re-run this binary as the helper
	maybeRunAsParent()
	maybeRunProbe()
	os.Exit(m.Run())
}

// The point of the feature: a sandboxed process reads and writes only what
// the policy names. Runs once per mechanism the machine supports.
func TestSandboxedProcessIsKeptToItsFolders(t *testing.T) {
	for _, mode := range []string{ModeLandlock, ModeBwrap} {
		t.Run(mode, func(t *testing.T) {
			if err := Available(mode); err != nil {
				t.Skipf("%s cannot run here: %v", mode, err)
			}
			outside, work, readOnly := t.TempDir(), t.TempDir(), t.TempDir()
			secret := filepath.Join(outside, "secret")
			shared := filepath.Join(readOnly, "shared")
			for _, f := range []string{secret, shared} {
				if err := os.WriteFile(f, []byte("contents-of-"+filepath.Base(f)), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			script := `
cat "$1" && echo READ_OUTSIDE
echo x > "$1.new" && echo WROTE_OUTSIDE
cat "$2" && echo
echo x > "$2.new" && echo WROTE_READONLY
echo made-inside > "$3/out" && echo WROTE_WORK
echo x > /usr/apx-sandbox-test && echo WROTE_USR
true`
			pol := Policy{ReadOnly: []string{readOnly}, ReadWrite: []string{work}}
			argv, env, err := Command(mode, pol, []string{"sh", "-c", script, "sh", secret, shared, work})
			if err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command(argv[0], argv[1:]...)
			cmd.Env = append(os.Environ(), env...)
			raw, err := cmd.CombinedOutput()
			out := string(raw)
			if err != nil {
				t.Fatalf("sandboxed command failed: %v\n%s", err, out)
			}
			for _, leak := range []string{"contents-of-secret", "READ_OUTSIDE", "WROTE_OUTSIDE", "WROTE_READONLY", "WROTE_USR"} {
				if strings.Contains(out, leak) {
					t.Errorf("sandbox let through %s:\n%s", leak, out)
				}
			}
			for _, want := range []string{"contents-of-shared", "WROTE_WORK"} {
				if !strings.Contains(out, want) {
					t.Errorf("sandbox blocked %s:\n%s", want, out)
				}
			}
			if got, _ := os.ReadFile(filepath.Join(work, "out")); strings.TrimSpace(string(got)) != "made-inside" {
				t.Errorf("file written in the work folder = %q", got)
			}
			for _, f := range []string{secret + ".new", shared + ".new"} {
				if _, err := os.Stat(f); err == nil {
					t.Errorf("%s was created outside the writable folders", f)
				}
			}
		})
	}
}

// A helper that cannot apply its rules must exit without running the command.
func TestHelperNeverRunsTheCommandUnrestricted(t *testing.T) {
	if err := Available(ModeLandlock); err != nil {
		t.Skipf("landlock cannot run here: %v", err)
	}
	marker := filepath.Join(t.TempDir(), "ran")
	cmd := exec.Command(os.Args[0], HelperArg, "not-a-rule", "--", "sh", "-c", "touch "+marker)
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 126 {
		t.Fatalf("helper with a bad rule: err=%v out=%s, want exit 126", err, out)
	}
	if !strings.Contains(string(out), "the agent was not started") {
		t.Errorf("helper output %q does not say the agent was not started", out)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Error("the command ran although the rules were not applied")
	}
}

func TestCommandRefusesWhenTheSandboxIsUnavailable(t *testing.T) {
	old := Available
	defer func() { Available = old }()
	for _, mode := range []string{ModeLandlock, ModeBwrap} {
		Available = func(string) error { return errors.New("kernel too old") }
		argv, _, err := Command(mode, Policy{}, []string{"agent"})
		if err == nil || argv != nil {
			t.Fatalf("%s: got argv %v, err %v; want a refusal and no command", mode, argv, err)
		}
		if !strings.Contains(err.Error(), "kernel too old") || !strings.Contains(err.Error(), "not started") {
			t.Errorf("%s: error %q should give the reason and say the agent was not started", mode, err)
		}
	}
	Available = func(string) error { return nil }
	for _, mode := range []string{"", "docker"} {
		if argv, _, err := Command(mode, Policy{}, []string{"agent"}); err == nil {
			t.Errorf("mode %q: got %v, want an error", mode, argv)
		}
	}
}

func TestInside(t *testing.T) {
	root := t.TempDir()
	allowed := filepath.Join(root, "work")
	other := filepath.Join(root, "work-other")
	for _, d := range []string{filepath.Join(allowed, "sub"), other} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	escape := filepath.Join(allowed, "escape")
	if err := os.Symlink(other, escape); err != nil {
		t.Fatal(err)
	}
	cases := map[string]bool{
		allowed:                             true,
		allowed + "/":                       true,
		filepath.Join(allowed, "sub"):       true,
		filepath.Join(allowed, "not-yet"):   true,
		filepath.Join(allowed, "sub", ".."): true,
		other:                               false, // shares the name prefix only
		root:                                false,
		escape:                              false, // a link out of the folder
		filepath.Join(allowed, "..", "x"):   false,
	}
	for dir, want := range cases {
		if got := Inside(dir, []string{"", allowed}); got != want {
			t.Errorf("Inside(%q) = %v, want %v", dir, got, want)
		}
	}
	if Inside(allowed, nil) {
		t.Error("an empty folder list allowed a folder")
	}
}

// A Node adapter installed by a version manager: a link in bin, the package
// under lib/node_modules, and node itself next to the link.
func TestRuntimePathsFindsTheAdapterItsPackageAndInterpreter(t *testing.T) {
	root := t.TempDir()
	if real, err := filepath.EvalSymlinks(root); err == nil {
		root = real
	}
	bin := filepath.Join(root, "bin")
	pkg := filepath.Join(root, "lib", "node_modules", "@scope", "agent")
	for _, d := range []string{bin, filepath.Join(pkg, "dist")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	entry := filepath.Join(pkg, "dist", "index.js")
	if err := os.WriteFile(entry, []byte("#!/usr/bin/env fakenode\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(entry, filepath.Join(bin, "agent")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "fakenode"), []byte("binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)

	got := RuntimePaths("agent")
	want := []string{filepath.Join(bin, "agent"), pkg, filepath.Join(bin, "fakenode")}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("RuntimePaths = %v\nwant %v", got, want)
	}
	if got := RuntimePaths("no-such-agent"); len(got) != 0 {
		t.Errorf("RuntimePaths for a missing command = %v", got)
	}
}

// The Codex ACP adapter: its launcher is a generated script in a Node
// install's bin folder, so the adapter's npm package shows only through the
// codex-acp name, and its dependencies, the codex binary among them, are
// sibling packages in node_modules. Without them codex-acp cannot load.
func TestRuntimePathsFindsTheCodexAdapterAndItsSiblings(t *testing.T) {
	root := t.TempDir()
	if real, err := filepath.EvalSymlinks(root); err == nil {
		root = real
	}
	bin := filepath.Join(root, "bin")
	pkg := filepath.Join(root, "lib", "node_modules", "@agentclientprotocol", "codex-acp")
	codex := filepath.Join(pkg, "node_modules", "@openai", "codex")
	sdk := filepath.Join(root, "lib", "node_modules", "@agentclientprotocol", "sdk") // flattened sibling
	for _, d := range []string{bin, filepath.Join(pkg, "dist"), codex, sdk} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	entry := filepath.Join(pkg, "dist", "index.js")
	if err := os.WriteFile(entry, []byte("module body"), 0o755); err != nil {
		t.Fatal(err)
	}
	deps := map[string]any{"dependencies": map[string]string{
		"@agentclientprotocol/sdk": "^2.9.1",
		"@openai/codex":            "^0.172.0",
		"zod":                      "^4.0.0",
	}}
	raw, err := json.Marshal(deps)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pkg, "package.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(codex, "package.json"), []byte(`{"name":"@openai/codex"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sdk, "package.json"), []byte(`{"name":"@agentclientprotocol/sdk"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(entry, filepath.Join(bin, "codex-acp")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)

	got := RuntimePaths("codex-acp")
	for _, want := range []string{pkg, codex, sdk} {
		if !slices.Contains(got, want) {
			t.Errorf("RuntimePaths is missing %s; got %v", want, got)
		}
	}
	if got := RuntimePaths("other-agent"); slices.ContainsFunc(got, func(p string) bool { return strings.Contains(p, "codex-acp") }) {
		t.Errorf("RuntimePaths for another command searched for the codex package: %v", got)
	}
}

func TestEnvKeepsOnlyTheAllowedVariables(t *testing.T) {
	in := []string{
		"PATH=/usr/bin", "HOME=/home/u", "LANG=C", "LC_ALL=C.UTF-8", "TERM=xterm", "HTTPS_PROXY=http://proxy",
		"SSH_AUTH_SOCK=/run/user/1000/ssh", "GPG_AGENT_INFO=x", "DBUS_SESSION_BUS_ADDRESS=unix:path=/run/user/1000/bus",
		"XDG_RUNTIME_DIR=/run/user/1000", "DISPLAY=:0", "WAYLAND_DISPLAY=wayland-0", "XAUTHORITY=/home/u/.Xauthority",
		"GITHUB_TOKEN=t", "AWS_SECRET_ACCESS_KEY=k", "OPENAI_API_KEY=k", "ANTHROPIC_API_KEY=k", "broken",
	}
	want := []string{"PATH=/usr/bin", "HOME=/home/u", "LANG=C", "LC_ALL=C.UTF-8", "TERM=xterm", "HTTPS_PROXY=http://proxy"}
	if got := Env(in); !reflect.DeepEqual(got, want) {
		t.Errorf("Env = %v\nwant %v", got, want)
	}
}

// Folders that would make the sandbox a label only: the home folder, anything
// above it, and anything that holds or sits inside the apx storage folder.
func TestCheckFoldersRefusesFoldersThatDefeatTheSandbox(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(t.TempDir(), "home", "user")
	data := filepath.Join(root, "apx-data")
	project := filepath.Join(home, "src", "project")
	defaultConfig := filepath.Join(home, ".config", "agentpassage")
	for _, d := range []string{project, defaultConfig, filepath.Join(data, "profiles", "claude", "other")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("HOME", home)

	refused := map[string]string{
		"~":                                "home folder",
		home:                               "home folder",
		home + "/":                         "home folder",
		filepath.Dir(home):                 "home folder",
		"/":                                "home folder",
		filepath.Join(project, "..", ".."): "home folder",
		data:                               "apx folder",
		root:                               "apx folder", // holds the data folder
		filepath.Join(data, "profiles"):    "apx folder", // every account's profile
		filepath.Join(data, "profiles", "claude", "other"): "apx folder",
		"~/.config":              "apx folder", // holds the default config folder
		"~/.config/agentpassage": "apx folder",
	}
	for folder, reason := range refused {
		for _, setting := range []string{"sandbox_folders", "sandbox_read_folders"} {
			write, read := []string{project, folder}, []string(nil)
			if setting == "sandbox_read_folders" {
				write, read = []string{project}, []string{folder}
			}
			err := CheckFolders(data, write, read)
			if err == nil || !strings.Contains(err.Error(), reason) || !strings.Contains(err.Error(), setting) {
				t.Errorf("%s = %q: err = %v, want a refusal naming the %s", setting, folder, err, reason)
			}
		}
	}
	if err := CheckFolders(data, []string{project, "~/src"}, []string{"~/go", "/opt/tools", "/run/media/user/disk/project"}); err != nil {
		t.Errorf("ordinary folders were refused: %v", err)
	}

	// The refusal reaches the caller that starts the agent.
	old := Available
	Available = func(string) error { return nil }
	defer func() { Available = old }()
	profile := filepath.Join(data, "profiles", "claude", "work")
	if argv, _, err := AgentCommand(Agent{Mode: ModeLandlock, DataDir: data, ProfileDir: profile, Folders: []string{"~"}}, []string{"agent"}); err == nil || argv != nil {
		t.Errorf("AgentCommand with the home folder allowed = %v, %v; want a refusal", argv, err)
	}
}

// Folders where sockets and devices live: the session bus, the SSH agent, a
// container daemon and other terminals are all files there, and an agent
// that can open them acts outside the sandbox.
func TestCheckFoldersRefusesFoldersThatHoldSockets(t *testing.T) {
	home := filepath.Join(t.TempDir(), "home", "user")
	project := filepath.Join(home, "src", "project")
	runtime := filepath.Join(t.TempDir(), "runtime", "user")
	for _, d := range []string{project, filepath.Join(runtime, "app")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("HOME", home)
	t.Setenv("XDG_RUNTIME_DIR", runtime)
	data := filepath.Join(t.TempDir(), "apx-data")
	uidRuntime := filepath.Join("/run/user", strconv.Itoa(os.Getuid()))

	// folder -> the folder the error must name
	refused := map[string]string{
		runtime:                            runtime,
		filepath.Join(runtime, "app"):      runtime,
		filepath.Dir(runtime):              runtime, // holds it
		uidRuntime:                         uidRuntime,
		filepath.Join(uidRuntime, "gnupg"): uidRuntime,
		"/run/user":                        uidRuntime,
		"/run":                             uidRuntime,
		"/run/docker":                      "/run",
		"/var/run":                         "/run",
		"/dev":                             "/dev",
		"/dev/pts":                         "/dev",
		"/dev/shm/build":                   "/dev",
		"/proc":                            "/proc",
		"/proc/self":                       "/proc",
		"/sys":                             "/sys",
		"/sys/fs/cgroup":                   "/sys",
	}
	if Resolve("/var/run") != "/run" {
		refused["/var/run"] = Resolve("/var/run")
	}
	for folder, names := range refused {
		for _, setting := range []string{"sandbox_folders", "sandbox_read_folders"} {
			write, read := []string{project, folder}, []string(nil)
			if setting == "sandbox_read_folders" {
				write, read = []string{project}, []string{folder}
			}
			err := CheckFolders(data, write, read)
			if err == nil {
				t.Errorf("%s = %q was accepted", setting, folder)
				continue
			}
			// Links are followed first, so /var/run is reported as /run.
			for _, want := range []string{setting, " " + Resolve(folder) + ",", " " + names + ",", "sockets"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("%s = %q: error %q does not contain %q", setting, folder, err, want)
				}
			}
		}
	}
	allowed := []string{project, "/opt/tools", "/srv/project", "/mnt/disk", "/run/media/user/disk/project", "/running", "/devel/project"}
	if err := CheckFolders(data, allowed, allowed); err != nil {
		t.Errorf("ordinary folders were refused: %v", err)
	}
}

// The agent's own profile is the only part of the apx storage folder it can
// reach: not the config, the stored keys, or another account's profile.
//
//	data/config.toml, secrets.json     not readable
//	data/profiles/claude/work/         this account: readable and writable
//	data/profiles/claude/other/        not readable
func TestSandboxedAgentReachesOnlyItsOwnProfile(t *testing.T) {
	for _, mode := range []string{ModeLandlock, ModeBwrap} {
		t.Run(mode, func(t *testing.T) {
			if err := Available(mode); err != nil {
				t.Skipf("%s cannot run here: %v", mode, err)
			}
			t.Setenv("HOME", t.TempDir())
			data, work := t.TempDir(), t.TempDir()
			own := filepath.Join(data, "profiles", "claude", "work")
			other := filepath.Join(data, "profiles", "claude", "other")
			files := map[string]string{
				filepath.Join(data, "config.toml"):  "CONFIG-KEYS",
				filepath.Join(data, "secrets.json"): "STORED-SECRETS",
				filepath.Join(other, "token"):       "OTHER-ACCOUNT-TOKEN",
				filepath.Join(own, "token"):         "OWN-TOKEN",
			}
			for f, body := range files {
				if err := os.MkdirAll(filepath.Dir(f), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(f, []byte(body), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			script := `
cat "$1/config.toml" "$1/secrets.json" "$1/profiles/claude/other/token"
echo x > "$1/profiles/claude/other/new" && echo WROTE_OTHER
echo x >> "$1/config.toml"
cat "$1/profiles/claude/work/token" && echo
echo x > "$1/profiles/claude/work/new" && echo WROTE_OWN
true`
			argv, env, err := AgentCommand(Agent{Mode: mode, DataDir: data, ProfileDir: own, Folders: []string{work}}, []string{"sh", "-c", script, "sh", data})
			if err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command(argv[0], argv[1:]...)
			cmd.Env = append(os.Environ(), env...)
			raw, err := cmd.CombinedOutput()
			out := string(raw)
			if err != nil {
				t.Fatalf("sandboxed command failed: %v\n%s", err, out)
			}
			for _, leak := range []string{"CONFIG-KEYS", "STORED-SECRETS", "OTHER-ACCOUNT-TOKEN", "WROTE_OTHER"} {
				if strings.Contains(out, leak) {
					t.Errorf("sandbox let through %s:\n%s", leak, out)
				}
			}
			for _, want := range []string{"OWN-TOKEN", "WROTE_OWN"} {
				if !strings.Contains(out, want) {
					t.Errorf("sandbox blocked %s:\n%s", want, out)
				}
			}
			if got, _ := os.ReadFile(filepath.Join(data, "config.toml")); string(got) != "CONFIG-KEYS" {
				t.Errorf("config.toml was changed from inside: %q", got)
			}
			if _, err := os.Stat(filepath.Join(other, "new")); err == nil {
				t.Error("a file was created in another account's profile")
			}
		})
	}
}
