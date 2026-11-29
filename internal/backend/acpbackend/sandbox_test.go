package acpbackend

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/bberka/agentpassage/internal/backend"
	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/descriptors"
	"github.com/bberka/agentpassage/internal/sandbox"
)

func TestMain(m *testing.M) {
	sandbox.MaybeRunHelper() // sandboxed test agents start through this binary
	os.Exit(m.Run())
}

// sandboxTest lets the fake agent be sandboxed and replaces the availability
// check for the length of a test.
func sandboxTest(t *testing.T, available func(string) error) {
	t.Helper()
	oldAvailable := sandbox.Available
	if available != nil {
		sandbox.Available = available
	}
	sandboxAgents["custom-acp"] = true
	t.Cleanup(func() {
		sandbox.Available = oldAvailable
		delete(sandboxAgents, "custom-acp")
	})
}

func sandboxedAccount(folder string) config.AccountConfig {
	return config.AccountConfig{
		ID:             "custom-acp-boxed",
		Name:           "boxed",
		Kind:           config.KindACP,
		Backend:        "custom-acp",
		Enabled:        true,
		PermissionMode: config.PermDeny,
		CustomCommand:  []string{os.Args[0], "-test.run=TestHelperACPProcess"},
		CustomEnv:      map[string]string{"APX_TEST_ACP_HELPER": "1", "APX_TEST_PROFILE": "{profile}"},
		Sandbox:        sandbox.ModeLandlock,
		SandboxFolders: []string{folder},
	}
}

func streamIn(mgr *Manager, acct config.AccountConfig, cwd string) error {
	return mgr.Stream(context.Background(), acct, backend.ChatRequest{
		Model:         "custom-acp/boxed/default",
		UpstreamModel: "default",
		Messages:      []backend.Message{{Role: "user", Content: "hello"}},
		SessionKey:    "conv-sandbox",
		Cwd:           cwd,
	}, func(backend.StreamChunk) error { return nil })
}

func newTestManager(t *testing.T) *Manager {
	t.Helper()
	dataDir := t.TempDir()
	reg, _ := descriptors.LoadRegistry(dataDir)
	mgr := NewManager(dataDir, reg, nil, config.ToolActivityDrop)
	t.Cleanup(mgr.Close)
	return mgr
}

func workerCount(mgr *Manager) int {
	mgr.mu.Lock()
	defer mgr.mu.Unlock()
	return len(mgr.workers)
}

func TestSandboxOffLeavesTheCommandAlone(t *testing.T) {
	sandboxTest(t, func(string) error {
		t.Error("the availability check ran for an account without a sandbox")
		return nil
	})
	argv := []string{"agent", "--flag"}
	acct := sandboxedAccount(t.TempDir())
	acct.Sandbox = ""
	got, env, err := sandboxCommand(acct, t.TempDir(), t.TempDir(), argv)
	if err != nil || env != nil || !reflect.DeepEqual(got, []string{"agent", "--flag"}) {
		t.Errorf("sandboxCommand = %v, %v, %v; want the command unchanged and no environment", got, env, err)
	}
	if err := sandboxFolder(acct, "/anywhere"); err != nil {
		t.Errorf("an account without a sandbox had a folder refused: %v", err)
	}
	if sandboxKey(acct) != "" {
		t.Error("an account without a sandbox has a sandbox key")
	}
}

// The refusal the issue asks for: no fallback to an unprotected agent.
func TestSandboxUnavailableRefusesToStartTheAgent(t *testing.T) {
	sandboxTest(t, func(string) error { return errors.New("this kernel has no Landlock") })
	mgr := newTestManager(t)
	work := t.TempDir()
	marker := filepath.Join(work, "agent-ran")
	acct := sandboxedAccount(work)
	acct.CustomCommand = []string{"sh", "-c", "touch " + marker}

	err := streamIn(mgr, acct, work)
	if err == nil {
		t.Fatal("the turn ran although the sandbox is unavailable")
	}
	for _, want := range []string{"this kernel has no Landlock", "was not started"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not contain %q", err, want)
		}
	}
	if be, ok := backend.AsBackendError(err); !ok || be.Kind != backend.ErrKindClient {
		t.Errorf("error %v should go to the caller without a health penalty", err)
	}
	if _, statErr := os.Stat(marker); statErr == nil || workerCount(mgr) != 0 {
		t.Error("the agent was started without its sandbox")
	}
	if _, err := mgr.DiscoverAccount(context.Background(), acct, nil); err == nil || !strings.Contains(err.Error(), "was not started") {
		t.Errorf("account test with an unavailable sandbox: %v", err)
	}
}

func TestSandboxRefusesASessionOutsideTheAllowedFolders(t *testing.T) {
	sandboxTest(t, func(string) error { return nil })
	mgr := newTestManager(t)
	allowed, other := t.TempDir(), t.TempDir()
	acct := sandboxedAccount(allowed)

	err := streamIn(mgr, acct, other)
	if err == nil || !strings.Contains(err.Error(), "outside the sandbox_folders") || !strings.Contains(err.Error(), other) {
		t.Fatalf("session in %s: err = %v, want a refusal naming the folder", other, err)
	}
	if workerCount(mgr) != 0 {
		t.Error("the agent was started for a session that was refused")
	}

	acct.SandboxFolders = nil
	if err := streamIn(mgr, acct, allowed); err == nil || !strings.Contains(err.Error(), "no sandbox_folders") {
		t.Errorf("account without folders: err = %v", err)
	}
}

// sandbox_folders = ["~"] would leave the setting on and protect nothing.
func TestSandboxRefusesFoldersThatDefeatIt(t *testing.T) {
	sandboxTest(t, func(string) error { return nil })
	home := t.TempDir()
	t.Setenv("HOME", home)
	mgr := newTestManager(t)
	work := filepath.Join(home, "src")
	if err := os.MkdirAll(work, 0o700); err != nil {
		t.Fatal(err)
	}
	cases := map[string]config.AccountConfig{}
	for name, folder := range map[string]string{"home": "~", "root": "/", "data": mgr.dataDir, "above data": filepath.Dir(mgr.dataDir)} {
		write := sandboxedAccount(work)
		write.SandboxFolders = append(write.SandboxFolders, folder)
		cases[name+" writable"] = write
		read := sandboxedAccount(work)
		read.SandboxReadFolders = []string{folder}
		cases[name+" readable"] = read
	}
	for name, acct := range cases {
		err := streamIn(mgr, acct, work)
		if err == nil || !strings.Contains(err.Error(), "sandbox_") || !(strings.Contains(err.Error(), "home folder") || strings.Contains(err.Error(), "apx folder")) {
			t.Errorf("%s: err = %v, want a refusal naming the setting and the reason", name, err)
		}
	}
	if workerCount(mgr) != 0 {
		t.Error("an agent was started with folders that defeat its sandbox")
	}
}

func TestSandboxRefusesAgentsAndProfilesItCannotProtect(t *testing.T) {
	old := sandbox.Available
	sandbox.Available = func(string) error { return nil }
	t.Cleanup(func() { sandbox.Available = old })
	mgr := newTestManager(t)
	work := t.TempDir()

	acct := sandboxedAccount(work) // custom-acp is not on the supported list here
	if err := streamIn(mgr, acct, work); err == nil || !strings.Contains(err.Error(), "sandbox not supported for this agent yet") {
		t.Errorf("unsupported agent: err = %v", err)
	}

	sandboxTest(t, nil)
	acct.UseHostProfile = true
	if err := streamIn(mgr, acct, work); err == nil || !strings.Contains(err.Error(), "use_host_profile") {
		t.Errorf("host profile: err = %v", err)
	}
	if workerCount(mgr) != 0 {
		t.Error("an agent was started although its sandbox was refused")
	}
}

// Codex accounts are sandboxed like Claude ones, and the read rules include
// the adapter's npm package and the sibling packages it loads, which its
// launcher does not name.
func TestSandboxSupportsTheCodexAgent(t *testing.T) {
	old := sandbox.Available
	sandbox.Available = func(string) error { return nil }
	t.Cleanup(func() { sandbox.Available = old })

	root := t.TempDir()
	if real, err := filepath.EvalSymlinks(root); err == nil {
		root = real
	}
	bin := filepath.Join(root, "bin")
	pkg := filepath.Join(root, "lib", "node_modules", "@agentclientprotocol", "codex-acp")
	codex := filepath.Join(pkg, "node_modules", "@openai", "codex")
	for _, d := range []string{bin, filepath.Join(pkg, "dist"), codex} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	entry := filepath.Join(pkg, "dist", "index.js")
	if err := os.WriteFile(entry, []byte("module body"), 0o755); err != nil {
		t.Fatal(err)
	}
	pkgJSON := `{"name":"@agentclientprotocol/codex-acp","dependencies":{"@openai/codex":"^0.172.0"}}`
	if err := os.WriteFile(filepath.Join(pkg, "package.json"), []byte(pkgJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(codex, "package.json"), []byte(`{"name":"@openai/codex"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(entry, filepath.Join(bin, "codex-acp")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)

	work, data, profile := t.TempDir(), t.TempDir(), t.TempDir()
	acct := sandboxedAccount(work)
	acct.Backend = "codex"
	wrapped, _, err := sandboxCommand(acct, data, profile, []string{"codex-acp"})
	if err != nil {
		t.Fatalf("sandboxCommand for codex: %v", err)
	}
	if wrapped[0] == "codex-acp" {
		t.Errorf("sandboxCommand = %v; the agent did not start wrapped", wrapped)
	}
	for _, want := range []string{"ro=" + pkg, "ro=" + codex} {
		if !slices.Contains(wrapped, want) {
			t.Errorf("sandboxCommand = %v; missing %q", wrapped, want)
		}
	}
}

// childEnv is the environment the process was started with.
func childEnv(t *testing.T, pid int) string {
	t.Helper()
	raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/environ", pid))
	if err != nil {
		t.Fatal(err)
	}
	return "\x00" + string(raw)
}

func noNewPrivs(t *testing.T, pid int) bool {
	t.Helper()
	status, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", pid))
	if err != nil {
		t.Fatal(err)
	}
	return strings.Contains(string(status), "NoNewPrivs:\t1")
}

// End to end with the real kernel feature: the fake agent answers a turn from
// inside the sandbox, and switching the setting on replaces a process that
// was started without it.
func TestSandboxedAgentRunsATurnAndReplacesAnUnprotectedProcess(t *testing.T) {
	if err := sandbox.Available(sandbox.ModeLandlock); err != nil {
		t.Skipf("landlock cannot run here: %v", err)
	}
	sandboxTest(t, nil)
	// Stand-ins for what a user's shell exports and the file rules cannot guard.
	inherited := []string{"SSH_AUTH_SOCK", "DBUS_SESSION_BUS_ADDRESS", "GITHUB_TOKEN", "APX_TEST_EXPORTED_API_KEY"}
	for _, name := range inherited {
		t.Setenv(name, "from-the-parent")
	}
	mgr := newTestManager(t)
	work := t.TempDir()
	boxed := sandboxedAccount(work)
	plain := boxed
	plain.Sandbox, plain.SandboxFolders = "", nil

	pid := func() int {
		mgr.mu.Lock()
		defer mgr.mu.Unlock()
		return mgr.workers[boxed.ID].cmd.Process.Pid
	}
	if err := streamIn(mgr, plain, work); err != nil {
		t.Fatalf("turn without a sandbox: %v", err)
	}
	plainPid := pid()
	plainEnv := childEnv(t, plainPid)
	if noNewPrivs(t, plainPid) {
		t.Fatal("the plain agent process is restricted; the check below would prove nothing")
	}
	if err := streamIn(mgr, boxed, work); err != nil {
		t.Fatalf("turn inside the sandbox: %v", err)
	}
	boxedPid := pid()
	if boxedPid == plainPid {
		t.Fatal("the unprotected process was reused after the sandbox was switched on")
	}
	if !noNewPrivs(t, boxedPid) {
		t.Error("the agent process did not go through the Landlock helper")
	}
	boxedEnv := childEnv(t, boxedPid)
	for _, name := range inherited {
		if !strings.Contains(plainEnv, "\x00"+name+"=from-the-parent") {
			t.Errorf("%s did not reach the agent started without a sandbox", name)
		}
		if strings.Contains(boxedEnv, "\x00"+name+"=") {
			t.Errorf("%s reached the sandboxed agent", name)
		}
	}
	for _, name := range []string{"PATH", "APX_TEST_ACP_HELPER", "APX_IN_CHILD", "TMPDIR"} {
		if !strings.Contains(boxedEnv, "\x00"+name+"=") {
			t.Errorf("the sandboxed agent lost %s", name)
		}
	}
	if err := streamIn(mgr, boxed, work); err != nil || pid() != boxedPid {
		t.Errorf("second sandboxed turn: err = %v, process reused = %v", err, pid() == boxedPid)
	}

	// Switching the account to the host profile must not ride on the process
	// already running: that combination is refused.
	hostProfile := boxed
	hostProfile.UseHostProfile = true
	if err := streamIn(mgr, hostProfile, work); err == nil || !strings.Contains(err.Error(), "use_host_profile") {
		t.Errorf("turn after use_host_profile was switched on: err = %v, want the host profile refusal", err)
	}
}
