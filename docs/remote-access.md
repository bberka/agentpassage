# Remote access guide (Tailscale & Cloudflare Tunnel)

By default, `apx` binds strictly to `127.0.0.1:8787` so it is never accidentally exposed on your LAN or public internet.

To reach your `apx` gateway safely from a laptop, phone, VPS, or work machine, keep `apx` bound to `127.0.0.1:8787` and serve it over HTTPS through Tailscale Serve or Cloudflare Tunnel.

## Step 1: Create a dedicated client API key

A `client` key reaches API-key models only. It can call the `/v1` endpoints, but gets `403 Forbidden` from `/admin/*`, which is where the AgentPassage Dashboard gets its data, and from ACP and CLI models, which it also doesn't see in `/v1/models`.

A `dashboard` key is read-only. It can open `/usage` and the dashboard's `GET /admin/usage`, `GET /admin/state`, `GET /admin/health`, and `GET /admin/quota` routes, but it gets `403 Forbidden` from every `/v1/*` route (so it can never call a model or run an agent) and from admin actions such as `POST /admin/reload`, `POST /admin/quota/refresh`, and `GET /admin/logs`. Use it to share the dashboard without handing over model or agent access.

> **Warning:** `apx keys agents <name> on` lets a client key run your ACP and CLI accounts (Claude, AGY, Codex, Grok). Those agents act on the host with the account's `permission_mode` (default `auto-approve`), and the caller can choose their working folder with `X-Apx-Cwd`. Treat such a key like shell access. Admin keys, including the primary key, always have this access.
>
> A client key that can call a model of an account with a [start command](routing-and-security.md#local-servers-that-start-on-request) can make apx run that command on the host. It runs only that fixed command, with no input from the caller.

> **Where agents run:** ACP and CLI agents always run on the `apx` host, not on the device sending the request. See [Where agents run](acp-backends.md#where-agents-run).

Create a separate `client` key per remote device so you can revoke one device without rotating your primary key.

```bash
# API-key models only:
apx keys create laptop --role client

# Read-only dashboard access (no models, no agents):
apx keys create dash --role dashboard

# Optional: restrict a key to specific models:
apx keys create work-ide --role client --models "deepseek/*"

# Optional: let a trusted device run your agent accounts:
apx keys agents work-ide on
apx keys models work-ide "deepseek/*"   # change a key's allowed models, or "all"

# View, disable, or revoke anytime (hot-reloads the running service):
apx keys list
apx keys disable work-ide
apx keys revoke work-ide
```

You can also manage keys inside the TUI: `7 Settings`, then `API Keys`.

## Option A: Tailscale Serve (recommended, private tailnet HTTPS)

Tailscale gives you automatic HTTPS certificates on your private mesh network, with no public exposure and no open firewall ports.

1. Install and sign in to [Tailscale](https://tailscale.com/download) on both the `apx` host and your remote device, and enable HTTPS Certificates in the Tailscale Admin Console (`DNS` tab).
2. Make sure `apx` is running (e.g. `apx service install` or `apx serve`).
3. Proxy `127.0.0.1:8787` onto your tailnet over HTTPS:

```bash
tailscale serve --bg --https=443 http://127.0.0.1:8787
```

4. Check the generated HTTPS URL:

```bash
tailscale serve status
# Example output: https://my-workstation.tail1234.ts.net
```

5. Configure your remote client:
   - **OpenAI-compatible Base URL:** `https://my-workstation.tail1234.ts.net/v1`
   - **Anthropic-compatible Base URL:** `https://my-workstation.tail1234.ts.net`
   - **API Key:** the `apx_...` key from `apx keys create`

To stop exposing it later:
```bash
tailscale serve --https=443 off
```

### Alternative: Direct Tailscale IP (without Tailscale Serve)
If you prefer plain HTTP inside your WireGuard tailnet:
```bash
TS_IP=$(tailscale ip -4)
apx serve --bind "$TS_IP" --port 8787 --allow-remote
```
Then point clients on your tailnet to `http://<TS_IP>:8787/v1`.

## Option B: Cloudflare Tunnel (`cloudflared`, no open ports)

Cloudflare Tunnel exposes `http://127.0.0.1:8787` behind Cloudflare's edge TLS with no port forwarding on your router.

### B1. Quick temporary tunnel (30-second test)

```bash
cloudflared tunnel --url http://127.0.0.1:8787
```

`cloudflared` prints a temporary `https://<random>.trycloudflare.com` URL. Point clients to `https://<random>.trycloudflare.com/v1` with your `client`-role `apx_...` key.

### B2. Permanent custom domain (`https://ai.yourdomain.com/v1`)

1. Install `cloudflared` and authenticate with your Cloudflare account:
   ```bash
   cloudflared tunnel login
   cloudflared tunnel create apx
   cloudflared tunnel route dns apx ai.yourdomain.com
   ```
2. Create `~/.cloudflared/config.yml` (replace `<TUNNEL-UUID>` with the UUID printed by `create`):
   ```yaml
   tunnel: <TUNNEL-UUID>
   credentials-file: /home/<user>/.cloudflared/<TUNNEL-UUID>.json

   ingress:
     - hostname: ai.yourdomain.com
       service: http://127.0.0.1:8787
       originRequest:
         # Long-running streaming responses & reasoning models
         keepAliveTimeout: 90s
         connectTimeout: 15s
     - service: http_status:404
   ```
3. Test and install as an auto-starting service:
   ```bash
   cloudflared tunnel run apx
   # Once verified:
   sudo cloudflared service install
   ```

### Recommended Cloudflare hardening
- Use a `client`-role key (`apx keys create cf-client --role client`). `/admin/*` returns `403` even if someone guesses an admin path.
- Block `/usage` and `/admin/*` at Cloudflare WAF (Custom Rule: if `URI Path starts with /admin` or `URI Path equals /usage`, then Block), keeping the AgentPassage Dashboard local-only or Tailscale-only.
- Add a Cloudflare Access Service Token or IP allowlist if you want an extra authentication layer before traffic even reaches `apx`.

## Failed-key rate limiting

With a local proxy in front (`cloudflared`, Tailscale Serve), `apx` reads `CF-Connecting-IP` first, then the rightmost non-private address in `X-Forwarded-For`, and only trusts those headers when the request arrives from loopback. Direct remote clients are keyed by their real socket address, so spoofed headers do not change the limit.

Ten failed API key attempts from one IP within 5 minutes block that IP for 15 minutes. A blocked request gets `429 Too Many Requests` with a `Retry-After` header. One successful key use clears that IP's count. If you lock yourself out, wait for the block to expire or connect from another address.

## Remote client examples

### Environment variables (OpenAI / Anthropic SDKs & CLIs)
```bash
export OPENAI_BASE_URL="https://ai.yourdomain.com/v1"
export OPENAI_API_KEY="apx_<your_client_key>"

export ANTHROPIC_BASE_URL="https://ai.yourdomain.com"
export ANTHROPIC_AUTH_TOKEN="apx_<your_client_key>"
```

### Quick verification with `curl`
```bash
curl -s https://ai.yourdomain.com/v1/models \
  -H "Authorization: Bearer apx_<your_client_key>" | jq .
```

### Quick reference command
Run `apx remote` anytime (or open `7 Settings`, then `Remote Access`, in the TUI) to print and copy commands pre-filled with your active `apx` port.

## Moving a setup with an encrypted bundle (Tailscale/HTTPS)

Use `apx bundle pull` when you want to move docs, skills, MCP definitions, config, API keys, sessions and usage between machines as an encrypted `.apxbundle` rather than copying the whole setup:

```sh
# On the source machine, expose apx over Tailscale Serve HTTPS (see Option A):
tailscale serve --bg --https=443 http://127.0.0.1:8787

# On the new device, pull with an admin key:
export APX_KEY='apx_...'
apx bundle pull https://my-workstation.tail1234.ts.net --key-env APX_KEY --out laptop.apxbundle
apx bundle pull https://my-workstation.tail1234.ts.net --key-env APX_KEY --import --apply-mcp --sync-profiles
```

In the TUI, open **7 Settings → Maintenance → Backup & transfer → Pull encrypted bundle**. The form takes the HTTPS URL, a masked admin key and masked passphrase, section toggles (logins off by default), and optional conflict mode, `apply MCP configs` and `sync profiles after import` toggles. It previews the import and requires an explicit `y` confirm before writing anything; admin key and passphrase fields are cleared on close, cancel, error, or completion.

`apx bundle pull` enforces HTTPS or a loopback/SSH-forwarded address on the client and the source apx `POST /admin/bundle` endpoint enforces an `admin` key. The passphrase is sent in the POST body and never in the URL.

> **Warning:** an `admin` key can call ACP and CLI models, which run agents on the host with the account's `permission_mode`. Treat an admin key like shell access on that machine, and only send it over HTTPS (Tailscale Serve, Cloudflare Tunnel, or an SSH forward).

See [Encrypted multi-machine bundles](bundle.md) for all flags and sections.

## Setting up a second device

Run `apx setup` on the new device (or press `e` in the TUI setup screen / open `Use existing apx` in the Accounts menu) to choose between:

1. **Copy the setup and run here** (`apx setup copy`): copies accounts, models, routing, and settings from your existing `apx` over HTTPS (or an SSH-forwarded loopback address) using an `admin` key. ACP and CLI agents run locally on the new device. For docs, skills, MCP definitions, usage and selective sections, use `apx bundle pull` (or **Pull encrypted bundle** in the TUI) instead.
   - Asks separately before copying API-key account secrets into the new device's keychain.
   - Never copies subscription (ACP/CLI) tokens; sign in again on the new device. Two devices on one subscription track quota separately and providers may treat it as account sharing, so imported subscription accounts stay disabled unless you opt in.
   - Previews imported `start_command`, `stop_command`, `custom_command`, and `custom_login` entries before keeping them, and flags folder paths that do not exist on the new device.
2. **Use the other apx as a remote API** (`apx setup remote`): adds the existing `apx` as a custom OpenAI-compatible HTTP account. ACP and CLI agents stay on the host `apx`; for API-key models, tool calls pass through so the client on the new device runs them.
