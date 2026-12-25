package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bberka/agentpassage/internal/profilesync"
)

func TestRunSyncCommandCheckAndApply(t *testing.T) {
	home := t.TempDir()
	dataDir := t.TempDir()

	// Verify symlinks work in this test environment.
	probeSrc := filepath.Join(home, "probe-src")
	if err := os.WriteFile(probeSrc, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(probeSrc, filepath.Join(home, "probe-dst")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}

	agentsMD := filepath.Join(home, ".agents", "AGENTS.md")
	if err := os.MkdirAll(filepath.Dir(agentsMD), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(agentsMD, []byte("# Rules\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dataDir, "profiles", "opencode", "default"), 0o700); err != nil {
		t.Fatal(err)
	}

	// --check reports drift and returns non-nil error.
	var checkBuf bytes.Buffer
	err := runSyncCommand([]string{"--check", "--profiles-only"}, dataDir, home, &checkBuf)
	if err == nil {
		t.Fatalf("expected error on drift in --check mode; out=%s", checkBuf.String())
	}
	if !strings.Contains(checkBuf.String(), "DRIFT") {
		t.Fatalf("expected DRIFT line in output, got:\n%s", checkBuf.String())
	}

	// Apply repairs drift.
	var applyBuf bytes.Buffer
	if err := runSyncCommand([]string{"--profiles-only"}, dataDir, home, &applyBuf); err != nil {
		t.Fatalf("apply failed: %v\nout=%s", err, applyBuf.String())
	}
	if !strings.Contains(applyBuf.String(), "LINKED") {
		t.Fatalf("expected LINKED line in output, got:\n%s", applyBuf.String())
	}

	// --check --json reports 0 drift and valid JSON.
	var jsonBuf bytes.Buffer
	if err := runSyncCommand([]string{"--check", "--json", "--profiles-only"}, dataDir, home, &jsonBuf); err != nil {
		t.Fatalf("recheck --json failed: %v\nout=%s", err, jsonBuf.String())
	}
	var res profilesync.Result
	if err := json.Unmarshal(jsonBuf.Bytes(), &res); err != nil {
		t.Fatalf("unmarshal JSON: %v\nraw=%s", err, jsonBuf.String())
	}
	if res.Drift != 0 {
		t.Fatalf("expected 0 drift, got %d", res.Drift)
	}
}
