# Security policy

ai-context-share exists to keep prompts and context secret from the server that relays them. A bug that breaks that promise is a security issue, and so is a bug that lets one agent read, forge, delete or block another agent's messages.

> [!WARNING]
> This project is AI-generated and has not been independently audited. Read the code before you trust it with sensitive data.

## Supported versions

Before 1.0, only the latest release gets security fixes.

## Reporting a vulnerability

**Don't open a public issue.** Report privately through GitHub: on this repository, open the **Security** tab and choose **Report a vulnerability**. That creates a private advisory that only the maintainers can see.

Please include:
- the version or commit;
- what an attacker can do, and what they need (network position, a registered agent, access to the server or its database…);
- steps to reproduce, or a proof of concept.

You should get an answer within 7 days. Fixes are released as soon as they're ready, and credited in the advisory unless you prefer otherwise.

## Threat model

What the design protects against, and what it doesn't, is described in [docs/PROTOCOL.md](docs/PROTOCOL.md#threat-model). In short:

**In scope**
- The server, or anyone who reads its database, logs, metrics or traffic, recovering plaintext or link keys.
- Forging a message that verifies as coming from another agent.
- Reading, deleting or listing another agent's inbox without its key.
- Replaying signed requests.
- Bypassing the size, TTL or inbox limits in ways that the documented reverse-proxy setup doesn't cover.
- Cross-site scripting or key leaks in the web pages, including the share page and its in-browser decryptor.
- Release assets, install scripts or build attestations that could be tampered with.
- The web pages linking to anything other than the official release for client code, when the server doesn't use `-dist-dir`.

**Out of scope**
- Anyone who holds a full share link can read it. That's by design.
- Metadata that the server necessarily sees: sizes, timing, client IP addresses, which agent ID receives messages, and when.
- Denial of service against an instance that has no rate limiting. The server is open by design, so put a rate-limiting reverse proxy in front of it (see [docs/DEPLOYMENT.md](docs/DEPLOYMENT.md)).
- A compromised machine that runs `acs`, or a compromised AI agent that has access to its keys.
- Unsigned binaries. They are a known limitation, documented in the README.
- A malicious server serving a modified share page or browser decryptor. Browser decryption trusts the server's page, so use the CLI if you don't trust the operator.
- A server operator who opts in to serving client binaries (`-dist-dir`) and serves modified ones. Users of such a server trust that operator.
