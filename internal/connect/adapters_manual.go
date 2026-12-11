package connect

import "fmt"

func init() {
	registerAdapter("vibekanban", targetAdapter{apply: applyVibeKanban})
	registerAdapter("warp", targetAdapter{apply: applyWarp})
	registerAdapter("conductor", targetAdapter{apply: applyConductor})
	registerAdapter("copilot", targetAdapter{apply: applyCopilot})
	registerAdapter("gemini", targetAdapter{apply: applyGemini})
	registerAdapter("amp", targetAdapter{apply: applyAmp})
	registerAdapter("agy", targetAdapter{apply: applyShellEnv})
}

func applyVibeKanban(ctx applyContext, res *Result) error {
	res.Snippet = fmt.Sprintf(
		"Vibe Kanban -> Settings -> Agents -> JSON Editor:\n"+
			"  {\n"+
			"    \"agent_servers\": {\n"+
			"      \"apx\": { \"type\": \"custom\", \"command\": %q, \"args\": [\"acp\"] }\n"+
			"    }\n"+
			"  }\n"+
			"  Models: %d enabled (auto-discovered via ACP)\n",
		ctx.apxBin, ctx.enabledCount,
	)
	res.Message = "Paste the JSON snippet into Vibe Kanban -> Settings -> Agents -> JSON Editor."
	return nil
}

func applyWarp(ctx applyContext, res *Result) error {
	res.Snippet = fmt.Sprintf(
		"Warp -> Settings -> AI / Custom ACP Agent:\n"+
			"  Command:  %s acp\n"+
			"  Base URL: %s\n"+
			"  API Key:  %s\n"+
			"  Models:   %d enabled\n",
		ctx.apxBin, ctx.baseURL, ctx.key, ctx.enabledCount,
	)
	res.Message = "Copy Warp ACP / OpenAI-compatible settings above."
	return nil
}

func applyConductor(ctx applyContext, res *Result) error {
	res.Snippet = fmt.Sprintf(
		"Conductor / Emdash / Superset — Custom ACP Agent:\n"+
			"  Command:  %s\n"+
			"  Args:     acp\n"+
			"  Base URL: %s\n"+
			"  API Key:  %s\n"+
			"  Models:   %d enabled\n",
		ctx.apxBin, ctx.baseURL, ctx.key, ctx.enabledCount,
	)
	res.Message = "Copy ACP / OpenAI-compatible settings above."
	return nil
}

func applyCopilot(ctx applyContext, res *Result) error {
	res.Snippet = fmt.Sprintf(
		"GitHub Copilot CLI — OpenAI-compatible BYOK / ACP:\n"+
			"  Base URL: %s\n"+
			"  API Key:  %s\n"+
			"  ACP Cmd:  %s acp\n"+
			"  Models:   %d enabled (default: %s)\n",
		ctx.baseURL, ctx.key, ctx.apxBin, ctx.enabledCount, ctx.effectiveModels[0],
	)
	res.Message = "Copy GitHub Copilot CLI settings above."
	return nil
}

func applyGemini(ctx applyContext, res *Result) error {
	res.Snippet = fmt.Sprintf(
		"Gemini CLI — OpenAI/Anthropic gateway exports or ACP:\n"+
			"  export OPENAI_BASE_URL=%q\n"+
			"  export OPENAI_API_KEY=%q\n"+
			"  ACP Cmd: %s acp\n"+
			"  Models:  %d enabled%s\n",
		ctx.baseURL, ctx.key, ctx.apxBin, ctx.enabledCount, ctx.loopNote,
	)
	res.Message = "Copy Gemini CLI settings above."
	return nil
}

func applyAmp(ctx applyContext, res *Result) error {
	res.Snippet = fmt.Sprintf(
		"Sourcegraph Amp — ACP & OpenAI-compatible gateway:\n"+
			"  ACP Cmd:  %s acp\n"+
			"  Base URL: %s\n"+
			"  API Key:  %s\n"+
			"  Models:   %d enabled\n",
		ctx.apxBin, ctx.baseURL, ctx.key, ctx.enabledCount,
	)
	res.Message = "Copy Amp settings above."
	return nil
}

func applyShellEnv(ctx applyContext, res *Result) error {
	res.Snippet = fmt.Sprintf(
		"export OPENAI_BASE_URL=%q\n"+
			"export OPENAI_API_KEY=%q\n"+
			"export ANTHROPIC_BASE_URL=%q\n"+
			"export ANTHROPIC_API_KEY=%q\n"+
			"# Native ACP stdio server (%d models):\n"+
			"# %s acp\n",
		ctx.baseURL, ctx.key, ctx.anthURL, ctx.key, ctx.enabledCount, ctx.apxBin,
	)
	res.Message = "Shell exports ready."
	return nil
}
