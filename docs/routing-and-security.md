# Routing, account pools & security

## Model namespace

Every enabled account contributes models to one merged namespace served at `GET /v1/models`:

- **Pooled model:** `<backend>/<model>` (e.g. `agy/gemini-3.1-pro`, `deepseek/deepseek-chat`). It is routed across matching accounts using the active routing rule.
- **Manual account targeting:** `<backend>/<account>/<model>` (e.g. `agy/work/gemini-3.1-pro`, `agy/personal/gemini-3.1-pro`). It always routes to that exact account.
- **Aliases & overrides:** On the **Models** screen (`3`), press `a` to assign short aliases (e.g. `pro` for `agy/work/gemini-3.1-pro`), `r` to rename a model (the NAME column shows what clients see; save a blank name to restore the automatic one), or `h` to hide models from `/v1/models`.

## Routing strategies

Configured per model pattern (`agy/*`, `deepseek/deepseek-chat`, or `*`) on the **Routing** screen (`4`):

| Strategy | Behavior | Subscription Accounts |
|---|---|---|
| `failover` **(default)** | Uses the primary account fully and switches to the next account only when the active one hits quota/429, cooldown, concurrency cap, or outage. | Recommended default |
| `sticky` | Keeps a session (`X-Apx-Session` or `user`) pinned to one account; new sessions start on the primary account (never alternating/rotating). | Enabled by default |
| `manual` | Routes to the exact account named in `<backend>/<account>/<model>` or `<prefix><model>`. | Enabled by default |
| `most-quota` | Picks the eligible account with the lowest quota use for the requested model. Ties keep account order. | No opt-in required |
| `fastest` | Picks the eligible account with the lowest recent average latency. An account with no measurement yet goes first. | No opt-in required |
| `round-robin` | Rotates new threads/requests across eligible accounts. Intended for API-key pools. | **Blocked unless explicitly opted in** (ban-risk confirmation required) |
| `least-busy` | Picks the eligible account with the fewest in-flight requests. Intended for API-key pools. | **Blocked unless explicitly opted in** (ban-risk confirmation required) |

**Free-first OpenRouter route:** add the free-only OpenRouter account first and the paid OpenRouter account second. Both use the `openrouter` backend, so `openrouter/<model>:free` goes to the free account, and `failover` moves it to the paid account when the free daily cap returns 429. The paid account then spends credits, so skip that second account if you want free calls only. Providers with different free models (Google, Groq, Cloudflare) do not share model IDs, so they do not fail over to each other.

### Why `round-robin` and `least-busy` require explicit confirmation

Spreading or alternating traffic across multiple subscription accounts (ACP and CLI agents, and OpenCode Go keys) can violate provider Terms of Service and cause account bans. Both strategies work freely for API-key pools, while `apx` prompts with a ban-risk warning in the TUI and blocks subscription accounts at runtime unless `subscription_warning_acked = true` is explicitly confirmed on that rule. For subscriptions, stick with the default primary-first `failover`.

## OpenCode Go

[OpenCode Go](https://opencode.ai/docs/go/) is a subscription with an HTTP API. Add it as an API-key account (`apx add --kind api_key --backend opencode-go --name main`, or **OpenCode Go** in the add-account picker) with a Go API key from the OpenCode console. Its chat models are then served on every apx endpoint as `opencode-go/<model>`, for example `opencode-go/kimi-k3`, to any client and not only to the OpenCode agent.

OpenCode monitors Go traffic and asks clients to identify themselves and to name each conversation. apx sends this to Go and to no other provider:

- `User-Agent: apx/<version>` on every request.
- `x-opencode-session` on chat requests. If your client already sends that header, apx forwards it unchanged. Otherwise apx sends `apx-` followed by 32 hex characters of a SHA-256 hash, so no local session ID or prompt text is in the header. The hash is of the account and the conversation's session ID when apx has one (`X-Apx-Session`, or the host's session in `apx acp`). A client's own session header counts too: Codex's `session-id` (or `thread-id`) on `/v1/responses`, and Claude Code's `X-Claude-Code-Session-Id` on `/v1/messages`, each after the apx headers and before a plain request. A plain request names no conversation, so the hash is then of the account, the system prompt and the first user message, plus the `user` field when the request has one. That stays the same for every turn of a conversation, but two conversations that open with the same text get the same ID. A request with no system prompt and no user text gets no header.

apx reads the model list from `/inference/go/v1/models` and lists only the chat models, with the names and reasoning levels that list gives. Chat goes to Go's OpenAI-compatible API, which serves every text model.

The plan's terms are yours to follow. Go is meant for coding agents, so apx treats the account as a subscription: `failover` is the default, and `round-robin` and `least-busy` need the same confirmation as for agent accounts. apx reads Go's 5-hour, weekly and monthly meters and shows them in `apx usage` and the Usage screen. Routing uses those meters for paid models: a used-up meter sends the request to another Go account or another model before Go has to refuse it. Free models skip the meters because Go serves them past every limit; apx keeps the model list's `cost` with the account to tell them apart. An account with **Extra Usage** also keeps serving past the meters from its Console credit, so a used-up meter does not block it; set that on the account screen, with `apx add --extra-usage`, or with `extra_usage = true` in the account's config. A model whose list does not say whether it is free yet, such as just after an upgrade, also skips the meters until the next model fetch. A weekly limit you set on the account still applies. The model list is public, so apx checks the key against Go's usage endpoint when it tests the account. Usage shows the list price of the same tokens for models in the price table, and counts the others as unpriced.

## Vercel Token Pass

[Vercel Token Pass](https://vercel.com/docs/ai-gateway/token-pass) is a monthly subscription on Vercel AI Gateway (`https://ai-gateway.vercel.sh/v1`) that covers featured open-weight models. Add it as an API-key account (`apx add --kind api_key --backend vercel-token-pass --name main`, or **Vercel Token Pass** in the add-account picker) with either a Token Pass-scoped API key (`vercel ai-gateway api-keys create --token-pass`) or a standard AI Gateway API key.

- **Models:** Vercel's `/v1/models` list is public and includes the entire AI Gateway catalog, so apx filters discovery to the featured Token Pass models and reads their display names and `reasoning_options` effort levels. You can still add extra model IDs manually in the model picker or via `--models`.
- **Key validation and credits:** Because `/v1/models` is public, apx checks the key against `/v1/credits` when testing the account. Invalid keys return HTTP 401 and fail the test. Token Pass-scoped keys receive HTTP 403 on `/v1/credits`, which apx accepts as valid authentication and tracks usage locally; standard AI Gateway keys return HTTP 200 and show live team credit balances in `apx usage`.
- **Limits and routing:** Token Pass is treated as a subscription (`failover` by default; `round-robin` and `least-busy` require confirmation). HTTP 429 (5-hour window cap) and HTTP 403 allowance-exhausted responses are classified as rate limits so apx can cool down or fail over instead of marking the key signed out. New accounts default to `active_hours = "deepseek-off-peak"`, which blocks only DeepSeek models during DeepSeek peak hours while keeping Kimi, GLM, and Ergo available 24/7 (clear `active_hours` in the account editor to allow DeepSeek during peak hours).

## Project-based routing

As a local proxy, `apx` routes by project using an explicit identifier supplied by the client:

1. **Project-scoped API key (recommended for isolation):**
   ```sh
   apx keys create work-bot --role client --project work
   ```
   Every request using that key is automatically pinned to `project = "work"` for both routing and usage reporting (the key cannot spoof another project via header).
2. **Per-request header (for admin or unscoped keys):**
   Pass `X-Apx-Project: work` (or legacy `X-Acpx-Project`).

Configure project-scoped routing rules with `apx routing add <pattern> --project <name>` or `p` in the TUI (`4 Routing`). Matching project rules always take priority over global rules.

## Conversations and agent sessions

An ACP or CLI account continues its own session for a conversation only when the request's earlier user messages are the ones that session saw. Otherwise apx starts a new session and sends the whole history. A request with only the newest message also continues a conversation named by `X-Apx-Session` or `previous_response_id`, but not one named only by the OpenAI `user` field or Anthropic `metadata.user_id`. Each client key has its own sessions. A session of an API conversation closes after an hour without use.

### Auto compact

Off by default. Set `auto_compact_percent` (50 to 95), `auto_compact_tokens`, or `auto_compact_idle_seconds` to shrink a conversation before its context fills or its prompt cache expires:

```toml
[sessions]
  auto_compact_percent = 80
  auto_compact_tokens = 150000      # or a fixed number of context tokens
  auto_compact_idle_seconds = 3300  # optional: compact after idle (e.g. 55m for a 1h cache, 82800 for 24h)
```

Set either or both of the size thresholds; whichever is reached first compacts. `auto_compact_tokens` needs no `context_window`. When `auto_compact_idle_seconds` is set, apx arms a one-shot idle timer after each turn (once the conversation has enough context to be worth compacting, at least 8,000 tokens or the configured threshold if smaller) and compacts in the background while the provider's prompt cache is still warm.

- **ACP agent sessions:** when the agent's context reaches the threshold (from `usage_update`, or from the session's token usage/character estimate when `usage_update` is omitted), apx compacts it before the next turn or after `auto_compact_idle_seconds` of idle time while the prompt cache is still warm (holding any incoming turn until compaction finishes). Agents that advertise a native `/compact` command receive `/compact` and have its output dropped; agents without native `/compact` (such as `agy`/Gemini) are summarized on the live warm session and rotated to a fresh upstream session seeded with that summary on the next turn.
- **CLI accounts:** only the Claude Code CLI so far, because it reports its context use. apx reads it from the stream, and before the next resumed turn (or after `auto_compact_idle_seconds` of idle time) it runs `claude --resume <id> "/compact"` and drops the output. The percent uses the context window Claude reports. Other CLI agents are left alone.
- **API-key accounts:** the percent needs `context_window` (tokens) in the account's entry; `auto_compact_tokens` does not. When a request is estimated (about 4 characters a token) at or past the limit, apx asks the same model for a summary of the older messages and sends the system messages, that summary and the current turn. With `auto_compact_idle_seconds`, apx appends the summarize instruction to the last turn's exact message prefix so the provider's prompt cache is hit, stores the summary in memory, and reuses it on the next turn. If the summary call fails, the request goes unchanged. This changes what the model sees, so leave it off if you need exact history.

## Health & protection rules

Applied automatically across all strategies:

- **Hung or failing API providers:** a request ends after 5 minutes of silence while streaming (10 minutes for a non-streaming answer). Three server errors in a row pause an API-key account for 30 seconds.
- **Restricted `agy` account:** apx disables it and pauses your other `agy` accounts for 24h. Restarting apx ends the pause sooner.
- **HTTP 429 / quota / rate limit:** Places that account into cooldown (respecting `Retry-After` headers and parsed reset durations like `"Resets in 48m24s"` up to 6h, or exponential backoff from 60s up to 10m). By default, `failover` switches to the next eligible account (`allow_cross_account_retry_on_429 = true`, toggleable with `4` in Routing).
- **Live quota:** Every strategy skips an account whose quota for the requested model is used up. Only the windows that meter that model count: agy uses its Gemini or Claude & GPT group (Gemini ranks by weekly, but a used-up 5h window still blocks it), and Claude adds the Fable/Opus/Sonnet weekly limit only for that model. If every account looks used up, apx tries them anyway, since quota data can be a few minutes old.
- **Conversations keep their account while it has quota:** Requests that share a session key (`X-Apx-Session`, the OpenAI `user` field, or the ACP session) prefer the account they last succeeded on. When that account runs out of quota or is cooling down after a 429, apx switches the conversation to another eligible account by default. To keep the conversation on the same account and return 429 until quota resets instead:
  ```toml
  [sessions]
    wait_for_reset_when_exhausted = true
  ```
  New conversations always go to an account with quota left.
- **Repeated 401 / 403:** First auth error marks the account `login_needed`. Consecutive auth errors auto-disable the account and display a red health banner.
- **Account restricted / suspended:** Immediately auto-disables the account and displays a critical banner advising you to stop using it.
- **Concurrency caps:** Default `1` concurrent request per subscription (ACP) account and `8` per API-key account.
- **Budgets:** Optional `hourly_limit` and `daily_limit` per account in `config.toml`.
- **Client key spend caps:** Set `daily_budget_usd` or `monthly_budget_usd` on an entry in `[[server.api_keys]]`. Once the key's estimated spend for the calendar day or month (server time) reaches the cap, apx answers its requests with 429 and the time left until the cap resets. `0` means no cap. `GET /v1/models` stays open, and the primary local key has no cap.
- **Low-quota alerts:** apx sends a desktop notification or webhook when any limit crosses `quota_threshold_pct`, if alerts are enabled. That covers account-wide limits and per-model ones (agy Gemini and Claude & GPT, Claude Fable). Each limit alerts once per period:
  ```toml
  [alerts]
    enabled = true
    desktop = true
    quota_threshold_pct = 90
  ```
- **Low-balance alerts:** Set `balance_threshold`, and apx sends one when a prepaid balance drops below that amount, in the balance's own currency. It works for DeepSeek and for OpenRouter keys that have a spending limit, with or without `quota_threshold_pct`. An account with several currencies is low only when all of them are below the threshold, so an unused `0.00 CNY` entry next to a funded USD balance stays quiet. `reminder_hours` repeats the alert while the balance stays low (`0` alerts once). Once the balance is back at or above the threshold, the next drop alerts again:
  ```toml
  [alerts]
    enabled = true
    desktop = true
    balance_threshold = 5.0
    reminder_hours = 24
  ```
  Alerts are on by default: desktop notifications with `quota_threshold_pct = 90`, `balance_threshold = 2` and `reminder_hours = 24`. The thresholds apply to all accounts. Set a threshold to `0` to turn that alert off, or `enabled = false` to turn all alerts off. A config that already has an `[alerts]` section keeps the values written there.

  Balances are checked every 5 minutes, and config changes apply at the next check. Sent alerts are remembered only while apx runs, so a restart can repeat one. Failed desktop or webhook deliveries are logged as warnings.

## Local servers that start on request

A local model server (llama.cpp, ComfyUI, Ollama) can stay stopped until a request needs it. Give its account a start command:

```sh
apx accounts start-command llamacpp/local --timeout 90 -- systemctl --user start inkling.service
apx accounts start-command llamacpp/local            # show it
apx accounts start-command llamacpp/local --clear
```

```toml
[[accounts]]
  base_url = "http://127.0.0.1:8080/v1"
  start_command = ["systemctl", "--user", "start", "inkling.service"]
  start_timeout_seconds = 90   # default 60, at most 600
  stop_command = ["systemctl", "--user", "stop", "inkling.service"]
  stop_after_idle_seconds = 900   # stop after 15 minutes with no request
```

- **When it runs:** a request to the account (chat, embeddings, images, audio, or an `apx acp` turn) finds nothing listening at the base URL. apx runs the command, waits until the server's model list answers, then sends the request. A server that answers with an error is not restarted.
- **Once per start:** requests that arrive while the server is starting wait for the same start, in one apx process or another: a lock file in the data dir keeps the service and each `apx acp` process from running the command at the same moment. A start that fails or times out can still be tried again by a later request, so a command that is safe to run twice, as `systemctl start` is, stays the safer choice.
- **If it does not start:** the request fails with `<account> did not start: ...` and moves to the next account like any other outage. The reason and the command's output (first 4 KB) are in the apx log.
- **Health:** the periodic probe never runs the command. A stopped account shows as `stopped, starts on request` in `apx health` and the TUI, stays in routing, and does not count as unhealthy.
- **No shell:** both commands are lists of arguments, run as is. Put pipes or variables in a script and name the script.
- **Local only:** apx refuses to run either command unless the base URL names `localhost` or a loopback or private IP address.
- **Who stops it:** with `stop_command` and `stop_after_idle_seconds`, apx stops a server it started once no request has used it for that long. The idle time counts requests through every apx process, including a stream that is still being answered, but not use that bypasses apx: a direct `curl` to the server does not keep it alive. Any apx process may run the stop, and a stop that fails is retried on later checks while the server stays idle. A server apx did not start is never stopped. Without a stop command nothing changes: a command that returns, like `systemctl start`, leaves the server running after apx exits, and a command that keeps running (a launcher script that is the server) belongs to the apx process that ran it: apx stops it when that process exits, and so does systemd when the apx service restarts.

**Safety:** any client key that can call one of the account's models can make apx run its start command on this machine. Give such models only to keys you would let do that (`models` on the key).

## Usage limits

Ration a weekly or monthly limit, or a prepaid balance, over days. For example, at most 20 percentage points of each account's weekly limit per day:

```toml
# default for every account
[limits]
every = "1d"    # "1d" to "30d", counted from local midnight, or "pace"
weekly = 20     # percentage points of the whole window
monthly = 5
balance = 1.50  # in the balance's currency
```

`every = "pace"` spreads what is left of a weekly or monthly window evenly over the days until it resets: 60% left and 3 days means about 20% today, and a lighter day leaves more for tomorrow. Under a day left, the rest may be used. If the reset time is unknown, the fixed allowance above stays in force and the status line says so.

An account's `[accounts.limits]` replaces the values it sets, and `-1` removes one. Edit them with Custom usage limits in an account's menu on the TUI Accounts screen, the Custom Usage Limits row in Settings, or `apx limits`.

An account at its limit is skipped, so a conversation moves to the next account. When no account is left, the request fails with 429 and the time left. `apx limits allow <account>` (or `ctrl+a` on the limits screen) frees one more allowance for the current period. Each window has its own allowance and blocks only the models it meters. 5-hour windows are ignored.

The count is approximate:

- Providers report rounded percentages, apx refreshes them every few minutes, and the check happens before a turn, so a long turn can go over.
- Use outside apx counts too, but apx can only block its own requests.
- If apx isn't running when a period starts, counting begins at the first reading.
- An account without live quota data can't be limited; `apx limits` says so.

## Security model

- **Localhost only by default:** Binds to `127.0.0.1:8787`. Binding to a non-loopback address is refused unless `--allow-remote` is passed, which logs an explicit warning.
- **Local API key:** Every `/v1/*` and `/admin/*` endpoint requires the local key via `Authorization: Bearer <key>` or `x-api-key: <key>`. Rotate it anytime from **Settings** (`g`).
- **Secret storage:** API keys are stored in the OS keychain (Secret Service on Linux, Keychain on macOS, Credential Manager on Windows). If no keychain is available, `apx` falls back to `<data-dir>/secrets.json` with `0600` permissions and shows a warning banner in the TUI and `apx doctor`.
- **No secrets in logs:** Known API keys, bearer tokens, and local keys are redacted before entering the in-memory log buffer or `logs/apx.log`.
- **Clean deletion:** Removing an ACP account in the TUI asks for confirmation and permanently deletes its isolated `profiles/<backend>/<account>/` directory.

## Agent sandbox (Linux, optional)

An agent process runs as you and can read and write whatever you can. An account can limit that. It is off by default and set per account in `config.toml`:

```toml
[[accounts]]
name = "work"
backend = "claude"
sandbox = "landlock"                 # or "bwrap"; leave out for no sandbox
sandbox_folders = ["~/src/project"]  # folders sessions may work in
sandbox_read_folders = ["~/go"]      # optional: extra folders the agent may only read
sandbox_network = "proxy"            # optional, bwrap only: "proxy" or "none"
```

By default the sandbox limits files only. **The network stays open unless you set `sandbox_network`:** the agent reaches the internet and services on `127.0.0.1`. See [Network](#network) below.

Not blocked: reading `/etc` and `/proc`, and the network when `sandbox_network` is left out.

**Your desktop session can stay reachable.** The X server and the session bus listen on sockets, and an agent that reaches the X server can read the screen and send keys and clicks to your other windows, terminals included. Whether it can depends on the mode and the kernel:

| The agent reaches | `landlock` | `bwrap` |
|---|---|---|
| Socket files (`/tmp/.X11-unix/X0`, `/run/user/<uid>/bus`, the SSH agent) | no on kernels with Landlock version 9; yes on older ones, if the agent knows the path | no, the files are not there |
| Abstract sockets (the X server's `@/tmp/.X11-unix/X0`, a session bus without a file) | yes before Linux 6.12, no from 6.12 | yes before Linux 6.12, no from 6.12 |

So `bwrap` on Linux 6.12 or newer closes both, and `landlock` closes the socket files too on kernels with Landlock version 9, which treats connecting to a unix socket by its path as file access the sandbox never grants. Sockets made inside the sandbox, such as a tool's own local server, still connect. The X server still asks for its access cookie unless local users are allowed without one (`xhost` lists `SI:localuser:<you>` or `LOCAL:`), which many desktops set up. With `bwrap` the 6.12 protection also needs a `bwrap` that runs without setuid, which is how distributions ship it where user namespaces are open; a setuid `bwrap` runs without it.

Inside the sandbox the agent can:

- write its own profile folder and the folders in `sandbox_folders`;
- read the system folders (`/usr`, `/etc`, `/opt` and the like), the program it runs from (for a Node adapter: the adapter's package and `node`, even when they are under your home folder) and the folders in `sandbox_read_folders`;
- read, but not change, the skills and local MCP servers you share with accounts (see below).

It cannot read or write the rest of your home folder, including `~/.ssh` and other agents' sign-ins. In the apx folder it reaches only its own profile, `profiles/<backend>/<account>/`: not `config.toml`, `secrets.json` or another account's profile.

The agent also starts with a short list of environment variables instead of yours: `PATH`, `HOME`, `USER`, `LOGNAME`, `SHELL`, `LANG`, `LANGUAGE`, `LC_*`, `TERM`, `COLORTERM`, `TZ`, `TMPDIR`, the proxy variables (`HTTPS_PROXY` and the like), `SSL_CERT_FILE`, `SSL_CERT_DIR`, `NODE_EXTRA_CA_CERTS`, what apx sets for the agent and the account's `custom_env`. `SSH_AUTH_SOCK`, the desktop session variables and tokens exported in your shell are dropped. It runs in a terminal session of its own, so it has no terminal to send input to through the terminal device, and it is killed when apx stops. Typing into a terminal window through the X server is a separate route; see the table above.

Which accounts can be sandboxed:

| Agent | ACP account | CLI account |
|---|---|---|
| Claude, Codex, agy, Grok | yes | yes |
| OpenCode | no | no: it hands its work to a background service that runs outside the sandbox |
| Any other agent, custom commands | no | no: the files they need are not mapped |

An account that cannot be sandboxed is refused with "sandbox not supported for this agent yet" and the reason, and its usage check does not start the agent. An agent that apx would start through `npx` or `uvx` is refused too, because those download into your home folder; this happens to a Grok ACP account when the `grok` command is not installed. Usage checks and the account test in the Accounts screen start the agent's own program, so for a sandboxed account they run inside its sandbox as well.

**Shared skills and MCP servers.** A sandboxed account gets the same skills and MCP servers as any other account: the skills that are switched on and the MCP servers you approved in the Tools screen. Both live under your home folder, so apx lets the agent read exactly these and nothing around them:

- each shared skill's folder;
- for each approved MCP server that runs as a local program: the program's files (found the same way as the agent's own), and each file or folder its arguments name. For a script that is its project folder, found by a `package.json`, `pyproject.toml`, `go.mod` or `Cargo.toml` up to three levels above it, or else the script's own folder.

None of it is writable. A skill or server file is left out, and logged, when it is your home folder or above it, when it holds or is inside the apx folder or a socket folder, or when it is reached through a link kept in one of the account's `sandbox_folders`: the agent can write there and could point the link at any file. Other accounts' profiles and `secrets.json` stay unreadable either way.

What an MCP server still cannot do inside the sandbox: write outside the profile and `sandbox_folders`, read its own settings under your home folder unless you list that folder in `sandbox_read_folders`, reach the session bus, or download itself (`npx -y some-server` fails; install the server instead). `apx mcp`, apx's own server, is not given to a sandboxed account because it needs the apx folder. MCP servers the host sends are passed on as before; a local one starts inside the sandbox and fails if it needs files outside it. Remote (HTTP) servers work as they do without a sandbox.

| | `landlock` | `bwrap` |
|---|---|---|
| Needs | Linux 6.2 or newer, nothing to install | the `bwrap` program (bubblewrap) and unprivileged user namespaces |
| Other paths | still exist, access is denied | do not exist |
| `/tmp` | not reachable; temporary files go to `tmp` in the profile | private and empty |
| Tracing other processes (`ptrace`) | refused: Landlock lets a sandboxed process trace only processes inside its own sandbox. This does not depend on the system's `ptrace_scope` setting | refused: the agent has its own process list, so your processes have no ID it could name |
| Signalling other processes | refused from Linux 6.12; allowed on older kernels | refused, for the same reason as tracing |
| `sandbox_network` | not available: the account is refused | `"proxy"` or `"none"` |
| Other terminals (`/dev/pts`) | cannot be opened. The agent cannot make a pseudo-terminal either, so a tool that needs one fails | not visible. The agent has a `/dev/pts` of its own, so tools that need a pseudo-terminal work |

### Network

`sandbox_network` takes the agent off your machine's network. It needs `sandbox = "bwrap"`, which gives the agent a network of its own with nothing in it but a loopback interface.

| `sandbox_network` | The agent reaches |
|---|---|
| left out | everything, as without the setting: the internet, services on `127.0.0.1`, your local network |
| `"proxy"` | public internet hosts, through a proxy apx runs. Not this machine, not your local network |
| `"none"` | nothing. Only for an agent that works offline: the agents apx supports need their provider, so use `"proxy"` for those |

With either value, services on `localhost`, your local network and the host's abstract sockets (the X server, a session bus without a file) are unreachable, over TCP, UDP or anything else, on any kernel. The agent can still open ports on its own loopback, so a tool that starts a local server and talks to it keeps working.

How `"proxy"` works:

- apx listens on a unix socket in your runtime folder and mounts that one socket into the sandbox. A small helper inside listens on the sandbox's `127.0.0.1:3128` and carries connections to the socket.
- The agent is started with `HTTP_PROXY`, `HTTPS_PROXY` and `ALL_PROXY` (and the lower-case names) pointing there, and `NODE_USE_ENV_PROXY=1` so Node's `fetch` follows them. These replace proxy variables from your own environment.
- The proxy forwards plain HTTP and opens `CONNECT` tunnels to any port. It does not read what goes through a tunnel.
- It refuses addresses on this machine and on private networks: loopback (`127.0.0.0/8`, `::1`), private ranges (`10.0.0.0/8`, `172.16.0.0/12`, `192.168.0.0/16`, `fc00::/7`), link-local (`169.254.0.0/16`, which holds the cloud metadata address, and `fe80::/10`), carrier-grade NAT (`100.64.0.0/10`, which Tailscale uses), multicast and reserved ranges. The check is made on the address it connects to, after the name is looked up, so a public name that points at `127.0.0.1` is refused too. A refused request gets `403`.

Limits of `"proxy"`:

- Only programs that follow the proxy variables get out. Checked inside the sandbox: `curl`, and Node's `fetch` and `https` module. A tool that connects by itself (`ssh`, `git` over SSH, a database client) has no route. There is no DNS inside; the proxy looks names up.
- It closes the local network, not the internet. The agent can still send what it can read to any public host.
- apx connects straight to the target. If your machine itself needs a proxy to reach the internet, `"proxy"` does not work yet.
- Checked with `curl` and Node, not yet with a signed-in agent running a real turn.

`landlock` cannot do this, and an account with `sandbox = "landlock"` and `sandbox_network` is refused. Landlock's network rules cover plain TCP only: a process inside can still send UDP, and it reaches any TCP service by opening a Multipath TCP socket, which the rules do not see (checked on Linux 7.3).

Signing in to an account runs outside the sandbox, on the open network, as before.

Rules:

- If `sandbox_network` is set and can't be enforced, apx refuses to start the agent and says why: the account has no sandbox or uses `landlock`, `bwrap` cannot make a network of its own, or the system is not Linux. It never starts the agent on the open network instead. An unknown `sandbox_network` value stops `config.toml` from loading.
- If the sandbox can't be used (old kernel, `bwrap` missing, user namespaces restricted, macOS or Windows), apx refuses to start the agent and says why. It never starts it without the sandbox.
- A session whose working folder is outside `sandbox_folders` is refused. One agent process serves every session of an ACP account and its rules are fixed when it starts, so list each folder the account works in. A CLI account starts one process per request, in the request's folder, and that folder has to be listed too.
- An unknown `sandbox` value stops `config.toml` from loading.
- A folder in `sandbox_folders` or `sandbox_read_folders` is refused when it is your home folder or above it (`~`, `/home`, `/`), or when it holds or is inside the apx folder. Either would open what the sandbox protects.
- A folder is also refused when it is, holds or is inside `/run/user/<uid>` or `$XDG_RUNTIME_DIR`, or is `/run`, `/var/run`, `/dev`, `/proc` or `/sys` or inside one. The session bus, the SSH agent, container daemons and other terminals are files there. Mounted disks under `/run/media` and `/run/mount` are allowed.
- `use_host_profile` cannot be combined with a sandbox; the account is refused.
- Changing these settings replaces the account's running agent process on its next request. So does sharing a new skill or approving a new local MCP server, or removing one: the process can read only what was shared when it started.

Limits today:

- For Codex ACP the adapter's npm package (`@agentclientprotocol/codex-acp`) and the sibling packages it loads, `@openai/codex` with the codex binary among them, are found wherever the `codex-acp` command points, including a Node version manager's or a tool's own install tree.
- A sandboxed account gets no shared plugins. They live under your home folder and nothing makes them readable yet; skills and approved local MCP servers are shared.
- Codex also reads `~/.agents/skills` by itself. A sandboxed Codex account cannot, and gets only the skills apx links into its profile.
- For an ACP account the MCP servers Claude keeps for a single project are not made readable, because one process serves every folder; a CLI account gets them for the folder it runs in.
- Tools the agent runs (git, compilers, package managers) see the same limits. A tool that needs a folder under your home, such as `~/.gitconfig` or `~/go`, needs it in `sandbox_read_folders`.
- A tool that needs a variable outside the list above does not get it; set it per account in `custom_env`.
- With `landlock` on a kernel older than Landlock version 9, sockets in `/run/user` such as the SSH agent stay reachable if the agent knows their path. The agent no longer gets `SSH_AUTH_SOCK`, but the path is easy to guess.
- Signing in from the Accounts screen runs the agent's login command outside the sandbox, with your full environment, for ACP and CLI accounts alike.
- Not checked yet: a signed-in account running a real turn with tool use, a skill or an MCP server. Checked with real agents: Claude, Codex, agy and Grok start and answer up to the sign-in prompt under both modes, as ACP agents and from their command line. The file rules themselves are covered by tests with stand-in programs.
