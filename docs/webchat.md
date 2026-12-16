# WebChat Browser Bridge

AgentPassage (`apx`) can expose consumer web chat interfaces (ChatGPT, Gemini, and extensible site adapters) as streaming, tool-calling agent models over both **`apx acp`** (e.g. T3 Code) and **`apx` HTTP `/v1`**.

## How it works

1. `apx` hosts a **localhost-only** WebSocket endpoint (`ws://127.0.0.1:<port>/_apx/webchat/ws`) authenticated with `server.local_key`.
2. The Chromium Manifest V3 extension in `extensions/apx-webchat/` runs inside your real, logged-in browser (Chrome, Edge, Brave, etc.).
3. Each conversation (`thread_id`) gets its own browser tab, tagged with `[apx:<short_id>]` and persisted in `<dataDir>/webchat_threads.json` (`remote_url`, `tab_id`, `last_msg_count`).
4. On Turn 1, `apx` compiles the system prompt, workspace context (`AGENTS.md`, `CLAUDE.md`, top-level `ls`, and available `skills` from `.agents/skills` / `.claude/skills` when running under `apx acp`), and available workspace + MCP tool schemas into the initial prompt. Mentioning `$skill-name` in a prompt tells the model which `SKILL.md` to read.
5. As the web chat streams its reply, `apx` parses `<apx_tool_call>{"name":"...","arguments":{...}}</apx_tool_call>` blocks incrementally into real OpenAI/ACP tool calls, executes them locally with your host's permission rules, and sends **delta-only** `<apx_tool_result>` messages back to the same tab.

## Quick start

1. Start `apx serve` (or your `apx` background service).
2. Load the browser extension:
   - Open `chrome://extensions` (or `edge://extensions`).
   - Enable **Developer mode** and click **Load unpacked**.
   - Select `extensions/apx-webchat/`.
   - Open the extension popup, confirm your `apx` gateway URL (`http://127.0.0.1:8787`), paste your `local_key` (if enabled), and click **Save & Connect**.
3. Sign in to `https://chatgpt.com` and/or `https://gemini.google.com` in that browser.
4. Add WebChat accounts to `apx`:
   ```sh
   apx webchat add chatgpt-web
   apx webchat add gemini-web
   apx webchat status
   ```
5. Select `ChatGPT Web ...` or `Gemini Web ...` in T3 Code (`apx acp`) or call `/v1/chat/completions`.

## Thread recovery and compaction

- **Recovery:** Every thread's `remote_url` and `tab_id` are saved in `<dataDir>/webchat_threads.json`. If you close a tab or restart Chrome, the next turn reopens `remote_url` and continues from `last_msg_count`.
  - Inspect saved threads: `apx webchat threads` or open the extension popup (click **Open** to focus a tab, **Reset** to forget one thread, or **Clear All**).
  - Reset a thread from CLI: `apx webchat forget <thread-id>`
- **Compaction / Context Handoff:** Web chat UIs don't have `/compact`. Send `/compact` (or configure `sessions.auto_compact_tokens` / `sessions.auto_compact_percent` with `context_window`) and `apx` will ask the current tab for a concise handoff summary, then continue in a fresh tab seeded with that summary.

## Large tool output attachments

When a tool result exceeds `[webchat] max_tool_output_chars` (default `24000`), `apx` sends an inline preview plus a `.txt` attachment (`apx_tool_result_1.txt`) over the WebSocket. The extension uploads the file via the site's `<input type="file">` control when available, and falls back gracefully to the inline preview if the site doesn't expose a file input.

## Customizing the system prompt

- Global: `[webchat] system_prompt = "..."` in `config.toml`, or **Settings → WebChat System Prompt** in the TUI.
- Per account: `system_prompt = "..."` on a `kind = "webchat"` account, or **Edit Account → System Prompt** in the TUI.
- Tool output cap: `[webchat] max_tool_output_chars = 24000` (default `24000`) to keep large tool results within web input limits.

## Concurrency & future multi-account scaling

- WebChat accounts default to `max_concurrency = 1` because consumer sites (especially ChatGPT) typically reject simultaneous generations on the same account. Multiple threads still keep separate open tabs and queue cleanly.
- **Future scaling:** Running multiple browser profiles (each logged into a different account and connected as separate WebChat accounts in `apx`, e.g. 10 Google accounts) can scale concurrency to N parallel sessions.

## Supported chat sites & adding more

Built-in browser adapters ship for **7 sites**:
- **ChatGPT** (`chatgpt-web` → `chatgpt.com`)
- **Gemini** (`gemini-web` → `gemini.google.com`)
- **Claude** (`claude-web` → `claude.ai`)
- **DeepSeek** (`deepseek-web` → `chat.deepseek.com`)
- **Grok** (`grok-web` → `grok.com`)
- **Perplexity** (`perplexity-web` → `www.perplexity.ai`)
- **MiniMax** (`minimax-web` → `chat.minimax.io`)

To add another chat UI:

1. Add a site adapter in `extensions/apx-webchat/content/adapters/<site>.js` implementing `{ id, listModels, runTurn }`.
2. Register its URL match in `extensions/apx-webchat/manifest.json` and `SITE_HOME` / `SITE_HOST_PREFIX` in `extensions/apx-webchat/background.js`.
3. Add it in `apx` with `apx webchat add <site>-web`.

## Risks & limitations

- **ToS & rate limits:** Consumer chat subscriptions generally restrict automated/programmatic usage even through a real browser UI. Heavy agent loops can trigger rate limits, verification prompts, or account warnings.
- **CAPTCHA / login prompts:** The extension never attempts to bypass login screens or CAPTCHAs/Turnstile. When one appears, it brings the tab to focus and pauses so you can complete it manually.
- **DOM changes:** Web chat providers frequently update their HTML/CSS selectors; if a site stops responding, update its adapter in `extensions/apx-webchat/content/adapters/`.
