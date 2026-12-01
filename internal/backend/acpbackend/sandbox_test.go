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
	"github.com/bberka/agentpassage/internal/hostmcp"
	"github.com/bberka/agentpassage/internal/sandbox"
	"github.com/bberka/agentpassage/internal/sharing"
)

func TestMain(m *testing.M) {
	sandbox.MaybeRunHelper() // sandboxed test agents start through this binary
	os.Exit(m.Run())
}

// sandboxTest lets the fake agent be sandboxed and replaces the availability
// check for the length of a test.
func sandboxTest(t *testing.T, available func(string) error) {
	t.Helper()
	t.Setenv("HOME", t.TempDir()) // a sandboxed account is given the skills and MCP servers found there
	oldAvailable := sandbox.Available
	if available != nil {
		sandbox.Available = available
	}
	sandbox.Agents["custom-acp"] = true
	t.Cleanup(func() {
		sandbox.Available = oldAvailable
		delete(sandbox.Agents, "custom-acp")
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
	got, env, err := backend.SandboxCommand(acct, backend.SandboxStart{DataDir: t.TempDir(), ProfileDir: t.TempDir()}, argv)
	if err != nil || env != nil || !reflect.DeepEqual(got, []string{"agent", "--flag"}) {
		t.Errorf("SandboxCommand = %v, %v, %v; want the command unchanged and no environment", got, env, err)
	}
	if err := backend.SandboxFolder(acct, "/anywhere"); err != nil {
		t.Errorf("an account without a sandbox had a folder refused: %v", err)
	}
	if sandboxKey(acct) != "" || workerKey(acct, []string{"/shared"}) != "" {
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
	wrapped, _, err := backend.SandboxCommand(acct, backend.SandboxStart{DataDir: data, ProfileDir: profile}, []string{"codex-acp"})
	if err != nil {
		t.Fatalf("SandboxCommand for codex: %v", err)
	}
	if wrapped[0] == "codex-acp" {
		t.Errorf("SandboxCommand = %v; the agent did not start wrapped", wrapped)
	}
	for _, want := range []string{"ro=" + pkg, "ro=" + codex} {
		if !slices.Contains(wrapped, want) {
			t.Errorf("SandboxCommand = %v; missing %q", wrapped, want)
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

// agy and Grok accounts start wrapped like Claude and Codex ones. Grok's
// registry entry falls back to npx when its own command is missing, and npx
// downloads into the home folder the sandbox hides, so that start is refused.
func TestSandboxSupportsAgyAndGrokButNotAStartThroughNpx(t *testing.T) {
	sandboxTest(t, func(string) error { return nil })
	bin := t.TempDir()
	for _, name := range []string{"agy", "grok"} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin)
	work, data, profile := t.TempDir(), t.TempDir(), t.TempDir()
	for _, agent := range []string{"agy", "grok"} {
		acct := sandboxedAccount(work)
		acct.Backend, acct.CustomCommand = agent, nil
		wrapped, _, err := backend.SandboxCommand(acct, backend.SandboxStart{DataDir: data, ProfileDir: profile}, []string{agent, "acp"})
		if err != nil || !slices.Contains(wrapped, sandbox.HelperArg) || !slices.Contains(wrapped, "ro="+filepath.Join(sandbox.Resolve(bin), agent)) {
			t.Errorf("%s: SandboxCommand = %v, %v; want the agent wrapped with its program readable", agent, wrapped, err)
		}
	}

	t.Setenv("PATH", t.TempDir()) // no grok command: the registry starts it through npx
	mgr := newTestManager(t)
	acct := sandboxedAccount(work)
	acct.ID, acct.Backend, acct.CustomCommand, acct.CustomEnv = "grok-boxed", "grok", nil, nil
	err := streamIn(mgr, acct, work)
	if err == nil || !strings.Contains(err.Error(), "npx") || !strings.Contains(err.Error(), "install the agent") {
		t.Errorf("grok through npx: err = %v, want a refusal that names npx", err)
	}
	if workerCount(mgr) != 0 {
		t.Error("an agent was started through npx although its account is sandboxed")
	}
}

// A sandboxed agent's rules include the skills shared with it. They are fixed
// when the process starts, so a skill added later replaces the process, and
// nothing else does.
func TestSandboxedAgentReadsSharedSkillsAndRestartsWhenTheyChange(t *testing.T) {
	if err := sandbox.Available(sandbox.ModeLandlock); err != nil {
		t.Skipf("landlock cannot run here: %v", err)
	}
	sandboxTest(t, nil)
	home := sandbox.Resolve(t.TempDir())
	t.Setenv("HOME", home)
	addSkill := func(name string) string {
		dir := filepath.Join(home, ".config", "agents", "skills", name)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("---\nname: "+name+"\n---\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	first := addSkill("review")
	mgr := newTestManager(t)
	work := t.TempDir()
	acct := sandboxedAccount(work)
	running := func() (int, []string) {
		mgr.mu.Lock()
		defer mgr.mu.Unlock()
		cmd := mgr.workers[acct.ID].cmd
		return cmd.Process.Pid, cmd.Args
	}

	if err := streamIn(mgr, acct, work); err != nil {
		t.Fatalf("turn inside the sandbox: %v", err)
	}
	pid, args := running()
	if !slices.Contains(args, "ro="+first) {
		t.Errorf("agent rules = %v; the shared skill %s is not readable", args, first)
	}
	profile, err := config.ProfileDir(mgr.dataDir, acct.Backend, acct.Name)
	if err != nil {
		t.Fatal(err)
	}
	if target, err := os.Readlink(filepath.Join(profile, ".config", "agents", "skills", "review")); err != nil || target != first {
		t.Errorf("skill link in the profile = %q, %v; want %s", target, err, first)
	}
	if err := streamIn(mgr, acct, work); err != nil {
		t.Fatal(err)
	}
	if again, _ := running(); again != pid {
		t.Error("the agent was restarted although nothing shared changed")
	}

	second := addSkill("deploy")
	if err := streamIn(mgr, acct, work); err != nil {
		t.Fatalf("turn after a skill was added: %v", err)
	}
	newPid, args := running()
	if newPid == pid || !slices.Contains(args, "ro="+second) {
		t.Errorf("after a skill was added: process reused = %v, rules = %v; want a new process that reads %s", newPid == pid, args, second)
	}
}

// A sandboxed session still gets the user's approved MCP servers, without
// apx's own, which needs the apx folder the agent is kept out of.
func TestSandboxedSessionGetsApprovedServersWithoutTheBuiltIn(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	if err := os.WriteFile(filepath.Join(home, ".claude.json"), []byte(`{"mcpServers":{"files":{"command":"no-such-program-apx-test"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	mgr := newTestManager(t)
	servers, err := hostmcp.LoadAll(home, "claude", "")
	if err != nil {
		t.Fatal(err)
	}
	choices := sharing.Choices{MCP: map[string]map[string]bool{}}
	for _, s := range append(servers, hostmcp.BuiltIn()) {
		choices.Set(sharing.Item{Kind: sharing.KindMCP, Name: s.Name, Fingerprint: s.Fingerprint}, true)
	}
	if err := sharing.Save(mgr.dataDir, choices); err != nil {
		t.Fatal(err)
	}
	names := func(acct config.AccountConfig) []string {
		var out []string
		for _, raw := range mgr.withHostMCP(nil, acct, "", hostmcp.Capabilities{}) {
			out = append(out, raw.(map[string]any)["name"].(string))
		}
		return out
	}
	acct := config.AccountConfig{Name: "work", Kind: config.KindACP, Backend: "claude"}
	if got := names(acct); !slices.Equal(got, []string{"apx", "files"}) {
		t.Fatalf("without a sandbox the session gets %v, want apx and files", got)
	}
	acct.Sandbox = sandbox.ModeLandlock
	if got := names(acct); !slices.Equal(got, []string{"files"}) {
		t.Errorf("a sandboxed session gets %v, want only files", got)
	}
}

// sandbox_network is part of what a running agent was started under: a
// change replaces the process, and a setting no sandbox can enforce stops the
// turn instead of riding on a process that is already running.
func TestSandboxNetworkRestartsTheAgentAndFailsClosed(t *testing.T) {
	if err := sandbox.Available(sandbox.ModeBwrap); err != nil {
		t.Skipf("bwrap cannot run here: %v", err)
	}
	if err := sandbox.NetworkAvailable(); err != nil {
		t.Skipf("bwrap cannot limit the network here: %v", err)
	}
	sandboxTest(t, nil)
	runtimeDir, err := os.MkdirTemp("", "apxt") // short enough for the proxy's socket
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(runtimeDir) })
	t.Setenv("XDG_RUNTIME_DIR", runtimeDir)
	mgr := newTestManager(t)
	work := t.TempDir()
	acct := sandboxedAccount(work)
	acct.Sandbox = sandbox.ModeBwrap

	// The command line of the account's running process.
	started := func() (int, string) {
		mgr.mu.Lock()
		defer mgr.mu.Unlock()
		pid := mgr.workers[acct.ID].cmd.Process.Pid
		raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
		if err != nil {
			t.Fatal(err)
		}
		return pid, string(raw)
	}
	if err := streamIn(mgr, acct, work); err != nil {
		t.Fatalf("turn on the host's network: %v", err)
	}
	hostPid, cmdline := started()
	if strings.Contains(cmdline, "--unshare-net") {
		t.Fatal("an account without sandbox_network got a network of its own")
	}

	acct.SandboxNetwork = sandbox.NetworkNone
	if err := streamIn(mgr, acct, work); err != nil {
		t.Fatalf("turn with sandbox_network = none: %v", err)
	}
	nonePid, cmdline := started()
	if nonePid == hostPid || !strings.Contains(cmdline, "--unshare-net") {
		t.Fatalf("after sandbox_network = none: process reused = %v, command %q", nonePid == hostPid, cmdline)
	}
	if err := streamIn(mgr, acct, work); err != nil {
		t.Fatal(err)
	}
	if pid, _ := started(); pid != nonePid {
		t.Error("the agent was restarted although its settings did not change")
	}

	acct.SandboxNetwork = sandbox.NetworkProxy
	if err := streamIn(mgr, acct, work); err != nil {
		t.Fatalf("turn with sandbox_network = proxy: %v", err)
	}
	proxyPid, cmdline := started()
	if proxyPid == nonePid || !strings.Contains(cmdline, "--unshare-net") || !strings.Contains(cmdline, "bridge=") {
		t.Fatalf("after sandbox_network = proxy: process reused = %v, command %q", proxyPid == nonePid, cmdline)
	}

	// Landlock cannot enforce the setting, and without a sandbox nothing can.
	for _, mode := range []config.SandboxMode{sandbox.ModeLandlock, ""} {
		refused := acct
		refused.Sandbox = mode
		err := streamIn(mgr, refused, work)
		if err == nil || !strings.Contains(err.Error(), "bwrap") || !strings.Contains(err.Error(), "not started") {
			t.Errorf("sandbox %q with sandbox_network: err = %v, want a refusal that names bwrap", mode, err)
		}
		if be, ok := backend.AsBackendError(err); !ok || be.Kind != backend.ErrKindClient {
			t.Errorf("sandbox %q: the refusal should reach the caller without a health penalty: %v", mode, err)
		}
	}
}

// A plain process must not serve an account that has since asked for a
// network limit nothing enforces.
func TestSandboxNetworkWithoutASandboxDoesNotReuseAPlainProcess(t *testing.T) {
	sandboxTest(t, nil)
	mgr := newTestManager(t)
	work := t.TempDir()
	acct := sandboxedAccount(work)
	acct.Sandbox, acct.SandboxFolders = "", nil
	if err := streamIn(mgr, acct, work); err != nil {
		t.Fatalf("plain turn: %v", err)
	}
	acct.SandboxNetwork = sandbox.NetworkNone
	if err := streamIn(mgr, acct, work); err == nil || !strings.Contains(err.Error(), "sandbox_network") {
		t.Errorf("turn after sandbox_network was set without a sandbox: err = %v, want a refusal", err)
	}
	if sandboxKey(acct) == "" {
		t.Error("the setting is not part of the key a running process is matched on")
	}
}
