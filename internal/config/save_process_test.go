package config

import (
	"bufio"
	"fmt"
	"os"
	"os/exec"
	"strconv"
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

	got := make(chan string, 1)
	go func() {
		line, err := bufio.NewReader(stdout).ReadString('\n')
		if err != nil {
			got <- ""
			return
		}
		got <- line
	}()
	select {
	case line := <-got:
		if line != "held\n" {
			t.Fatalf("holder said %q", line)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("holder did not take the lock")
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
