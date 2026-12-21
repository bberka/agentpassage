package main

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"github.com/bberka/agentpassage/internal/selfupdate"
	"github.com/bberka/agentpassage/internal/service"
)

type updateTestHarness struct {
	stdout         bytes.Buffer
	deps           updateDeps
	fetched        bool
	built          bool
	replaced       bool
	restarted      bool
	terminatedPIDs []int
	updatedTools   []string
	failToolID     string
}

func newUpdateTestHarness(stdin string) *updateTestHarness {
	h := &updateTestHarness{}
	h.deps = updateDeps{
		stdout:         &h.stdout,
		stdin:          strings.NewReader(stdin),
		currentVersion: "0.1.0 (e267ab1)",
		currentCommit:  "e267ab1",
		selfPID:        9999,
		resolveExe:     func() (string, error) { return "/usr/local/bin/apx", nil },
		checkLatest: func(ctx context.Context, repo, branch string) (selfupdate.CommitInfo, error) {
			return selfupdate.CommitInfo{
				SHA:      "ee537c4891234567890abcdef1234567890abcde",
				ShortSHA: "ee537c4",
				Subject:  "Omit disabled models from management usage",
			}, nil
		},
		fetchSource: func(ctx context.Context, repo, branch, destDir string) (string, error) {
			h.fetched = true
			return "ee537c4", nil
		},
		buildBinary: func(ctx context.Context, srcDir, outPath, commit string) error {
			h.built = true
			return nil
		},
		verifyBinary: func(ctx context.Context, binPath string) (string, error) {
			return "AgentPassage (apx) 0.1.0 (ee537c4)", nil
		},
		replaceBinary: func(newBinPath, targetPath string) error {
			h.replaced = true
			return nil
		},
		serviceStatus: func() service.StatusInfo {
			return service.StatusInfo{Installed: true, Running: true}
		},
		serviceRestart: func() error {
			h.restarted = true
			return nil
		},
		waitServiceReady: func(ctx context.Context, commit string) bool {
			return true
		},
		findOldProcesses: func(targetPath string, replacedAt time.Time, selfPID int) ([]selfupdate.ProcessInfo, error) {
			return []selfupdate.ProcessInfo{
				{PID: 1234, Kind: "acp", Command: "apx acp"},
				{PID: 5678, Kind: "tui", Command: "apx"},
			}, nil
		},
		terminateProcess: func(pid int) error {
			h.terminatedPIDs = append(h.terminatedPIDs, pid)
			return nil
		},
		discoverTools: func(includeRegistry bool) ([]selfupdate.ToolTarget, error) {
			var out []selfupdate.ToolTarget
			if includeRegistry {
				out = append(out, selfupdate.ToolTarget{
					ID:         "registry",
					Name:       "ACP Agent Registry",
					Kind:       selfupdate.ToolKindRegistry,
					Method:     "sync official registry.json",
					IsRegistry: true,
				})
			}
			out = append(out,
				selfupdate.ToolTarget{
					ID:      "agy",
					Name:    "Google Antigravity CLI",
					Kind:    selfupdate.ToolKindCLI,
					Method:  "agy update",
					Command: []string{"agy", "update"},
				},
				selfupdate.ToolTarget{
					ID:      "claude-cli",
					Name:    "Claude Code CLI",
					Kind:    selfupdate.ToolKindCLI,
					Method:  "claude update",
					Command: []string{"claude", "update"},
				},
			)
			return out, nil
		},
		runToolUpdate: func(ctx context.Context, target selfupdate.ToolTarget, logFn func(string)) error {
			h.updatedTools = append(h.updatedTools, target.ID)
			if h.failToolID != "" && target.ID == h.failToolID {
				return context.DeadlineExceeded
			}
			if logFn != nil {
				logFn("ok " + target.ID)
			}
			return nil
		},
		now: func() time.Time {
			return time.Date(2026, 12, 9, 15, 0, 0, 0, time.UTC)
		},
	}
	return h
}

func TestRunUpdateAlreadyUpToDate(t *testing.T) {
	h := newUpdateTestHarness("")
	h.deps.currentCommit = "ee537c4"
	h.deps.currentVersion = "0.1.0 (ee537c4)"

	if err := runUpdate(nil, h.deps); err != nil {
		t.Fatalf("runUpdate: %v", err)
	}
	if h.fetched || h.replaced {
		t.Fatal("should not fetch or replace when already up to date")
	}
	if !strings.Contains(h.stdout.String(), "already up to date") {
		t.Errorf("unexpected output:\n%s", h.stdout.String())
	}
}

func TestRunUpdateCheckOnly(t *testing.T) {
	h := newUpdateTestHarness("")
	if err := runUpdate([]string{"--check"}, h.deps); err != nil {
		t.Fatalf("runUpdate --check: %v", err)
	}
	if h.fetched || h.replaced || h.restarted {
		t.Fatal("--check must not modify anything")
	}
	if !strings.Contains(h.stdout.String(), "Update available") {
		t.Errorf("expected update available message:\n%s", h.stdout.String())
	}
}

func TestRunUpdateDeclineInstall(t *testing.T) {
	h := newUpdateTestHarness("n\n")
	if err := runUpdate(nil, h.deps); err != nil {
		t.Fatalf("runUpdate: %v", err)
	}
	if h.fetched || h.replaced || h.restarted {
		t.Fatal("declining install should not fetch, replace, or restart")
	}
	if !strings.Contains(h.stdout.String(), "Update cancelled.") {
		t.Errorf("expected cancelled message:\n%s", h.stdout.String())
	}
}

func TestRunUpdateInteractiveRestartAndCloseOld(t *testing.T) {
	// Confirm install (y), confirm restart (y), close all old processes (c).
	h := newUpdateTestHarness("y\ny\nc\n")
	if err := runUpdate(nil, h.deps); err != nil {
		t.Fatalf("runUpdate: %v", err)
	}
	if !h.fetched || !h.built || !h.replaced || !h.restarted {
		t.Fatalf("expected fetch/build/replace/restart, got fetched=%v built=%v replaced=%v restarted=%v",
			h.fetched, h.built, h.replaced, h.restarted)
	}
	if len(h.terminatedPIDs) != 2 || h.terminatedPIDs[0] != 1234 || h.terminatedPIDs[1] != 5678 {
		t.Fatalf("terminatedPIDs = %v, want [1234 5678]", h.terminatedPIDs)
	}
	out := h.stdout.String()
	if !strings.Contains(out, "Restarted apx service (serving ee537c4).") {
		t.Errorf("missing restart confirmation in output:\n%s", out)
	}
	if !strings.Contains(out, "Closed 2/2 old apx process(es).") {
		t.Errorf("missing close summary in output:\n%s", out)
	}
}

func TestRunUpdateInteractiveDeclineRestartAndKeepOld(t *testing.T) {
	// Confirm install (y), decline restart (n), keep old processes (k).
	h := newUpdateTestHarness("y\nn\nk\n")
	if err := runUpdate(nil, h.deps); err != nil {
		t.Fatalf("runUpdate: %v", err)
	}
	if !h.replaced {
		t.Fatal("expected binary to be replaced")
	}
	if h.restarted {
		t.Fatal("service should not restart when declined")
	}
	if len(h.terminatedPIDs) != 0 {
		t.Fatalf("old processes should be kept, got terminated=%v", h.terminatedPIDs)
	}
	out := h.stdout.String()
	if !strings.Contains(out, "Service not restarted") {
		t.Errorf("expected service not restarted message:\n%s", out)
	}
	if !strings.Contains(out, "Keeping old apx processes running.") {
		t.Errorf("expected keep message:\n%s", out)
	}
}

func TestRunUpdateYesRestartsServiceAndKeepsOldProcesses(t *testing.T) {
	h := newUpdateTestHarness("")
	if err := runUpdate([]string{"--yes"}, h.deps); err != nil {
		t.Fatalf("runUpdate --yes: %v", err)
	}
	if !h.replaced || !h.restarted {
		t.Fatalf("expected replace and restart with --yes, got replaced=%v restarted=%v", h.replaced, h.restarted)
	}
	if len(h.terminatedPIDs) != 0 {
		t.Fatalf("--yes alone should not kill old host-owned processes, got %v", h.terminatedPIDs)
	}
}

func TestRunUpdateCloseOldAndNoRestartFlags(t *testing.T) {
	h := newUpdateTestHarness("")
	if err := runUpdate([]string{"--yes", "--no-restart", "--close-old"}, h.deps); err != nil {
		t.Fatalf("runUpdate: %v", err)
	}
	if !h.replaced {
		t.Fatal("expected replace")
	}
	if h.restarted {
		t.Fatal("expected --no-restart to skip service restart")
	}
	if len(h.terminatedPIDs) != 2 {
		t.Fatalf("expected --close-old to terminate 2 processes, got %v", h.terminatedPIDs)
	}
}

func TestRunUpdateForceReinstallsSameCommit(t *testing.T) {
	h := newUpdateTestHarness("")
	h.deps.currentCommit = "ee537c4"
	if err := runUpdate([]string{"--force", "--yes", "--keep-old"}, h.deps); err != nil {
		t.Fatalf("runUpdate --force: %v", err)
	}
	if !h.replaced {
		t.Fatal("expected --force to reinstall even on same commit")
	}
}

func TestRunUpdateConflictingFlags(t *testing.T) {
	h := newUpdateTestHarness("")
	if err := runUpdate([]string{"--restart", "--no-restart"}, h.deps); err == nil {
		t.Fatal("expected error for --restart + --no-restart")
	}
	if err := runUpdate([]string{"--close-old", "--keep-old"}, h.deps); err == nil {
		t.Fatal("expected error for --close-old + --keep-old")
	}
	if err := runUpdate([]string{"--all", "--tools"}, h.deps); err == nil {
		t.Fatal("expected error for --all + --tools")
	}
}

func TestRunUpdateAllUpdatesApxAndTools(t *testing.T) {
	h := newUpdateTestHarness("")
	if err := runUpdate([]string{"all", "--yes"}, h.deps); err != nil {
		t.Fatalf("runUpdate all --yes: %v", err)
	}
	if !h.replaced || !h.restarted {
		t.Fatalf("expected apx replace and restart, got replaced=%v restarted=%v", h.replaced, h.restarted)
	}
	wantTools := []string{"registry", "agy", "claude-cli"}
	if strings.Join(h.updatedTools, ",") != strings.Join(wantTools, ",") {
		t.Fatalf("updatedTools = %v, want %v", h.updatedTools, wantTools)
	}
	if !strings.Contains(h.stdout.String(), "Updated 3/3 tool(s).") {
		t.Errorf("missing summary in output:\n%s", h.stdout.String())
	}
}

func TestRunUpdateToolsOnlyWithFilter(t *testing.T) {
	h := newUpdateTestHarness("")
	if err := runUpdate([]string{"tools", "--yes", "--no-registry", "agy"}, h.deps); err != nil {
		t.Fatalf("runUpdate tools: %v", err)
	}
	if h.fetched || h.replaced {
		t.Fatal("tools mode must not rebuild apx")
	}
	if len(h.updatedTools) != 1 || h.updatedTools[0] != "agy" {
		t.Fatalf("updatedTools = %v, want [agy]", h.updatedTools)
	}
}

func TestRunUpdateToolsCheckOnlyDoesNotRun(t *testing.T) {
	h := newUpdateTestHarness("")
	if err := runUpdate([]string{"--all", "--check"}, h.deps); err != nil {
		t.Fatalf("runUpdate --all --check: %v", err)
	}
	if h.fetched || h.replaced || len(h.updatedTools) != 0 {
		t.Fatalf("--check must not modify anything, updatedTools=%v", h.updatedTools)
	}
	out := h.stdout.String()
	if !strings.Contains(out, "Installed CLIs & tools (3):") {
		t.Errorf("expected tool list in output:\n%s", out)
	}
}

func TestRunUpdateToolsContinuesAfterFailure(t *testing.T) {
	h := newUpdateTestHarness("")
	h.failToolID = "agy"
	err := runUpdate([]string{"tools", "--yes"}, h.deps)
	if err == nil {
		t.Fatal("expected error when a tool update fails")
	}
	if len(h.updatedTools) != 3 {
		t.Fatalf("expected all 3 tools attempted despite failure, got %v", h.updatedTools)
	}
	if !strings.Contains(h.stdout.String(), "Updated 2/3 tool(s).") {
		t.Errorf("expected partial success summary:\n%s", h.stdout.String())
	}
}
