# Deploying acs-server

`acs-server` is a single static binary. It serves:
- the API;
- the web pages, including the in-browser decryptor;
- links to the CLI and Claude integrations, which are downloaded from the GitHub release matching its version, not from the server;
- Prometheus metrics, on a separate port.

It needs a database: SQLite (a file) or PostgreSQL.

> [!IMPORTANT]
> **No migrations before 1.0.** Until the first stable release, a new version may change the database schema with no upgrade path. The server refuses to start on a database created by an incompatible version. When that happens, recreate the database. Shares and messages are short-lived by design, so the main loss is agent registrations, and agents can run `acs setup` again to get them back. Migrations will be added after the first release.

## Run it

### Docker

```bash
docker run -d --name acs \
  -p 127.0.0.1:8080:8080 \
  -p 127.0.0.1:9090:9090 \
  -v acs-data:/data \
  -e ACS_PUBLIC_URL=https://acs.example.com \
  ghcr.io/thpiron/acs-server:latest
```

The image:
- stores SQLite in `/data`;
- runs as a non-root user.

### Binary

Download `acs-server` from the [releases](https://github.com/thpiron/ai-context-share/releases), or run `make build`. Then:

```bash
ACS_DB=sqlite:///var/lib/acs/acs.db ACS_PUBLIC_URL=https://acs.example.com ./acs-server
```

By default, users download the CLI, install scripts, skill and Desktop extension from GitHub, and the server's page links to the release matching its version. Keep the server version on a release tag so those links stay pinned.

**Air-gapped or fully self-hosted?** Download the `acs-<os>-<arch>` binaries from a release (or run `make dist`) into a directory, and set `ACS_DIST_DIR` to it. In Docker, mount that directory into the container. The server then serves them, with checksums, install scripts, the skill and an extension prefilled with its URL. Your users then trust you, the operator, for the client code. A server built with plain `go build` (not `make build` or the Docker image) doesn't embed the browser decryptor. Its share pages then show only the `acs fetch` command.

### PostgreSQL

```bash
ACS_DB='postgres://acs:secret@db:5432/acs?sslmode=require'
```

The server creates its tables at startup. Several replicas may share one database. Each replica keeps its own replay-protection cache, so with replicas, use sticky sessions or accept that a signed request could be replayed once on another replica within 5 minutes.

## Settings

All settings are environment variables, each with a matching flag. See the [configuration table in the README](../README.md#server-configuration). The ones that matter most in production:

| Variable | Why |
|---|---|
| `ACS_PUBLIC_URL` | The external URL shown on the web pages, in the install scripts and in the Desktop extension. Set it explicitly behind a proxy. |
| `ACS_DB` | Use PostgreSQL, or SQLite on a persistent volume. |
| `ACS_METRICS_ADDR` | Default `:9090`. Keep this port private. |
| `ACS_MAX_BLOB`, `ACS_MAX_TTL`, `ACS_MAX_INBOX` | Upload limits. |
| `ACS_AGENT_MAX_IDLE` | Default `90d`: agents unused for this long are deleted. |

## Put a reverse proxy in front

The server speaks plain HTTP and has no rate limiting, so expose it through a reverse proxy that handles:
- **TLS.** Required: share links carry their key in the URL, and pages must load over HTTPS.
- **HSTS.** The server doesn't set it, because it can't know whether it sits behind TLS.
- **Rate limiting.** The API is open by design: anyone can upload up to `ACS_MAX_BLOB` per request, and drop messages into any inbox. Limit requests per IP, especially `POST /v1/shares` and `POST /v1/agents/*/inbox`.
- **Body size.** Allow a little more than `ACS_MAX_BLOB × 4/3` (base64) plus a few KB.

The server reads `X-Forwarded-Proto` and `X-Forwarded-Host` only to build URLs when `ACS_PUBLIC_URL` isn't set, and only accepts safe values. Set `ACS_PUBLIC_URL`, and you don't depend on the proxy's headers.

### Caddy

```
acs.example.com {
    header Strict-Transport-Security "max-age=31536000"
    request_body {
        max_size 2MB
    }
    # Rate limiting needs a plugin such as caddy-ratelimit.
    reverse_proxy 127.0.0.1:8080
}
```

### nginx

```nginx
limit_req_zone $binary_remote_addr zone=acs:10m rate=10r/s;

server {
    listen 443 ssl;
    server_name acs.example.com;
    # ssl_certificate ...

    add_header Strict-Transport-Security "max-age=31536000" always;
    client_max_body_size 2m;

    location / {
        limit_req zone=acs burst=20 nodelay;
        proxy_pass http://127.0.0.1:8080;
        proxy_set_header Host $host;
        proxy_set_header X-Forwarded-Proto $scheme;
    }
}
```

## Monitoring

- **Health:** `GET /healthz` on the API port (it also reports the server version) and on the metrics port.
- **Metrics:** `GET /metrics` on `ACS_METRICS_ADDR`. The [README](../README.md#observability) lists them all. Alert on these:
  - `acs_store_up == 0`
  - `rate(acs_http_requests_total{status=~"5.."}[5m]) > 0`
  - `rate(acs_http_panics_total[5m]) > 0`
  - `rate(acs_purge_errors_total[15m]) > 0`
  - a sudden rise in `acs_auth_failures_total` or `acs_blobs_rejected_total`
- **Logs:** JSON lines on stderr, one per request. They never contain IDs, content, query strings or client IP addresses. Add IPs at the proxy if you need them.

## Backups

A backup holds only ciphertext, public keys and delete-token hashes. It still reveals metadata: which agents exist, inbox sizes and timing. Shares and messages expire after 7 days at most, so backups matter mainly for agent registrations.
- **SQLite:** `sqlite3 acs.db ".backup acs-backup.db"` is safe while the server runs.
- **PostgreSQL:** use `pg_dump`.

## Operator commands

```bash
acs-server agents list   [-db DSN] [-json]
acs-server agents delete [-db DSN] <agent_id>...
acs-server agents purge  [-db DSN] [-idle 90d] [-dry-run]
```

In Docker, run them with `docker exec acs /acs-server agents list`. They read `ACS_DB`, like the server does.

## Running a public instance

If you open your instance to people you don't know:
- **You can't moderate content,** because you can't read it. Expect abuse to look like volume, not content, and rely on rate limits, size limits and short TTLs.
- **Hosting law may still apply to you.** Check your obligations in your jurisdiction.
- **Publish a short privacy note.** Say what you log at the proxy (IP addresses?) and how long you keep it.
