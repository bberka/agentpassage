package connect

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

func init() {
	registerAdapter("t3code", targetAdapter{
		skipSelfLoopGuard: true,
		apply:             applyT3Code,
		disconnect:        disconnectJSONKey("providerInstances", "apx"),
		isConnected:       jsonKeyConnected("providerInstances", "apx"),
	})
	registerAdapter("zed", targetAdapter{
		skipSelfLoopGuard: true,
		apply:             applyZed,
		disconnect:        disconnectJSONKey("agent_servers", "apx"),
		isConnected:       jsonKeyConnected("agent_servers", "apx"),
	})
	registerAdapter("delta", targetAdapter{
		apply: applyDelta,
	})
	registerAdapters([]string{"vscode", "vscode-insiders", "vscodium"}, targetAdapter{
		skipSelfLoopGuard: true,
		apply:             applyVSCode,
		disconnect:        disconnectVSCode,
		isConnected:       isConnectedVSCode,
	})
	registerAdapter("jetbrains", targetAdapter{
		skipSelfLoopGuard: true,
		apply:             applyJetBrains,
		disconnect:        disconnectJSONKey("agent_servers", "apx"),
		isConnected:       jsonKeyConnected("agent_servers", "apx"),
	})
	registerAdapter("continue", targetAdapter{
		skipSelfLoopGuard: true,
		apply:             applyContinue,
		disconnect:        disconnectMarkerBlock,
		isConnected:       markerBlockConnected,
	})
	registerAdapter("neovim", targetAdapter{
		skipSelfLoopGuard: true,
		apply:             applyNeovim,
		disconnect:        disconnectRemoveFile,
		isConnected: func(raw []byte) bool {
			return strings.Contains(string(raw), "apx")
		},
	})
	registerAdapter("cursor", targetAdapter{
		apply: applyCursor,
	})
	registerAdapter("windsurf", targetAdapter{
		apply: applyWindsurf,
	})
	registerAdapter("cline", targetAdapter{
		apply: applyCline,
	})
	registerAdapter("emacs", targetAdapter{
		apply: applyEmacs,
	})
	registerAdapter("obsidian", targetAdapter{
		apply: applyObsidian,
	})
}

func applyT3Code(ctx applyContext, res *Result) error {
	res.Snippet = fmt.Sprintf(
		"T3 Code — Native ACP Agent (Settings -> Providers -> Custom ACP Agent):\n"+
			"    Name:         AgentPassage\n"+
			"    Command Path: %s\n"+
			"    Command Args: acp\n"+
			"    Models:       %d enabled (auto-discovered via ACP)\n\n"+
			"OpenAI-compatible endpoint (optional):\n"+
			"    Base URL: %s\n"+
			"    API Key:  %s\n",
		ctx.apxBin, ctx.enabledCount, ctx.baseURL, ctx.key,
	)
	if ctx.apply && ctx.path != "" {
		bak, err := mergeJSONFile(ctx.path, func(root map[string]any) {
			provs, _ := root["providerInstances"].(map[string]any)
			if provs == nil {
				provs = make(map[string]any)
			}
			delete(provs, "acpx")
			existing, _ := provs["apx"].(map[string]any)
			displayName := "AgentPassage"
			accentColor := "#0050ff"
			if existing != nil {
				if dn, ok := existing["displayName"].(string); ok && dn != "" {
					displayName = dn
				}
				if ac, ok := existing["accentColor"].(string); ok && ac != "" {
					accentColor = ac
				}
			}
			provs["apx"] = map[string]any{
				"driver":      "acpRegistry",
				"displayName": displayName,
				"accentColor": accentColor,
				"enabled":     true,
				"config": map[string]any{
					"agentId":     "apx",
					"source":      "local",
					"commandPath": ctx.apxBin,
					"commandArgs": []string{"acp"},
				},
			}
			root["providerInstances"] = provs
		})
		if err != nil {
			return err
		}
		res.Applied = true
		res.Backup = bak
		res.Message = fmt.Sprintf("Registered AgentPassage (%d models) in %s — reload T3 Code to activate", ctx.enabledCount, ctx.path)
	}
	return nil
}

func applyZed(ctx applyContext, res *Result) error {
	agentEntry := map[string]any{
		"type":    "custom",
		"command": ctx.apxBin,
		"args":    []string{"acp"},
	}
	snipRaw, _ := json.MarshalIndent(map[string]any{
		"agent_servers": map[string]any{
			"apx": agentEntry,
		},
	}, "", "  ")
	res.Snippet = string(snipRaw) + fmt.Sprintf("\n# %d models auto-discovered via ACP\n", ctx.enabledCount)

	if ctx.apply && ctx.path != "" {
		bak, err := setAgentServer(ctx.path, agentEntry)
		if err != nil {
			return err
		}
		res.Applied = true
		res.Backup = bak
		res.Message = fmt.Sprintf("Registered apx ACP agent_server (%d models) in %s", ctx.enabledCount, ctx.path)
	}
	return nil
}

func applyJetBrains(ctx applyContext, res *Result) error {
	agentEntry := map[string]any{
		"type":    "custom",
		"command": ctx.apxBin,
		"args":    []string{"acp"},
	}
	snipRaw, _ := json.MarshalIndent(map[string]any{
		"agent_servers": map[string]any{
			"apx": agentEntry,
		},
	}, "", "  ")
	res.Snippet = string(snipRaw) + fmt.Sprintf("\n# JetBrains AI Chat -> %d models auto-discovered via ACP\n", ctx.enabledCount)

	if ctx.apply && ctx.path != "" {
		bak, err := setAgentServer(ctx.path, agentEntry)
		if err != nil {
			return err
		}
		res.Applied = true
		res.Backup = bak
		res.Message = fmt.Sprintf("Registered apx in JetBrains %s (%d models) — reopen AI Chat to reload", ctx.path, ctx.enabledCount)
	}
	return nil
}

func isConnectedVSCode(raw []byte) bool {
	var arr []map[string]any
	if json.Unmarshal(stripJSONC(raw), &arr) == nil {
		for _, item := range arr {
			if name, _ := item["name"].(string); strings.EqualFold(name, "apx") {
				return true
			}
		}
	}
	return false
}

func applyVSCode(ctx applyContext, res *Result) error {
	vsModels := make([]map[string]any, 0, len(ctx.effectiveModels))
	for _, id := range ctx.effectiveModels {
		vsModels = append(vsModels, map[string]any{
			"id":     id,
			"name":   ctx.labels[id],
			"url":    ctx.baseURL + "/chat/completions",
			"tokens": 128000,
			"capabilities": map[string]any{
				"toolCalling": true,
				"imageInput":  false,
			},
		})
	}
	vsEntry := map[string]any{
		"name":    "apx",
		"vendor":  "customendpoint",
		"apiKey":  ctx.key,
		"apiType": "chat-completions",
		"models":  vsModels,
	}
	res.Snippet = fmt.Sprintf(
		"%s — Copilot BYOK (chatLanguageModels.json):\n"+
			"  Endpoint: %s/chat/completions\n"+
			"  API Key:  %s\n"+
			"  Models:   %d enabled (open Chat -> Manage Language Models -> apx)\n",
		ctx.target.Name, ctx.baseURL, ctx.key, ctx.enabledCount,
	)

	if ctx.apply && ctx.path != "" {
		bak, err := mergeJSONArrayFile(ctx.path, func(items []map[string]any) []map[string]any {
			for i, item := range items {
				if name, _ := item["name"].(string); strings.EqualFold(name, "apx") {
					items[i] = vsEntry
					return items
				}
			}
			return append(items, vsEntry)
		})
		if err != nil {
			return err
		}
		res.Applied = true
		res.Backup = bak
		res.Message = fmt.Sprintf("Registered apx (%d models) in %s", ctx.enabledCount, ctx.path)
	}
	return nil
}

func disconnectVSCode(path string) (bool, string, error) {
	removed := false
	bak, err := mergeJSONArrayFile(path, func(items []map[string]any) []map[string]any {
		kept := make([]map[string]any, 0, len(items))
		for _, item := range items {
			if name, _ := item["name"].(string); strings.EqualFold(name, "apx") {
				removed = true
				continue
			}
			kept = append(kept, item)
		}
		return kept
	})
	if err != nil {
		return false, "", err
	}
	return removed, bak, nil
}

func applyContinue(ctx applyContext, res *Result) error {
	var sb strings.Builder
	sb.WriteString(apxBlockStart + "\n")
	sb.WriteString("models:\n")
	for _, id := range ctx.effectiveModels {
		sb.WriteString(fmt.Sprintf("  - name: %q\n", "apx / "+ctx.labels[id]))
		sb.WriteString("    provider: openai\n")
		sb.WriteString(fmt.Sprintf("    model: %s\n", id))
		sb.WriteString(fmt.Sprintf("    apiBase: %s\n", ctx.baseURL))
		sb.WriteString(fmt.Sprintf("    apiKey: %s\n", ctx.key))
		sb.WriteString("    roles:\n      - chat\n      - edit\n      - apply\n")
	}
	sb.WriteString(apxBlockEnd + "\n")
	res.Snippet = fmt.Sprintf(
		"Continue.dev (~/.continue/config.yaml):\n"+
			"  Provider: openai\n"+
			"  API Base: %s\n"+
			"  API Key:  %s\n"+
			"  Models:   %d enabled\n",
		ctx.baseURL, ctx.key, ctx.enabledCount,
	)
	if ctx.apply && ctx.path != "" {
		bak, err := upsertTextBlock(ctx.path, apxBlockStart, apxBlockEnd, sb.String())
		if err != nil {
			return err
		}
		res.Applied = true
		res.Backup = bak
		res.Message = fmt.Sprintf("Registered apx (%d models) in %s", ctx.enabledCount, ctx.path)
	}
	return nil
}

func applyNeovim(ctx applyContext, res *Result) error {
	lua := fmt.Sprintf(`-- Generated by apx (disconnect anytime with: apx disconnect neovim)
-- Works with codecompanion.nvim (native ACP or OpenAI) and avante.nvim
return {
  acp = {
    command = %q,
    args = { "acp" },
  },
  openai = {
    endpoint = %q,
    api_key = %q,
    model = %q,
  },
}
`, ctx.apxBin, ctx.baseURL, ctx.key, ctx.effectiveModels[0])
	res.Snippet = lua + fmt.Sprintf("-- %d models available via apx\n", ctx.enabledCount)
	if ctx.apply && ctx.path != "" {
		if err := os.MkdirAll(filepath.Dir(ctx.path), 0o700); err != nil {
			return err
		}
		if err := os.WriteFile(ctx.path, []byte(lua), 0o600); err != nil {
			return err
		}
		res.Applied = true
		res.Message = fmt.Sprintf("Wrote Neovim helper module (%d models) to %s", ctx.enabledCount, ctx.path)
	}
	return nil
}

func applyDelta(ctx applyContext, res *Result) error {
	res.Snippet = fmt.Sprintf(
		"Delta (Zed Agent IDE) -> Settings -> Custom ACP Agent:\n"+
			"  Name:    AgentPassage (apx)\n"+
			"  Command: %s\n"+
			"  Args:    acp\n"+
			"  Models:  %d enabled (auto-discovered via ACP)\n\n"+
			"Or connect via OpenAI-compatible provider:\n"+
			"  Base URL: %s\n"+
			"  API Key:  %s\n",
		ctx.apxBin, ctx.enabledCount, ctx.baseURL, ctx.key,
	)
	res.Message = "Copy Delta (Zed Agent IDE) settings above (Delta encrypts its settings.json)."
	return nil
}

func applyCursor(ctx applyContext, res *Result) error {
	res.Snippet = fmt.Sprintf(
		"Cursor Settings -> Models -> OpenAI API Key:\n"+
			"  Override OpenAI Base URL: %s\n"+
			"  OpenAI API Key:           %s\n"+
			"  Models:                   %d enabled\n",
		ctx.baseURL, ctx.key, ctx.enabledCount,
	)
	res.Message = "Copy Cursor settings above (Cursor stores settings in its GUI)."
	return nil
}

func applyWindsurf(ctx applyContext, res *Result) error {
	res.Snippet = fmt.Sprintf(
		"Windsurf Settings -> Custom OpenAI-compatible Provider:\n"+
			"  Base URL: %s\n"+
			"  API Key:  %s\n"+
			"  Models:   %d enabled\n",
		ctx.baseURL, ctx.key, ctx.enabledCount,
	)
	res.Message = "Copy Windsurf settings above."
	return nil
}

func applyCline(ctx applyContext, res *Result) error {
	res.Snippet = fmt.Sprintf(
		"Cline / Roo Code / Kilo Code -> API Provider -> OpenAI Compatible:\n"+
			"  Base URL: %s\n"+
			"  API Key:  %s\n"+
			"  Models:   %d enabled (default: %s)\n",
		ctx.baseURL, ctx.key, ctx.enabledCount, ctx.effectiveModels[0],
	)
	res.Message = "Copy Cline / Roo / Kilo settings above."
	return nil
}

func applyEmacs(ctx applyContext, res *Result) error {
	res.Snippet = fmt.Sprintf(
		";; init.el\n"+
			"(require 'agent-shell)\n"+
			"(defun apx-agent-shell-config ()\n"+
			"  (agent-shell-make-agent-config\n"+
			"   :identifier 'apx\n"+
			"   :mode-line-name \"apx\"\n"+
			"   :buffer-name \"apx\"\n"+
			"   :shell-prompt \"apx> \"\n"+
			"   :shell-prompt-regexp \"apx> \"\n"+
			"   :client-maker (lambda (buffer)\n"+
			"                   (agent-shell--make-acp-client\n"+
			"                    :command %q\n"+
			"                    :command-params '(\"acp\")\n"+
			"                    :context-buffer buffer))))\n"+
			"(add-to-list 'agent-shell-agent-configs #'apx-agent-shell-config)\n",
		ctx.apxBin,
	)
	res.Message = "Add this to your Emacs config."
	return nil
}

func applyObsidian(ctx applyContext, res *Result) error {
	res.Snippet = fmt.Sprintf(
		"Obsidian -> Settings -> Agent Client -> Custom agents -> add:\n"+
			"  Agent ID:     apx\n"+
			"  Display name: AgentPassage\n"+
			"  Path:         %s\n"+
			"  Arguments:    acp\n",
		ctx.apxBin,
	)
	res.Message = "Enter these in the Agent Client plugin settings."
	return nil
}
