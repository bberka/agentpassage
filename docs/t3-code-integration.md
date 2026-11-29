# T3 Code integration

What T3 Code reads from apx. These were found by reading the installed T3 Code nightly app in November 2026, so check them again after a T3 Code update. When you change one, assert the field in a test.

## Models and chat (`apx acp`)

T3 Code runs `apx acp` through its ACP registry provider.

- **Model names:** the `name` of each model option. apx builds them in `internal/acpbridge/names.go` and the router.
- **Model IDs changed for agents whose model IDs start with their own provider:** OpenCode's `opencode/beam-free` is now listed as `opencode/beam-free` in `apx acp` `availableModels` and `GET /v1/models`, not `opencode/opencode/beam-free`. The old ID still routes and is not listed, so a saved selection keeps working. Hosts that stored the old ID are accepted in `session/set_model`, `session/set_config_option` (`configId` `model`), `session/load`, `session/resume` and `session/fork`. The bridge stores and reports the listed ID (`currentModelId`, or the model option's `currentValue`), so the dropdown shows one row, and the prompt goes to the agent as `opencode/beam-free`. `session/new` takes no model from the host in apx, so it has no old-ID path. A model an agent reports under `<backend>/<model>` that a direct `<backend>` account already serves is switched off when first discovered. It is not listed or served until the user turns it on in the Models screen.
- **Thinking effort:** in `apx acp` (`session/new`, `session/set_config_option`, and `session/update` with `sessionUpdate: "config_option_update"`), a `configOptions` entry with `id: "thought_level"`, `category: "thought_level"`, `type: "select"`, `currentValue`, and `options` (`{value, name}`). In `GET /v1/models`, each reasoning-capable model entry in `data` includes `reasoning_efforts` (array of effort level strings). Both are omitted for models without upstream reasoning support so T3 Code does not show a reasoning selector for them.
- **Mode menu:** hidden unless `[acp] expose_modes = true`. With no mode from the host, apx follows the account's `permission_mode` for permission requests and sends the agent no mode, so each agent uses its own default. Claude's default is `auto`, whose safety check can deny an action without asking the host.
- **Skills and slash commands:** T3 Code reads them only from the `available_commands_update` session update. A command whose name starts with `$` is a skill. apx passes an ACP agent's commands through as the agent sends them, followed by the skills in the project's `.agents/skills` and `.claude/skills` and the same folders in your home. It sends the skills after `session/new`, `session/load`, `session/resume` and `session/fork`, then opens the agent's session in the background so its commands arrive before the first prompt, and again after a model switch. A typed command reaches the agent unchanged while its session is live or was resumed. When the first prompt after a restart or an account switch replays the history instead (see Agent session), a command in that prompt reaches the agent as text. When a prompt mentions `$name`, apx adds the path of that `SKILL.md` for the agent.
- **Agent session:** apx stores the agent's own session ID in the conversation's file (`sessions/<id>.json` in the data directory, field `agent_session`: IDs and a hash of the user turns, no prompt text). After `apx acp` restarts it reopens that session with `session/resume`, or with `session/load` when the agent advertises only `loadSession`, and the first prompt carries only the new message. The host's model and mode are applied as on a new session. What the agent replays during `session/load` is not sent to the host, which still gets only apx's own replay of the saved turns in reply to its `session/load`. apx sends the whole history as text when another account answers, the agent advertises neither method, the call fails, the saved turns no longer match what the session saw, the folder changed, the agent's command, environment or sandbox settings changed, or the entry is older than 30 days.
- **Cancel:** a cancelled turn keeps the agent session when the agent ends it with stop reason `cancelled`. The reply to the cancelled `session/prompt` (`stopReason: "cancelled"`) arrives once the agent has ended the turn, or after 5 seconds, and a prompt sent over a running turn starts after that. A cancelled or failed turn is saved at once, so `session/load` after a restart replays its user message as a `user_message_chunk`. Before, it was saved only with the next completed turn.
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
