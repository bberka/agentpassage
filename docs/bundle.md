# Encrypted multi-machine bundles

`apx bundle` moves a portable slice of your setup between machines as a single encrypted `.apxbundle` file. It is narrower than `apx backup`/`apx restore`: it never copies binaries, logs, caches or other machines' absolute paths, and it does not run as a full data-directory restore.

## Commands

```sh
apx bundle export -o laptop.apxbundle
apx bundle inspect laptop.apxbundle
apx bundle import laptop.apxbundle --dry-run
apx bundle import laptop.apxbundle
apx bundle pull https://host.tailnet.ts.net --key-env APX_KEY --out laptop.apxbundle
apx bundle pull https://host.tailnet.ts.net --key-env APX_KEY --import
```

### Export

```sh
apx bundle export -o <path> [--sections docs,skills,mcp,config,secrets,sessions,usage] \
  [--include-logins] [--full-profile] [--data-dir <dir>] [--home-dir <dir>]
```

- `-o` / `--out` is required.
- The default sections are `docs`, `skills`, `mcp`, `config`, `secrets`, `sessions` and `usage`.
- `logins` is off by default. Pass `--include-logins` to add profile credential files, or `--full-profile` to copy every file under `profiles/` (which also includes logins). Export warns when logins are included.
- API keys for accounts in `config.toml` are read from the local secret store when `secrets` is included. Secret values are never printed.

### Inspect

```sh
apx bundle inspect <path> [--json]
```

Prints the manifest summary without secret values: schema and APX version, creation time, source OS/arch/data-dir kind, sections, file count and size, dereferenced symlinks, `MachinePaths` warnings, accounts needing re-login, and manual follow-up notes. MCP entries are listed as manual follow-ups because they are not imported automatically.

### Import

```sh
apx bundle import <path> [--sections docs,skills,...] [--conflict skip|overwrite|fail] \
  [--dry-run] [--yes|-y] [--backup-dir <dir>] [--config-dir <dir>] [--data-dir <dir>] \
  [--apply-mcp] [--sync-profiles]
```

`import` always previews first: creates, overwrites, skips, conflicts, account IDs whose secrets will be re-sealed, `MachinePaths` warnings, re-login accounts, manual MCP notes, MCP target config paths/server names (when `--apply-mcp` is set) and whether profile sync will run.

- `--dry-run` exits without touching any files.
- Without `--yes`, import asks for confirmation. Declining leaves files unchanged.
- `--conflict skip` (default) keeps existing destination files.
- `--conflict overwrite` replaces them and keeps backups next to the target (or under `--backup-dir`).
- `--conflict fail` exits non-zero without writing anything when any destination already exists.
- Unrelated files in the target directories are left alone.
- `--apply-mcp` is opt-in: it writes the bundle's MCP server definitions into the host tool configs it knows (`claude`, `codex`, `opencode`, `agy`, `grok`, `cursor`, `gemini`), adds or updates only the listed server names, preserves unrelated keys, and creates a `.apx.bak` (or numbered `.apx.bak.N`) backup before changing an existing config file. Env, header and token values are never printed in previews, summaries or errors. Existing configs follow `--conflict` (`skip` keeps them, `overwrite` merges and backs them up, `fail` exits before writing anything).
- `--sync-profiles` runs `profilesync.SyncAll` after the import finishes and reports linked/updated/skipped/error counts. It is off unless requested.

### Pull from another apx

```sh
apx bundle pull <url> [--key-env <VAR> | --key-file <path> | --key <admin-key>] \
  (--out <path> | --import) [--sections ...] [--include-logins] [--full-profile] \
  [--conflict skip|overwrite|fail] [--dry-run] [--yes] \
  [--apply-mcp] [--sync-profiles] \
  [--passphrase-env <VAR> | --passphrase-file <path>] [--config-dir <dir>] [--data-dir <dir>] [--backup-dir <dir>]
```

`pull` asks the source machine's `POST /admin/bundle` endpoint to build an encrypted `.apxbundle` and returns the encrypted bytes over HTTPS or a loopback/SSH-forwarded address. The passphrase travels in the POST body, never in the URL or query string, and is rejected in argv just like `export`/`inspect`/`import`.

- `--out <path>` saves the encrypted bundle without decrypting it locally; `--import` previews, confirms and applies it with the same flags as `apx bundle import` (`--sections`, `--conflict`, `--dry-run`, `--apply-mcp`, `--sync-profiles`, `--yes`). Passing both saves and then previews the import.
- The endpoint enforces an `admin` key and HTTPS or loopback on the client, and excludes `logins` unless `--include-logins` or `--full-profile` is passed.
- **Remote access warning:** an `admin` key can call ACP and CLI models, and those agents run on the host with the account's permission mode. Treat an admin key like shell access on that machine, and only send it over HTTPS or a loopback/SSH-forwarded address.
- Passphrase, admin key, API keys and MCP env/header/token values are never logged or printed.

## TUI

In the TUI, open **Settings → Maintenance → Backup & transfer** and pick **Export encrypted bundle**, **Inspect encrypted bundle**, **Import encrypted bundle**, or **Pull encrypted bundle**. The forms use masked passphrase and admin-key fields, section toggles (logins off by default when exporting or pulling), a conflict mode picker (`skip`, `overwrite`, `fail`), and a preview with an explicit confirm or cancel before an import writes anything. Admin key and passphrase fields are cleared when the window closes, cancels, errors, or finishes.

## Passphrase sources

Passphrases are never accepted as command-line arguments (`--passphrase` is rejected explicitly), so they do not appear in shell history or process lists.

Use one of:

```sh
apx bundle export -o laptop.apxbundle --passphrase-env APX_BUNDLE_PASSPHRASE
apx bundle export -o laptop.apxbundle --passphrase-file /run/keys/bundle-passphrase
```

- `--passphrase-env <VAR>` reads the passphrase from an environment variable.
- `--passphrase-file <PATH>` reads the first line from a private file.
- If neither is given and stdin is an interactive terminal, apx prompts without echoing.
- If neither is given on non-interactive stdin, the command fails with a clear error.
- Supplying both `--passphrase-env` and `--passphrase-file` is rejected.

Empty passphrase values are rejected. The bundle is encrypted with AES-256-GCM and a PBKDF2-SHA256 key derived from the passphrase.

## Sections

| Section | Contents |
|---|---|
| `docs` | Shared agent instruction and settings files (`AGENTS.md`, `CLAUDE.md`, `.claude/settings.json`) |
| `skills` | Agent skills from `.agents`, `.claude`, `.codex` and `.gemini` skills folders |
| `mcp` | MCP server definitions (`mcp/<agent>.json` for writable host tools) and apx shared-tool choices (`tools.json`) |
| `config` | `config.toml` |
| `secrets` | API keys for configured accounts, re-sealed into the target secret store on import |
| `logins` | Profile credential files (opt-in) |
| `sessions` | Saved conversation files |
| `usage` | `usage.jsonl` and `limits.json` |

Both `export --sections` and `import --sections` accept a comma-separated list and reject unknown or duplicate names.

## Manual follow-ups after import

- **MCP servers**: listed in the preview and not written automatically unless `--apply-mcp` (CLI) or `apply MCP configs` (TUI) is enabled. Add or re-apply host MCP configuration separately when it is off.
- **Machine paths**: `default_cwd`, sandbox folders, sandbox read folders and similar `MachinePaths` values point at paths from the source machine. Review and rewrite them for the new machine.
- **Re-login accounts**: keyring-only logins, browser-extension pairings and any login whose credential files were not transferred need a fresh sign-in on the target machine.
- **Symlinks**: dereferenced during export into regular files. Recreate any hand-maintained symlinks if you want the new machine to follow the same links.
- **Restart**: restart any running apx service so it loads the imported config and secrets.

The bundle holds API keys and optionally agent logins. Keep the file private and use a strong passphrase.
