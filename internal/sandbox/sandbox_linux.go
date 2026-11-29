//go:build linux

package sandbox

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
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
)

// landlockDevices are the device files programs expect to read and write.
// /dev/tty is left out: the agent runs in its own session without a terminal.
var landlockDevices = []string{
	"/dev/null", "/dev/zero", "/dev/full", "/dev/random", "/dev/urandom",
	"/dev/ptmx", "/dev/pts",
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

// runHelper applies the rules in args ("parent=pid", "ro=path", "rw=path", then "--" and the
// command) and replaces the process with the command. It only returns on
// failure, and never runs the command unrestricted.
func runHelper(args []string) error {
	var pol Policy
	var argv []string
	parent := 0
	for i, a := range args {
		if a == "--" {
			argv = args[i+1:]
			break
		}
		kind, path, ok := strings.Cut(a, "=")
		switch {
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
	// Found before the rules apply: the search may pass through folders the
	// sandbox hides.
	bin, err := exec.LookPath(argv[0])
	if err != nil {
		return err
	}
	// Landlock applies to the calling thread and what it executes.
	runtime.LockOSThread()
	if err := leaveTerminal(parent); err != nil {
		return err
	}
	if err := restrictSelf(pol); err != nil {
		return err
	}
	return fmt.Errorf("run %s: %w", argv[0], unix.Exec(bin, argv, os.Environ()))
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
	if abi >= 6 {
		// No signals to, and no abstract unix sockets of, processes outside.
		attr.Scoped = unix.LANDLOCK_SCOPE_SIGNAL | unix.LANDLOCK_SCOPE_ABSTRACT_UNIX_SOCKET
	}
	attr.Access_fs = handled
	fd, _, errno := unix.Syscall(unix.SYS_LANDLOCK_CREATE_RULESET, uintptr(unsafe.Pointer(&attr)), unsafe.Sizeof(attr), 0)
	if errno != 0 {
		return fmt.Errorf("create Landlock rules: %v", errno)
	}
	ruleset := int(fd)
	defer unix.Close(ruleset)

	read := append(append([]string{"/proc"}, systemReadOnly...), pol.ReadOnly...)
	for _, p := range read {
		if err := allow(ruleset, p, fsRightsRead); err != nil {
			return err
		}
	}
	for _, p := range append(append([]string(nil), landlockDevices...), pol.ReadWrite...) {
		if err := allow(ruleset, p, handled); err != nil {
			return err
		}
	}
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
