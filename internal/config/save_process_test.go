package config

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestSeparateProcessesKeepEveryConfigChange(t *testing.T) {
	if os.Getenv("APX_CONFIG_LOCK_HELPER") == "1" {
		helperAppendModels(t)
		return
	}

	dir := t.TempDir()
	cfg := Default()
	cfg.Server.LocalKey = "process-lock-key"
	if err := Save(dir, cfg); err != nil {
		t.Fatal(err)
	}

	const procs = 4
	const each = 30
	var wg sync.WaitGroup
	errCh := make(chan error, procs)
	for p := range procs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			cmd := exec.Command(os.Args[0], "-test.run=^TestSeparateProcessesKeepEveryConfigChange$")
			cmd.Env = append(os.Environ(),
				"APX_CONFIG_LOCK_HELPER=1",
				"APX_CONFIG_LOCK_DIR="+dir,
				fmt.Sprintf("APX_CONFIG_LOCK_PROC=%d", p),
				fmt.Sprintf("APX_CONFIG_LOCK_N=%d", each),
			)
			out, err := cmd.CombinedOutput()
			if err != nil {
				errCh <- fmt.Errorf("process %d: %w\n%s", p, err, out)
			}
		}()
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Error(err)
	}
	if t.Failed() {
		return
	}

	got, _, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got.Server.LocalKey != "process-lock-key" {
		t.Fatal("local key changed")
	}
	have := map[string]bool{}
	for _, m := range got.Models {
		have[m.ID] = true
	}
	var missing []string
	for p := range procs {
		for i := range each {
			id := fmt.Sprintf("p%d-%d", p, i)
			if !have[id] {
				missing = append(missing, id)
			}
		}
	}
	if len(missing) > 0 {
		t.Fatalf("lost %d/%d model edits, first missing %s", len(missing), procs*each, missing[0])
	}
}

func helperAppendModels(t *testing.T) {
	t.Helper()
	dir := os.Getenv("APX_CONFIG_LOCK_DIR")
	proc, err := strconv.Atoi(os.Getenv("APX_CONFIG_LOCK_PROC"))
	if err != nil {
		t.Fatal(err)
	}
	n, err := strconv.Atoi(os.Getenv("APX_CONFIG_LOCK_N"))
	if err != nil {
		t.Fatal(err)
	}
	for i := range n {
		id := fmt.Sprintf("p%d-%d", proc, i)
		if _, err := Update(dir, func(cfg *Config) error {
			cfg.Models = append(cfg.Models, ModelOverride{ID: id, Hidden: true})
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
}

func TestConfigLockReleasedWhenHolderDies(t *testing.T) {
	if os.Getenv("APX_CONFIG_LOCK_HOLD") == "1" {
		unlock, err := lockConfig(os.Getenv("APX_CONFIG_LOCK_DIR"))
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		defer unlock()
		fmt.Println("held")
		_ = os.Stdout.Sync()
		// Sleep, not a bare channel receive: the runtime treats that as a deadlock
		// and exits, which would drop the lock before the parent kills us.
		time.Sleep(time.Hour)
		return
	}

	dir := t.TempDir()
	if err := Save(dir, Default()); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestConfigLockReleasedWhenHolderDies$")
	cmd.Env = append(os.Environ(), "APX_CONFIG_LOCK_HOLD=1", "APX_CONFIG_LOCK_DIR="+dir)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill() }()
	if err := waitForLine(stdout, "held", 10*time.Second); err != nil {
		t.Fatal(err)
	}

	done := make(chan error, 1)
	go func() {
		_, err := Update(dir, func(cfg *Config) error {
			cfg.UI.Theme = "dark"
			return nil
		})
		done <- err
	}()
	select {
	case err := <-done:
		t.Fatalf("update finished while the holder was alive: %v", err)
	case <-time.After(200 * time.Millisecond):
	}
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("config stayed locked after the holder died")
	}
	gotCfg, _, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if gotCfg.UI.Theme != "dark" {
		t.Fatalf("theme = %q", gotCfg.UI.Theme)
	}
}

func TestConfigLockTimesOutWhileAnotherProcessHoldsIt(t *testing.T) {
	if os.Getenv("APX_CONFIG_LOCK_HOLD_TIMEOUT") == "1" {
		unlock, err := lockConfig(os.Getenv("APX_CONFIG_LOCK_DIR"))
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		defer unlock()
		fmt.Println("held")
		_ = os.Stdout.Sync()
		time.Sleep(time.Hour)
		return
	}

	prev := lockWait
	lockWait = 300 * time.Millisecond
	t.Cleanup(func() { lockWait = prev })

	dir := t.TempDir()
	if err := Save(dir, Default()); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestConfigLockTimesOutWhileAnotherProcessHoldsIt$")
	cmd.Env = append(os.Environ(), "APX_CONFIG_LOCK_HOLD_TIMEOUT=1", "APX_CONFIG_LOCK_DIR="+dir)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill() }()
	if err := waitForLine(stdout, "held", 10*time.Second); err != nil {
		t.Fatal(err)
	}

	_, err = Update(dir, func(cfg *Config) error {
		cfg.UI.Theme = "dark"
		return nil
	})
	if err == nil || !strings.Contains(err.Error(), "another apx process is holding the config lock") {
		t.Fatalf("got %v", err)
	}
}

func TestTwoProcessesCreatingConfigKeepTheFirstDefaults(t *testing.T) {
	if os.Getenv("APX_CONFIG_CREATE_HELPER") == "1" {
		dir := os.Getenv("APX_CONFIG_LOCK_DIR")
		ready := filepath.Join(dir, "ready-"+os.Getenv("APX_CONFIG_LOCK_PROC"))
		if err := os.WriteFile(ready, []byte("ready"), 0o600); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		deadline := time.Now().Add(10 * time.Second)
		for {
			if _, err := os.Stat(filepath.Join(dir, "go")); err == nil {
				break
			}
			if time.Now().After(deadline) {
				fmt.Fprintln(os.Stderr, "start signal missing")
				os.Exit(1)
			}
			time.Sleep(time.Millisecond)
		}
		cfg, _, err := Load(dir)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		fmt.Printf("key %s\n", cfg.Server.LocalKey)
		fmt.Printf("port %d\n", cfg.Server.Port)
		return
	}

	dir := t.TempDir()
	const procs = 2
	var wg sync.WaitGroup
	outs := make([]string, procs)
	errCh := make(chan error, procs)
	for p := range procs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			cmd := exec.Command(os.Args[0], "-test.run=^TestTwoProcessesCreatingConfigKeepTheFirstDefaults$")
			cmd.Env = append(os.Environ(),
				"APX_CONFIG_CREATE_HELPER=1",
				"APX_CONFIG_LOCK_DIR="+dir,
				fmt.Sprintf("APX_CONFIG_LOCK_PROC=%d", p),
			)
			out, err := cmd.CombinedOutput()
			outs[p] = string(out)
			if err != nil {
				errCh <- fmt.Errorf("process %d: %w\n%s", p, err, out)
			}
		}()
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		ready := 0
		for p := range procs {
			if _, err := os.Stat(filepath.Join(dir, fmt.Sprintf("ready-%d", p))); err == nil {
				ready++
			}
		}
		if ready == procs {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("helpers did not become ready")
		}
		time.Sleep(time.Millisecond)
	}
	if err := os.WriteFile(filepath.Join(dir, "go"), []byte("go"), 0o600); err != nil {
		t.Fatal(err)
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Error(err)
	}
	if t.Failed() {
		return
	}

	var keys []string
	for p := range procs {
		key, port := parseCreateOutput(outs[p])
		if key == "" || port != DefaultPort {
			t.Fatalf("process %d output %q", p, outs[p])
		}
		keys = append(keys, key)
	}
	if keys[0] != keys[1] {
		t.Fatalf("processes created different defaults: %q and %q", keys[0], keys[1])
	}
	got, created, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if created {
		t.Fatal("file was missing after both processes created it")
	}
	if got.Server.LocalKey != keys[0] || got.Server.Port != DefaultPort {
		t.Fatalf("file key %q port %d, processes saw %q", got.Server.LocalKey, got.Server.Port, keys[0])
	}
}

func parseCreateOutput(out string) (string, int) {
	var key string
	var port int
	for line := range strings.SplitSeq(out, "\n") {
		if rest, ok := strings.CutPrefix(line, "key "); ok {
			key = rest
		}
		if rest, ok := strings.CutPrefix(line, "port "); ok {
			port, _ = strconv.Atoi(rest)
		}
	}
	return key, port
}

func waitForLine(r io.Reader, want string, d time.Duration) error {
	lines := make(chan string, 1)
	go func() {
		sc := bufio.NewScanner(r)
		for sc.Scan() {
			lines <- sc.Text()
		}
		close(lines)
	}()
	deadline := time.After(d)
	for {
		select {
		case line, ok := <-lines:
			if !ok {
				return fmt.Errorf("output ended before %q", want)
			}
			if line == want {
				return nil
			}
		case <-deadline:
			return fmt.Errorf("holder did not take the lock")
		}
	}
}
