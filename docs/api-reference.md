# API reference

All `/v1/*` endpoints require `Authorization: Bearer <key>` or `x-api-key: <key>`. Admin endpoints (`/admin/*`) require the primary key or an `admin`-role API key.

## Inference endpoints

### `GET /v1/models`
Returns enabled models across all configured accounts (filtered by key allowlist if the API key restricts models).

### `POST /v1/chat/completions`
OpenAI-compatible chat completions (streaming SSE and non-streaming). Supports `reasoning_effort`, project routing, account failover, model fallback, and reversible privacy filtering.

### `POST /v1/messages`
Anthropic Messages API compatible endpoint (streaming SSE and non-streaming), including `thinking` and `output_config.effort`.

### `POST /v1/responses`
OpenAI Responses API compatible endpoint.

### Images, audio and files in chat
All three chat endpoints accept non-text content, in any of these part types:

| Format | Part types |
|---|---|
| Chat Completions | `image_url` (data: or https URL), `input_audio`, `file` (`file_data`) |
| Responses | `input_image`, `input_file` (`file_data` or `file_url`) |
| Messages | `image`, `document` (base64, text or URL source) |

Where it goes depends on the account:
- **API-key and local accounts** get the content in their own format. A Chat Completions request to an OpenAI-compatible account is passed through unchanged.
- **Subscription (ACP) accounts** get images inline, text files as embedded files, and http(s) URLs downloaded first (up to 32 MB). Content the agent does not accept inline, such as audio for every current agent, is saved to a private temp folder for 24 hours. The agent gets it as a file link and can open it with its own tools.
- **CLI accounts** get text files inline and the path of a saved temp file for everything else.

Provider `file_id` references cannot be resolved and are passed on as references only. Request bodies may be up to 64 MB.

For image generation and voice, use `POST /v1/images/generations`, `POST /v1/audio/speech` and `POST /v1/audio/transcriptions`. These pass through to API-key or local accounts (OpenAI, OpenRouter, a local server). apx waits up to 15 minutes for an image and 2 minutes for audio; a proxy in front of apx may give up sooner.

ComfyUI has no OpenAI API of its own. With an add-on that serves `/v1/models` and `/v1/images/generations` on it, add it as a local account:

```
apx accounts add -kind api_key -backend comfyui -name local
```

Image models are not chat models. Every model of a ComfyUI account is one, and so are `dall-e-*`, `gpt-image-*` and `imagen-*` on any account. `GET /v1/models` lists them with `"model_type": "image"`, a field chat models don't have, so a client that builds a chat model list can leave them out. A chat request to one (`/v1/chat/completions`, `/v1/responses` or `/v1/messages`) generates an image instead of a text reply: the last user message is the prompt, and the answer is the image as a data URL in the assistant text. Set `[images] prompt_writer` to a text model and apx first sends the conversation to that model with a `generate_image` tool, then runs the writer's single call on the image model and returns the image, or returns the writer's text if it answered without calling the tool. The writer must be an API-key or local model (never an agent account), the requesting API key needs access to both the writer and the image model, and the privacy filter applies to the writer request. Earlier images are stripped from the history sent to the writer. Through `apx acp` a chat to an image model is still refused, since image models are not offered there. A routing rule's fallback models never switch a request between a chat model and an image model.

### `generate_image` for agents

`apx mcp` is an MCP server over stdio with one tool, `generate_image`. Its arguments are `prompt` and `model`, and optionally `size`, `negative_prompt`, `seed` and `n` (up to 10). It sends the same request as `/v1/images/generations`, saves each image as `image-<time>-<random>.png` (or `.jpg`, `.webp`, `.gif`, `.bmp`) in the `images` folder of the apx data directory, readable only by you, and returns the file paths. apx never deletes these files. The tool's description lists the image models.

A call fails, and leaves no file behind, when any image of the answer is larger than 32 MB or is not a PNG, JPEG, WebP, GIF or BMP image. When the backend answers with a link, apx downloads it and follows redirects only within the same host. The link is not checked otherwise: the image backend you configured is trusted to name it.

Closing the server's input, or a `notifications/cancelled` for a call, stops that call's request to the backend, and a cancelled call gets no answer. A message longer than 4 MB is skipped and answered with a JSON-RPC error; the server keeps running.

The server is in the shared MCP list as `apx` and is off. Turn it on with `apx tools on apx` or on the TUI Accounts screen (`s`); see [Choosing what is shared](acp-backends.md#choosing-what-is-shared). To use it from an agent that apx doesn't run, add the command `apx mcp` to that agent's MCP servers yourself.

### Tool calls

`/v1/chat/completions` and `/v1/messages` pass tool definitions, tool choice, tool calls and tool results between the client and API-key or local accounts, converting between the two formats when needed. The client runs the tools. `/v1/responses` returns text only. ACP and CLI accounts ignore client tools and use their own (`X-Apx-Tools-Ignored: true`).

### `POST /v1/embeddings`
OpenAI-compatible embeddings endpoint routed to HTTP API-key providers:

```sh
curl http://127.0.0.1:8787/v1/embeddings \
  -H "Authorization: Bearer $APX_KEY" \
  -H "X-Apx-Project: search" \
  -H "Content-Type: application/json" \
  -d '{"model":"text-embedding-3-small","input":["hello","world"]}'
```

### `POST /v1/rerank`
Standard Cohere/Jina/vLLM-compatible reranking endpoint routed to HTTP API-key providers:

```sh
curl http://127.0.0.1:8787/v1/rerank \
  -H "Authorization: Bearer $APX_KEY" \
  -H "X-Apx-Project: search" \
  -H "Content-Type: application/json" \
  -d '{"model":"rerank-v3","query":"local gateway","documents":["cats","agentpassage proxy"],"top_n":2}'
```

## Browser apps (CORS)

Web apps on any origin can call paths under `/v1/`. apx answers the browser's `OPTIONS` check without a key, and every real request still needs one. No cookie authorizes a request, so a site without your key gets only `401`. Admin, usage and management paths send no CORS headers. Use a base URL that ends in `/v1`. A base URL without it works too: `/models`, `/chat/completions`, `/responses`, `/messages`, `/embeddings`, `/rerank`, `/images/generations` and `/audio/*` are served as their `/v1` paths.

## Request & response headers

- **Request headers:**
  - `X-Apx-Project` (or legacy `X-Acpx-Project`): project identifier for project-based routing and usage attribution. Ignored when the API key is already pinned to a specific project.
  - `X-Apx-Session` (or legacy `X-Acpx-Session`): session or thread key. Requests that share it keep the account they last succeeded on while that account has quota.
  - `X-Apx-Cwd`: working directory passed to ACP agents.
- **Response headers:**
  - `X-Apx-Account`: `<backend>/<account>` that served the request.
  - `X-Apx-Model`: actual model that served the request.
  - `X-Apx-Fallback-From`: original requested model when a fallback model handled the request.
  - `X-Apx-Project`: effective project identifier when set.
  - `X-Apx-Redacted`: category counts (e.g. `api_key=1,email=1`) when the privacy filter redacted values.

## Health & admin endpoints

- `GET /healthz`: lightweight liveness and account health summary (unauthenticated).
- `GET /usage`: local web Usage Report Hub (unlocks with admin key).
- `GET /admin/state`: accounts, banners, exposed model count (`models_count`, chat models only), secrets backend.
- `GET /admin/usage?period=1h|24h|7d|30d|all`: requests, latency, effective output throughput (`avg_tok_per_sec`), estimated costs, and breakdowns by account, model, API key, and project. Token counts are split into `prompt_tokens` (input), `completion_tokens` (output), `cache_read_tokens` (prompt-cache hits) and `cache_write_tokens`, with `cache_hit_rate` as the percentage of input tokens served from the cache. `total_tokens` stays input + output. Requests that switched accounts carry `account_switched: true` and `prev_account` in `recent`, aggregated as `account_switches` and `switch_cache_drops` (switched requests with `prompt_tokens >= 8000` and `cache_read_tokens == 0`) on the summary, `by_account`, and `by_model`.
- `GET /admin/quota` & `POST /admin/quota/refresh`: live subscription limits, API balances, and rolling 5h/7d counts.
- `GET /admin/health` & `POST /admin/health/check`: live account health probes.
- `GET /admin/logs`: redacted recent request and system logs.
- `POST /admin/reload`: hot-reload `config.toml` and secrets from disk.
- `POST /admin/export`: export accounts, models, routing, and settings for setting up another device. Requires an `admin` key over HTTPS (or a direct loopback / SSH-forwarded connection). Pass `{"include_api_keys": true}` to also include API-key account secrets; subscription (ACP/CLI) tokens and server keys are never exported.
