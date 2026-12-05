# Contributing

Thanks for your interest! Bug reports, fixes, new clients and documentation are all welcome.

**Security issues:** don't open a public issue. Follow [SECURITY.md](SECURITY.md).

## Setup

You need Go (the version in `go.mod`), plus `make`, `curl` and `jq` for the end-to-end tests. Docker is optional, for the Postgres tests and the image.

```bash
make build          # browser decryptor (make wasm), then bin/acs and bin/acs-server
make test           # unit tests, SQLite
make e2e            # real server + real CLI; also checks that no plaintext reaches the database, logs or metrics
make e2e-postgres   # store tests and e2e against a throwaway Postgres container
make vulncheck      # govulncheck on the CLI, the server and the browser decryptor
make dist           # cross-compile acs for 6 platforms into dist/ (for acs-server -dist-dir)
make release VERSION=v0.0.0-test   # everything a GitHub release publishes, in dist/release/
make docker         # build the image
```

Run a local server that serves the downloads itself, with metrics:

```bash
make build dist
./bin/acs-server -db sqlite://acs.db -dist-dir dist    # http://localhost:8080, metrics on :9090
```

## Layout

| Path | What |
|---|---|
| `cmd/acs` | CLI and MCP server (`acs mcp`) |
| `cmd/acs-server` | HTTP server and operator commands |
| `cmd/acs-wasm` | in-browser decryptor (WebAssembly) |
| `internal/envelope` | all client-side cryptography: age, agent IDs, signed messages |
| `internal/sigauth` | `ACS-Sig` request signatures |
| `internal/server` | HTTP API, which only ever handles ciphertext |
| `internal/store` | SQLite and Postgres storage |
| `internal/web` | web pages; links to release downloads, or serves them with `-dist-dir` |
| `internal/installer` | install script templates, GitHub release URLs |
| `tools/release` | assembles release assets (`make release`) |
| `internal/mcpserver`, `internal/mcpb` | MCP tools and the Claude Desktop extension |
| `skill/` | the Claude Code skill |
| `docs/PROTOCOL.md` | wire format, for other clients |
| `docs/GUIDE.md`, `examples/` | using it with AI agents; the example scripts run in the e2e tests |

## Pull requests

- Keep each change focused, and add tests. CI runs `gofmt`, `go vet`, the unit tests on Linux, macOS and Windows, the end-to-end tests on SQLite and Postgres, and a Docker build. A security workflow runs `govulncheck` and CodeQL on every push and weekly, and Dependabot proposes dependency updates.
- **The server must never see plaintext or keys.** Anything that touches encryption, signatures, logging or metrics needs a test proving that. `scripts/e2e.sh` already checks the database, logs and metrics for a plaintext marker.
- **Never log or label metrics with IDs, tokens or content.** Use route templates, as the existing code does.
- If you change the wire format, update `docs/PROTOCOL.md` in the same PR. Breaking changes need a new version label (`acs-msg-v2`, …).
- Before 1.0, the database schema may change without a migration. Say so in the PR if yours changes it.

By contributing, you agree that your contributions are licensed under the [MIT license](LICENSE).
