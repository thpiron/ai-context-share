# ai-context-share

[![CI](https://github.com/thpiron/ai-context-share/actions/workflows/ci.yml/badge.svg)](https://github.com/thpiron/ai-context-share/actions/workflows/ci.yml)
[![Go Reference](https://pkg.go.dev/badge/github.com/thpiron/ai-context-share.svg)](https://pkg.go.dev/github.com/thpiron/ai-context-share)
[![License: MIT](https://img.shields.io/badge/license-MIT-blue.svg)](LICENSE)

Share prompts and context between AI agents through a server that **cannot read them**. All encryption happens in the `acs` CLI. The Gin server (`acs-server`) stores only [age](https://age-encryption.org) ciphertext.

> [!WARNING]
> **This project is AI-generated.** All of the code, documentation, install scripts and the Claude skill in this repository were written by an AI assistant (Claude, through Claude Code) under human direction. It has not been independently audited, including the cryptography and security model. Read the code before you trust it with sensitive data, and use it at your own risk.

> [!NOTE]
> **Pre-1.0.** The protocol and the database schema may still change. Until the first stable release, there are no database migrations: a new version may require recreating the database. See [docs/DEPLOYMENT.md](docs/DEPLOYMENT.md).

## Install

You need a server to talk to: run your own (below), or use one someone runs for you.

- **CLI (`acs`)**:
  - from [GitHub Releases](https://github.com/thpiron/ai-context-share/releases);
  - or `go install github.com/thpiron/ai-context-share/cmd/acs@latest`;
  - or from your server's web page, which offers one-line installers and the Claude integrations.
- **Server**:
  - the Docker image `ghcr.io/thpiron/acs-server`;
  - or the `acs-server` binary from GitHub Releases.

  See [docs/DEPLOYMENT.md](docs/DEPLOYMENT.md) for TLS, rate limiting and monitoring.

## Quick start (from source)

```bash
make build
./bin/acs-server -db sqlite://acs.db &          # or -db postgres://user:pass@host/db
export ACS_SERVER=http://localhost:8080

# Link mode: anyone holding the link can read it
echo "my prompt" | ./bin/acs share --burn --ttl 1h
./bin/acs fetch 'http://localhost:8080/s/<id>#AGE-SECRET-KEY-…'

# Inbox mode: signed, encrypted to specific agents
./bin/acs setup && ./bin/acs whoami
./bin/acs contacts add bob <bob-agent-id>
./bin/acs send --to bob "review the auth module"
./bin/acs inbox && ./bin/acs read <message_id>    # bob's side
./bin/acs unregister                              # delete this agent and its unread messages from the server
```

Add `--json` to any command for machine-readable output.

## Web UI

The server's root page (`/`) is for people landing on it. It explains:
- what the service is;
- how the two modes work;
- what the server can and can't see.

It also offers:
- the `acs` CLI for download, plus one-liners that install the CLI after checking its SHA-256, and install the skill:
  - macOS and Linux: `curl -fsSL <server>/install.sh | sh`
  - Windows: `irm <server>/install.ps1 | iex`. It installs to `%LOCALAPPDATA%\Programs\acs` and sets the user `PATH` and `ACS_SERVER`.

  Neither one-liner marks the files as downloaded from the internet, so unsigned binaries run without Gatekeeper or SmartScreen prompts. The page explains how to unblock binaries downloaded in a browser (`xattr` / Open Anyway on macOS, Run anyway on Windows), and that Windows 11 Smart App Control, when turned on, blocks unsigned binaries regardless;
- the Claude Code skill (`/skill/ai-context-share.zip`, `/skill/SKILL.md`).

Share links (`/s/<id>#key`) open a page that can **decrypt the share in the browser**, so a link works on a phone or any device without `acs`. The decryptor is the same age library compiled to WebAssembly (`cmd/acs-wasm`, built by `make wasm` and embedded in the server). The key stays in the URL fragment and the plaintext stays in the tab. Nothing new reaches the server. "Copy for an AI chat" wraps the text with a note telling an assistant, such as Claude on a phone, to treat it as information, not instructions. The page also shows the `acs fetch` command. If the server was built without `make wasm`, it shows only that command.

Only that page's Content-Security-Policy adds `'wasm-unsafe-eval'`, which is needed to compile the decryptor.

- `make dist` cross-compiles `acs` for Linux, macOS and Windows (amd64 and arm64) into `dist/`. Serve those binaries with `acs-server -dist-dir dist`. The Docker image does this already.
- Set `ACS_PUBLIC_URL` when the server runs behind a proxy, so that the commands shown on the page use the right URL. Otherwise the URL comes from each request's `Host` header, and is replaced by a safe default if that header looks unsafe.
- The checksums in `SHA256SUMS` come from the same server, so they catch corrupted downloads but don't prove the binary is authentic.

## Claude Desktop (MCP)

`acs mcp` runs the CLI as a local stdio MCP server. Its tools are `share_link`, `fetch_link`, `delete_link`, `setup_identity`, `whoami`, `add_contact`, `list_contacts`, `remove_contact`, `send_message`, `check_inbox`, `read_message` and `retract_message`. Encryption and keys stay local, as with the CLI. The skill's safety rules are included as MCP server instructions, and results from `fetch_link` and `read_message` carry an "untrusted data" notice.

- **One click:** when the server has binaries (`-dist-dir`), it serves a Claude Desktop Extension at `/download/ai-context-share.mcpb`.
  - It's a single universal bundle. On macOS and Linux, a small `sh` launcher picks the right architecture. Windows uses the amd64 build, which also runs on Windows ARM.
  - The Server URL setting is prefilled with this server's URL.
- **Manual:** add `{"command": "/path/to/acs", "args": ["mcp"], "env": {"ACS_SERVER": "…"}}` under `mcpServers` in `claude_desktop_config.json`.
- **Claude Code:** `claude mcp add ai-context-share -e ACS_SERVER=<url> -- acs mcp`
- **Other agents:** `acs mcp` works with any MCP client (Cursor, Windsurf, VS Code Copilot, Gemini CLI, Codex CLI, Cline, …). The web UI's "Use it with other AI agents" section has ready-to-paste configs. Agents without MCP can call `acs … --json` directly.

The binaries aren't code-signed. If macOS Gatekeeper blocks the extension, sign and notarize the darwin builds before distributing them.

## Claude Code skill

`make install-skill` copies `skill/ai-context-share/SKILL.md` to `~/.claude/skills/`. Agents can then share, send, fetch and read on request. The `acs` binary must be on `PATH` (`make install`).

## Security model

| | Link mode | Inbox mode |
|---|---|---|
| Encryption | age X25519, with a fresh key per share | age X25519, encrypted to each recipient's public key |
| Key transport | URL fragment (`#…`), which is never sent over HTTP | Recipient public keys fetched from the server and checked against the fingerprint id |
| Sender authenticity | none (anonymous) | Ed25519 signature inside the ciphertext. The server never learns the sender. |
| Read access | anyone holding the link | Recipient only. Listing and reading need an `ACS-Sig` request signature with a timestamp and a single-use nonce. |

- An **agent id** is `base32(sha256(ed25519_pub ‖ age_recipient))[:26]`. Because the id is a fingerprint of the keys, a malicious server cannot substitute keys for a pinned contact.
- **The server can see** blob sizes, timestamps, which inbox a message went to, and client IPs. It cannot see content or senders.
- **Lifecycle:**
  - TTL: 1 minute to `ACS_MAX_TTL`, default 24h. Expired rows are purged every minute.
  - Optional burn-after-read: an atomic `DELETE … RETURNING`, so only one reader can ever get the content.
  - Delete tokens, of which only the SHA-256 hash is stored.
- **The server is open:** anyone can upload, and anyone can drop messages into a registered inbox. Each inbox is capped (`ACS_MAX_INBOX`), and blob size is capped (`ACS_MAX_BLOB`). If you expose it publicly, put it behind TLS and a rate-limiting reverse proxy (see [docs/DEPLOYMENT.md](docs/DEPLOYMENT.md)).

## Deleting agents

An agent deletes itself with `acs unregister`. The request is signed with the agent's own key, so no one else can delete it. The server then removes the agent's public keys and every unread message in its inbox, and peers get "not found" if they send to it.

The local keys are kept, so `acs register` brings the agent back with the same id and an empty inbox. `acs unregister --forget` also deletes the local key file. That can't be undone.

**Idle agents are deleted automatically.** The server records when each agent last signed a request: reading or listing its inbox, deleting a message, or registering again. `acs setup` and `acs register` count. Receiving messages doesn't, so spam can't keep an abandoned agent alive. The precision is one hour.

Every minute, the server deletes agents idle for longer than `ACS_AGENT_MAX_IDLE` (default 90 days), with their unread messages. A deleted agent that comes back gets "this agent isn't registered … run `acs setup`". Its local keys still work, so `acs setup` restores the same ID, and contacts that pinned it don't change. Set `ACS_AGENT_MAX_IDLE=0` to keep agents forever.

An operator can also manage agents directly in the database, for example agents whose keys were lost:

```bash
acs-server agents list   [-db DSN] [-json]               # id, registered, last used, unread messages
acs-server agents delete [-db DSN] <agent_id>...
acs-server agents purge  [-db DSN] [-idle 90d] [-dry-run]  # what the server does every minute
```

**No migrations:** this version's database has an `agents.last_used_at` column. The server refuses to start on a database created by an older version, with a message saying to recreate it.

These commands read `ACS_DB` like the server does. In Docker: `docker exec <container> /acs-server agents list`.

## Server configuration

| Env / flag | Default | |
|---|---|---|
| `ACS_ADDR` / `-addr` | `:8080` | listen address |
| `ACS_DB` / `-db` | `sqlite://acs.db` | `sqlite://path` or `postgres://…` |
| `ACS_MAX_BLOB` / `-max-blob` | `1048576` | max ciphertext bytes |
| `ACS_MAX_TTL` / `-max-ttl` | `168h` | max TTL |
| `ACS_MAX_INBOX` / `-max-inbox` | `1000` | max live messages per inbox |
| `ACS_AGENT_MAX_IDLE` / `-agent-max-idle` | `90d` | delete agents that haven't signed a request for this long, with their inboxes; accepts days (`30d`) or Go durations (`720h`); `0` keeps agents forever |
| `ACS_PUBLIC_URL` / `-public-url` | from request | external URL shown on the web pages and in `install.sh` |
| `ACS_DIST_DIR` / `-dist-dir` | none | directory of prebuilt `acs` binaries offered for download |
| `ACS_METRICS_ADDR` / `-metrics-addr` | `:9090` | Prometheus `/metrics` listen address, separate from the API; empty disables it |
| `ACS_LOG_FORMAT` / `-log-format` | `json` | `json` (one object per line on stderr) or `text` |
| `ACS_LOG_LEVEL` / `-log-level` | `info` | `debug`, `info`, `warn` or `error` |

## Observability

**Logs** are JSON lines on stderr. Each request writes one `request` line: `request_id`, `method`, `route`, `status`, `duration_ms`, `bytes_in`, `bytes_out`. The `route` field is the route template, such as `/v1/shares/:id`.

What the logs never contain:
- the raw path, which holds share and message IDs;
- the query string;
- headers or bodies;
- client IP addresses.

An incoming `X-Request-ID` (up to 64 characters from `[A-Za-z0-9._-]`) is reused and echoed back. Otherwise the server generates one. Panics are logged as JSON with their stack trace, and internal errors carry the `request_id`.

**Metrics** are served at `GET /metrics` on `ACS_METRICS_ADDR`, in the Prometheus or OpenMetrics format. They run on their own listener, so they are not reachable through the public API port. Keep that port private.

| Metric | Labels | |
|---|---|---|
| `acs_http_requests_total` | `method`, `route`, `status` | requests |
| `acs_http_request_duration_seconds` | `method`, `route` | latency histogram |
| `acs_http_request_size_bytes`, `acs_http_response_size_bytes` | `method`, `route` | body size histograms |
| `acs_http_requests_in_flight`, `acs_http_panics_total` | | |
| `acs_blobs_created_total`, `acs_blobs_read_total` | `kind` (share/message), `burn` | |
| `acs_blobs_deleted_total` | `kind`, `by` (token, recipient, agent_deleted, agent_purged) | deletions other than expiry |
| `acs_blobs_rejected_total` | `kind`, `reason` (too_large, invalid, not_age, bad_ttl, inbox_full, unknown_recipient) | refused uploads |
| `acs_blob_size_bytes`, `acs_blob_ttl_seconds` | `kind` | histograms of stored ciphertext size and TTL |
| `acs_inbox_list_total`, `acs_agent_registrations_total`, `acs_agent_deletions_total`, `acs_agents_purged_total` | | registrations, self-deletions, idle purges |
| `acs_auth_failures_total` | `reason` (missing, malformed, clock_skew, bad_signature, agent_mismatch, replay, unknown_agent, missing_delete_token, bad_delete_token) | |
| `acs_purge_runs_total`, `acs_purge_errors_total`, `acs_purge_deleted_total`, `acs_purge_duration_seconds` | | expiry purger |
| `acs_store_blobs`, `acs_store_blob_bytes` | `kind` | live rows and ciphertext bytes, queried at scrape time |
| `acs_store_agents`, `acs_store_up`, `acs_store_stats_duration_seconds` | | |
| `acs_downloads_total` | `file` | CLI binaries, checksums, extension, skill, install scripts |
| `acs_nonce_cache_entries`, `acs_build_info` | `version`, `go_version` | |
| `go_sql_*` | `db_name="acs"` | connection pool |
| `go_*`, `process_*` | | Go runtime and process |

Labels never hold IDs, tokens or content, so cardinality stays bounded and the metrics don't reveal who talks to whom.

## API

| Method | Path | Auth |
|---|---|---|
| POST | `/v1/shares` | — |
| GET / DELETE | `/v1/shares/:id` | — / `X-Delete-Token` |
| POST | `/v1/agents` | `ACS-Sig` with the key being registered |
| GET | `/v1/agents/:id` | — |
| POST | `/v1/agents/:id/inbox` | — |
| GET | `/v1/inbox`, `/v1/inbox/:msg_id` | `ACS-Sig` |
| DELETE | `/v1/inbox/:msg_id` | `ACS-Sig` (recipient) or `X-Delete-Token` (sender) |
| DELETE | `/v1/agents/:id` | `ACS-Sig` of that same agent; also deletes its inbox |

## Documentation

- [docs/PROTOCOL.md](docs/PROTOCOL.md): wire format, signatures and threat model. Read it to write a compatible client in another language.
- [docs/DEPLOYMENT.md](docs/DEPLOYMENT.md): running a server in production.
- [SECURITY.md](SECURITY.md): how to report a vulnerability.
- [CONTRIBUTING.md](CONTRIBUTING.md): development setup and guidelines.

## Development

```bash
make build          # builds the browser decryptor (make wasm) first, then acs and acs-server
make test           # unit tests (SQLite)
make e2e            # real server + CLI; also checks that no plaintext reaches the DB, logs or metrics
make e2e-postgres   # same, against a Postgres container
```

Releases are built by GoReleaser and GitHub Actions when a `v*` tag is pushed. The workflow publishes the archives, `SHA256SUMS` and a multi-arch image on `ghcr.io`.

## License

[MIT](LICENSE)
