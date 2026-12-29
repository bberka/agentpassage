package bundle

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/bberka/agentpassage/internal/hostmcp"
)

const (
	testMCPToken   = "mcp-bearer-secret-value"
	testMCPHeader  = "Bearer header-secret-value"
	testMCPEnv     = "env-secret-value"
	testMCPCommand = "/bin/mcp-test"
)

func mcpBundleForTest(t *testing.T, agents map[string][]hostmcp.Definition) *Bundle {
	t.Helper()
	files := make(map[string][]byte)
	var entries []FileEntry
	add := func(path string, data []byte) {
		files[path] = data
		entries = append(entries, testFileEntry(path, "mcp", 0o600, data))
	}
	for agent, defs := range agents {
		payload, err := json.MarshalIndent(MCPDefinitionFile{
			SchemaVersion: 1,
			Agent:         agent,
			Servers:       defs,
		}, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		payload = append(payload, '\n')
		add("mcp/"+agent+".json", payload)
	}
	b := &Bundle{
		Manifest: Manifest{
			SchemaVersion: SchemaVersion,
			CreatedAt:     fixedNow(),
			Sections:      []string{"mcp"},
			Files:         entries,
		},
		Files: files,
	}
	if err := b.Manifest.Validate(); err != nil {
		t.Fatal(err)
	}
	return b
}

func testMCPDefinitions() map[string][]hostmcp.Definition {
	return map[string][]hostmcp.Definition{
		"codex": {
			{
				Name:    "local",
				Type:    "stdio",
				Command: testMCPCommand,
				Args:    []string{"serve"},
				Env:     map[string]string{"API_TOKEN": testMCPEnv},
			},
			{
				Name:           "remote",
				Type:           "http",
				URL:            "https://mcp.example.test/mcp",
				Headers:        map[string]string{"Authorization": testMCPHeader},
				BearerTokenEnv: testMCPToken,
			},
		},
		"claude": {
			{
				Name:    "local",
				Type:    "stdio",
				Command: testMCPCommand,
				Env:     map[string]string{"API_TOKEN": testMCPEnv},
			},
		},
	}
}

func TestPlanMCPApplyIsReadOnlyAndRedactsSecrets(t *testing.T) {
	b := mcpBundleForTest(t, testMCPDefinitions())
	home := t.TempDir()
	plan, err := PlanMCPApply(b, MCPOptions{ConfigDir: home})
	if err != nil {
		t.Fatalf("PlanMCPApply: %v", err)
	}
	entries, err := os.ReadDir(home)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("PlanMCPApply modified ConfigDir: %v", entries)
	}
	if len(plan.Targets) != 2 {
		t.Fatalf("targets = %d, want 2", len(plan.Targets))
	}
	var text strings.Builder
	text.WriteString(strings.Join(plan.Lines(true), "\n"))
	text.WriteString("\n")
	text.WriteString(strings.Join(plan.Notes, "\n"))
	for _, target := range plan.Targets {
		text.WriteString("\n" + target.Agent + " " + target.LogicalPath + " " + target.Destination + " " + target.Backup + " " + target.Note)
		for _, s := range target.Servers {
			text.WriteString("\n" + s.Name + " " + string(s.Action))
		}
	}
	out := text.String()
	for _, secret := range []string{testMCPToken, testMCPHeader, testMCPEnv, "header-secret-value", "env-secret-value"} {
		if strings.Contains(out, secret) {
			t.Fatalf("MCP plan leaked secret %q:\n%s", secret, out)
		}
	}
	for _, want := range []string{"codex", filepath.Join(home, ".codex", "config.toml"), "local", "remote", "claude", filepath.Join(home, ".claude.json")} {
		if !strings.Contains(out, want) {
			t.Errorf("MCP plan missing %q:\n%s", want, out)
		}
	}
	// Health check on every string field of the plan.
	var fields []string
	for _, target := range plan.Targets {
		fields = append(fields, target.Agent, target.LogicalPath, target.Destination, target.Backup, target.Note)
		for _, s := range target.Servers {
			fields = append(fields, s.Name, string(s.Action))
		}
	}
	joined := strings.Join(fields, "\n")
	if !SecretFree(joined, b) {
		t.Fatalf("plan fields contain a secret value: %q", joined)
	}
}

func TestApplyMCPApplyCreatesUpdatesPreservesBacksUp(t *testing.T) {
	b := mcpBundleForTest(t, testMCPDefinitions())
	home := t.TempDir()
	// Existing codex config with unrelated keys and an existing server.
	existing := `model = "gpt-test"

[mcp_servers.keep]
command = "/bin/keep"
`
	writeInventoryFile(t, home, ".codex/config.toml", existing)

	plan, err := PlanMCPApply(b, MCPOptions{ConfigDir: home, Conflict: ConflictOverwrite})
	if err != nil {
		t.Fatalf("PlanMCPApply: %v", err)
	}
	if !plan.HasBackups() {
		t.Fatal("existing MCP target should plan a backup")
	}
	if plan.Added() != 3 || plan.Updated() != 0 {
		t.Fatalf("plan counts = added %d updated %d, want 3 and 0", plan.Added(), plan.Updated())
	}
	res, err := ApplyMCPApply(b, plan, MCPOptions{ConfigDir: home, Conflict: ConflictOverwrite})
	if err != nil {
		t.Fatalf("ApplyMCPApply: %v", err)
	}
	if res.FilesChanged != 2 || res.ServersAdded != 3 || res.ServersUpdated != 0 {
		t.Fatalf("MCP result = %+v", res)
	}
	if len(res.Backups) != 1 || res.Backups[0] != filepath.Join(home, ".codex", "config.toml.apx.bak") {
		t.Fatalf("backups = %v", res.Backups)
	}
	bak, err := os.ReadFile(filepath.Join(home, ".codex", "config.toml.apx.bak"))
	if err != nil {
		t.Fatal(err)
	}
	if string(bak) != existing {
		t.Fatalf("backup = %q, want %q", bak, existing)
	}
	codex, err := os.ReadFile(filepath.Join(home, ".codex", "config.toml"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`model = "gpt-test"`, "[mcp_servers.keep]", "[mcp_servers.local]", "[mcp_servers.remote]", testMCPCommand, testMCPEnv, "https://mcp.example.test/mcp", testMCPHeader, testMCPToken} {
		if !strings.Contains(string(codex), want) {
			t.Errorf("codex config missing %q:\n%s", want, codex)
		}
	}
	claude, err := os.ReadFile(filepath.Join(home, ".claude.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(claude), testMCPCommand) {
		t.Errorf("claude config missing server:\n%s", claude)
	}
	if runtime.GOOS != "windows" {
		for _, p := range []string{
			filepath.Join(home, ".codex", "config.toml"),
			filepath.Join(home, ".claude.json"),
			filepath.Join(home, ".codex", "config.toml.apx.bak"),
		} {
			info, err := os.Stat(p)
			if err != nil {
				t.Fatal(err)
			}
			if perm := info.Mode().Perm(); perm != 0o600 {
				t.Errorf("%s mode = %#o, want 0600", p, perm)
			}
		}
	}

	// A second overwrite keeps both backups by numbering the new one.
	plan2, err := PlanMCPApply(b, MCPOptions{ConfigDir: home, Conflict: ConflictOverwrite})
	if err != nil {
		t.Fatalf("PlanMCPApply second: %v", err)
	}
	if plan2.Targets[0].Backup == res.Backups[0] {
		t.Fatalf("second backup reused %s", plan2.Targets[0].Backup)
	}
	res2, err := ApplyMCPApply(b, plan2, MCPOptions{ConfigDir: home, Conflict: ConflictOverwrite})
	if err != nil {
		t.Fatalf("ApplyMCPApply second: %v", err)
	}
	if len(res2.Backups) != 2 {
		t.Fatalf("second backups = %v, want 2", res2.Backups)
	}
	if res2.ServersUpdated != 3 || res2.ServersAdded != 0 {
		t.Fatalf("second result = %+v, want 3 updated", res2)
	}
}

func TestMCPConflictModes(t *testing.T) {
	b := mcpBundleForTest(t, testMCPDefinitions())

	t.Run("skip keeps existing", func(t *testing.T) {
		home := t.TempDir()
		writeInventoryFile(t, home, ".codex/config.toml", "model = \"keep\"\n")
		plan, err := PlanMCPApply(b, MCPOptions{ConfigDir: home, Conflict: ConflictSkip})
		if err != nil {
			t.Fatal(err)
		}
		codex := mcpTargetPlan(plan, "codex")
		if codex == nil || codex.Action != ActionSkip {
			t.Fatalf("codex target = %+v, want skip", codex)
		}
		if _, err := ApplyMCPApply(b, plan, MCPOptions{ConfigDir: home, Conflict: ConflictSkip}); err != nil {
			t.Fatal(err)
		}
		got, err := os.ReadFile(filepath.Join(home, ".codex", "config.toml"))
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != "model = \"keep\"\n" {
			t.Fatalf("existing changed: %q", got)
		}
	})
	t.Run("fail leaves files alone", func(t *testing.T) {
		home := t.TempDir()
		writeInventoryFile(t, home, ".codex/config.toml", "model = \"keep\"\n")
		plan, err := PlanMCPApply(b, MCPOptions{ConfigDir: home, Conflict: ConflictFail})
		if err != nil {
			t.Fatal(err)
		}
		if plan.Conflicts() != 1 || mcpTargetPlan(plan, "codex").Action != ActionConflict {
			t.Fatalf("conflicts = %d, want 1 and codex conflict", plan.Conflicts())
		}
		if _, err := ApplyMCPApply(b, plan, MCPOptions{ConfigDir: home, Conflict: ConflictFail}); !errors.Is(err, ErrImportConflict) {
			t.Fatalf("error = %v, want ErrImportConflict", err)
		}
		if _, err := os.Stat(filepath.Join(home, ".claude.json")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("fail mode created .claude.json: %v", err)
		}
	})
}

func mcpTargetPlan(plan *MCPPlan, agent string) *MCPTargetPlan {
	for i := range plan.Targets {
		if plan.Targets[i].Agent == agent {
			return &plan.Targets[i]
		}
	}
	return nil
}

func TestMCPApplyRejectsSymlinkTargetsAndTraversal(t *testing.T) {
	b := mcpBundleForTest(t, map[string][]hostmcp.Definition{
		"cursor": {{Name: "local", Type: "stdio", Command: testMCPCommand}},
	})

	external := filepath.Join(t.TempDir(), "external.json")
	if err := os.WriteFile(external, []byte(`{"keep":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	makeSymlink(t, external, filepath.Join(home, ".cursor"))
	opts := MCPOptions{ConfigDir: home, Conflict: ConflictOverwrite}
	if _, err := PlanMCPApply(b, opts); !errors.Is(err, ErrUnsafeImportTarget) {
		t.Fatalf("PlanMCPApply symlink error = %v, want ErrUnsafeImportTarget", err)
	}
	if got, _ := os.ReadFile(external); string(got) != `{"keep":true}` {
		t.Fatalf("symlink target changed: %q", got)
	}

	// Symlink introduced between plan and apply.
	applyHome := t.TempDir()
	plan, err := PlanMCPApply(b, MCPOptions{ConfigDir: applyHome, Conflict: ConflictOverwrite})
	if err != nil {
		t.Fatal(err)
	}
	makeSymlink(t, t.TempDir(), filepath.Join(applyHome, ".cursor"))
	if _, err := ApplyMCPApply(b, plan, MCPOptions{ConfigDir: applyHome, Conflict: ConflictOverwrite}); !errors.Is(err, ErrUnsafeImportTarget) {
		t.Fatalf("ApplyMCPApply symlink error = %v, want ErrUnsafeImportTarget", err)
	}

	// A tampered plan destination outside ConfigDir is rejected.
	badPlan := &MCPPlan{Targets: []MCPTargetPlan{{
		Agent:       "cursor",
		LogicalPath: "mcp/cursor.json",
		RelPath:     ".cursor/mcp.json",
		Destination: filepath.Join(t.TempDir(), "escape.json"),
		Action:      ActionCreate,
	}}}
	if _, err := ApplyMCPApply(b, badPlan, MCPOptions{ConfigDir: applyHome}); !errors.Is(err, ErrInvalidBundle) {
		t.Fatalf("tampered destination error = %v, want ErrInvalidBundle", err)
	}
	// Explicit traversal path is rejected.
	if _, err := mapMCPTarget(applyHome, "../escape.json", "cursor"); err == nil {
		t.Fatal("mapMCPTarget accepted traversal")
	}
}

func TestMCPApplyRejectsInvalidDefinitionPayload(t *testing.T) {
	b := mcpBundleForTest(t, map[string][]hostmcp.Definition{
		"cursor": {{Name: "local", Type: "stdio", Command: testMCPCommand}},
	})
	b.Files["mcp/cursor.json"] = []byte(`{"schema_version":1,"agent":"cursor","servers":[{"name":"../bad","command":"/bin/x"}]}`)
	b.Manifest.Files[0] = testFileEntry("mcp/cursor.json", "mcp", 0o600, b.Files["mcp/cursor.json"])
	if _, err := PlanMCPApply(b, MCPOptions{ConfigDir: t.TempDir()}); !errors.Is(err, ErrInvalidBundle) {
		t.Fatalf("bad server name error = %v, want ErrInvalidBundle", err)
	}
}
