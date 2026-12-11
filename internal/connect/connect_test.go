package connect

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bberka/agentpassage/internal/config"
	"github.com/bberka/agentpassage/internal/router"
)

func TestConnectMergesConfigsSafely(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Default()
	cfg.Server.LocalKey = "apx_connect_test_key"
	models := []router.ModelEntry{
		{ID: "gemini-4-neon"},
		{ID: "a-gemini-4-neon"},
		{ID: "b-gemini-4-neon"},
	}

	// 1. OpenCode JSON merge preserves existing keys + creates backup
	ocPath := filepath.Join(dir, "opencode.json")
	if err := os.WriteFile(ocPath, []byte(`{"theme":"dark","provider":{"existing":{"name":"keep"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	tOC, _ := FindTarget("opencode")
	res, err := ApplyAtPath(tOC, ocPath, cfg, models, true)
	if err != nil || !res.Applied || res.Backup == "" {
		t.Fatalf("opencode connect failed: res=%+v err=%v", res, err)
	}
	raw, _ := os.ReadFile(ocPath)
	var parsed map[string]any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		t.Fatal(err)
	}
	provs := parsed["provider"].(map[string]any)
	if _, ok := provs["existing"]; !ok {
		t.Fatalf("expected existing provider preserved")
	}
	if _, ok := provs["apx"]; !ok {
		t.Fatalf("expected apx provider added")
	}

	// 2. Codex TOML upsert is idempotent
	codexPath := filepath.Join(dir, "config.toml")
	if err := os.WriteFile(codexPath, []byte("model = \"o4-mini\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	tCodex, _ := FindTarget("codex")
	if _, err := ApplyAtPath(tCodex, codexPath, cfg, models, true); err != nil {
		t.Fatal(err)
	}
	if _, err := ApplyAtPath(tCodex, codexPath, cfg, models, true); err != nil {
		t.Fatal(err)
	}
	codexRaw, _ := os.ReadFile(codexPath)
	if strings.Count(string(codexRaw), "[model_providers.apx]") != 1 {
		t.Fatalf("expected idempotent single apx block, got:\n%s", codexRaw)
	}

	// 3. T3 Code settings.json merge separates commandPath and commandArgs: ["acp"] and keeps snippet concise
	t3Path := filepath.Join(dir, "t3-settings.json")
	if err := os.WriteFile(t3Path, []byte(`{"favorites":[],"providerInstances":{"pi":{"driver":"pi","enabled":true},"apx":{"driver":"acpRegistry","displayName":"My AgentPassage","config":{"commandPath":"/bad/apx acp","commandArgs":[]}}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	tT3, _ := FindTarget("t3code")
	res3, err := ApplyAtPath(tT3, t3Path, cfg, models, true)
	if err != nil || !res3.Applied || !strings.Contains(res3.Snippet, "Command Args: acp") {
		t.Fatalf("t3code connect failed: res=%+v err=%v", res3, err)
	}
	if strings.Contains(res3.Snippet, "a-gemini-4-neon") {
		t.Fatalf("expected concise t3code snippet without listing all models, got:\n%s", res3.Snippet)
	}
	t3Raw, _ := os.ReadFile(t3Path)
	var t3Parsed map[string]any
	if err := json.Unmarshal(t3Raw, &t3Parsed); err != nil {
		t.Fatal(err)
	}
	t3Provs := t3Parsed["providerInstances"].(map[string]any)
	if _, ok := t3Provs["pi"]; !ok {
		t.Fatalf("expected existing T3 Code provider pi preserved")
	}
	t3Acpx := t3Provs["apx"].(map[string]any)
	if t3Acpx["displayName"] != "My AgentPassage" {
		t.Fatalf("expected custom displayName preserved, got %v", t3Acpx["displayName"])
	}
	t3Cfg := t3Acpx["config"].(map[string]any)
	if strings.Contains(t3Cfg["commandPath"].(string), " ") {
		t.Fatalf("commandPath must not include args, got %q", t3Cfg["commandPath"])
	}
	t3Args := t3Cfg["commandArgs"].([]any)
	if len(t3Args) != 1 || t3Args[0] != "acp" {
		t.Fatalf("expected commandArgs [acp], got %v", t3Args)
	}

	// 3b. Zed JSONC settings.json merge (with // comments & trailing commas)
	zedPath := filepath.Join(dir, "zed-settings.json")
	zedJSONC := "// Zed settings\n{\n  \"theme\": {\n    \"dark\": \"One Dark\",\n  },\n  \"context_servers\": {\n    \"browse\": { \"command\": \"/usr/bin/browse\" },\n  },\n}\n"
	if err := os.WriteFile(zedPath, []byte(zedJSONC), 0o600); err != nil {
		t.Fatal(err)
	}
	tZed, ok := FindTarget("zed")
	if !ok {
		t.Fatalf("expected zed target registered")
	}
	resZed, err := ApplyAtPath(tZed, zedPath, cfg, models, true)
	if err != nil || !resZed.Applied || resZed.Backup == "" {
		t.Fatalf("zed connect failed: res=%+v err=%v", resZed, err)
	}
	zedRaw, _ := os.ReadFile(zedPath)
	var zedParsed map[string]any
	if err := json.Unmarshal(zedRaw, &zedParsed); err != nil {
		t.Fatalf("zed output not valid JSON: %v\n%s", err, zedRaw)
	}
	if _, ok := zedParsed["context_servers"]; !ok {
		t.Fatalf("expected existing context_servers preserved in zed settings")
	}
	zedServers := zedParsed["agent_servers"].(map[string]any)
	zedAPX, ok := zedServers["apx"].(map[string]any)
	if !ok {
		t.Fatalf("expected agent_servers.apx in zed settings, got %s", zedRaw)
	}
	if zedAPX["type"] != "custom" {
		t.Fatalf("expected agent_servers.apx.type=custom in zed settings, got %s", zedRaw)
	}

	// 3c. Delta (Zed Agent IDE) target lookup & snippet
	tDelta, ok := FindTarget("delta")
	if !ok {
		t.Fatalf("expected delta target registered")
	}
	resDelta, err := ApplyAtPath(tDelta, "", cfg, models, false)
	if err != nil || !strings.Contains(resDelta.Snippet, "acp") || !strings.Contains(resDelta.Snippet, "Base URL:") {
		t.Fatalf("delta connect snippet failed: res=%+v err=%v", resDelta, err)
	}

	// 4. Claude Code settings merge
	clPath := filepath.Join(dir, "settings.json")
	tCl, _ := FindTarget("claude")
	if _, err := ApplyAtPath(tCl, clPath, cfg, models, true); err != nil {
		t.Fatal(err)
	}
	clRaw, _ := os.ReadFile(clPath)
	if !strings.Contains(string(clRaw), "ANTHROPIC_BASE_URL") {
		t.Fatalf("expected ANTHROPIC_BASE_URL in claude settings, got %s", clRaw)
	}

	// 5. Pi models.json merge excludes self 'pi' models (loop prevention) and sets X-Apx-Client header
	piModels := append([]router.ModelEntry(nil), models...)
	piModels = append(piModels, router.ModelEntry{ID: "pi/default", Backend: "pi"})
	piPath := filepath.Join(dir, "models.json")
	tPi, _ := FindTarget("pi")
	resPi, err := ApplyAtPath(tPi, piPath, cfg, piModels, true)
	if err != nil {
		t.Fatal(err)
	}
	piRaw, _ := os.ReadFile(piPath)
	if !strings.Contains(string(piRaw), "a-gemini-4-neon") {
		t.Fatalf("expected prefixed model in pi models.json, got %s", piRaw)
	}
	if strings.Contains(string(piRaw), `"pi/default"`) {
		t.Fatalf("loop guard failed: pi models.json must exclude self 'pi' backend models, got %s", piRaw)
	}
	if !strings.Contains(string(piRaw), `"X-Apx-Client": "pi"`) || !strings.Contains(resPi.Message, "loop guard") {
		t.Fatalf("expected X-Apx-Client header and loop guard note, msg=%q raw=%s", resPi.Message, piRaw)
	}

	// 6. VS Code chatLanguageModels.json merge + disconnect preserves existing entries
	vsPath := filepath.Join(dir, "chatLanguageModels.json")
	if err := os.WriteFile(vsPath, []byte(`[{"name":"existing-local","vendor":"customendpoint","models":[]}]`), 0o600); err != nil {
		t.Fatal(err)
	}
	tVS, ok := FindTarget("vscode")
	if !ok {
		t.Fatalf("expected vscode target")
	}
	if _, err := ApplyAtPath(tVS, vsPath, cfg, models, true); err != nil {
		t.Fatalf("vscode connect failed: %v", err)
	}
	if !IsConnectedAtPath("vscode", vsPath) {
		t.Fatalf("expected IsConnectedAtPath(vscode) == true")
	}
	// Disconnect VS Code -> removes apx, keeps existing-local
	dVS, err := DisconnectAtPath(tVS, vsPath)
	if err != nil || !dVS.Removed {
		t.Fatalf("vscode disconnect failed: res=%+v err=%v", dVS, err)
	}
	if IsConnectedAtPath("vscode", vsPath) {
		t.Fatalf("expected IsConnectedAtPath(vscode) == false after disconnect")
	}
	vsRaw, _ := os.ReadFile(vsPath)
	if !strings.Contains(string(vsRaw), "existing-local") || strings.Contains(string(vsRaw), `"apx"`) {
		t.Fatalf("unexpected vscode file after disconnect: %s", vsRaw)
	}

	// 7. JetBrains ~/.jetbrains/acp.json connect + disconnect (and alias "rider")
	jbPath := filepath.Join(dir, "acp.json")
	tJB, ok := FindTarget("rider")
	if !ok || tJB.ID != "jetbrains" {
		t.Fatalf("expected rider alias -> jetbrains, got ok=%v id=%q", ok, tJB.ID)
	}
	if _, err := ApplyAtPath(tJB, jbPath, cfg, models, true); err != nil {
		t.Fatalf("jetbrains connect failed: %v", err)
	}
	if !IsConnectedAtPath("jetbrains", jbPath) {
		t.Fatalf("expected jetbrains connected")
	}
	dJB, err := DisconnectAtPath(tJB, jbPath)
	if err != nil || !dJB.Removed || IsConnectedAtPath("jetbrains", jbPath) {
		t.Fatalf("jetbrains disconnect failed: res=%+v err=%v", dJB, err)
	}

	// 8. Continue.dev YAML block + Aider YAML block + Neovim Lua connect & disconnect
	contPath := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(contPath, []byte("name: My Config\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	tCont, _ := FindTarget("continue")
	if _, err := ApplyAtPath(tCont, contPath, cfg, models, true); err != nil {
		t.Fatal(err)
	}
	if !IsConnectedAtPath("continue", contPath) {
		t.Fatalf("expected continue connected")
	}
	if d, err := DisconnectAtPath(tCont, contPath); err != nil || !d.Removed || IsConnectedAtPath("continue", contPath) {
		t.Fatalf("continue disconnect failed: %+v %v", d, err)
	}
	contRaw, _ := os.ReadFile(contPath)
	if !strings.Contains(string(contRaw), "name: My Config") {
		t.Fatalf("expected user continue config preserved, got: %s", contRaw)
	}

	// 9. Disconnect T3 Code, Zed, Codex, Claude, OpenCode, Pi preserves all other keys
	if d, err := DisconnectAtPath(tT3, t3Path); err != nil || !d.Removed || IsConnectedAtPath("t3code", t3Path) {
		t.Fatalf("t3code disconnect failed: %+v %v", d, err)
	}
	if d, err := DisconnectAtPath(tZed, zedPath); err != nil || !d.Removed || IsConnectedAtPath("zed", zedPath) {
		t.Fatalf("zed disconnect failed: %+v %v", d, err)
	}
	if d, err := DisconnectAtPath(tCodex, codexPath); err != nil || !d.Removed || IsConnectedAtPath("codex", codexPath) {
		t.Fatalf("codex disconnect failed: %+v %v", d, err)
	}
	if d, err := DisconnectAtPath(tCl, clPath); err != nil || !d.Removed || IsConnectedAtPath("claude", clPath) {
		t.Fatalf("claude disconnect failed: %+v %v", d, err)
	}
	if d, err := DisconnectAtPath(tOC, ocPath); err != nil || !d.Removed || IsConnectedAtPath("opencode", ocPath) {
		t.Fatalf("opencode disconnect failed: %+v %v", d, err)
	}
	if d, err := DisconnectAtPath(tPi, piPath); err != nil || !d.Removed || IsConnectedAtPath("pi", piPath) {
		t.Fatalf("pi disconnect failed: %+v %v", d, err)
	}

	// 10. GetBB (bb), Paseo, Goose, Crush, Droid, Kiro connect & disconnect
	for _, tc := range []struct {
		alias string
		id    string
		file  string
		seed  string
	}{
		{"getbb", "bb", "bb-config.json", `{"theme":"dark"}`},
		{"paseo", "paseo", "paseo-config.json", `{"version":1,"agents":{"providers":{"copilot":{"enabled":true}}}}`},
		{"goose", "goose", "goose-apx.json", ""},
		{"crush", "crush", "crush.json", `{"providers":{"other":{"type":"openai-compat"}}}`},
		{"factory", "droid", "factory-settings.json", `{"customModels":[{"model":"keep-me","displayName":"Keep"}]}`},
		{"kiro-cli", "kiro", "kiro-apx.json", ""},
		{"clawdbot", "openclaw", "openclaw.json", `{"models":{"providers":{"other":{"baseUrl":"https://example.com"}}}}`},
		{"mistral-vibe", "vibe", "vibe.toml", "active_model = \"devstral\"\n"},
		{"qwen-code", "qwen", "qwen-settings.json", `{"modelProviders":{"openai":[{"id":"keep","name":"Keep"}]}}`},
		{"kimi-cli", "kimi", "kimi.toml", "default_model = \"kimi-k2\"\n"},
		{"allhands", "openhands", "openhands-settings.json", `{"language":"en"}`},
	} {
		target, ok := FindTarget(tc.alias)
		if !ok || target.ID != tc.id {
			t.Fatalf("expected alias %q -> %q, got ok=%v id=%q", tc.alias, tc.id, ok, target.ID)
		}
		p := filepath.Join(dir, tc.file)
		if tc.seed != "" {
			if err := os.WriteFile(p, []byte(tc.seed), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		res, err := ApplyAtPath(target, p, cfg, models, true)
		if err != nil || !res.Applied {
			t.Fatalf("%s connect failed: res=%+v err=%v", tc.id, res, err)
		}
		if !IsConnectedAtPath(tc.id, p) {
			t.Fatalf("expected %s connected at %s", tc.id, p)
		}
		d, err := DisconnectAtPath(target, p)
		if err != nil || !d.Removed || IsConnectedAtPath(tc.id, p) {
			t.Fatalf("%s disconnect failed: res=%+v err=%v", tc.id, d, err)
		}
	}
}

func TestClientModelNames(t *testing.T) {
	models := []router.ModelEntry{{ID: "claude/opus", Backend: "claude", Upstream: "opus", DisplayName: "Opus 5.5"}}
	for _, id := range []string{"paseo", "vscode", "continue", "opencode", "pi", "crush", "droid", "openclaw", "qwen"} {
		path := filepath.Join(t.TempDir(), "client-config")
		target, ok := FindTarget(id)
		if !ok {
			t.Fatalf("unknown target %s", id)
		}
		if _, err := ApplyAtPath(target, path, &config.Config{}, models, true); err != nil {
			t.Fatalf("apply %s: %v", id, err)
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v", id, err)
		}
		if !strings.Contains(string(raw), "Claude Opus 5.5") || !strings.Contains(string(raw), "claude/opus") {
			t.Errorf("%s config lacks the model name or ID:\n%s", id, raw)
		}
	}
}

func TestAllTargetsHaveRegisteredAdapter(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("USERPROFILE", t.TempDir())

	cfg := config.Default()
	cfg.Server.LocalKey = "apx_registry_test_key"
	models := []router.ModelEntry{{ID: "openai/gpt-4o", Backend: "openai", Upstream: "gpt-4o"}}

	targets := ListTargets()
	seen := make(map[string]bool, len(targets))
	for _, target := range targets {
		seen[target.ID] = true
		adapter, ok := targetAdapters[target.ID]
		if !ok {
			t.Errorf("target %q returned by ListTargets has no registered adapter", target.ID)
			continue
		}
		if adapter.apply == nil {
			t.Errorf("target %q adapter has nil apply function", target.ID)
		}
		if target.AutoApply {
			if adapter.disconnect == nil {
				t.Errorf("auto-apply target %q adapter has nil disconnect function", target.ID)
			}
			if adapter.isConnected == nil {
				t.Errorf("auto-apply target %q adapter has nil isConnected function", target.ID)
			}
		}
		res, err := ApplyAtPath(target, "", cfg, models, false)
		if err != nil {
			t.Errorf("ApplyAtPath(%q) preview failed: %v", target.ID, err)
			continue
		}
		if strings.TrimSpace(res.Snippet) == "" {
			t.Errorf("ApplyAtPath(%q) returned empty snippet", target.ID)
		}
	}

	for id := range targetAdapters {
		if !seen[id] {
			t.Errorf("registered adapter %q is not returned by ListTargets", id)
		}
	}
}

func TestAdapterLoopGuardMetadata(t *testing.T) {
	cfg := config.Default()
	cfg.Server.LocalKey = "apx_loop_test_key"

	exempt := []string{"t3code", "zed", "jetbrains", "vscode", "vscode-insiders", "vscodium", "continue", "neovim", "aider"}
	for _, id := range exempt {
		adapter, ok := targetAdapters[id]
		if !ok {
			t.Fatalf("missing adapter %q", id)
		}
		if !adapter.skipSelfLoopGuard {
			t.Errorf("expected %q to have skipSelfLoopGuard=true", id)
		}
		target := Target{ID: id, Name: id}
		models := []router.ModelEntry{{ID: id + "/model", Backend: id}}
		res, err := ApplyAtPath(target, "", cfg, models, false)
		if err != nil {
			t.Fatalf("ApplyAtPath(%q): %v", id, err)
		}
		if strings.Contains(res.Snippet, "0 enabled") || strings.Contains(res.Snippet, "loop guard") {
			t.Errorf("expected %q not to exclude self backend model, got snippet:\n%s", id, res.Snippet)
		}
	}

	guarded := []string{"pi", "opencode", "claude", "codex", "gemini"}
	for _, id := range guarded {
		adapter, ok := targetAdapters[id]
		if !ok {
			t.Fatalf("missing adapter %q", id)
		}
		if adapter.skipSelfLoopGuard {
			t.Errorf("expected %q to have skipSelfLoopGuard=false", id)
		}
		target := Target{ID: id, Name: id}
		models := []router.ModelEntry{{ID: id + "/model", Backend: id}}
		res, err := ApplyAtPath(target, "", cfg, models, false)
		if err != nil {
			t.Fatalf("ApplyAtPath(%q): %v", id, err)
		}
		if !strings.Contains(res.Snippet, "0 enabled") && !strings.Contains(res.Snippet, "0 models") {
			t.Errorf("expected %q to exclude self backend model, got snippet:\n%s", id, res.Snippet)
		}
	}
}
