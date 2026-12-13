# ACP backends & custom descriptors

`apx` drives subscription CLIs through the **Agent Client Protocol (ACP)** over stdio JSON-RPC 2.0. It runs the official CLI binary installed on the apx machine, and apx does not change how that binary identifies itself. Outside ACP, the Grok usage check reads the Grok CLI's sign-in token, calls xAI's billing endpoint itself and identifies as `grok-cli`.

## Where agents run

ACP and CLI agents run on the machine where apx runs. A request from another device still reads files and runs commands on the apx machine, and `X-Apx-Cwd` names a folder there. OpenAI and Anthropic `tools` sent by your client are not passed to these agents, so your client can't run their tools for them.

- To work on a device's own files with a subscription agent, install apx on that device and sign in there.
- Through a remote apx, only API-key and local models return [tool calls](api-reference.md#tool-calls) for your client to run.

## How ACP mode works

1. When a request targets an ACP account, `apx` lazily spawns that account's official CLI command in an isolated profile directory:
   ```
   <data-dir>/profiles/<backend>/<account>/
   ```
2. `apx` performs the ACP `initialize` handshake (`protocolVersion: 1`), opens or reuses a session (`session/new`), optionally selects the requested model (`session/set_config_option` / `session/set_model`), and executes `session/prompt`.
3. Streaming `session/update` notifications (`agent_message_chunk`, and optionally `tool_call`/`tool_call_update`) are converted into OpenAI or Anthropic SSE deltas in real time.
4. OpenAI `tools` and `functions` parameters are ignored for ACP backends because ACP agents run their own tools. Responses include `X-Apx-Tools-Ignored: true` when client tools were sent.

## Sessions & working directory

- **Session reuse:** Pass `X-Apx-Session: <id>` (or set the OpenAI `user` / Anthropic `metadata.user_id` field). Subsequent requests with the same key reuse both the sticky account and the live ACP session.
- **No session hint:** Each request opens a fresh ACP session.
- **Working directory:** Pass `X-Apx-Cwd: /path/to/dir` per request, or configure a default working directory per account on the **Accounts** screen (`e`).

## Permission handling

When an ACP agent calls `session/request_permission`, `apx` answers it with the account's `permission_mode` (press `p` on the Accounts screen to cycle):

- `deny`: Rejects tool permission requests automatically.
- `ask`: Opens an interactive approval modal in the TUI (`[y] Approve once / [n] Deny`). In headless mode (`--no-tui`), falls back to deny. Under `apx acp`, the request goes to the host.
- `auto-approve`: Approves tool permission requests for that account without asking anyone, the host included. This is the default when `permission_mode` is not set.

`apx acp` hosts (T3 Code, Zed and other ACP clients) own permissions by default. Newly added accounts leave `permission_mode` unset so the host's choice decides; setting an explicit `permission_mode` on an account overrides host ownership when the host has not chosen a mode. Once a host sets a session mode (`session/set_mode` or `session/set_config_option` with `configId: "mode"`), apx applies it immediately to any open upstream session and maps it across ACP, CLI, external harnesses, and built-in API-key tools:

- Manual (`default`): `ask`, so each mutating or shell request goes to the host (`session/request_permission`). Selecting `reject_once` or `reject_always` denies execution.
- Accept edits (`acceptEdits`): auto-approves workspace file edits while still asking the host for shell commands and external/MCP actions.
- Auto / Full access (`auto`, `bypassPermissions`): `auto-approve`, so the host is never asked.
- Plan (`plan`): allows read and search operations while denying edits and shell commands (and maps to `plan` / `read-only` on supported agents and CLIs).

Until the host sets a mode, and while `[acp] expose_modes` is off (the default), accounts without an explicit `permission_mode` forward permission prompts to the host and do not force auto-approve flags or `INITIAL_AGENT_MODE=agent-full-access`. apx shows no Mode menu of its own by default. To show apx's Mode menu (Manual, Accept edits, Auto, Full access, Plan):

```toml
[acp]
  expose_modes = true
```

With the menu shown, new sessions start in Auto.

## Tool activity streaming

In Settings (`7`), toggle ACP Tool Activity:
- `drop` (**default**): Only assistant text chunks are streamed.
- `text`: Formats tool calls and updates inline as plain text (e.g. `[tool: read_file]`).

## Built-in ACP descriptors

| ID | Name | Detect Binary | Isolation Mechanism |
|---|---|---|---|
| `agy` | Google Antigravity | `agy` | `--gemini-dir {profile}/.gemini --app-data-dir antigravity-cli` (real `HOME`) |
| `gemini` | Gemini CLI | `gemini` | `GEMINI_CLI_HOME={profile}`, `XDG_CONFIG_HOME={profile}/.config` |
| `hermes` | Hermes Agent | `hermes acp` | `HERMES_HOME={profile}` |
| `codex` | OpenAI Codex (ACP) | `codex-acp` | `CODEX_HOME={profile}` |
| `claude` | Claude Code (ACP) | `claude-agent-acp` | `CLAUDE_CONFIG_DIR={profile}` |
| `custom-acp` | Custom ACP Command | *(user supplied)* | Custom command & env with `{profile}` substitution |

Since 2026-06-18 Gemini CLI serves only API keys and Gemini Code Assist Enterprise; use `agy` for personal Google accounts. ([Google's notice](https://github.com/google-gemini/gemini-cli/discussions/28017))

agy 1.5 keeps one sign-in in the shared OS keyring (Windows Credential Manager on Windows) unless it believes it runs over SSH, so apx sets `SSH_CONNECTION` for agy sessions, sign-ins and usage polls, and the direct CLI profile moves `USERPROFILE` on Windows as well. Each profile then holds its own sign-in in `{profile}/.gemini/antigravity-cli/antigravity-oauth-token`, and an account without one is shown as needing a sign-in instead of using the host's session.

> **Terms notice:** Check each provider's terms of service before driving a subscription CLI from third-party clients or across multiple accounts.

## Adding custom descriptors (`backends.d/*.yaml`)

Drop a YAML file into `<data-dir>/backends.d/` (on Linux, `~/.config/agentpassage/backends.d/`) to add or override an ACP tool without rebuilding `apx`:

```yaml
id: myagent
name: My ACP Agent
detect: myagent
command: ["myagent", "acp", "--stdio"]
profile_args: ["--data-dir", "{profile}"]
profile_env:
  MYAGENT_HOME: "{profile}"
login: ["myagent", "login", "--data-dir", "{profile}"]
default_models:
  - default
  - myagent-pro
terms_note: "Runs the official myagent CLI over ACP."
```

Every `{profile}` placeholder in `command`, `profile_args`, `profile_env`, and `login` is expanded to the account's isolated profile directory. For unsandboxed accounts where `HOME` or `XDG_CONFIG_HOME` is overridden, `apx` preserves `GH_CONFIG_DIR` (and `GIT_CONFIG_GLOBAL` when a host global Git config exists), unless already set, so `gh` and `git` keep using your host login and identity.

## Skills

`apx acp` lists the skills it finds to the host: the project's `.agents/skills` and `.claude/skills`, then the same folders in your home. A project skill wins over a user skill with the same name.

Accounts run in isolated profiles that hide your agent's own folders, so apx links your skills into each profile before a request. A skill you add to an agent reaches every account of that agent:

| Agent | Skills linked from |
|---|---|
| Claude | `~/.claude/skills`, `~/.agents/skills` |
| Codex | `~/.codex/skills` (Codex reads `~/.agents/skills` itself) |
| Antigravity | `~/.gemini/config/skills`, `~/.agents/skills` |
| Grok | `~/.grok/skills`, `~/.agents/skills` |
| Cursor | `~/.cursor/skills`, `~/.agents/skills` |
| Pi | `~/.pi/agent/skills` (Pi reads `~/.agents/skills` itself) |
| OpenCode | `~/.config/opencode/skills` (OpenCode reads `~/.agents/skills` itself) |
| Gemini | `~/.gemini/skills` (Gemini reads `~/.agents/skills` itself) |
| Cline | `~/.cline/skills`, `~/.agents/skills` |
| Muse Code | `~/.config/muse/skills`, `~/.claude/skills`, `~/.codex/skills`, `~/.agents/skills` |
| Any other | `~/.config/<agent>/skills` and `~/.config/agents/skills` (`<agent>` is the backend ID without `-acp`) |

CLI-backend accounts get the same skills.

The agent's own folder wins over `~/.agents/skills` for a shared name. apx never replaces an entry already in a profile, and removes only its own links to skills you deleted. It doesn't install or update skills; use your skill manager for that.

## Choosing what is shared

One choice covers every account. A new MCP server or plugin, or one whose command, address, path or version changed, stays off until you approve it. A new skill is on. Servers that your accounts already got before you upgraded stay on.

Review them on the TUI Accounts screen (`s`), which also opens after setup and at start when a tool waits, or with the CLI:

```bash
apx tools list
apx tools on browse
apx tools on my-plugin@marketplace --plugin
apx tools off pr --skill
```

apx's own server, `apx`, is always in the list and is off until you turn it on. It gives an agent the [`generate_image` tool](api-reference.md#generate_image-for-agents).

apx stores names and a fingerprint of each server's command or address (and each plugin's path and version) in `tools.json` in its data directory, never env values or headers. A change applies to new sessions. Accounts that use your own agent setup or run in a sandbox aren't affected. Project skills are always on, and agents that read `~/.agents/skills` themselves (see the table above) still see a skill you switched off.

## Plugins

Claude and Codex plugins installed on the host can be shared with isolated, non-sandboxed accounts:

| Agent | Discovered from | Shared into profile |
|---|---|---|
| Claude | `~/.claude/plugins/installed_plugins.json` and `~/.claude/plugins/<name>/` | `plugins/installed_plugins.json`, `settings.json` (`enabledPlugins`), and symlinks under `plugins/` |
| Codex | `~/.codex/plugins/cache/<marketplace>/<plugin>/<version>/` and `~/.codex/plugins/<name>/` | Symlinks under `plugins/` and `plugins/cache/`, plus `[plugins.<name>]` in `config.toml` |

Plugins start off until you approve them with `apx tools on <name> --plugin` or the TUI Accounts screen (`s`). Turning a plugin off removes its symlink and profile enablement entry without touching unrelated settings.

## MCP servers

`apx acp` sessions also get the MCP servers from your own agent config, read when the session starts:

| Agent | Read from |
|---|---|
| Claude | `~/.claude.json` (user servers and the project's local servers) |
| Codex | `~/.codex/config.toml` |
| Antigravity | `~/.gemini/config/mcp_config.json` |
| Grok | `~/.grok/config.toml` |
| Cursor | `~/.cursor/mcp.json` |
| Gemini | `~/.gemini/settings.json` |
| OpenCode | `~/.config/opencode/opencode.json` and `opencode.jsonc` |
| Pi | `~/.pi/agent/mcp.json`, linked into the account's profile (its adapter ignores servers sent over ACP) |
| Cline | `~/.cline/data/settings/cline_mcp_settings.json` |
| Muse Code | `~/.config/muse/settings.json` |
| Kilo | `~/.config/kilo/` (`kilo.json`, `opencode.json` and their `.jsonc` forms) |
| Goose | `~/.config/goose/config.yaml` (command and streamable HTTP extensions) |
| Amp | `~/.config/amp/settings.json` and `settings.jsonc` |

Other agents get no servers from apx. Those that apx isolates only through `XDG_CONFIG_HOME` still read files in your home folder, but not ones under `~/.config`.

apx sends these servers over ACP; whether an agent uses them is up to the agent. This is tested live with OpenCode, but not with Cline, Muse Code, Kilo, Goose, Amp, Cursor or Gemini.

CLI-backend accounts used through `apx acp` get the servers for one run at a time:

| CLI backend | How |
|---|---|
| `claude` | `--mcp-config` with a temporary file |
| `codex` | `-p` with a temporary profile file |
| `opencode` | `OPENCODE_CONFIG_CONTENT` |
| `agy` | `mcp_config.json` in its profile, restored after the run |
| `grok` | `config.toml` in its profile, restored after the run |
| `cursor` | `mcp.json` in its profile and `--approve-mcps`, restored after the run |
| `gemini` | `settings.json` in its profile, restored after the run |

None of `agy`, `grok`, `cursor` or `gemini` has a per-run MCP flag. apx merges the approved servers into the config file their isolated profile already reads, then puts the file back, so an API request that starts the same account later finds no servers. An account with a custom command gets none either. The CLI's own permission rules still apply to MCP tools.

A server the host sends wins over one with the same name. Disabled servers are skipped, as are HTTP and SSE servers when the agent doesn't accept them. Servers that need an OAuth sign-in stored by the agent aren't covered. Each server starts with your real home folder, so it keeps its own settings and sign-ins.

HTTP API requests never get these servers, because anyone with an API key could then use them. For Pi, API requests start it with `--no-mcp`. That switch covers Pi's built-in MCP support, not an extension that replaces it. To turn this off for `apx acp` too:

```toml
[acp]
disable_host_mcp = true
```

Accounts with `use_host_profile = true` read your config directly, so apx adds nothing to them.

Accounts with a [sandbox](routing-and-security.md#agent-sandbox-linux-optional) get no shared skills and none of your MCP servers.

A `bwrap` sandbox can also take the agent off your machine's network with [`sandbox_network`](routing-and-security.md#network). An MCP server that runs as a local program starts inside the sandbox and shares that network: with `"proxy"` it reaches public hosts only if it follows the proxy variables, and with `"none"` it reaches nothing. A remote (HTTP) MCP server on `localhost` or your local network is unreachable with either.
