# Open work

## Free-tier presets

- Add Kilo's gateway (`api.kilo.ai`) as a free source once its terms are read. Its public model list (`/api/gateway/models`) marks 12 models free, and every one is flagged `mayTrainOnYourPrompts`. Checked 2026-11-29.
- Check whether Antigravity CLI (`agy`) has a free tier for an unpaid Google account. Gemini CLI's own page says it was replaced by Antigravity CLI on 2026-06-18, so Gemini CLI is not listed.
- Confirm Qwen Code's free OAuth tier. Third-party pages say it was discontinued on 2026-04-15, but the official README read on 2026-11-29 did not say so. Not listed.
- Re-check OpenCode Zen's free models that returned no answer on 2026-11-29: `nemotron-3.5-lightning-free`, `nemotron-3.5-super-vl-free`, `seaglass-alpha-free` and `tidepool-alpha-free` were blocked by an account cooldown, not tested. `deepseek-v4.1-flash-free` and `mimo-v2.6-flash-free` returned "Free usage limit reached" (429).
- Do not add GitHub Models: GitHub's docs say it was retired on 2026-07-30.
- Do not add Mistral's free plan: its help page says free mode has no API access.
- Do not add Cerebras as a free tier: its $5 trial needs a verified payment method and expires after 30 days.
- Do not add OpenCode Zen's endpoint as an API preset: its docs say free chat models "require OpenCode" and are not for other clients. The free list uses the `opencode` agent instead.
- Read OpenRouter's free-model caps: its limits page does not give a daily number, so the catch reads "free-model request caps".
- Check each free provider's terms for use through a proxy or gateway. The terms pages read on 2026-11-29 did not say (Google, OpenRouter, Groq, Cloudflare).
- Add a Z.AI preset once its OpenAI-compatible base URL and free model list are on its own pages. Its free prices are "Limited-time Free" and it has no published daily limit, and the legal terms page returned 404.
- Add a Cohere preset only if its trial keys may be used through apx. The trial page says they are for evaluation, and the base URL was not confirmed.
- Add NVIDIA build.nvidia.com only when its limits are published. The page says free inference, with no limits.
- Re-check OpenRouter's free daily cap and its default models. Its limits table and models page are rendered in the browser, so their values were not readable on 2026-11-29.
- Check whether Groq and OpenRouter use free-tier prompts for training. The pages read did not say.

## OpenCode Go

- Use a client's own session header (Codex, Claude Code) as the conversation ID for `x-opencode-session`, once their header names are checked. Today only `x-opencode-session` and `X-Apx-Session` are read.
- Send a live chat request with a Go key. Only a fake upstream has been tested.

## Security

- Check whether `apx acp` should forward permission requests to the host when the host sets no mode.

- Agent sandbox: agy, Grok and CLI accounts are unmapped; Codex ACP is supported.
- Agent sandbox: restrict the network. Localhost services and the internet stay reachable today; closing that needs a proxy.
- Agent sandbox: check signed-in Claude and Codex accounts running a real turn with tools, and decide how skills and local MCP servers reach a sandboxed account (read-only access to their folders).

## Reliability

- Check agent session resume live with Claude, Codex, agy and Grok accounts. All four advertise `session/resume` and `loadSession`, and only a fake agent has been tested.
- Drop `session/load` replay that an agent sends after its reply. apx drops only what arrives before the reply, as the protocol orders it, because a later replayed update looks the same as a live one. Needs an agent that does this, or a marker in the protocol.
- Give up on a silent ACP or CLI agent. Only HTTP providers have a silence limit, since an agent turn can wait long on tools or permission.
- Stop `agy`'s internal 429 retries early, if they can be seen. Its local logs showed quota errors but no retry loop to act on.

## Agent profiles

- Share Claude and Codex plugins.
- Stop two host runs on one `agy`, `grok`, `cursor` or `gemini` account from overwriting each other's profile MCP file. None of the four has a per-run MCP flag, so apx merges the servers into the profile config for the run and restores it afterwards.
- Test MCP and skills sharing live with Pi, Cursor, Gemini, Cline, Muse Code, Kilo, Goose and Amp accounts.

## Cleanup

- Decide whether to remove the unused release workflow and GoReleaser config.
- Remove the TUI letter keys the footer no longer shows, once the `enter` action menu has replaced them in use. `?` lists them per screen.
