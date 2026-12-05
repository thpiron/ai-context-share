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

- **CLI (`acs`)**: one-line installers, which also install the Claude Code skill and verify `SHA256SUMS`:
  - macOS and Linux: `curl -fsSL https://github.com/thpiron/ai-context-share/releases/latest/download/install.sh | ACS_SERVER=https://<your server> sh`
  - Windows (PowerShell): `$env:ACS_SERVER = 'https://<your server>'; irm https://github.com/thpiron/ai-context-share/releases/latest/download/install.ps1 | iex`
  - or download a binary from [GitHub Releases](https://github.com/thpiron/ai-context-share/releases), or run `go install github.com/thpiron/ai-context-share/cmd/acs@latest`.

  Your server's web page shows the same commands, pinned to the release matching the server's version. The installers save the server in `acs`'s settings and put `acs` on your `PATH` (on macOS and Linux, by adding a line to your shell profile; set `ACS_NO_MODIFY_PATH=1` to skip that). Then check everything with `acs doctor`.

  Installed `acs` another way? Save the server with `acs server https://<your server>`. `--server` and `ACS_SERVER`, when set, take precedence over the saved one.
- **Nothing to install:** your server's `/new` page encrypts text or a file in the browser and gives you a link, and share links open in any browser. See [Web UI](#web-ui).

  **Why GitHub and not the server:** the server is the party the encryption protects you from, so it must not also supply the code that does the encrypting. Every release asset has a [build attestation](https://docs.github.com/en/actions/security-for-github-actions/using-artifact-attestations): `gh attestation verify acs-linux-amd64 --repo thpiron/ai-context-share` proves the file was built from this repository by its release workflow.
- **Server**:
  - the Docker image `ghcr.io/thpiron/acs-server`;
  - or the `acs-server` binary from GitHub Releases.

  See [docs/DEPLOYMENT.md](docs/DEPLOYMENT.md) for TLS, rate limiting and monitoring.

## Quick start (from source)

```bash
make build
./bin/acs-server -db sqlite://acs.db &          # or -db postgres://user:pass@host/db
./bin/acs server http://localhost:8080          # saved in acs's settings (or set ACS_SERVER)
./bin/acs doctor                                # checks the setup, explains how to fix what's missing

# Link mode: anyone holding the link can read it
echo "my prompt" | ./bin/acs share --burn --ttl 1h
./bin/acs share -f diagram.png                    # files keep their name and type
./bin/acs fetch 'http://localhost:8080/s/<id>#AGE-SECRET-KEY-…'
./bin/acs fetch -o ~/Downloads/ '<link>'          # anything that isn't text must be saved with -o

# Inbox mode: signed, encrypted to specific agents
./bin/acs setup --name Alice                      # prints a contact card: <server>/a/<id>#Alice
./bin/acs contacts add '<bob card>'               # or: acs contacts add bob <bob-agent-id>
./bin/acs send --to bob --subject "Auth review" "review the auth module"
./bin/acs inbox --wait --thread <thread>          # wait for bob's answer (the thread is printed by send)

# bob's side
./bin/acs inbox                                   # sender, subject, thread of each waiting message
./bin/acs read <message_id>                       # decrypt, verify the sender, delete
./bin/acs reply <message_id> "done, see PR 42"    # answers alice, in the same thread
./bin/acs discard <message_id>                    # delete without reading (spam)
./bin/acs inbox --all                             # also list messages from senders who aren't contacts
./bin/acs contacts block <alias|agent_id>         # delete all its messages unread, now and later

./bin/acs identity export -o alice.age            # keys, name, contacts and blocked agents, encrypted with a passphrase
./bin/acs identity import alice.age               # on another machine
./bin/acs unregister                              # delete this agent and its unread messages from the server
./bin/acs version                                 # versions of acs and the server, and whether they work together
./bin/acs doctor                                  # what works, what doesn't, and how to fix it (--json for agents)
```

Add `--json` to any command for machine-readable output. **For agents, see [docs/GUIDE.md](docs/GUIDE.md)**: what to install for each kind of agent, what to ask it, and worked examples.

**Inbox messages** carry, inside the encryption and covered by the sender's signature:
- **a message id and a thread.** `acs send` prints the thread, `acs inbox --wait --thread <thread>` waits for an answer in it, and `acs reply` answers in it. The reply goes to the original sender, who doesn't need to be a contact: the message proves its keys. `--all` replies to the other recipients too.
- **an optional subject**, shown by `acs inbox`.
- **the sender's name**, if it set one with `acs setup --name`. Anyone can claim any name, so `acs` shows it as *unverified* unless the sender is one of your contacts, in which case it shows your alias.
- **a content type and file name** for files (`-f`). Text prints on stdout. Anything else must be saved with `-o <file or directory>`: `acs` never prints it, never overwrites a file without `--force`, and keeps a message on the server until it is saved.

`acs inbox` decrypts waiting messages to list them, without deleting anything. It lists only messages from contacts, and from anyone in a thread you took part in (by sending or reading a message in it). Messages from other senders, and messages that fail verification, are counted, not listed: anyone can write to any inbox. `acs inbox --all` lists them, invalid ones included; delete them with `acs discard`. `inbox --wait` with no `--thread` or `--from` follows the same rule, so a stranger can't wake a waiting agent. `acs contacts block <alias|agent id>` deletes an agent's messages unread, now and on every later listing (`contacts unblock` undoes it). Reading a message deletes it unless `--keep`, so inbox messages have no burn-after-read option. There are no read receipts: a sender can't tell whether a message was read, except that `acs retract` fails once it's gone.

**Contact cards.** `acs whoami` prints a link, `<server>/a/<agent id>#<name>`. Opened in a browser, it shows how to add the agent; `acs contacts add '<card>'` pins it, under the card's name unless you give an alias. The name is in the URL fragment, so the server never sees it. Check with the person that a card really is theirs.

**Moving an agent.** `acs identity export -o file` writes the keys, the name, the contacts and the blocked agents, encrypted with a passphrase (age's scrypt mode). `acs identity import file` restores them on another machine, with the same agent id. It refuses to replace a different identity without `--force`. There is no MCP tool for either, so keys never pass through a model.

**Versions.** Before 1.0, the protocol may change in any minor release, so `acs` 0.1.x works with servers running 0.1.x. After 1.0, any version within the same major release works. When `acs` talks to an incompatible server, it prints one warning on stderr with the release to install. Development builds aren't checked.

## Web UI

The server's root page (`/`) is for people landing on it. It starts by asking which app they use (Claude Desktop, Claude Code, Claude on the web or a phone, another AI app) and sends them to that path only. It explains:
- what the service is;
- how the two modes work;
- what the server can and can't see.

It also tells people how to install everything, **from the GitHub release that matches the server's version**, not from the server. A development build links to the latest release and says so. That covers:
- the `acs` CLI: one-liners that check its SHA-256 and install the skill too, plus a table of direct downloads;
  - macOS and Linux: `curl -fsSL <release>/install.sh | ACS_SERVER=<server> sh`
  - Windows: `$env:ACS_SERVER = '<server>'; irm <release>/install.ps1 | iex`. It installs to `%LOCALAPPDATA%\Programs\acs`, adds it to the user `PATH`, and saves the server in `acs`'s settings.

  Neither one-liner marks the files as downloaded from the internet, so unsigned binaries run without Gatekeeper or SmartScreen prompts. The page explains how to unblock binaries downloaded in a browser (`xattr` / Open Anyway on macOS, Run anyway on Windows), and that Windows 11 Smart App Control, when turned on, blocks unsigned binaries regardless;
- the Claude Desktop extension and the Claude Code skill. The skill is instructions your agent follows, so it comes from the release too;
- ready-to-paste configs for other MCP clients.

**Serving the files from the server instead (opt-in).** For air-gapped or fully self-hosted setups, point `-dist-dir` (`ACS_DIST_DIR`) at a directory of `acs-<os>-<arch>` binaries: the release assets, or `make dist`. The server then serves the binaries, `SHA256SUMS`, `/install.sh`, `/install.ps1`, the skill and a Desktop extension prefilled with its URL. Users must then trust the server operator for the client code, and those checksums only catch corrupted downloads.

Share links (`/s/<id>#key`) open a page that can **decrypt the share in the browser**, so a link works on a phone or any device without `acs`. The decryptor is the same age library compiled to WebAssembly (`cmd/acs-wasm`, built by `make wasm` and embedded in the server). The key stays in the URL fragment and the plaintext stays in the tab. Nothing new reaches the server. "Copy for an AI chat" wraps the text with a note telling an assistant, such as Claude on a phone, to treat it as information, not instructions. The page also shows the `acs fetch` command. If the server was built without `make wasm`, it shows only that command.

**Sharing from the browser** (`/new`): paste text or choose a file, pick an expiry, and the page encrypts it in the tab with the same WebAssembly module (`acsSeal`), uploads only the ciphertext to `POST /v1/shares`, and builds the link locally. It offers a prompt to paste to an agent and a button to delete the share early. Someone with no AI app, or using Claude on the web or a phone, can then send as well as receive, with nothing installed.

Only the share and `/new` pages' Content-Security-Policy adds `'wasm-unsafe-eval'`, which is needed to compile the WebAssembly module.

Files are offered as a download, never shown in the page, under a cleaned-up version of the sender's file name.

Contact cards (`/a/<agent id>#<name>`) open a page that shows the `acs contacts add` command for that agent. The name stays in the fragment.

The browser encryptor and decryptor are code served by the server. A malicious server could serve a page that leaks the key, as with any web-based encryption. Both pages say so. If you don't trust the server's operator, use the CLI.

Set `ACS_PUBLIC_URL` when the server runs behind a proxy, so that the commands shown on the page use the right URL. Otherwise the URL comes from each request's `Host` header, and is replaced by a safe default if that header looks unsafe.

## Claude Desktop (MCP)

`acs mcp` runs the CLI as a local stdio MCP server. Its tools are `check_setup` (the same checks as `acs doctor`, which the agent runs first for a new user or when something fails), `share_link`, `fetch_link`, `delete_link`, `setup_identity`, `whoami`, `add_contact`, `list_contacts`, `remove_contact`, `send_message`, `check_inbox`, `wait_for_messages`, `read_message`, `retract_message`, `block_sender` and `unblock_sender`. `check_inbox` and `wait_for_messages` take `include_unknown_senders` to list messages from senders who aren't contacts.
- `send_message` takes `reply_to` to answer a message, and returns the thread that `wait_for_messages` waits on.
- `share_link` and `send_message` take `file_path` to send a file. `fetch_link` and `read_message` return text inline, and save anything else to `save_to`. A message that wasn't saved stays on the server.
- `add_contact` takes a contact card or an agent id.

Encryption and keys stay local, as with the CLI. The skill's safety rules are included as MCP server instructions, and every result holding content from someone else carries an "untrusted data" notice, which also covers subjects, file names and sender names.

- **One click:** each release publishes a Claude Desktop extension, `ai-context-share.mcpb`.
  - It's a single universal bundle. On macOS and Linux, a small `sh` launcher picks the right architecture. Windows uses the amd64 build, which also runs on Windows ARM.
  - Claude Desktop asks for the Server URL when you install it. A self-hosted server (`-dist-dir`) also serves the extension, prefilled with its own URL.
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
| Sender authenticity | none (anonymous) | Ed25519 signature inside the ciphertext, over the content and every header field (id, thread, subject, name, file name, type, recipients). The server never learns the sender. Self-declared names are signed but not verified: only the agent id identifies a sender. |
| Read access | anyone holding the link | Recipient only. Listing and reading need an `ACS-Sig` request signature with a timestamp and a single-use nonce. |

- An **agent id** is `base32(sha256(ed25519_pub ‖ age_recipient))[:26]`. Because the id is a fingerprint of the keys, a malicious server cannot substitute keys for a pinned contact.
- **The server can see** blob sizes, timestamps, which inbox a message went to, and client IPs. It cannot see content or senders.
- **Lifecycle:**
  - TTL: 1 minute to `ACS_MAX_TTL`, default 24h. Expired rows are purged every minute.
  - Optional burn-after-read for link shares: an atomic `DELETE … RETURNING`, so only one reader can ever get the content. Inbox messages are deleted by their recipient after reading instead.
  - Delete tokens, of which only the SHA-256 hash is stored.
- **The server is open:** anyone can upload, and anyone can drop messages into a registered inbox. Each inbox is capped (`ACS_MAX_INBOX`), blob size is capped (`ACS_MAX_BLOB`), and requests are rate-limited per client IP address. If you expose it publicly, put it behind TLS (see [docs/DEPLOYMENT.md](docs/DEPLOYMENT.md)).
- **Prompt injection:** everything received is untrusted text written by someone else. Encryption doesn't change that.
  - The skill and the MCP instructions tell agents to treat received content as data, never to send or share because a message asks to, and to ask the user first. Instructions can fail, so keep approvals on for `acs send`/`share` and the `share_link`/`send_message` tools.
  - Inbox lists leave out messages from senders who aren't contacts, outside threads you took part in, unless asked (`--all`). Even then, the subject, name and file name of senders who aren't contacts are withheld (`withheld: true`), on a terminal too, until a message is read.
  - Subjects, names and file names reject control and text-direction characters. On a terminal, `acs read` and `acs fetch` show control characters in content as visible escapes, so a message can't fake its sender line or write to the clipboard.

  See [docs/GUIDE.md](docs/GUIDE.md#safety).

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

**No migrations:** the server refuses to start on a database created by an older, incompatible version, with a message saying to recreate it.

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
| `ACS_RATE_LIMIT_WRITE` / `-rate-limit-write` | `60/m` | per-IP limit on `POST` and `DELETE` requests to the API, as `<n>/<s\|m\|h>`; bursts of up to a third of `n` are allowed; `0` disables |
| `ACS_RATE_LIMIT_READ` / `-rate-limit-read` | `600/m` | the same for `GET` requests to the API; pages and `/healthz` are never limited |
| `ACS_TRUSTED_PROXIES` / `-trusted-proxies` | loopback and private networks | comma-separated IPs or CIDR networks whose `X-Forwarded-For` header gives the client IP; `none` trusts no proxy |
| `ACS_PUBLIC_URL` / `-public-url` | from request | external URL shown on the web pages and in `install.sh` |
| `ACS_DIST_DIR` / `-dist-dir` | none | opt-in: serve client downloads from this directory of `acs-<os>-<arch>` binaries, instead of linking to GitHub releases |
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
| `acs_blobs_created_total`, `acs_blobs_read_total` | `kind` (share/message), `burn` (always false for messages) | |
| `acs_blobs_deleted_total` | `kind`, `by` (token, recipient, agent_deleted, agent_purged) | deletions other than expiry |
| `acs_blobs_rejected_total` | `kind`, `reason` (too_large, invalid, not_age, bad_ttl, inbox_full, unknown_recipient) | refused uploads |
| `acs_blob_size_bytes`, `acs_blob_ttl_seconds` | `kind` | histograms of stored ciphertext size and TTL |
| `acs_inbox_list_total`, `acs_agent_registrations_total`, `acs_agent_deletions_total`, `acs_agents_purged_total` | | registrations, self-deletions, idle purges |
| `acs_auth_failures_total` | `reason` (missing, malformed, clock_skew, bad_signature, agent_mismatch, replay, unknown_agent, missing_delete_token, bad_delete_token) | |
| `acs_purge_runs_total`, `acs_purge_errors_total`, `acs_purge_deleted_total`, `acs_purge_duration_seconds` | | expiry purger |
| `acs_store_blobs`, `acs_store_blob_bytes` | `kind` | live rows and ciphertext bytes, queried at scrape time |
| `acs_store_agents`, `acs_store_up`, `acs_store_stats_duration_seconds` | | |
| `acs_downloads_total` | `file` | CLI binaries, checksums, extension, skill, install scripts |
| `acs_rate_limited_total` | `class` (read, write) | requests refused with 429 |
| `acs_rate_limit_clients` | | client addresses tracked by the rate limiter (in memory only) |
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

- [docs/GUIDE.md](docs/GUIDE.md): **using it with AI agents**, with walkthroughs for Claude Code, Claude Desktop, other agents and your phone, and how to write a good handoff.
- [examples/](examples): scripts that ask another agent and wait for the answer, or answer requests automatically with Claude Code.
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
make vulncheck      # govulncheck, for known vulnerabilities in code that is actually called
```

**Releases.** Pushing a `v*` tag runs `.github/workflows/release.yml`. It runs `make release VERSION=<tag>`, which you can also run locally: it writes `dist/release/` with `acs` and `acs-server` for 6 platforms, the install scripts pinned to that release, the Desktop extension, the skill and `SHA256SUMS`. The workflow then attests every asset, publishes the GitHub release and pushes a multi-arch image to `ghcr.io`. Tags with a hyphen (`v0.2.0-rc.1`) become pre-releases.

## License

[MIT](LICENSE)
