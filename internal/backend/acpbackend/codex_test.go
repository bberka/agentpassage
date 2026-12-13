package acpbackend

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/bberka/agentpassage/internal/config"
)

func TestCodexCLIEnv(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	t.Setenv("CODEX_PATH", "")
	var acct config.AccountConfig
	if got := codexCLIEnv(acct, nil); len(got) != 0 {
		t.Fatal("lost bundled fallback")
	}
	name := "codex"
	if runtime.GOOS == "windows" {
		name += ".cmd"
	}
	if err := os.WriteFile(filepath.Join(dir, name), nil, 0755); err != nil {
		t.Fatal(err)
	}
	if got := codexCLIEnv(acct, []string{"CODEX_HOME=isolated"}); len(got) != 2 || got[0] != "CODEX_HOME=isolated" || got[1] != "CODEX_PATH="+filepath.Join(dir, name) {
		t.Fatal(got)
	}
	if got := codexCLIEnv(acct, []string{"CODEX_PATH=custom"}); len(got) != 1 || got[0] != "CODEX_PATH=custom" {
		t.Fatal(got)
	}
	for _, a := range []config.AccountConfig{{Sandbox: "strict"}, {CustomCommand: []string{"custom"}}} {
		if got := codexCLIEnv(a, nil); len(got) != 0 {
			t.Fatal(got)
		}
	}
	t.Setenv("CODEX_PATH", "custom")
	if got := codexCLIEnv(acct, nil); len(got) != 0 {
		t.Fatal(got)
	}
}

func TestCodexModeEnv(t *testing.T) {
	t.Setenv("INITIAL_AGENT_MODE", "")

	autoAcct := config.AccountConfig{PermissionMode: config.PermAutoApprove, PermissionModeExplicit: true}
	got := codexModeEnv(autoAcct, []string{"CODEX_HOME=isolated"})
	if len(got) != 2 || got[0] != "CODEX_HOME=isolated" || got[1] != "INITIAL_AGENT_MODE=agent-full-access" {
		t.Fatalf("explicit auto-approve env = %v, want INITIAL_AGENT_MODE=agent-full-access", got)
	}

	// Host-owned (non-explicit) auto-approve default must NOT force full-access at worker spawn.
	defaultAcct := config.AccountConfig{PermissionMode: config.PermAutoApprove, PermissionModeExplicit: false}
	if got := codexModeEnv(defaultAcct, []string{"CODEX_HOME=isolated"}); len(got) != 1 || got[0] != "CODEX_HOME=isolated" {
		t.Fatalf("host-owned default env = %v, want no INITIAL_AGENT_MODE", got)
	}

	// Respect explicit custom env override.
	if got := codexModeEnv(autoAcct, []string{"INITIAL_AGENT_MODE=read-only"}); len(got) != 1 || got[0] != "INITIAL_AGENT_MODE=read-only" {
		t.Fatalf("custom env override = %v", got)
	}

	// Non-auto-approve accounts do not get forced into full access.
	for _, mode := range []string{"", config.PermAsk, config.PermDeny} {
		if got := codexModeEnv(config.AccountConfig{PermissionMode: mode}, nil); len(got) != 0 {
			t.Fatalf("permission_mode=%q got %v, want empty", mode, got)
		}
	}

	// Respect host environment override.
	t.Setenv("INITIAL_AGENT_MODE", "workspace-write")
	if got := codexModeEnv(autoAcct, nil); len(got) != 0 {
		t.Fatalf("host env override got %v, want empty", got)
	}
}

func TestResolveUpstreamModeForCodex(t *testing.T) {
	codexSess := &acpSession{
		currentMode:    "agent",
		availableModes: []string{"read-only", "workspace-write", "agent", "agent-full-access"},
	}

	cases := []struct {
		name     string
		sess     *acpSession
		acpMode  string
		permMode string
		want     string
	}{
		{"bypassPermissions maps to agent-full-access", codexSess, "bypassPermissions", config.PermAutoApprove, "agent-full-access"},
		{"auto maps to agent-full-access", codexSess, "auto", config.PermAutoApprove, "agent-full-access"},
		{"acceptEdits maps to workspace-write", codexSess, "acceptEdits", config.PermAutoApprove, "workspace-write"},
		{"default maps to workspace-write", codexSess, "default", config.PermAsk, "workspace-write"},
		{"plan maps to read-only", codexSess, "plan", config.PermDeny, "read-only"},
		{"no host mode + auto-approve upgrades agent to agent-full-access", codexSess, "", config.PermAutoApprove, "agent-full-access"},
		{"no host mode + ask keeps agent", codexSess, "", config.PermAsk, ""},
		{"no host mode + deny keeps agent", codexSess, "", config.PermDeny, ""},
		{"no availableModes passes through verbatim", &acpSession{currentMode: "default"}, "bypassPermissions", config.PermAutoApprove, "bypassPermissions"},
		{"exact match preserved", &acpSession{availableModes: []string{"default", "bypassPermissions"}}, "bypassPermissions", config.PermAutoApprove, "bypassPermissions"},
		{"yolo matched for bypassPermissions", &acpSession{availableModes: []string{"ask", "auto_edit", "yolo"}}, "bypassPermissions", config.PermAutoApprove, "yolo"},
		{"auto_edit matched for acceptEdits", &acpSession{availableModes: []string{"ask", "auto_edit", "yolo"}}, "acceptEdits", config.PermAsk, "auto_edit"},
		{"ask matched for default", &acpSession{availableModes: []string{"ask", "auto_edit", "yolo"}}, "default", config.PermAsk, "ask"},
		{"host-owned ask switches away from yolo default", &acpSession{currentMode: "yolo", availableModes: []string{"ask", "yolo"}}, "", config.PermAsk, "ask"},
	}
	for _, tc := range cases {
		if got := resolveUpstreamMode(tc.sess, tc.acpMode, tc.permMode); got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestBuildSessionCollectsAvailableModes(t *testing.T) {
	w := &worker{}
	res := sessionNewResult{
		SessionID: "s1",
		ConfigOptions: []configOption{
			{
				ID:           "mode",
				Category:     "mode",
				CurrentValue: "agent",
				Options: []configOptionValue{
					{
						Options: []configOptionValue{
							{Value: "read-only", Name: "Read-only"},
							{Value: "workspace-write", Name: "Workspace access"},
							{Value: "agent", Name: "Auto review"},
							{Value: "agent-full-access", Name: "Full access"},
						},
					},
				},
			},
		},
	}
	sess := w.buildSession("s1", "/tmp", res)
	if sess.modeConfigID != "mode" || sess.currentMode != "agent" {
		t.Fatalf("modeConfigID=%q currentMode=%q", sess.modeConfigID, sess.currentMode)
	}
	if got := resolveUpstreamMode(sess, "", config.PermAutoApprove); got != "agent-full-access" {
		t.Fatalf("resolveUpstreamMode = %q, want agent-full-access", got)
	}
}
