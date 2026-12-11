package connect

import (
	"encoding/json"
	"fmt"
	"maps"
	"strings"

	"github.com/bberka/agentpassage/internal/router"
)

func init() {
	registerAdapter("bb", targetAdapter{
		apply:       applyBB,
		disconnect:  disconnectBB,
		isConnected: isConnectedBB,
	})
	registerAdapter("paseo", targetAdapter{
		apply:       applyPaseo,
		disconnect:  disconnectJSONKey("agents", "providers", "apx"),
		isConnected: jsonKeyConnected("agents", "providers", "apx"),
	})
	registerAdapter("opencode", targetAdapter{
		apply:       applyOpenCode,
		disconnect:  disconnectJSONKey("provider", "apx"),
		isConnected: jsonKeyConnected("provider", "apx"),
	})
	registerAdapter("codex", targetAdapter{
		apply:       applyCodex,
		disconnect:  disconnectMarkerBlock,
		isConnected: markerBlockConnected,
	})
	registerAdapter("claude", targetAdapter{
		apply:       applyClaude,
		disconnect:  disconnectClaude,
		isConnected: isConnectedClaude,
	})
	registerAdapter("pi", targetAdapter{
		apply:       applyPi,
		disconnect:  disconnectJSONKey("providers", "apx"),
		isConnected: jsonKeyConnected("providers", "apx"),
	})
	registerAdapter("grok", targetAdapter{
		apply:       applyGrok,
		disconnect:  disconnectGrok,
		isConnected: isConnectedGrok,
	})
	registerAdapter("aider", targetAdapter{
		skipSelfLoopGuard: true,
		apply:             applyAider,
		disconnect:        disconnectMarkerBlock,
		isConnected:       markerBlockConnected,
	})
	registerAdapter("goose", targetAdapter{
		apply:       applyGoose,
		disconnect:  disconnectRemoveFile,
		isConnected: jsonNameIsAPX,
	})
	registerAdapter("crush", targetAdapter{
		apply:       applyCrush,
		disconnect:  disconnectJSONKey("providers", "apx"),
		isConnected: jsonKeyConnected("providers", "apx"),
	})
	registerAdapter("droid", targetAdapter{
		apply:       applyDroid,
		disconnect:  disconnectDroid,
		isConnected: isConnectedDroid,
	})
	registerAdapter("kiro", targetAdapter{
		apply:       applyKiro,
		disconnect:  disconnectRemoveFile,
		isConnected: jsonNameIsAPX,
	})
	registerAdapter("openclaw", targetAdapter{
		apply:       applyOpenClaw,
		disconnect:  disconnectJSONKey("models", "providers", "apx"),
		isConnected: jsonKeyConnected("models", "providers", "apx"),
	})
	registerAdapter("vibe", targetAdapter{
		apply:       applyVibe,
		disconnect:  disconnectMarkerBlock,
		isConnected: markerBlockConnected,
	})
	registerAdapter("qwen", targetAdapter{
		apply:       applyQwen,
		disconnect:  disconnectQwen,
		isConnected: isConnectedQwen,
	})
	registerAdapter("kimi", targetAdapter{
		apply:       applyKimi,
		disconnect:  disconnectMarkerBlock,
		isConnected: markerBlockConnected,
	})
	registerAdapter("openhands", targetAdapter{
		apply:       applyOpenHands,
		disconnect:  disconnectOpenHands,
		isConnected: isConnectedOpenHands,
	})
}

func isConnectedBB(raw []byte) bool {
	var root map[string]any
	if json.Unmarshal(stripJSONC(raw), &root) == nil {
		if plugins, ok := root["plugins"].(map[string]any); ok {
			if acp, ok := plugins["provider-acp"].(map[string]any); ok {
				if agents, ok := acp["customAgents"].([]any); ok {
					for _, a := range agents {
						if m, ok := a.(map[string]any); ok && m["id"] == "apx" {
							return true
						}
					}
				}
			}
		}
		if cms, ok := root["customModels"].([]any); ok {
			for _, cm := range cms {
				if m, ok := cm.(map[string]any); ok && m["providerId"] == "acp-apx" {
					return true
				}
			}
		}
	}
	return false
}

func applyBB(ctx applyContext, res *Result) error {
	bbAgent := map[string]any{
		"id":          "apx",
		"displayName": "AgentPassage",
		"command":     ctx.apxBin,
		"args":        []string{"acp"},
	}
	agentsJSON, _ := json.Marshal([]map[string]any{bbAgent})
	res.Snippet = fmt.Sprintf(
		"GetBB (bb) — Native ACP custom agent:\n"+
			"  CLI: bb plugin config provider-acp set customAgents '%s'\n"+
			"  Config: ~/.bb/config.json (plugins.provider-acp.customAgents + customModels)\n"+
			"  Models: %d enabled (auto-discovered via ACP)\n",
		string(agentsJSON), ctx.enabledCount,
	)
	if ctx.apply && ctx.path != "" {
		bak, err := mergeJSONFile(ctx.path, func(root map[string]any) {
			plugins, _ := root["plugins"].(map[string]any)
			if plugins == nil {
				plugins = make(map[string]any)
			}
			acpCfg, _ := plugins["provider-acp"].(map[string]any)
			if acpCfg == nil {
				acpCfg = make(map[string]any)
			}
			existingAgents, _ := acpCfg["customAgents"].([]any)
			keptAgents := make([]any, 0, len(existingAgents)+1)
			for _, a := range existingAgents {
				if m, ok := a.(map[string]any); ok && m["id"] == "apx" {
					continue
				}
				keptAgents = append(keptAgents, a)
			}
			keptAgents = append(keptAgents, bbAgent)
			acpCfg["customAgents"] = keptAgents
			plugins["provider-acp"] = acpCfg
			root["plugins"] = plugins
		})
		if err != nil {
			return err
		}
		res.Applied = true
		res.Backup = bak
		res.Message = fmt.Sprintf("Registered AgentPassage ACP agent (%d models) in %s", ctx.enabledCount, ctx.path)
	}
	return nil
}

func disconnectBB(path string) (bool, string, error) {
	removed := false
	bak, err := mergeJSONFile(path, func(root map[string]any) {
		if plugins, ok := root["plugins"].(map[string]any); ok {
			if acpCfg, ok := plugins["provider-acp"].(map[string]any); ok {
				if agents, ok := acpCfg["customAgents"].([]any); ok {
					kept := make([]any, 0, len(agents))
					for _, a := range agents {
						if m, ok := a.(map[string]any); ok && m["id"] == "apx" {
							removed = true
							continue
						}
						kept = append(kept, a)
					}
					acpCfg["customAgents"] = kept
				}
			}
		}
	})
	if err != nil {
		return false, "", err
	}
	return removed, bak, nil
}

func applyPaseo(ctx applyContext, res *Result) error {
	paseoModels := make([]map[string]any, 0, len(ctx.effectiveModels))
	for i, id := range ctx.effectiveModels {
		mEntry := map[string]any{
			"id":    id,
			"label": ctx.labels[id],
		}
		if i == 0 {
			mEntry["isDefault"] = true
		}
		paseoModels = append(paseoModels, mEntry)
	}
	paseoProv := map[string]any{
		"enabled": true,
		"extends": "acp",
		"label":   "AgentPassage",
		"command": []string{ctx.apxBin, "acp"},
		"models":  paseoModels,
	}
	res.Snippet = fmt.Sprintf(
		"Paseo (~/.paseo/config.json -> agents.providers.apx):\n"+
			"  Extends: acp\n"+
			"  Command: %s acp\n"+
			"  Models:  %d enabled (use: paseo run --provider apx/%s \"...\")\n",
		ctx.apxBin, ctx.enabledCount, ctx.effectiveModels[0],
	)
	if ctx.apply && ctx.path != "" {
		bak, err := mergeJSONFile(ctx.path, func(root map[string]any) {
			agents, _ := root["agents"].(map[string]any)
			if agents == nil {
				agents = make(map[string]any)
			}
			provs, _ := agents["providers"].(map[string]any)
			if provs == nil {
				provs = make(map[string]any)
			}
			provs["apx"] = paseoProv
			agents["providers"] = provs
			root["agents"] = agents
		})
		if err != nil {
			return err
		}
		res.Applied = true
		res.Backup = bak
		res.Message = fmt.Sprintf("Registered AgentPassage ACP provider (%d models) in %s", ctx.enabledCount, ctx.path)
	}
	return nil
}

func applyOpenCode(ctx applyContext, res *Result) error {
	modelMap := make(map[string]any, len(ctx.effectiveModels))
	for _, id := range ctx.effectiveModels {
		modelMap[id] = map[string]any{"name": ctx.labels[id]}
	}
	providerObj := map[string]any{
		"npm":  "@ai-sdk/openai-compatible",
		"name": "apx",
		"options": map[string]any{
			"baseURL": ctx.baseURL,
			"apiKey":  ctx.key,
			"headers": map[string]string{
				"X-Apx-Client": "opencode",
			},
		},
		"models": modelMap,
	}
	res.Snippet = fmt.Sprintf(
		"OpenCode provider `apx`:\n"+
			"  Base URL: %s\n"+
			"  API Key:  %s\n"+
			"  Header:   X-Apx-Client: opencode\n"+
			"  Models:   %d enabled%s\n",
		ctx.baseURL, ctx.key, ctx.enabledCount, ctx.loopNote,
	)

	if ctx.apply && ctx.path != "" {
		bak, err := mergeJSONFile(ctx.path, func(root map[string]any) {
			if _, ok := root["$schema"]; !ok {
				root["$schema"] = "https://opencode.ai/config.json"
			}
			prov, _ := root["provider"].(map[string]any)
			if prov == nil {
				prov = make(map[string]any)
			}
			prov["apx"] = providerObj
			root["provider"] = prov
		})
		if err != nil {
			return err
		}
		res.Applied = true
		res.Backup = bak
		res.Message = fmt.Sprintf("Registered apx (%d models) in %s%s", ctx.enabledCount, ctx.path, ctx.loopNote)
	}
	return nil
}

func applyCodex(ctx applyContext, res *Result) error {
	block := fmt.Sprintf(
		apxBlockStart+"\n"+
			"[model_providers.apx]\n"+
			"name = \"apx\"\n"+
			"base_url = %q\n"+
			"env_key = \"APX_API_KEY\"\n"+
			"wire_api = \"responses\"\n"+
			apxBlockEnd+"\n",
		ctx.baseURL,
	)
	res.Snippet = block + fmt.Sprintf("\n# Run Codex with apx (%d models):\nexport APX_API_KEY=%q\ncodex -c model_provider=apx -m %s\n", ctx.enabledCount, ctx.key, ctx.effectiveModels[0])

	if ctx.apply && ctx.path != "" {
		bak, err := upsertTextBlock(ctx.path, apxBlockStart, apxBlockEnd, block)
		if err != nil {
			return err
		}
		res.Applied = true
		res.Backup = bak
		res.Message = "Registered [model_providers.apx] in " + ctx.path
	}
	return nil
}

func isConnectedClaude(raw []byte) bool {
	var root map[string]any
	if json.Unmarshal(stripJSONC(raw), &root) == nil {
		if env, ok := root["env"].(map[string]any); ok {
			tok, _ := env["ANTHROPIC_AUTH_TOKEN"].(string)
			key, _ := env["ANTHROPIC_API_KEY"].(string)
			return strings.HasPrefix(tok, "apx_") || strings.HasPrefix(key, "apx_")
		}
	}
	return false
}

func applyClaude(ctx applyContext, res *Result) error {
	envObj := map[string]any{
		"ANTHROPIC_BASE_URL":   ctx.anthURL,
		"ANTHROPIC_AUTH_TOKEN": ctx.key,
		"ANTHROPIC_API_KEY":    ctx.key,
	}
	snipRaw, _ := json.MarshalIndent(map[string]any{"env": envObj}, "", "  ")
	res.Snippet = string(snipRaw) + fmt.Sprintf("\n# %d models available\n", ctx.enabledCount)

	if ctx.apply && ctx.path != "" {
		bak, err := mergeJSONFile(ctx.path, func(root map[string]any) {
			env, _ := root["env"].(map[string]any)
			if env == nil {
				env = make(map[string]any)
			}
			maps.Copy(env, envObj)
			root["env"] = env
		})
		if err != nil {
			return err
		}
		res.Applied = true
		res.Backup = bak
		res.Message = "Configured Claude Code settings in " + ctx.path
	}
	return nil
}

func disconnectClaude(path string) (bool, string, error) {
	removed := false
	bak, err := mergeJSONFile(path, func(root map[string]any) {
		if env, ok := root["env"].(map[string]any); ok {
			tok, _ := env["ANTHROPIC_AUTH_TOKEN"].(string)
			key, _ := env["ANTHROPIC_API_KEY"].(string)
			base, _ := env["ANTHROPIC_BASE_URL"].(string)
			if strings.HasPrefix(tok, "apx_") || strings.HasPrefix(key, "apx_") || strings.Contains(base, "127.0.0.1") || strings.Contains(base, "localhost") {
				if strings.HasPrefix(tok, "apx_") {
					delete(env, "ANTHROPIC_AUTH_TOKEN")
					removed = true
				}
				if strings.HasPrefix(key, "apx_") {
					delete(env, "ANTHROPIC_API_KEY")
					removed = true
				}
				if strings.Contains(base, "127.0.0.1") || strings.Contains(base, "localhost") {
					delete(env, "ANTHROPIC_BASE_URL")
					removed = true
				}
			}
		}
	})
	if err != nil {
		return false, "", err
	}
	return removed, bak, nil
}

func applyPi(ctx applyContext, res *Result) error {
	piModels := make([]map[string]any, 0, len(ctx.effectiveModels))
	for _, id := range ctx.effectiveModels {
		var entry *router.ModelEntry
		if m, ok := ctx.entriesByID[id]; ok {
			entry = &m
		}
		piModels = append(piModels, buildPiModelEntry(id, ctx.labels[id], ctx.cfg, entry))
	}
	piProv := map[string]any{
		"baseUrl": ctx.baseURL,
		"apiKey":  ctx.key,
		"api":     "openai-completions",
		"headers": map[string]string{
			"X-Apx-Client": "pi",
		},
		"models": piModels,
	}
	res.Snippet = fmt.Sprintf(
		"Pi Coding Agent provider `apx`:\n"+
			"  Base URL: %s\n"+
			"  API Key:  %s\n"+
			"  Header:   X-Apx-Client: pi\n"+
			"  Models:   %d enabled%s\n",
		ctx.baseURL, ctx.key, ctx.enabledCount, ctx.loopNote,
	)

	if ctx.apply && ctx.path != "" {
		bak, err := mergeJSONFile(ctx.path, func(root map[string]any) {
			provs, _ := root["providers"].(map[string]any)
			if provs == nil {
				provs = make(map[string]any)
			}
			provs["apx"] = piProv
			root["providers"] = provs
		})
		if err != nil {
			return err
		}
		res.Applied = true
		res.Backup = bak
		res.Message = fmt.Sprintf("Registered apx (%d models) in %s%s", ctx.enabledCount, ctx.path, ctx.loopNote)
	}
	return nil
}

func isConnectedGrok(raw []byte) bool {
	var root map[string]any
	if json.Unmarshal(stripJSONC(raw), &root) == nil {
		key, _ := root["apiKey"].(string)
		return strings.HasPrefix(key, "apx_")
	}
	return false
}

func applyGrok(ctx applyContext, res *Result) error {
	snipRaw, _ := json.MarshalIndent(map[string]any{
		"baseURL": ctx.baseURL,
		"apiKey":  ctx.key,
		"model":   ctx.effectiveModels[0],
	}, "", "  ")
	res.Snippet = string(snipRaw) + fmt.Sprintf("\n# %d models available\n", ctx.enabledCount)

	if ctx.apply && ctx.path != "" {
		bak, err := mergeJSONFile(ctx.path, func(root map[string]any) {
			root["baseURL"] = ctx.baseURL
			root["apiKey"] = ctx.key
			if _, ok := root["model"]; !ok {
				root["model"] = ctx.effectiveModels[0]
			}
		})
		if err != nil {
			return err
		}
		res.Applied = true
		res.Backup = bak
		res.Message = "Configured Grok CLI in " + ctx.path
	}
	return nil
}

func disconnectGrok(path string) (bool, string, error) {
	removed := false
	bak, err := mergeJSONFile(path, func(root map[string]any) {
		if key, _ := root["apiKey"].(string); strings.HasPrefix(key, "apx_") {
			delete(root, "apiKey")
			delete(root, "baseURL")
			removed = true
		}
	})
	if err != nil {
		return false, "", err
	}
	return removed, bak, nil
}

func applyAider(ctx applyContext, res *Result) error {
	block := fmt.Sprintf(
		apxBlockStart+"\n"+
			"openai-api-base: %s\n"+
			"openai-api-key: %s\n"+
			"model: openai/%s\n"+
			apxBlockEnd+"\n",
		ctx.baseURL, ctx.key, ctx.effectiveModels[0],
	)
	res.Snippet = block + fmt.Sprintf("# %d models available\n", ctx.enabledCount)
	if ctx.apply && ctx.path != "" {
		bak, err := upsertTextBlock(ctx.path, apxBlockStart, apxBlockEnd, block)
		if err != nil {
			return err
		}
		res.Applied = true
		res.Backup = bak
		res.Message = "Configured Aider in " + ctx.path
	}
	return nil
}

func applyGoose(ctx applyContext, res *Result) error {
	gooseModels := make([]map[string]any, 0, len(ctx.effectiveModels))
	for _, id := range ctx.effectiveModels {
		gooseModels = append(gooseModels, map[string]any{
			"name":          id,
			"context_limit": 128000,
		})
	}
	gooseObj := map[string]any{
		"name":               "apx",
		"engine":             "openai",
		"display_name":       "AgentPassage (apx)",
		"description":        "Local AgentPassage OpenAI-compatible gateway",
		"api_key_env":        "APX_API_KEY",
		"base_url":           ctx.baseURL,
		"models":             gooseModels,
		"supports_streaming": true,
		"requires_auth":      true,
	}
	res.Snippet = fmt.Sprintf(
		"Goose custom provider (%s):\n"+
			"  Provider: apx (engine: openai)\n"+
			"  Base URL: %s\n"+
			"  Env:      export APX_API_KEY=%q\n"+
			"  Models:   %d enabled\n",
		ctx.path, ctx.baseURL, ctx.key, ctx.enabledCount,
	)
	if ctx.apply && ctx.path != "" {
		bak, err := mergeJSONFile(ctx.path, func(root map[string]any) {
			maps.Copy(root, gooseObj)
		})
		if err != nil {
			return err
		}
		res.Applied = true
		res.Backup = bak
		res.Message = fmt.Sprintf("Wrote Goose custom provider (%d models) to %s", ctx.enabledCount, ctx.path)
	}
	return nil
}

func applyCrush(ctx applyContext, res *Result) error {
	crushModels := make([]map[string]any, 0, len(ctx.effectiveModels))
	for _, id := range ctx.effectiveModels {
		crushModels = append(crushModels, map[string]any{
			"id":                 id,
			"name":               ctx.labels[id],
			"context_window":     128000,
			"default_max_tokens": 8192,
			"supports_tools":     true,
		})
	}
	crushProv := map[string]any{
		"type":     "openai-compat",
		"name":     "AgentPassage (apx)",
		"base_url": ctx.baseURL,
		"api_key":  ctx.key,
		"models":   crushModels,
	}
	res.Snippet = fmt.Sprintf(
		"Charm Crush (~/.config/crush/crush.json -> providers.apx):\n"+
			"  Type:     openai-compat\n"+
			"  Base URL: %s\n"+
			"  API Key:  %s\n"+
			"  Models:   %d enabled\n",
		ctx.baseURL, ctx.key, ctx.enabledCount,
	)
	if ctx.apply && ctx.path != "" {
		bak, err := mergeJSONFile(ctx.path, func(root map[string]any) {
			if _, ok := root["$schema"]; !ok {
				root["$schema"] = "https://charm.land/crush.json"
			}
			provs, _ := root["providers"].(map[string]any)
			if provs == nil {
				provs = make(map[string]any)
			}
			provs["apx"] = crushProv
			root["providers"] = provs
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

func isConnectedDroid(raw []byte) bool {
	var root map[string]any
	if json.Unmarshal(stripJSONC(raw), &root) == nil {
		if cms, ok := root["customModels"].([]any); ok {
			for _, cm := range cms {
				if m, ok := cm.(map[string]any); ok {
					if k, _ := m["apiKey"].(string); strings.HasPrefix(k, "apx_") {
						return true
					}
					if dn, _ := m["displayName"].(string); strings.HasPrefix(dn, "apx / ") {
						return true
					}
				}
			}
		}
	}
	return false
}

func applyDroid(ctx applyContext, res *Result) error {
	droidModels := make([]any, 0, len(ctx.effectiveModels))
	for _, id := range ctx.effectiveModels {
		droidModels = append(droidModels, map[string]any{
			"model":       id,
			"displayName": "apx / " + ctx.labels[id],
			"baseUrl":     ctx.baseURL,
			"apiKey":      ctx.key,
			"provider":    "generic-chat-completion-api",
		})
	}
	res.Snippet = fmt.Sprintf(
		"Factory Droid (~/.factory/settings.json -> customModels):\n"+
			"  Base URL: %s\n"+
			"  API Key:  %s\n"+
			"  Models:   %d enabled\n",
		ctx.baseURL, ctx.key, ctx.enabledCount,
	)
	if ctx.apply && ctx.path != "" {
		bak, err := mergeJSONFile(ctx.path, func(root map[string]any) {
			existing, _ := root["customModels"].([]any)
			kept := make([]any, 0, len(existing)+len(droidModels))
			for _, item := range existing {
				if m, ok := item.(map[string]any); ok {
					if k, _ := m["apiKey"].(string); strings.HasPrefix(k, "apx_") {
						continue
					}
					if dn, _ := m["displayName"].(string); strings.HasPrefix(dn, "apx / ") {
						continue
					}
				}
				kept = append(kept, item)
			}
			kept = append(kept, droidModels...)
			root["customModels"] = kept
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

func disconnectDroid(path string) (bool, string, error) {
	removed := false
	bak, err := mergeJSONFile(path, func(root map[string]any) {
		if existing, ok := root["customModels"].([]any); ok {
			kept := make([]any, 0, len(existing))
			for _, item := range existing {
				if m, ok := item.(map[string]any); ok {
					k, _ := m["apiKey"].(string)
					dn, _ := m["displayName"].(string)
					if strings.HasPrefix(k, "apx_") || strings.HasPrefix(dn, "apx / ") {
						removed = true
						continue
					}
				}
				kept = append(kept, item)
			}
			root["customModels"] = kept
		}
	})
	if err != nil {
		return false, "", err
	}
	return removed, bak, nil
}

func applyKiro(ctx applyContext, res *Result) error {
	kiroObj := map[string]any{
		"name":        "apx",
		"description": "AgentPassage local ACP gateway",
		"command":     ctx.apxBin,
		"args":        []string{"acp"},
	}
	res.Snippet = fmt.Sprintf(
		"Kiro custom ACP agent (%s):\n"+
			"  Command: %s acp\n"+
			"  Models:  %d enabled (auto-discovered via ACP)\n",
		ctx.path, ctx.apxBin, ctx.enabledCount,
	)
	if ctx.apply && ctx.path != "" {
		bak, err := mergeJSONFile(ctx.path, func(root map[string]any) {
			maps.Copy(root, kiroObj)
		})
		if err != nil {
			return err
		}
		res.Applied = true
		res.Backup = bak
		res.Message = fmt.Sprintf("Wrote Kiro custom ACP agent (%d models) to %s", ctx.enabledCount, ctx.path)
	}
	return nil
}

func applyOpenClaw(ctx applyContext, res *Result) error {
	ocModels := make([]map[string]any, 0, len(ctx.effectiveModels))
	for _, id := range ctx.effectiveModels {
		ocModels = append(ocModels, map[string]any{
			"id":            id,
			"name":          ctx.labels[id],
			"input":         []string{"text", "image"},
			"contextWindow": 128000,
			"maxTokens":     32000,
		})
	}
	ocProv := map[string]any{
		"baseUrl": ctx.baseURL,
		"apiKey":  ctx.key,
		"api":     "openai-completions",
		"models":  ocModels,
	}
	res.Snippet = fmt.Sprintf(
		"OpenClaw (~/.openclaw/openclaw.json -> models.providers.apx):\n"+
			"  Base URL: %s\n"+
			"  API Key:  %s\n"+
			"  Models:   %d enabled (use: openclaw models set apx/%s)\n",
		ctx.baseURL, ctx.key, ctx.enabledCount, ctx.effectiveModels[0],
	)
	if ctx.apply && ctx.path != "" {
		bak, err := mergeJSONFile(ctx.path, func(root map[string]any) {
			modelsObj, _ := root["models"].(map[string]any)
			if modelsObj == nil {
				modelsObj = make(map[string]any)
			}
			if _, ok := modelsObj["mode"]; !ok {
				modelsObj["mode"] = "merge"
			}
			provs, _ := modelsObj["providers"].(map[string]any)
			if provs == nil {
				provs = make(map[string]any)
			}
			provs["apx"] = ocProv
			modelsObj["providers"] = provs
			root["models"] = modelsObj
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

func applyVibe(ctx applyContext, res *Result) error {
	var sb strings.Builder
	sb.WriteString(apxBlockStart + "\n")
	sb.WriteString("[[providers]]\n")
	sb.WriteString("name = \"apx\"\n")
	sb.WriteString(fmt.Sprintf("api_base = %q\n", ctx.baseURL))
	sb.WriteString("api_key_env_var = \"APX_API_KEY\"\n")
	sb.WriteString("api_style = \"openai\"\n")
	sb.WriteString("backend = \"generic\"\n")
	for _, id := range ctx.effectiveModels {
		sb.WriteString("\n[[models]]\n")
		sb.WriteString(fmt.Sprintf("name = %q\n", id))
		sb.WriteString("provider = \"apx\"\n")
		sb.WriteString(fmt.Sprintf("alias = %q\n", "apx/"+id))
	}
	sb.WriteString(apxBlockEnd + "\n")
	res.Snippet = fmt.Sprintf(
		"Mistral Vibe (~/.vibe/config.toml):\n"+
			"  Provider: apx (%s)\n"+
			"  Env:      export APX_API_KEY=%q\n"+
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

func isConnectedQwen(raw []byte) bool {
	var root map[string]any
	if json.Unmarshal(stripJSONC(raw), &root) == nil {
		if env, ok := root["env"].(map[string]any); ok {
			if k, _ := env["OPENAI_API_KEY"].(string); strings.HasPrefix(k, "apx_") {
				return true
			}
		}
	}
	return false
}

func applyQwen(ctx applyContext, res *Result) error {
	qwenModels := make([]any, 0, len(ctx.effectiveModels))
	for _, id := range ctx.effectiveModels {
		qwenModels = append(qwenModels, map[string]any{
			"id":      id,
			"name":    "apx / " + ctx.labels[id],
			"baseUrl": ctx.baseURL,
		})
	}
	res.Snippet = fmt.Sprintf(
		"Qwen Code (~/.qwen/settings.json -> modelProviders.openai):\n"+
			"  Base URL: %s\n"+
			"  API Key:  %s\n"+
			"  Models:   %d enabled\n",
		ctx.baseURL, ctx.key, ctx.enabledCount,
	)
	if ctx.apply && ctx.path != "" {
		bak, err := mergeJSONFile(ctx.path, func(root map[string]any) {
			env, _ := root["env"].(map[string]any)
			if env == nil {
				env = make(map[string]any)
			}
			env["OPENAI_API_KEY"] = ctx.key
			root["env"] = env
			mp, _ := root["modelProviders"].(map[string]any)
			if mp == nil {
				mp = make(map[string]any)
			}
			existing, _ := mp["openai"].([]any)
			kept := make([]any, 0, len(existing)+len(qwenModels))
			for _, item := range existing {
				if m, ok := item.(map[string]any); ok {
					if nm, _ := m["name"].(string); strings.HasPrefix(nm, "apx / ") {
						continue
					}
				}
				kept = append(kept, item)
			}
			kept = append(kept, qwenModels...)
			mp["openai"] = kept
			root["modelProviders"] = mp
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

func disconnectQwen(path string) (bool, string, error) {
	removed := false
	bak, err := mergeJSONFile(path, func(root map[string]any) {
		if env, ok := root["env"].(map[string]any); ok {
			if k, _ := env["OPENAI_API_KEY"].(string); strings.HasPrefix(k, "apx_") {
				delete(env, "OPENAI_API_KEY")
				removed = true
			}
		}
		if mp, ok := root["modelProviders"].(map[string]any); ok {
			if existing, ok := mp["openai"].([]any); ok {
				kept := make([]any, 0, len(existing))
				for _, item := range existing {
					if m, ok := item.(map[string]any); ok {
						if nm, _ := m["name"].(string); strings.HasPrefix(nm, "apx / ") {
							removed = true
							continue
						}
					}
					kept = append(kept, item)
				}
				mp["openai"] = kept
			}
		}
	})
	if err != nil {
		return false, "", err
	}
	return removed, bak, nil
}

func applyKimi(ctx applyContext, res *Result) error {
	var sb strings.Builder
	sb.WriteString(apxBlockStart + "\n")
	sb.WriteString("[providers.apx]\n")
	sb.WriteString("type = \"openai\"\n")
	sb.WriteString(fmt.Sprintf("base_url = %q\n", ctx.baseURL))
	sb.WriteString(fmt.Sprintf("api_key = %q\n", ctx.key))
	for _, id := range ctx.effectiveModels {
		sb.WriteString(fmt.Sprintf("\n[models.%q]\n", "apx/"+id))
		sb.WriteString("provider = \"apx\"\n")
		sb.WriteString(fmt.Sprintf("model = %q\n", id))
		sb.WriteString("max_context_size = 128000\n")
	}
	sb.WriteString(apxBlockEnd + "\n")
	res.Snippet = fmt.Sprintf(
		"Kimi CLI (~/.kimi/config.toml -> [providers.apx]):\n"+
			"  Base URL: %s\n"+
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
		res.Message = fmt.Sprintf("Registered [providers.apx] (%d models) in %s", ctx.enabledCount, ctx.path)
	}
	return nil
}

func isConnectedOpenHands(raw []byte) bool {
	var root map[string]any
	if json.Unmarshal(stripJSONC(raw), &root) == nil {
		if k, _ := root["llm_api_key"].(string); strings.HasPrefix(k, "apx_") {
			return true
		}
	}
	return false
}

func applyOpenHands(ctx applyContext, res *Result) error {
	res.Snippet = fmt.Sprintf(
		"OpenHands (~/.openhands/settings.json):\n"+
			"  llm_base_url: %s\n"+
			"  llm_api_key:  %s\n"+
			"  llm_model:    openai/%s\n"+
			"  Models:       %d enabled\n",
		ctx.baseURL, ctx.key, ctx.effectiveModels[0], ctx.enabledCount,
	)
	if ctx.apply && ctx.path != "" {
		bak, err := mergeJSONFile(ctx.path, func(root map[string]any) {
			root["llm_base_url"] = ctx.baseURL
			root["llm_api_key"] = ctx.key
			root["llm_model"] = "openai/" + ctx.effectiveModels[0]
		})
		if err != nil {
			return err
		}
		res.Applied = true
		res.Backup = bak
		res.Message = fmt.Sprintf("Configured OpenHands (%d models) in %s", ctx.enabledCount, ctx.path)
	}
	return nil
}

func disconnectOpenHands(path string) (bool, string, error) {
	removed := false
	bak, err := mergeJSONFile(path, func(root map[string]any) {
		if k, _ := root["llm_api_key"].(string); strings.HasPrefix(k, "apx_") {
			delete(root, "llm_api_key")
			delete(root, "llm_base_url")
			removed = true
		}
	})
	if err != nil {
		return false, "", err
	}
	return removed, bak, nil
}
