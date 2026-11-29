# T3 Code integration

What T3 Code reads from apx. These were found by reading the installed T3 Code nightly app in November 2026, so check them again after a T3 Code update. When you change one, assert the field in a test.

## Models and chat (`apx acp`)

T3 Code runs `apx acp` through its ACP registry provider.

- **Model names:** the `name` of each model option. apx builds them in `internal/acpbridge/names.go` and the router.
- **Model IDs changed for agents whose model IDs start with their own provider:** OpenCode's `opencode/beam-free` is now listed as `opencode/beam-free` in `apx acp` `availableModels` and `GET /v1/models`, not `opencode/opencode/beam-free`. The old ID still routes and is not listed, so a saved selection keeps working. Hosts that stored the old ID are accepted in `session/set_model`, `session/set_config_option` (`configId` `model`), `session/load`, `session/resume` and `session/fork`. The bridge stores and reports the listed ID (`currentModelId`, or the model option's `currentValue`), so the dropdown shows one row, and the prompt goes to the agent as `opencode/beam-free`. `session/new` takes no model from the host in apx, so it has no old-ID path. A model an agent reports under `<backend>/<model>` that a direct `<backend>` account already serves is switched off when first discovered. It is not listed or served until the user turns it on in the Models screen.
- **Image models:** `apx acp` leaves image models (every model of a ComfyUI account, and `dall-e-*`, `gpt-image-*` and `imagen-*`) out of `availableModels` and out of the `model` config option. A saved selection of one falls back to the first chat model. In `GET /v1/models` they stay listed, each with `"model_type": "image"`; chat models have no `model_type`. A host that builds a chat model list from `/v1/models` should skip entries that have it. `connect` writes no image model into T3 Code's or any other tool's config.
- **Thinking effort:** in `apx acp` (`session/new`, `session/set_config_option`, and `session/update` with `sessionUpdate: "config_option_update"`), a `configOptions` entry with `id: "thought_level"`, `category: "thought_level"`, `type: "select"`, `currentValue`, and `options` (`{value, name}`). In `GET /v1/models`, each reasoning-capable model entry in `data` includes `reasoning_efforts` (array of effort level strings). Both are omitted for models without upstream reasoning support so T3 Code does not show a reasoning selector for them.
- **Mode menu:** hidden unless `[acp] expose_modes = true`. With no mode from the host, apx follows the account's `permission_mode` for permission requests and sends the agent no mode, so each agent uses its own default. Claude's default is `auto`, whose safety check can deny an action without asking the host.
- **Skills and slash commands:** T3 Code reads them only from the `available_commands_update` session update. A command whose name starts with `$` is a skill. apx passes an ACP agent's commands through as the agent sends them, followed by the skills in the project's `.agents/skills` and `.claude/skills` and the same folders in your home. It sends the skills after `session/new`, `session/load`, `session/resume` and `session/fork`, then opens the agent's session in the background so its commands arrive before the first prompt, and again after a model switch. A typed command reaches the agent unchanged while its session is live. After a restart or an account switch the first prompt replays the history, so a command in that prompt reaches the agent as text. When a prompt mentions `$name`, apx adds the path of that `SKILL.md` for the agent.
- **MCP servers:** apx passes the `mcpServers` from `session/new` to the agent and adds the ones from your own agent config. See [MCP servers](acp-backends.md#mcp-servers).
- **Updates:** a running `apx acp` process keeps its binary until T3 Code restarts it.
- **API-key tool markup:** when an API-key model's reply is tool-call markup written as text, `session/prompt` fails with JSON-RPC error `-32000` and the message `The model tried to call a tool. API-key models have no tools through apx, so pick an agent model for work that needs files or commands.` The markup is not sent as an `agent_message_chunk` when it can be held until the line is recognised. A fenced code block that quotes the markup is a normal answer.

## Usage limits (CLIProxyAPI compatibility)

T3 Code's Limits view reads apx as a CLIProxyAPI server through `/v0/management/*`, which needs an admin key. Handlers are in `internal/gateway/cliproxy_compat.go`.

| Account | Provider name apx sends | What T3 Code reads |
|---|---|---|
| Codex | `codex` | the `wham/usage` reply |
| Claude | `claude` | the `oauth/usage` reply; per-model limits come from `limits` entries with `kind: "weekly_scoped"` |
| AGY | `antigravity` | `retrieveUserQuotaSummary` groups with 5h and weekly buckets |
| Grok | `xai` | the `v1/billing?format=credits` reply |

T3 Code has no usage reader for other providers, so DeepSeek balances show only in apx.
