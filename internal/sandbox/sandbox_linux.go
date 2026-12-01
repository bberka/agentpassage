//go:build linux

package sandbox

import (
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"
)

// Landlock rights by the kernel ABI version that introduced them.
const (
	fsRightsV1 = unix.LANDLOCK_ACCESS_FS_EXECUTE | unix.LANDLOCK_ACCESS_FS_WRITE_FILE |
		unix.LANDLOCK_ACCESS_FS_READ_FILE | unix.LANDLOCK_ACCESS_FS_READ_DIR |
		unix.LANDLOCK_ACCESS_FS_REMOVE_DIR | unix.LANDLOCK_ACCESS_FS_REMOVE_FILE |
		unix.LANDLOCK_ACCESS_FS_MAKE_CHAR | unix.LANDLOCK_ACCESS_FS_MAKE_DIR |
		unix.LANDLOCK_ACCESS_FS_MAKE_REG | unix.LANDLOCK_ACCESS_FS_MAKE_SOCK |
		unix.LANDLOCK_ACCESS_FS_MAKE_FIFO | unix.LANDLOCK_ACCESS_FS_MAKE_BLOCK |
		unix.LANDLOCK_ACCESS_FS_MAKE_SYM
	fsRightsRead = unix.LANDLOCK_ACCESS_FS_EXECUTE | unix.LANDLOCK_ACCESS_FS_READ_FILE | unix.LANDLOCK_ACCESS_FS_READ_DIR
	// The rights that make sense on a file; the kernel rejects the others
	// in a rule for one.
	fsRightsFile = unix.LANDLOCK_ACCESS_FS_EXECUTE | unix.LANDLOCK_ACCESS_FS_WRITE_FILE |
		unix.LANDLOCK_ACCESS_FS_READ_FILE | unix.LANDLOCK_ACCESS_FS_TRUNCATE | unix.LANDLOCK_ACCESS_FS_IOCTL_DEV

	// Before ABI 3 (Linux 6.2) Landlock cannot stop truncate(2), so a
	// sandboxed process could empty files it may not open for writing.
	minLandlockABI = 3

	// From ABI 6 (Linux 6.12) Landlock can keep a process away from the
	// signals and abstract unix sockets of processes outside it.
	scopeLandlockABI = 6
	landlockScopes   = unix.LANDLOCK_SCOPE_SIGNAL | unix.LANDLOCK_SCOPE_ABSTRACT_UNIX_SOCKET

	// From ABI 9, connecting to a unix server socket by its path counts as
	// file access under LANDLOCK_ACCESS_FS_RESOLVE_UNIX (kernel headers,
	// linux/landlock.h; not yet named in golang.org/x/sys v0.38). Handling
	// the right and granting it on no path keeps the agent from sockets
	// outside its domain: the X server, the session bus and the SSH agent,
	// whose file paths it could guess. Sockets made inside the sandbox stay
	// reachable, like the scopes.
	resolveUnixLandlockABI = 9
	fsResolveUnix          = uint64(1 << 16) // LANDLOCK_ACCESS_FS_RESOLVE_UNIX

)

// landlockDevices are the device files programs expect to read and write.
// /dev/tty is left out: the agent runs in its own session without a terminal.
// /dev/pts and /dev/ptmx are left out too: every terminal the user has open
// is a file in /dev/pts, and Landlock cannot tell the agent's own from the
// others, so granting it would let the agent read what is typed elsewhere.
var landlockDevices = []string{
	"/dev/null", "/dev/zero", "/dev/full", "/dev/random", "/dev/urandom",
}

func landlockABI() (int, error) {
	v, _, errno := unix.Syscall(unix.SYS_LANDLOCK_CREATE_RULESET, 0, 0, unix.LANDLOCK_CREATE_RULESET_VERSION)
	if errno != 0 {
		return 0, errno
	}
	return int(v), nil
}

func available(mode string) error {
	switch mode {
	case ModeLandlock:
		abi, err := landlockABI()
		switch {
		case errors.Is(err, unix.ENOSYS):
			return errors.New("this kernel has no Landlock (needs Linux 6.2 or newer)")
		case errors.Is(err, unix.EOPNOTSUPP):
			return errors.New("this system has Landlock switched off")
		case err != nil:
			return fmt.Errorf("the Landlock check failed: %v", err)
		case abi < minLandlockABI:
			return fmt.Errorf("this kernel's Landlock is too old (version %d, needs %d: Linux 6.2 or newer)", abi, minLandlockABI)
		}
		return nil
	case ModeBwrap:
		bin, err := exec.LookPath("bwrap")
		if err != nil {
			return errors.New("the bwrap program (bubblewrap) is not installed")
		}
		out, err := exec.Command(bin, "--unshare-pid", "--ro-bind", "/", "/", "--", "true").CombinedOutput()
		if err != nil {
			msg := strings.TrimSpace(string(out))
			if msg == "" {
				msg = err.Error()
			}
			return fmt.Errorf("bwrap cannot start a sandbox (user namespaces may be restricted): %s", msg)
		}
		return nil
	}
	return fmt.Errorf("unknown sandbox %q", mode)
}

func networkAvailable() error {
	out, err := exec.Command("bwrap", "--unshare-pid", "--unshare-net", "--ro-bind", "/", "/", "--", "true").CombinedOutput()
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if msg == "" {
			msg = err.Error()
		}
		return fmt.Errorf("bwrap cannot give the agent a network of its own: %s", msg)
	}
	return nil
}

// processGone reports whether no process has this pid.
func processGone(pid int) bool {
	return errors.Is(unix.Kill(pid, 0), unix.ESRCH)
}

// bwrapScoped reports whether bwrap can be started through the helper with
// the Landlock scopes on: the kernel has them, and bwrap still starts once it
// can no longer gain privileges, which a setuid bwrap needs to.
func bwrapScoped() bool {
	if abi, err := landlockABI(); err != nil || abi < scopeLandlockABI {
		return false
	}
	self, err := helperPath()
	if err != nil {
		return false
	}
	return exec.Command(self, HelperArg, scopeRule, "--", "bwrap", "--unshare-pid", "--ro-bind", "/", "/", "--", "true").Run() == nil
}

// helperPath is the running binary, which still works after the file on disk
// was replaced by an update.
func helperPath() (string, error) {
	return "/proc/self/exe", nil
}

// MaybeRunHelper turns the process into a sandboxed agent when it was started
// as the Landlock helper, and returns otherwise. Call it first in main.
func MaybeRunHelper() {
	if len(os.Args) < 2 || os.Args[1] != HelperArg {
		return
	}
	err := runHelper(os.Args[2:])
	fmt.Fprintf(os.Stderr, "apx sandbox: %v; the agent was not started\n", err)
	os.Exit(126)
}

// runHelper applies the rules in args and runs the command after "--". The
// rules are Landlock's ("parent=pid", "ro=path", "rw=path"), or bwrap's
// ("scope", "self"), or "bridge=socket" alone. It only returns on failure,
// and never runs the command unrestricted.
func runHelper(args []string) error {
	var pol Policy
	var argv []string
	parent := 0
	scopeOnly, self, bridgeSock := false, false, ""
	for i, a := range args {
		if a == "--" {
			argv = args[i+1:]
			break
		}
		kind, path, ok := strings.Cut(a, "=")
		switch {
		case a == scopeRule:
			scopeOnly = true
		case a == selfRule:
			self = true
		case ok && kind == bridgeRule && path != "":
			bridgeSock = path
		case ok && kind == "ro":
			pol.ReadOnly = append(pol.ReadOnly, path)
		case ok && kind == "rw":
			pol.ReadWrite = append(pol.ReadWrite, path)
		case ok && kind == "parent":
			pid, err := strconv.Atoi(path)
			if err != nil || pid <= 0 {
				return fmt.Errorf("bad rule %q", a)
			}
			parent = pid
		default:
			return fmt.Errorf("bad rule %q", a)
		}
	}
	if len(argv) == 0 {
		return errors.New("no command given")
	}
	landlock := len(pol.ReadOnly) > 0 || len(pol.ReadWrite) > 0
	if (scopeOnly || self) && landlock {
		return errors.New("scope and self cannot be combined with file rules")
	}
	if bridgeSock != "" && (scopeOnly || self || landlock) {
		return errors.New("bridge cannot be combined with other rules")
	}
	// Found before the rules apply: the search may pass through folders the
	// sandbox hides.
	bin, err := exec.LookPath(argv[0])
	if err != nil {
		return err
	}
	// Landlock applies to the calling thread and what it executes.
	runtime.LockOSThread()
	if bridgeSock != "" {
		return runBridge(bridgeSock, bin, argv)
	}
	if scopeOnly || self {
		// The command is bwrap, which starts its own session and ties itself
		// to apx.
		if self {
			// Open without close-on-exec, so bwrap inherits it and can mount
			// the binary from its own /proc/self/fd.
			fd, err := unix.Open("/proc/self/exe", unix.O_RDONLY, 0)
			if err != nil {
				return fmt.Errorf("open the apx binary: %v", err)
			}
			argv = append([]string(nil), argv...)
			for i, a := range argv {
				if a == selfArg {
					argv[i] = "/proc/self/fd/" + strconv.Itoa(fd)
				}
			}
		}
		if scopeOnly {
			if err := restrictScope(); err != nil {
				return err
			}
		}
		return fmt.Errorf("run %s: %w", argv[0], unix.Exec(bin, argv, os.Environ()))
	}
	if err := leaveTerminal(parent); err != nil {
		return err
	}
	if err := restrictSelf(pol); err != nil {
		return err
	}
	return fmt.Errorf("run %s: %w", argv[0], unix.Exec(bin, argv, os.Environ()))
}

// runBridge runs inside a bwrap sandbox that has a network of its own with
// nothing in it. It listens on that network's loopback, carries what
// connects there to the proxy socket apx mounted in, and runs the command
// until it ends. It returns only when the command could not be started.
func runBridge(sock, bin string, argv []string) error {
	l, err := net.Listen("tcp4", "127.0.0.1:"+strconv.Itoa(bridgePort))
	if err != nil {
		return fmt.Errorf("listen for the proxy: %v", err)
	}
	go bridge(l, sock)
	cmd := &exec.Cmd{
		Path: bin, Args: argv,
		Stdin: os.Stdin, Stdout: os.Stdout, Stderr: os.Stderr,
		// The thread stays locked, so this fires only when the helper goes.
		SysProcAttr: &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL},
	}
	signals := make(chan os.Signal, 4)
	signal.Notify(signals, unix.SIGTERM, unix.SIGINT, unix.SIGHUP)
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("run %s: %w", argv[0], err)
	}
	go func() {
		for sig := range signals {
			cmd.Process.Signal(sig)
		}
	}()
	err = cmd.Wait()
	var exit *exec.ExitError
	switch {
	case err == nil:
		os.Exit(0)
	case errors.As(err, &exit):
		if ws, ok := exit.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			os.Exit(128 + int(ws.Signal()))
		}
		os.Exit(exit.ExitCode())
	}
	return fmt.Errorf("run %s: %w", argv[0], err)
}

// leaveTerminal puts the agent in a session of its own, so it has no
// controlling terminal and cannot type into the one apx runs in (TIOCSTI).
// The terminal's hangup and interrupt no longer reach it, so the kernel is
// asked to kill it when apx goes away; that request survives the exec. parent
// is the pid of the apx that started the helper, or 0 when unknown.
func leaveTerminal(parent int) error {
	if _, err := unix.Setsid(); err != nil {
		return fmt.Errorf("start a new session: %v", err)
	}
	if err := unix.Prctl(unix.PR_SET_PDEATHSIG, uintptr(unix.SIGKILL), 0, 0, 0); err != nil {
		return fmt.Errorf("tie the agent to apx: %v", err)
	}
	// apx may have gone before the request was in place.
	if parent != 0 && unix.Getppid() != parent {
		return errors.New("apx stopped while the agent was starting")
	}
	return nil
}

func restrictSelf(pol Policy) error {
	abi, err := landlockABI()
	if err != nil {
		return fmt.Errorf("the kernel refused Landlock: %v", err)
	}
	if abi < minLandlockABI {
		return fmt.Errorf("this kernel's Landlock (version %d) is too old", abi)
	}
	handled := uint64(fsRightsV1 | unix.LANDLOCK_ACCESS_FS_REFER | unix.LANDLOCK_ACCESS_FS_TRUNCATE)
	attr := unix.LandlockRulesetAttr{}
	if abi >= 5 {
		handled |= unix.LANDLOCK_ACCESS_FS_IOCTL_DEV
	}
	// The rights granted on the writable paths and devices: everything
	// handled but the socket path check, which is granted on no path, so a
	// socket file outside the sandbox cannot be connected to from inside.
	granted := handled
	if abi >= resolveUnixLandlockABI {
		handled |= fsResolveUnix
	}
	if abi >= scopeLandlockABI {
		attr.Scoped = landlockScopes
	}
	attr.Access_fs = handled
	ruleset, err := createRuleset(attr)
	if err != nil {
		return err
	}
	defer unix.Close(ruleset)

	read := append(append([]string{"/proc"}, systemReadOnly...), pol.ReadOnly...)
	for _, p := range read {
		if err := allow(ruleset, p, fsRightsRead); err != nil {
			return err
		}
	}
	for _, p := range append(append([]string(nil), landlockDevices...), pol.ReadWrite...) {
		if err := allow(ruleset, p, granted); err != nil {
			return err
		}
	}
	return applyRuleset(ruleset)
}

// restrictScope applies the Landlock scopes and no file rules. Landlock file
// rules forbid mounting, which bwrap has to do; the scopes alone do not.
func restrictScope() error {
	abi, err := landlockABI()
	if err != nil {
		return fmt.Errorf("the kernel refused Landlock: %v", err)
	}
	if abi < scopeLandlockABI {
		return fmt.Errorf("this kernel's Landlock (version %d) cannot scope sockets and signals", abi)
	}
	ruleset, err := createRuleset(unix.LandlockRulesetAttr{Scoped: landlockScopes})
	if err != nil {
		return err
	}
	defer unix.Close(ruleset)
	return applyRuleset(ruleset)
}

func createRuleset(attr unix.LandlockRulesetAttr) (int, error) {
	fd, _, errno := unix.Syscall(unix.SYS_LANDLOCK_CREATE_RULESET, uintptr(unsafe.Pointer(&attr)), unsafe.Sizeof(attr), 0)
	if errno != 0 {
		return -1, fmt.Errorf("create Landlock rules: %v", errno)
	}
	return int(fd), nil
}

func applyRuleset(ruleset int) error {
	if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
		return fmt.Errorf("no_new_privs: %v", err)
	}
	if _, _, errno := unix.Syscall(unix.SYS_LANDLOCK_RESTRICT_SELF, uintptr(ruleset), 0, 0); errno != 0 {
		return fmt.Errorf("apply Landlock rules: %v", errno)
	}
	return nil
}

// allow grants rights on path and everything below it. A path that does not
// exist is skipped: nothing is there to protect or to use.
func allow(ruleset int, path string, rights uint64) error {
	fd, err := unix.Open(path, unix.O_PATH|unix.O_CLOEXEC, 0)
	if errors.Is(err, unix.ENOENT) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("open %s: %v", path, err)
	}
	defer unix.Close(fd)
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return fmt.Errorf("stat %s: %v", path, err)
	}
	if st.Mode&unix.S_IFMT != unix.S_IFDIR {
		rights &= fsRightsFile
	}
	rule := unix.LandlockPathBeneathAttr{Allowed_access: rights, Parent_fd: int32(fd)}
	if _, _, errno := unix.Syscall6(unix.SYS_LANDLOCK_ADD_RULE, uintptr(ruleset), unix.LANDLOCK_RULE_PATH_BENEATH, uintptr(unsafe.Pointer(&rule)), 0, 0, 0); errno != 0 {
		return fmt.Errorf("allow %s: %v", path, errno)
	}
	return nil
}
