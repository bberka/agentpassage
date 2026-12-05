# Open work

## Free-tier presets

- Kilo gateway (`https://ai-gateway.kilo.ai/api/v1`, OpenAI-compatible): not added. Its terms (last updated 2026-11-02) allow the gateway API to serve your own end users (§1(A), §5(C)(i)), but §3(C), §4(I) and §5(B) bar account sharing and redistribution. About 33k characters of the terms were not read. The model list flags `kilo-auto/free` and `baidu/ernie-5.5-flash-preview:free` as training on prompts; the other free models were not counted. Read the rest of the terms for third-party tools and gateways. Checked 2026-12-01.
- Z.AI (`https://api.z.ai/api/paas/v4`): base URL and free Flash models confirmed (GLM-4.7-Flash, GLM-4.5-Flash, GLM-4.6V-Flash). Not added: its terms (last update 2026-04-14) bar unauthorized third-party tools and automated access, and do not name proxies. It publishes no daily limit. Checked 2026-12-01.
- Cohere (`https://api.cohere.ai/compatibility/v1`): trial keys give 1,000 calls a month, 20 chat requests a minute. Not added: its terms (dated 2022-09-07) bar giving access to an account to another person, and the trial page says keys are for evaluation. Checked 2026-12-01.
- Qwen Code: not listed. Its auth page (read 2026-12-01) says Qwen OAuth needs a Plus or Pro subscription and gives no free quota.
- Google, Cloudflare and OpenRouter terms: none says whether proxy or gateway use is allowed, so the terms are still unread for that point. OpenRouter's terms bar resale and reselling access, but do not ban personal gateways. Google's and Cloudflare's terms were not read on 2026-12-01.
- OpenRouter `:free` models: upstream providers may train on prompts. The per-provider list is at `https://openrouter.ai/docs/features/provider-routing#terms-of-service` and was not read. Checked 2026-12-01.
- Groq free plan: the per-model daily caps are not readable. The rate-limits page shows only the Developer plan base limits, and the exact free numbers are on the logged-in account page. Checked 2026-12-01.
- Antigravity CLI (`agy`): listed as a free source for personal Google accounts. Training use is not stated on its plans, pricing, or CLI pages. Read Google's terms and privacy pages for it. Checked 2026-12-01.
- OpenCode Zen's free models that returned no answer on 2026-11-29 (`nemotron-3.5-lightning-free`, `nemotron-3.5-super-vl-free`, `seaglass-alpha-free`, `tidepool-alpha-free`) were blocked by an account cooldown and have not been tested. `deepseek-v4.1-flash-free` and `mimo-v2.6-flash-free` returned "Free usage limit reached" (429).

## Security

- Agent sandbox network: check `sandbox_network = "proxy"` with signed-in Claude, Codex, agy and Grok accounts running a real turn. Only `curl` and Node were checked through the proxy.
- Agent sandbox network: `"proxy"` connects straight to the target, so it does not work on a machine that itself needs a proxy to reach the internet.
- Agent sandbox network: nothing for `landlock`. Its rules miss UDP and Multipath TCP; closing those needs a seccomp filter.
- Agent sandbox: check signed-in Claude, Codex, agy and Grok accounts running a real turn with tools, a shared skill and a local MCP server. Only start-up to the sign-in prompt was checked with the real agents.
- Agent sandbox: OpenCode, Gemini, Cursor and custom commands are refused; their files are unmapped, and OpenCode uses a background service outside the sandbox.

## Reliability

- Check agent session resume live with Claude, Codex, agy and Grok accounts. All four advertise `session/resume` and `loadSession`, and only a fake agent has been tested.
- Drop `session/load` replay that an agent sends after its reply. apx drops only what arrives before the reply, as the protocol orders it, because a later replayed update looks the same as a live one. Needs an agent that does this, or a marker in the protocol.
- Stop `agy`'s internal 429 retries early, if they can be seen. Its local logs showed quota errors but no retry loop to act on.

## Agent profiles

- Test MCP and skills sharing live with Pi, Cursor, Gemini, Cline, Muse Code, Kilo, Goose and Amp accounts.

## Untested integrations

- Hermes Agent backend, and the Emacs (`agent-shell`) and Obsidian (Agent Client) connector snippets: built from their docs and source, never run against the real tools.

## Second device

- Set up a new device from an existing apx install ([#73](https://github.com/bberka/agentpassage/issues/73)).
