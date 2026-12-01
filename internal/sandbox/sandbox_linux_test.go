//go:build linux

package sandbox

import (
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// parentEnv makes the test binary stand in for apx: it starts the command in
// its arguments, prints the child's pid and waits to be killed.
const parentEnv = "APX_SANDBOX_TEST_PARENT"

func maybeRunAsParent() {
	if os.Getenv(parentEnv) == "" {
		return
	}
	// The kernel ties the child to the thread that started it.
	runtime.LockOSThread()
	os.Unsetenv(parentEnv)
	args := append([]string(nil), os.Args[2:]...)
	for i, a := range args {
		if strings.HasPrefix(a, "parent=") {
			args[i] = fmt.Sprintf("parent=%d", os.Getpid()) // the helper checks who started it
		}
	}
	cmd := exec.Command(os.Args[1], args...)
	if err := cmd.Start(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Println(cmd.Process.Pid)
	select {}
}

// probeArg makes the test binary try one thing from inside a sandbox and
// print how the kernel answered, for what a shell cannot do.
const probeArg = "__sandbox-probe"

func maybeRunProbe() {
	if len(os.Args) != 4 || os.Args[1] != probeArg {
		return
	}
	switch kind, arg := os.Args[2], os.Args[3]; kind {
	case "abstract":
		conn, err := net.Dial("unix", "@"+arg)
		if err == nil {
			conn.Close()
		}
		fmt.Println("connect:", errnoName(err))
	case "pathsock":
		conn, err := net.Dial("unix", arg)
		if err == nil {
			conn.Close()
		}
		fmt.Println("connect:", errnoName(err))
	case "tcp":
		conn, err := net.DialTimeout("tcp", arg, 5*time.Second)
		if err == nil {
			conn.Close()
		}
		fmt.Println("connect:", errnoName(err))
	case "mptcp":
		fmt.Println("connect:", errnoName(dialMPTCP(arg)))
	case "udp":
		conn, err := net.Dial("udp", arg)
		if err == nil {
			_, err = conn.Write([]byte("x"))
			conn.Close()
		}
		fmt.Println("send:", errnoName(err))
	case "listen":
		ln, err := net.Listen("tcp", arg)
		if err == nil {
			ln.Close()
		}
		fmt.Println("listen:", errnoName(err))
	case "proxyget":
		probeProxyGet(arg)
	case "ptrace":
		pid, _ := strconv.Atoi(arg)
		runtime.LockOSThread() // the tracer is a thread
		err := unix.PtraceSeize(pid)
		fmt.Println("seize:", errnoName(err))
		if err == nil {
			break // exiting lets the process go; attaching as well would stop it
		}
		err = unix.PtraceAttach(pid)
		fmt.Println("attach:", errnoName(err))
		if err == nil {
			var status unix.WaitStatus
			_, _ = unix.Wait4(pid, &status, unix.WALL, nil)
			_ = unix.PtraceDetach(pid)
		}
	}
	os.Exit(0)
}

func errnoName(err error) string {
	var errno unix.Errno
	switch {
	case err == nil:
		return "OK"
	case !errors.As(err, &errno):
		return err.Error()
	case unix.ErrnoName(errno) != "":
		return unix.ErrnoName(errno)
	}
	return errno.Error()
}

// runProbe runs the probe under mode, or outside any sandbox when mode is "".
func runProbe(t *testing.T, mode, kind, arg string) string {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	argv, env := []string{self, probeArg, kind, arg}, []string(nil)
	if mode != "" {
		pol := Policy{ReadOnly: []string{self}, ReadWrite: []string{t.TempDir()}}
		if argv, env, err = Command(mode, pol, argv); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	// A binary built with the race detector otherwise waits a second on exit.
	cmd.Env = append(append(os.Environ(), env...), "GORACE=atexit_sleep_ms=0")
	raw, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("probe %s in %q failed: %v\n%s", kind, mode, err, raw)
	}
	return strings.TrimSpace(string(raw))
}

// requireScopes passes when mode keeps a process from abstract sockets and
// signals outside it on this machine, and skips the test with the reason
// when the machine cannot.
func requireScopes(t *testing.T, mode string) {
	t.Helper()
	abi, err := landlockABI()
	if err != nil || abi < scopeLandlockABI {
		t.Skipf("abstract sockets cannot be closed off here: Landlock version %d (err %v), needs %d (Linux 6.12)", abi, err, scopeLandlockABI)
	}
	if mode != ModeBwrap || bwrapScoped() {
		return
	}
	if bin, err := exec.LookPath("bwrap"); err == nil {
		if st, err := os.Stat(bin); err == nil && st.Mode()&os.ModeSetuid != 0 {
			t.Skip("bwrap is setuid here and cannot start once it may not gain privileges")
		}
	}
	t.Fatalf("the kernel has Landlock version %d but bwrap does not start through the scope helper", abi)
}

// bwrap keeps the host's network, and abstract unix sockets belong to the
// network: without the Landlock scope the agent reaches the X server and the
// session bus, which listen on such sockets.
func TestSandboxedProcessCannotReachAbstractSocketsOutside(t *testing.T) {
	name := fmt.Sprintf("apx-sandbox-test-%d-%d", os.Getpid(), time.Now().UnixNano())
	ln, err := net.Listen("unix", "@"+name)
	if err != nil {
		t.Skipf("cannot listen on an abstract socket here: %v", err)
	}
	defer ln.Close()
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			conn.Close()
		}
	}()
	if got := runProbe(t, "", "abstract", name); got != "connect: OK" {
		t.Fatalf("without a sandbox the listener answered %q; the check below would prove nothing", got)
	}
	for _, mode := range []string{ModeLandlock, ModeBwrap} {
		t.Run(mode, func(t *testing.T) {
			if err := Available(mode); err != nil {
				t.Skipf("%s cannot run here: %v", mode, err)
			}
			requireScopes(t, mode)
			if got := runProbe(t, mode, "abstract", name); got != "connect: EPERM" {
				t.Errorf("connecting to an abstract socket outside the sandbox: %q, want EPERM", got)
			}
		})
	}
}

// A socket file the sandbox does not name: the X server and the session bus
// listen on paths like /tmp/.X11-unix/X0 and /run/user/<uid>/bus that an
// agent can guess. From Landlock ABI 9 connecting to such a socket by its
// path counts as file access the sandbox never grants.
func TestSandboxedProcessCannotConnectToPathSocketsOutside(t *testing.T) {
	ln, err := net.Listen("unix", filepath.Join(t.TempDir(), "sock"))
	if err != nil {
		t.Skipf("cannot listen on a unix socket file here: %v", err)
	}
	defer ln.Close()
	path := ln.Addr().String()
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			conn.Close()
		}
	}()
	if got := runProbe(t, "", "pathsock", path); got != "connect: OK" {
		t.Skipf("the listener did not answer without a sandbox (%q), so this cannot show what the sandbox adds", got)
	}
	for _, mode := range []string{ModeLandlock, ModeBwrap} {
		t.Run(mode, func(t *testing.T) {
			if err := Available(mode); err != nil {
				t.Skipf("%s cannot run here: %v", mode, err)
			}
			if mode == ModeLandlock {
				if abi, err := landlockABI(); err != nil || abi < resolveUnixLandlockABI {
					t.Skipf("this kernel's Landlock is version %d (err %v), socket paths need %d", abi, err, resolveUnixLandlockABI)
				}
			}
			// Under bwrap the socket file does not exist inside; under
			// landlock it does but the connection is refused. Either way the
			// listener must not answer.
			if got := runProbe(t, mode, "pathsock", path); got == "connect: OK" {
				t.Errorf("connecting to a socket file outside the sandbox: %q, want a refusal", got)
			}
		})
	}
}

// The agent must not be able to trace apx or anything else outside. The test
// process first tells Yama that anyone may trace it, so what refuses below
// is the sandbox and not the system's ptrace_scope setting: Landlock refuses
// a target outside the agent's domain, and under bwrap the target has no pid
// inside.
func TestSandboxedProcessCannotTraceItsParent(t *testing.T) {
	// Fails without Yama, where nothing needs lifting.
	_ = unix.Prctl(unix.PR_SET_PTRACER, ^uintptr(0) /* PR_SET_PTRACER_ANY */, 0, 0, 0)
	t.Cleanup(func() { _ = unix.Prctl(unix.PR_SET_PTRACER, 0, 0, 0, 0) })
	pid := strconv.Itoa(os.Getpid())
	if got := runProbe(t, "", "ptrace", pid); got != "seize: OK" {
		t.Skipf("tracing is refused here even without a sandbox (%q), so this cannot show what the sandbox adds", got)
	}
	want := map[string]string{
		ModeLandlock: "seize: EPERM\nattach: EPERM",
		ModeBwrap:    "seize: ESRCH\nattach: ESRCH", // no such process inside
	}
	for _, mode := range []string{ModeLandlock, ModeBwrap} {
		t.Run(mode, func(t *testing.T) {
			if err := Available(mode); err != nil {
				t.Skipf("%s cannot run here: %v", mode, err)
			}
			if got := runProbe(t, mode, "ptrace", pid); got != want[mode] {
				t.Errorf("tracing the parent from inside:\n%s\nwant:\n%s", got, want[mode])
			}
		})
	}
}

// openPty makes a terminal the way a terminal window does and returns the
// path of its slave side, which is what a shell in that window reads from.
func openPty(t *testing.T) string {
	t.Helper()
	master, err := unix.Open("/dev/ptmx", unix.O_RDWR|unix.O_NOCTTY|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Skipf("cannot make a terminal here: %v", err)
	}
	t.Cleanup(func() { unix.Close(master) })
	if err := unix.IoctlSetPointerInt(master, unix.TIOCSPTLCK, 0); err != nil {
		t.Skipf("cannot unlock the terminal: %v", err)
	}
	n, err := unix.IoctlGetInt(master, unix.TIOCGPTN)
	if err != nil {
		t.Skipf("cannot name the terminal: %v", err)
	}
	return "/dev/pts/" + strconv.Itoa(n)
}

// Every terminal the user has open is a file in /dev/pts. An agent that can
// open one reads what is typed there, passwords included. bwrap gives the
// agent a /dev/pts of its own, so only there can it make terminals.
func TestSandboxedProcessCannotOpenAnotherTerminal(t *testing.T) {
	other := openPty(t)
	script := `(: <> "$1") 2>/dev/null && echo OPENED_OTHER; (: <> /dev/ptmx) 2>/dev/null && echo MADE_OWN; true`
	if out, _ := exec.Command("sh", "-c", script, "sh", other).CombinedOutput(); !strings.Contains(string(out), "OPENED_OTHER") {
		t.Skipf("the terminal cannot be opened here even without a sandbox (%q)", out)
	}
	want := map[string]string{ModeLandlock: "", ModeBwrap: "MADE_OWN"}
	for _, mode := range []string{ModeLandlock, ModeBwrap} {
		t.Run(mode, func(t *testing.T) {
			if err := Available(mode); err != nil {
				t.Skipf("%s cannot run here: %v", mode, err)
			}
			argv, env, err := Command(mode, Policy{ReadWrite: []string{t.TempDir()}}, []string{"sh", "-c", script, "sh", other})
			if err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command(argv[0], argv[1:]...)
			cmd.Env = append(os.Environ(), env...)
			raw, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("sandboxed command failed: %v\n%s", err, raw)
			}
			if got := strings.TrimSpace(string(raw)); got != want[mode] {
				t.Errorf("opening %s and /dev/ptmx from inside: %q, want %q", other, got, want[mode])
			}
		})
	}
}

// The agent runs in a session of its own, so it has no controlling terminal
// to type into.
func TestSandboxedProcessLeadsItsOwnSession(t *testing.T) {
	for _, mode := range []string{ModeLandlock, ModeBwrap} {
		t.Run(mode, func(t *testing.T) {
			if err := Available(mode); err != nil {
				t.Skipf("%s cannot run here: %v", mode, err)
			}
			work := t.TempDir()
			// Field 6 of /proc/<pid>/stat is the session; its leader has the same pid.
			script := `set -- $(cat /proc/$$/stat); echo "pid=$1 session=$6"; (: < /dev/tty) 2>/dev/null && echo HAS_TTY; true`
			argv, env, err := Command(mode, Policy{ReadWrite: []string{work}}, []string{"sh", "-c", script})
			if err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command(argv[0], argv[1:]...)
			cmd.Env = append(os.Environ(), env...)
			raw, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("sandboxed command failed: %v\n%s", err, raw)
			}
			var pid, session int
			if _, err := fmt.Sscanf(strings.TrimSpace(string(raw)), "pid=%d session=%d", &pid, &session); err != nil {
				t.Fatalf("output %q: %v", raw, err)
			}
			// Inside bwrap's own process list a session started outside shows as 0.
			if own, _ := unix.Getsid(0); session == 0 || session == own {
				t.Errorf("the sandboxed process (pid %d) is in session %d, the one apx is in (%d)", pid, session, own)
			}
			if strings.Contains(string(raw), "HAS_TTY") {
				t.Error("the sandboxed process can open a controlling terminal")
			}
		})
	}
}

// A new session means the terminal's hangup no longer reaches the agent, so
// it must still go away when apx does, even when apx is killed outright.
func TestSandboxedProcessDiesWithItsParent(t *testing.T) {
	for _, mode := range []string{ModeLandlock, ModeBwrap} {
		t.Run(mode, func(t *testing.T) {
			if err := Available(mode); err != nil {
				t.Skipf("%s cannot run here: %v", mode, err)
			}
			work := t.TempDir()
			ready := filepath.Join(work, "ready")
			argv, env, err := Command(mode, Policy{ReadWrite: []string{work}}, []string{"sh", "-c", `echo x > "$1"; exec sleep 300`, "sh", ready})
			if err != nil {
				t.Fatal(err)
			}
			parent := exec.Command(os.Args[0], argv...)
			parent.Env = append(append(os.Environ(), env...), parentEnv+"=1")
			stdout, err := parent.StdoutPipe()
			if err != nil {
				t.Fatal(err)
			}
			if err := parent.Start(); err != nil {
				t.Fatal(err)
			}
			var child int
			if _, err := fmt.Fscanf(stdout, "%d\n", &child); err != nil {
				_ = parent.Process.Kill()
				t.Fatalf("read the sandboxed child's pid: %v", err)
			}
			t.Cleanup(func() { _ = syscall.Kill(child, syscall.SIGKILL) })
			deadline := time.Now().Add(10 * time.Second)
			for {
				if _, err := os.Stat(ready); err == nil {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("the sandboxed child did not start")
				}
				time.Sleep(10 * time.Millisecond)
			}
			_ = parent.Process.Kill()
			_ = parent.Wait()
			deadline = time.Now().Add(10 * time.Second)
			for syscall.Kill(child, 0) == nil {
				if time.Now().After(deadline) {
					t.Fatal("the sandboxed child outlived its killed parent")
				}
				time.Sleep(20 * time.Millisecond)
			}
		})
	}
}
