//go:build linux

package sandbox

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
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
