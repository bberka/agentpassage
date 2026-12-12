# Development

## Commands

| Command | Does |
|---|---|
| `make check` | `gofmt`, `go vet`, `go test -race ./...`, and macOS and Windows builds. CI runs the same |
| `make deploy` | Installs the current commit, restarts the user service and checks it serves that commit (Linux) |
| `make lint` | staticcheck and govulncheck, run with `go run` at pinned versions. Needs network. CI runs it in a second job |
| `make build` / `make install` | Builds `./apx` / installs it to `~/.local/bin` without restarting anything |
| `make test`, `make bench`, `make size`, `make cross` | Tests, benchmarks, binary size, cross-built binaries in `dist/` |
| `apx routing explain <model>` | Shows which account a model would use, without spending quota |
| `apx version` | Version and the commit the binary was built from |

Set `APX_PUBLIC_URL=https://your.domain make deploy` to also check a public address.

`make deploy` lists processes still running an older binary. `apx acp` processes belong to the host app, so restart that app to update them.

## Discord status updates

The Discord status workflow posts changes merged into `main`, updates to changelog or patch notes files, issue activity, and completed CI and GitHub Pages runs. Use **Actions → Discord status → Run workflow** to announce a test request or a service update manually. Configure the Discord webhook URL as the `DISCORD_STATUS_WEBHOOK` repository secret.

To report gateway starts, store the Discord webhook URL on each gateway host in a file named `discord-status-webhook` in the apx data directory. Limit file access to the service user. `apx serve` reads it after opening the listener and posts the running version and commit. This covers initial starts and restarts, including service-manager restarts. Delivery failures appear in the gateway log. For a different service, configure a notification at its own startup or deployment entry point.

`go test` skips the live Antigravity check unless `APX_LIVE_AGY=1` is set.

## Backup and restore

`apx backup <file.tar.gz>` packs the data directory: `config.toml`, `secrets.json` (every API key apx or acpx stored in the OS keychain; on Linux it lists the keychain, elsewhere only configured accounts), `auth`, `sessions`, `usage.jsonl`, `limits.json`, `tools.json`, `servers`, `images`, and the agents' logins and settings from `profiles/`. It leaves out `bin`, `logs`, lock, temporary and older `.bak` files, and inside `profiles/` caches, tool installs and files over 2 MB. `--full` keeps all of `profiles/`, which can be many GB. Symlinks are left out, because they point at paths of the machine that made them. The command says how many, so you can link them again. The file is private: it holds keys, logins and chat text.

`apx restore <file.tar.gz>` unpacks it into the data directory. Stop apx first: restore refuses while something listens on the gateway port, unless you pass `--force`. A file that already exists is moved to `restore-backup-<time>/` before it is replaced. `apx export-sessions` and `apx import-sessions` move only the conversations.

## Packages

| Path | Contents |
|---|---|
| `cmd/apx` | CLI commands and service entry points |
| `internal/gateway` | HTTP API, request execution, failover, alerts, host usage compatibility |
| `internal/acpbridge` | `apx acp`: the ACP server that hosts such as T3 Code talk to |
| `internal/backend` | Talking to accounts: ACP, CLI and HTTP, plus attachments |
| `internal/pool`, `internal/router` | Account selection, model resolution and model names |
| `internal/quota`, `internal/usage`, `internal/health` | Provider limits, local usage, health probes |
| `internal/config`, `internal/secrets`, `internal/descriptors`, `internal/filelock` | `config.toml`, keys, agent and provider presets, cross-process locks |
| `internal/connect` | Writing other tools' configs |
| `internal/tui`, `internal/service` | Terminal UI and background service |
