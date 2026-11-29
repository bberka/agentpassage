package sandbox

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestMain(m *testing.M) {
	MaybeRunHelper() // the Landlock tests re-run this binary as the helper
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
