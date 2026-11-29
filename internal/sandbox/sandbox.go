// Package sandbox limits which files an agent process can read and write.
// It does not restrict the network.
package sandbox

import (
	"bufio"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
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

// Command returns the command line and extra environment that run argv under
// mode with pol applied. It fails when the sandbox cannot be enforced, so a
// caller never falls back to running argv unprotected.
func Command(mode string, pol Policy, argv []string) (wrapped []string, env []string, err error) {
	if !ValidMode(mode) || mode == ModeOff {
		return nil, nil, fmt.Errorf("unknown sandbox %q (use %q or %q)", mode, ModeLandlock, ModeBwrap)
	}
	if len(argv) == 0 {
		return nil, nil, fmt.Errorf("sandbox: no command to run")
	}
	if err := Available(mode); err != nil {
		return nil, nil, fmt.Errorf("sandbox %q was asked for but cannot be used here: %w; the agent was not started", mode, err)
	}
	if mode == ModeBwrap {
		return bwrapCommand(pol, argv), nil, nil
	}
	return landlockCommand(pol, argv)
}

// AgentCommand is Command with the policy every agent gets: its profile and
// the account's folders writable, and its own runtime and the account's
// read-only folders readable. The profile comes first, so it is where the
// agent starts and keeps its temporary files.
func AgentCommand(mode, profileDir string, folders, readFolders, argv []string) ([]string, []string, error) {
	if len(argv) == 0 {
		return nil, nil, fmt.Errorf("sandbox: no command to run")
	}
	pol := Policy{
		ReadOnly:  append(RuntimePaths(argv[0]), ExpandPaths(readFolders)...),
		ReadWrite: append([]string{Resolve(profileDir)}, ExpandPaths(folders)...),
	}
	return Command(mode, pol, argv)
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
	out := []string{self, HelperArg}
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
// empty home with only the policy's paths in it, a private /tmp and process
// list, and the host's network.
func bwrapCommand(pol Policy, argv []string) []string {
	out := []string{"bwrap", "--die-with-parent", "--unshare-pid", "--unshare-ipc"}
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
	for _, p := range pol.ReadOnly {
		out = append(out, "--ro-bind-try", p, p)
	}
	for _, p := range pol.ReadWrite {
		out = append(out, "--bind-try", p, p)
	}
	if len(pol.ReadWrite) > 0 {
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
		if interp := interpreter(real); interp != "" {
			queue = append(queue, interp)
		}
	}
	return out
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
