// Package sandbox limits which files an agent process can read and write,
// and on request which network addresses it can reach.
package sandbox

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

const (
	ModeOff      = ""
	ModeLandlock = "landlock"
	ModeBwrap    = "bwrap"
)

// HelperArg is the hidden first argument that makes apx apply Landlock to
// itself and then become the agent.
const HelperArg = "__sandbox-exec"

// ValidMode reports whether mode is a value the sandbox setting accepts.
func ValidMode(mode string) bool {
	return mode == ModeOff || mode == ModeLandlock || mode == ModeBwrap
}

// Policy lists what a sandboxed process may touch besides the system folders,
// which are always readable.
type Policy struct {
	ReadOnly  []string
	ReadWrite []string
	// Dir is where the process starts. Empty means the first writable folder.
	Dir string
	// Network is NetworkHost, NetworkProxy or NetworkNone.
	Network string
}

// Agents are the agents checked to start inside the sandbox, as an ACP agent
// and through their own command line: each keeps everything it writes in the
// account's profile folder. Tests add to it.
var Agents = map[string]bool{"claude": true, "codex": true, "agy": true, "grok": true}

// downloaders start an agent by fetching it first, into a cache under the
// home folder that the sandbox hides.
var downloaders = map[string]bool{"npx": true, "bunx": true, "pnpx": true, "uvx": true}

// Unsupported returns why agent, started with argv, cannot be sandboxed, or ""
// when it can.
func Unsupported(agent string, argv []string) string {
	switch {
	case agent == "opencode":
		return "OpenCode hands its work to a background service that runs outside the sandbox"
	case !Agents[agent]:
		return "the files it needs have not been mapped yet"
	}
	if len(argv) > 0 {
		if tool := filepath.Base(argv[0]); downloaders[tool] {
			return fmt.Sprintf("apx would start it through %s, which downloads into your home folder; install the agent so its own command is on PATH", tool)
		}
	}
	return ""
}

// systemReadOnly are readable and executable in every sandbox. Paths that do
// not exist are skipped.
var systemReadOnly = []string{
	"/usr", "/bin", "/sbin", "/lib", "/lib32", "/lib64", "/etc", "/opt", "/nix",
	"/run/current-system",
	"/run/systemd/resolve", // /etc/resolv.conf often links here
	"/sys",
}

// Available returns nil when mode can be enforced on this machine, and the
// reason when it cannot. Tests replace it.
var Available = available

// NetworkAvailable returns nil when bwrap can give a sandbox a network of
// its own on this machine, and the reason when it cannot. Tests replace it.
var NetworkAvailable = networkAvailable

// errLandlockNetwork is why sandbox_network is refused under Landlock. Its
// network rules cover plain TCP only: a process inside still sends UDP, and
// reaches any TCP service by asking for a Multipath TCP socket, which the
// rules do not see (checked on Linux 7.3). A limit that one line of code
// walks around is not offered.
var errLandlockNetwork = errors.New("the landlock sandbox cannot limit the network (Landlock sees plain TCP only, not UDP or Multipath TCP); use sandbox = \"bwrap\" for this account")

// Command returns the command line and extra environment that run argv under
// mode with pol applied. It fails when the sandbox or its network setting
// cannot be enforced, so a caller never falls back to running argv
// unprotected.
func Command(mode string, pol Policy, argv []string) (wrapped []string, env []string, err error) {
	if !ValidMode(mode) || mode == ModeOff {
		return nil, nil, fmt.Errorf("unknown sandbox %q (use %q or %q)", mode, ModeLandlock, ModeBwrap)
	}
	if !ValidNetwork(pol.Network) {
		return nil, nil, fmt.Errorf("unknown sandbox_network %q (use %q or %q)", pol.Network, NetworkProxy, NetworkNone)
	}
	if len(argv) == 0 {
		return nil, nil, fmt.Errorf("sandbox: no command to run")
	}
	if err := Available(mode); err != nil {
		return nil, nil, fmt.Errorf("sandbox %q was asked for but cannot be used here: %w; the agent was not started", mode, err)
	}
	if pol.Network != NetworkHost {
		err := errLandlockNetwork
		if mode == ModeBwrap {
			err = NetworkAvailable()
		}
		if err != nil {
			return nil, nil, fmt.Errorf("sandbox_network %q was asked for but cannot be enforced here: %w; the agent was not started", pol.Network, err)
		}
	}
	if mode == ModeLandlock {
		return landlockCommand(pol, argv)
	}

	var rules []string
	if pol.Network == NetworkProxy {
		sock, err := egress.socket()
		if err != nil {
			return nil, nil, fmt.Errorf("sandbox: start the proxy: %w", err)
		}
		wrapped = bwrapCommand(pol, sock, argv)
		// bwrap mounts the apx binary in, which the helper hands it.
		rules = append(rules, selfRule)
		env = proxyEnv(bridgePort)
	} else {
		wrapped = bwrapCommand(pol, "", argv)
	}
	if bwrapScoped() {
		// On the host's network bwrap keeps the host's abstract unix
		// sockets (X11, the session bus). The helper closes those, and the
		// signals of processes outside, and then becomes bwrap.
		rules = append(rules, scopeRule)
	}
	if len(rules) > 0 {
		self, err := helperPath()
		if err != nil {
			return nil, nil, fmt.Errorf("sandbox: find the apx binary: %w", err)
		}
		wrapped = append(append(append([]string{self, HelperArg}, rules...), "--"), wrapped...)
	}
	return wrapped, env, nil
}

// Helper rules that come before the command, besides the Landlock file rules.
const (
	// scopeRule cuts the command off from abstract unix sockets and signals
	// outside it, with no file rules. bwrap makes its own file view and
	// could not do that under Landlock file rules.
	scopeRule = "scope"
	// selfRule replaces selfArg in the command with a path to the running
	// apx binary, which still works after an update replaced the file.
	selfRule = "self"
	selfArg  = "{apx}"
	// bridgeRule ("bridge=socket") listens on the sandbox's own loopback
	// and carries what connects there to the proxy socket.
	bridgeRule = "bridge"
)

// Where the proxy is inside a bwrap sandbox under NetworkProxy.
const (
	bwrapProxySock = "/run/apx/proxy.sock"
	bwrapSelf      = "/run/apx/apx"
	// bridgePort is on the sandbox's own loopback, so it clashes with
	// nothing on the host.
	bridgePort = 3128
)

// Agent describes one start of an account's agent.
type Agent struct {
	Mode       string
	DataDir    string // the apx storage folder
	ProfileDir string
	// Folders and ReadFolders are the account's sandbox_folders and
	// sandbox_read_folders. One that would undo the sandbox is an error.
	Folders     []string
	ReadFolders []string
	// Shared are the skill folders and local MCP server files apx found for
	// the account. They are readable only, and one that would undo the
	// sandbox is left out: see Shareable.
	Shared []string
	// Dir is where the agent starts. Empty means its profile.
	Dir string
	// Network is the account's sandbox_network.
	Network string
}

// AgentCommand is Command with the policy every agent gets: its profile and
// the account's folders writable, and its own runtime, the account's
// read-only folders and what apx shares with it readable. The profile comes
// first, so it is where the agent keeps its temporary files. See CheckFolders
// for the folders that are refused.
func AgentCommand(a Agent, argv []string) ([]string, []string, error) {
	if len(argv) == 0 {
		return nil, nil, fmt.Errorf("sandbox: no command to run")
	}
	if err := CheckFolders(a.DataDir, a.Folders, a.ReadFolders); err != nil {
		return nil, nil, err
	}
	shared, _ := Shareable(a.DataDir, a.Folders, a.Shared)
	pol := Policy{
		ReadOnly:  append(append(RuntimePaths(argv[0]), ExpandPaths(a.ReadFolders)...), shared...),
		ReadWrite: append([]string{Resolve(a.ProfileDir)}, ExpandPaths(a.Folders)...),
		Dir:       a.Dir,
		Network:   a.Network,
	}
	return Command(a.Mode, pol, argv)
}

// Shareable splits the paths apx would share read-only with a sandboxed
// agent into the ones it may read and the ones left out. Nobody typed these
// paths into the config: they come from the user's skill folders and MCP
// server settings, so one is left out, and the agent goes without it, when
// it is the home folder or above it, holds or is inside the apx folder or a
// socket folder, or is reached through a link stored in one of folders. The
// agent can write those folders, and could point such a link at any file it
// wants to read after its next start.
func Shareable(dataDir string, folders, paths []string) (keep, dropped []string) {
	writable := ExpandPaths(folders)
	seen := map[string]bool{}
	for _, p := range paths {
		if p == "" || seen[p] {
			continue
		}
		seen[p] = true
		if _, err := os.Stat(p); err != nil {
			continue
		}
		if followsLinkIn(p, writable) || CheckFolders(dataDir, nil, []string{p}) != nil {
			dropped = append(dropped, p)
			continue
		}
		keep = append(keep, p)
	}
	return keep, dropped
}

// followsLinkIn reports whether opening path follows a link stored in one of
// folders, which must be resolved already. A path that cannot be walked
// counts as one.
func followsLinkIn(path string, folders []string) bool {
	abs, err := filepath.Abs(path)
	if err != nil {
		return true
	}
	rest := strings.Split(strings.Trim(abs, "/"), "/")
	cur := "/" // links followed up to here
	for links := 0; len(rest) > 0; {
		next := filepath.Join(cur, rest[0])
		rest = rest[1:]
		fi, err := os.Lstat(next)
		if err != nil {
			return true
		}
		if fi.Mode()&os.ModeSymlink == 0 {
			cur = next
			continue
		}
		for _, f := range folders {
			if next == f || strings.HasPrefix(next, strings.TrimSuffix(f, "/")+"/") {
				return true
			}
		}
		target, err := os.Readlink(next)
		if links++; err != nil || links > 40 {
			return true
		}
		if !filepath.IsAbs(target) {
			target = filepath.Join(cur, target)
		}
		rest = append(strings.Split(strings.Trim(filepath.Clean(target), "/"), "/"), rest...)
		if len(rest) > 0 && rest[0] == "" {
			rest = rest[1:] // the link points at /
		}
		cur = "/"
	}
	return false
}

// ServerPaths lists what a local MCP server started as command with args
// needs to read: the command's own runtime (see RuntimePaths), and for each
// argument that names a file or folder, that folder, or the file's project
// folder when one is found within a few levels above it. The file itself is
// listed too, for when Shareable leaves its folder out.
func ServerPaths(command string, args []string) []string {
	out := RuntimePaths(command)
	for _, arg := range args {
		if !filepath.IsAbs(arg) {
			continue
		}
		fi, err := os.Stat(arg)
		if err != nil {
			continue
		}
		if fi.IsDir() {
			out = append(out, arg)
			continue
		}
		out = append(out, projectFolder(arg), arg)
	}
	return out
}

// projectMarkers are the files that sit at the top of a program's source.
var projectMarkers = []string{"package.json", "pyproject.toml", "go.mod", "Cargo.toml"}

// projectFolder returns the nearest folder above file that holds a project
// marker, looking at most three levels up, or the file's own folder.
func projectFolder(file string) string {
	dir := filepath.Dir(file)
	for d, i := dir, 0; i < 3 && d != filepath.Dir(d); d, i = filepath.Dir(d), i+1 {
		for _, marker := range projectMarkers {
			if _, err := os.Stat(filepath.Join(d, marker)); err == nil {
				return d
			}
		}
	}
	return dir
}

// socketFolders are where the system keeps sockets and devices. An agent that
// can open them can talk to the session bus, the SSH agent, a container
// daemon or another terminal, and so act outside the sandbox.
var socketFolders = []string{"/run", "/var/run", "/dev", "/proc", "/sys"}

// mountFolders are inside a socket folder but hold only mounted disks, where
// a project may live.
var mountFolders = []string{"/run/media", "/run/mount"}

// runtimeFolders are the user's own socket folders: the session bus, the SSH
// and GPG agents, the Wayland and PipeWire sockets.
func runtimeFolders() []string {
	out := []string{Resolve(filepath.Join("/run/user", strconv.Itoa(os.Getuid())))}
	if dir := os.Getenv("XDG_RUNTIME_DIR"); dir != "" && filepath.IsAbs(dir) {
		out = append(out, Resolve(dir))
	}
	return out
}

// socketFolder returns the system or runtime folder that f is, holds or is
// inside, or "" when f is clear of them.
func socketFolder(f string) string {
	for _, dir := range runtimeFolders() {
		if Inside(dir, []string{f}) || Inside(f, []string{dir}) {
			return dir
		}
	}
	if Inside(f, mountFolders) {
		return ""
	}
	for _, dir := range socketFolders {
		dir = Resolve(dir) // /var/run is a link to /run
		if Inside(dir, []string{f}) || Inside(f, []string{dir}) {
			return dir
		}
	}
	return ""
}

// CheckFolders refuses allowed folders that would undo the sandbox: the home
// folder or anything above it, any folder that holds, or is inside, the apx
// storage folder, where every account's keys and profiles live, and the
// folders where sockets and devices live (see socketFolders).
func CheckFolders(dataDir string, folders, readFolders []string) error {
	home, _ := os.UserHomeDir()
	var protected []string
	if dataDir != "" {
		protected = append(protected, Resolve(dataDir))
	}
	if home != "" {
		protected = append(protected, Resolve(filepath.Join(home, ".config", "agentpassage")))
	}
	for _, list := range []struct {
		setting string
		folders []string
	}{{"sandbox_folders", folders}, {"sandbox_read_folders", readFolders}} {
		for _, f := range ExpandPaths(list.folders) {
			if home != "" && Inside(home, []string{f}) {
				return fmt.Errorf("%s lists %s, which is your home folder or above it; that opens everything the sandbox is meant to protect, so list the project folders instead", list.setting, f)
			}
			for _, dir := range protected {
				if Inside(dir, []string{f}) || Inside(f, []string{dir}) {
					return fmt.Errorf("%s lists %s, which holds or is inside the apx folder %s where every account's keys are kept; list another folder", list.setting, f, dir)
				}
			}
			if dir := socketFolder(f); dir != "" {
				return fmt.Errorf("%s lists %s, which is, holds or is inside %s, where sockets and devices live (the session bus, the SSH agent, other terminals); an agent that can open them can act outside the sandbox, so list the project folders instead", list.setting, f, dir)
			}
		}
	}
	return nil
}

// envAllowed are the inherited variables a sandboxed agent keeps. Everything
// else is dropped: the parent's environment carries agent sockets
// (SSH_AUTH_SOCK, DBUS_SESSION_BUS_ADDRESS), display access and exported
// tokens, which would hand the agent what the file rules keep from it. The
// proxy and certificate names stay so the agent still reaches its provider
// from behind a proxy; sandbox_network = "proxy" replaces the proxy ones.
var envAllowed = map[string]bool{
	"PATH": true, "HOME": true, "USER": true, "LOGNAME": true, "SHELL": true,
	"LANG": true, "LANGUAGE": true, "TERM": true, "COLORTERM": true, "TZ": true, "TMPDIR": true,
	"HTTP_PROXY": true, "HTTPS_PROXY": true, "NO_PROXY": true, "ALL_PROXY": true,
	"http_proxy": true, "https_proxy": true, "no_proxy": true, "all_proxy": true,
	"SSL_CERT_FILE": true, "SSL_CERT_DIR": true, "NODE_EXTRA_CA_CERTS": true,
}

// Env returns the entries of env a sandboxed agent may inherit. What apx sets
// for the agent itself (its profile location and the like) is added by the
// caller afterwards.
func Env(env []string) []string {
	out := make([]string, 0, len(envAllowed))
	for _, kv := range env {
		k, _, ok := strings.Cut(kv, "=")
		if ok && (envAllowed[k] || strings.HasPrefix(k, "LC_")) {
			out = append(out, kv)
		}
	}
	return out
}

// ExpandPaths resolves folders from the config: a leading ~ is the home
// folder, and empty entries are dropped.
func ExpandPaths(folders []string) []string {
	home, _ := os.UserHomeDir()
	var out []string
	for _, f := range folders {
		f = strings.TrimSpace(f)
		if f == "" {
			continue
		}
		if home != "" && (f == "~" || strings.HasPrefix(f, "~/")) {
			f = filepath.Join(home, f[1:])
		}
		out = append(out, Resolve(f))
	}
	return out
}

// landlockCommand re-runs apx as a helper that restricts itself and then
// becomes argv. Landlock cannot give a private /tmp, so temporary files go to
// the first writable folder, which is the account's profile.
func landlockCommand(pol Policy, argv []string) ([]string, []string, error) {
	self, err := helperPath()
	if err != nil {
		return nil, nil, fmt.Errorf("sandbox: find the apx binary: %w", err)
	}
	out := []string{self, HelperArg, "parent=" + strconv.Itoa(os.Getpid())}
	for _, p := range pol.ReadOnly {
		out = append(out, "ro="+p)
	}
	for _, p := range pol.ReadWrite {
		out = append(out, "rw="+p)
	}
	out = append(out, "--")
	out = append(out, argv...)
	var env []string
	if len(pol.ReadWrite) > 0 {
		tmp := filepath.Join(pol.ReadWrite[0], "tmp")
		if err := os.MkdirAll(tmp, 0o700); err != nil {
			return nil, nil, fmt.Errorf("sandbox: create temporary folder: %w", err)
		}
		env = []string{"TMPDIR=" + tmp}
	}
	return out, env, nil
}

// bwrapCommand builds a bubblewrap command line: system folders read-only, an
// empty home with only the policy's paths in it, and a private /tmp and
// process list. The network is the host's unless the policy says otherwise:
// then it is a private one with nothing in it, and proxySock, when given, is
// mounted in with the helper that carries connections to it.
func bwrapCommand(pol Policy, proxySock string, argv []string) []string {
	// --new-session: without its own session the agent shares apx's terminal
	// and could type into it (TIOCSTI).
	out := []string{"bwrap", "--die-with-parent", "--new-session", "--unshare-pid", "--unshare-ipc"}
	for _, p := range systemReadOnly {
		// /bin and friends are links into /usr on most distributions; keep them
		// as links so the paths inside match the host.
		if target, err := os.Readlink(p); err == nil {
			out = append(out, "--symlink", target, p)
			continue
		}
		out = append(out, "--ro-bind-try", p, p)
	}
	out = append(out, "--proc", "/proc", "--dev", "/dev", "--tmpfs", "/tmp")
	if pol.Network != NetworkHost {
		out = append(out, "--unshare-net")
	}
	if proxySock != "" {
		out = append(out, "--ro-bind", proxySock, bwrapProxySock, "--ro-bind", selfArg, bwrapSelf)
	}
	for _, p := range pol.ReadOnly {
		out = append(out, "--ro-bind-try", p, p)
	}
	for _, p := range pol.ReadWrite {
		out = append(out, "--bind-try", p, p)
	}
	if pol.Dir != "" {
		out = append(out, "--chdir", pol.Dir)
	} else if len(pol.ReadWrite) > 0 {
		out = append(out, "--chdir", pol.ReadWrite[0])
	}
	// The link the command was found through may not exist inside, so run the
	// file it points at.
	cmd := append([]string(nil), argv...)
	if p, err := exec.LookPath(cmd[0]); err == nil {
		if real, err := filepath.EvalSymlinks(p); err == nil {
			cmd[0] = real
		}
	}
	out = append(out, "--")
	if proxySock != "" {
		out = append(out, bwrapSelf, HelperArg, bridgeRule+"="+bwrapProxySock, "--")
	}
	return append(out, cmd...)
}

// Resolve returns dir as an absolute path with links followed, so two spellings
// of one folder compare equal. A path that does not exist is only cleaned.
func Resolve(dir string) string {
	abs, err := filepath.Abs(dir)
	if err != nil {
		abs = filepath.Clean(dir)
	}
	if real, err := filepath.EvalSymlinks(abs); err == nil {
		return real
	}
	return abs
}

// Inside reports whether dir is one of folders or below one. Links are
// followed first, so a link inside an allowed folder that points out of it
// does not count.
func Inside(dir string, folders []string) bool {
	dir = Resolve(dir)
	for _, f := range folders {
		if strings.TrimSpace(f) == "" {
			continue
		}
		f = Resolve(f)
		if dir == f || strings.HasPrefix(dir, strings.TrimSuffix(f, "/")+"/") {
			return true
		}
	}
	return false
}

// RuntimePaths finds the files an agent command needs that live outside the
// system folders: the command itself, the file a link points at, the npm
// package it belongs to, and the interpreter named on its first line (found
// the same way). Agent adapters installed with a Node version manager live
// under the home folder, which the sandbox otherwise hides.
func RuntimePaths(command string) []string {
	var out []string
	seen := map[string]bool{}
	add := func(p string) {
		if p == "" || seen[p] || Inside(p, systemReadOnly) {
			return
		}
		seen[p] = true
		out = append(out, p)
	}
	queue := []string{command}
	visited := map[string]bool{}
	for len(queue) > 0 && len(visited) < 8 {
		name := queue[0]
		queue = queue[1:]
		if visited[name] {
			continue
		}
		visited[name] = true
		p, err := exec.LookPath(name)
		if err != nil {
			continue
		}
		if abs, err := filepath.Abs(p); err == nil {
			p = abs
		}
		real, err := filepath.EvalSymlinks(p)
		if err != nil {
			continue
		}
		add(p)
		if root := npmPackageRoot(real); root != "" {
			add(root)
		} else {
			add(real)
		}
		for _, extra := range extraPaths(name, real) {
			add(extra)
		}
		if interp := interpreter(real); interp != "" {
			queue = append(queue, interp)
		}
	}
	return out
}

// codexACPPackage is the npm package the codex-acp command runs from, and the
// dependency packages it loads: among them @openai/codex, which holds the
// codex binary it starts.
var codexACPPackage = "@agentclientprotocol/codex-acp"

// extraPaths returns the read paths an adapter needs that the launcher's own
// path does not show. Codex ACP's launcher is a generated script under a Node
// install's bin folder, so its package and the sibling packages it loads are
// not on that path and the sandbox would hide them. The dependencies live in
// the package's own node_modules, or next to it when a tool such as vite-plus
// flattens them into the shared one.
func extraPaths(name, real string) []string {
	if filepath.Base(name) != "codex-acp" {
		return nil
	}
	var pkg string
	for dir := filepath.Dir(real); dir != filepath.Dir(dir); dir = filepath.Dir(dir) {
		for _, layout := range []string{"lib/node_modules", "node_modules"} {
			candidate := filepath.Join(dir, layout, codexACPPackage)
			if st, err := os.Stat(filepath.Join(candidate, "package.json")); err == nil && !st.IsDir() {
				pkg = candidate
				break
			}
		}
		if pkg != "" {
			break
		}
	}
	if pkg == "" {
		return nil
	}
	out := []string{pkg}
	deps, err := npmDependencies(filepath.Join(pkg, "package.json"))
	if err != nil {
		return out
	}
	for _, dep := range deps {
		depPkg := filepath.Join(pkg, "node_modules", dep)
		if _, err := os.Stat(filepath.Join(depPkg, "package.json")); err != nil {
			depPkg = filepath.Join(pkg, "..", "..", dep) // the sibling node_modules
		}
		if _, err := os.Stat(filepath.Join(depPkg, "package.json")); err == nil {
			out = append(out, depPkg)
		}
	}
	return out
}

// npmDependencies reads the dependencies a package loads when it runs.
// devDependencies are not read: the sandbox is for running, not building.
func npmDependencies(pkgJSON string) ([]string, error) {
	f, err := os.Open(pkgJSON)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var pkg struct {
		Dependencies map[string]string `json:"dependencies"`
	}
	if err := json.NewDecoder(f).Decode(&pkg); err != nil {
		return nil, err
	}
	deps := make([]string, 0, len(pkg.Dependencies))
	for name := range pkg.Dependencies {
		deps = append(deps, name)
	}
	sort.Strings(deps)
	return deps, nil
}

// npmPackageRoot returns the folder of the top-level npm package that file is
// in, which also holds the package's own dependencies.
func npmPackageRoot(file string) string {
	const marker = "/node_modules/"
	i := strings.Index(file, marker)
	if i < 0 {
		return ""
	}
	parts := strings.Split(file[i+len(marker):], "/")
	n := 1
	if strings.HasPrefix(parts[0], "@") {
		n = 2
	}
	if len(parts) <= n {
		return ""
	}
	return file[:i+len(marker)] + strings.Join(parts[:n], "/")
}

// interpreter returns the program named on a script's first line, looking
// through /usr/bin/env.
func interpreter(file string) string {
	f, err := os.Open(file)
	if err != nil {
		return ""
	}
	defer f.Close()
	line, _ := bufio.NewReaderSize(f, 256).ReadString('\n')
	if !strings.HasPrefix(line, "#!") {
		return ""
	}
	fields := strings.Fields(line[2:])
	if len(fields) == 0 {
		return ""
	}
	if filepath.Base(fields[0]) != "env" {
		return fields[0]
	}
	for _, f := range fields[1:] {
		if !strings.HasPrefix(f, "-") && !strings.Contains(f, "=") {
			return f
		}
	}
	return ""
}
