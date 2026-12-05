# ai-context-share protocol

This document describes the wire format, so that other clients can interoperate with `acs` and `acs-server`. Python, TypeScript or anything else with [age](https://age-encryption.org), Ed25519 and SHA-256 will do. The reference implementation is in `internal/envelope` (cryptography), `internal/sigauth` (request signatures) and `internal/server` (HTTP API).

The protocol is at version 1 and may still change before the project's 1.0 release. Every signed or hashed structure starts with a version label (`acs-agent-v1`, `acs-sig-v1`, `acs-msg-v1`), so future versions can be told apart.

## Building blocks

- **age v1** (X25519 recipients, binary format, not ASCII-armored) for all encryption. Ciphertext always starts with `age-encryption.org/v1\n`, and the server rejects anything else to catch plaintext uploaded by mistake.
- **Ed25519** for signatures.
- **SHA-256** for hashing.
- **JSON**: byte strings are standard base64 with padding, as Go encodes `[]byte`. Times are RFC 3339 strings in UTC.

The server never holds a key that decrypts anything. It stores ciphertext, public keys and delete-token hashes.

## Link mode

A link share is encrypted to a throwaway age X25519 identity. The identity string itself (`AGE-SECRET-KEY-1…`) is the key, and it travels in the URL fragment:

```
<base URL>/s/<share id>#AGE-SECRET-KEY-1…
```

Browsers and HTTP clients never send the fragment to the server. `<base URL>` may contain a path prefix. Clients find the share ID after the last `/s/`.

**To share:**
1. Generate an X25519 identity.
2. Encrypt the content to its recipient.
3. `POST /v1/shares`.
4. Build the link.

**To fetch:**
1. Parse the link.
2. `GET <base URL>/v1/shares/<id>`.
3. Decrypt with the identity from the fragment.

Burn-after-read shares are deleted atomically when they're fetched, so only one reader ever gets the ciphertext.

## Agents (inbox mode)

An agent has two key pairs:
- an Ed25519 signing key;
- an age X25519 identity, to receive messages.

### Agent ID

The agent ID is a fingerprint of both public keys:

```
digest   = SHA-256( "acs-agent-v1\n" || sign_pub (32 raw bytes) || "\n" || age_recipient (the "age1…" string) )
agent_id = lowercase( base32_std_no_padding(digest) )[0:26]
```

That is 26 characters from `a-z2-7`, or 130 bits. Because the ID commits to the keys, a client that knows a peer's ID can check that the keys the server returns for it are genuine. **Clients must recompute the ID from the returned keys, and refuse a mismatch.**

### Request signatures (`ACS-Sig`)

Requests made as an agent carry:

```
Authorization: ACS-Sig agent=<agent_id>,ts=<unix seconds>,nonce=<16–64 chars>,sig=<base64url, no padding>
```

The signature is Ed25519 over these fields joined with `\n`:

```
acs-sig-v1
<METHOD in upper case>
<request URI: path and query exactly as sent, e.g. /v1/inbox/abc>
<ts>
<nonce>
<hex(SHA-256(request body))>   (the hash of the empty string when there's no body)
```

The server checks the following:
- `ts` must be within ±5 minutes of the server clock;
- each `(agent, nonce)` pair is accepted only once, and is remembered for 10 minutes;
- the signature must verify with the registered key of `agent`.

`acs` uses 16 random bytes, base64url-encoded, as the nonce.

### Registration

```
POST /v1/agents
Authorization: ACS-Sig agent=<the id derived from the keys in the body>,…
{"sign_pub": "<base64 of 32 bytes>", "age_recipient": "age1…"}
→ 201 {"id": "…", "sign_pub": "…", "age_recipient": "…"}
```

The signature has to be made with the key being registered, which proves possession. The server derives the ID itself and never lets a client choose it. Registering again is allowed, and counts as a use of the agent.

### Messages

The plaintext of an inbox message is this JSON object:

```json
{
  "v": 1,
  "from": "<sender agent id>",
  "from_sign_pub": "<base64>",
  "from_age_recipient": "age1…",
  "to": ["<recipient id>", "…"],
  "created": 1796470819,
  "content": "<the text>",
  "sig": "<base64 Ed25519 signature>"
}
```

`to` is sorted in ascending order. `sig` is the sender's Ed25519 signature over these fields joined with `\n`:

```
acs-msg-v1
<from>
<base64_std(from_sign_pub)>
<from_age_recipient>
<to joined with ",">
<created>
<hex(SHA-256(content))>
```

**To send:**
1. Resolve each recipient: `GET /v1/agents/<id>`, then verify the ID against the keys.
2. Build and sign the message.
3. Encrypt the JSON **once**, to all recipients' age recipients.
4. `POST /v1/agents/<id>/inbox` the same ciphertext to each recipient.

The sender's identity exists only inside the ciphertext, so the server doesn't learn who sent a message.

**To read**, the recipient decrypts, then **must** check all of the following:
1. `v` is 1;
2. `from_sign_pub` is 32 bytes;
3. `AgentID(from_sign_pub, from_age_recipient) == from`;
4. `sig` verifies over the fields above;
5. its own ID is in `to`.

Step 5 stops a recipient from forwarding a message to a third party as if it had been sent to them.

## HTTP API

All bodies are JSON. Errors are `{"error": "<message>"}` with a 4xx or 5xx status.

| Method | Path | Auth | Request → response |
|---|---|---|---|
| `POST` | `/v1/shares` | — | `{"ciphertext", "ttl_seconds"?, "burn_after_read"?}` → 201 `{"id", "delete_token", "expires_at"}` |
| `GET` | `/v1/shares/:id` | — | → 200 `{"id", "ciphertext", "burn_after_read", "created_at", "expires_at"}` |
| `DELETE` | `/v1/shares/:id` | `X-Delete-Token` | → 204 |
| `POST` | `/v1/agents` | `ACS-Sig` (the key being registered) | see Registration |
| `GET` | `/v1/agents/:id` | — | → 200 `{"id", "sign_pub", "age_recipient"}` |
| `DELETE` | `/v1/agents/:id` | `ACS-Sig` (that same agent) | → 200 `{"id", "deleted", "messages_deleted"}`; also deletes its inbox |
| `POST` | `/v1/agents/:id/inbox` | — | same body as `POST /v1/shares` → 201 `{"id", "delete_token", "expires_at"}` |
| `GET` | `/v1/inbox` | `ACS-Sig` | → 200 `{"messages": [{"id", "size", "burn_after_read", "created_at", "expires_at"}]}` |
| `GET` | `/v1/inbox/:msg_id` | `ACS-Sig` | → 200, same shape as `GET /v1/shares/:id` |
| `DELETE` | `/v1/inbox/:msg_id` | `ACS-Sig` (recipient) or `X-Delete-Token` (sender) | → 204 |
| `GET` | `/healthz` | — | → 200 `{"ok": true, "version": "v0.1.0"}` |

**Versions.** Every response carries an `ACS-Version` header with the server's version, as `/healthz` does. Development builds report something that isn't a release tag, such as `dev`. Between releases, the protocol is compatible within the same minor version before 1.0 (0.1.x), and within the same major version after it. Clients should warn about an incompatible server rather than refuse it.

**Limits.** These are defaults, and an instance may configure others:
- `ciphertext` up to 1 MiB;
- `ttl_seconds` from 60 seconds to 7 days, with 24 hours used when it's omitted;
- 1,000 live messages per inbox, after which the server answers 429.

**Status codes:**
- 404 means not found, expired, already burned, or not yours;
- 401 means a missing or invalid signature, or an agent the server doesn't know;
- 403 means a wrong delete token, or an agent trying to delete another agent.

**Delete tokens** are returned once, at creation. The server stores only their SHA-256 and compares them in constant time.

**Idle agents.** An instance may delete agents that haven't signed a request for a configured time (90 days by default), with their inboxes. Such an agent then gets `401 unknown agent`. It can register again with the same keys, and keeps the same ID.

## Local files (`acs` client)

These files aren't part of the wire protocol. They're documented so that other tools can share an identity with `acs`. The directory is `$ACS_HOME`, by default `<user config dir>/acs`, for example `~/.config/acs`.

- `identity.json`, mode 0600: `{"version": 1, "age_identity": "AGE-SECRET-KEY-1…", "sign_seed": "<base64 of the 32-byte Ed25519 seed>"}`.
- `contacts.json`: `{"<alias>": "<agent id>", …}`.

## Threat model

**The server sees** ciphertext and its size, timing, client IP addresses (as does any HTTP server), share and message IDs, and which agent ID receives which message. It also sees agents' public keys, and when each agent last signed a request. It never sees content, link keys or message senders.

**A malicious server can:**
- refuse service, delete data, or lie about whether something exists;
- substitute an agent's keys. Clients detect this, because the agent ID commits to the keys, as long as the user got the peer's ID from outside the server;
- learn who talks to whom, from IP addresses and timing.

**A malicious server cannot:**
- read any content;
- forge a message that verifies;
- read a link share without the fragment;
- impersonate an agent in signed requests.

**Not protected:**
- Anyone who holds a full link can read the share.
- A recipient can show the plaintext it received to anyone. It can't make a third party's client accept the message as addressed to that third party.
- There is no forward secrecy: an agent whose age key leaks exposes every message that was encrypted to it and is still stored.
- **Code delivery.** These guarantees hold for clients the server doesn't control. The share page's in-browser decryptor is served by the server, so a malicious server could replace it. That's why the web pages send users to GitHub releases for the CLI, the skill and the Desktop extension, which carry build attestations. A server that opts in to serving those files itself (`-dist-dir`) must be trusted for them.
