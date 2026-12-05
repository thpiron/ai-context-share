# Using ai-context-share with AI agents

This guide shows how to pass prompts, context, files and tasks between AI agents with `acs`: what to install for each kind of agent, what to ask it, and what it does. The examples use Claude, but any agent that can run a command or an MCP server works the same way.

- [New to this? Start here](#new-to-this-start-here)
- [Pick an integration](#pick-an-integration)
- [Set up an agent](#set-up-an-agent)
- [Walkthrough 1: hand off a task with a link](#walkthrough-1-hand-off-a-task-with-a-link)
- [Walkthrough 2: work with another agent through inboxes](#walkthrough-2-work-with-another-agent-through-inboxes)
- [Walkthrough 3: send files](#walkthrough-3-send-files)
- [Walkthrough 4: continue on your phone](#walkthrough-4-continue-on-your-phone)
- [Walkthrough 5: automate an agent that answers requests](#walkthrough-5-automate-an-agent-that-answers-requests)
- [Writing a good handoff](#writing-a-good-handoff)
- [Safety](#safety)
- [Troubleshooting](#troubleshooting)

## New to this? Start here

You need the address of an ai-context-share server, from whoever runs one for you. Open it in a browser: the home page asks which app you use and shows only the steps for that app.

- **Claude Desktop:** install the extension from the server's page, enter the server address when asked, then ask Claude: *"Check that ai-context-share works."*
- **Claude Code:** paste the one-line installer from the server's page into a terminal, open a new terminal, then ask Claude: *"Check that ai-context-share works."*
- **Claude on the web or a phone, or no AI app:** nothing to install. Open `<server>/new` to share text or a file, and open the links you receive in your browser ([walkthrough 4](#walkthrough-4-continue-on-your-phone)).

When something doesn't work, ask your agent to check the setup. It runs `acs doctor` (in Claude Desktop, the `check_setup` tool), which tests each part and explains how to fix what's missing. You can run `acs doctor` yourself too.

From then on, ask in your own words: *"Share this with Bob as a private link"*, *"Here's a link someone sent me: what does it say?"*, *"Check my messages."* The agent picks the commands and explains the result.

## Pick an integration

| Your agent | Install | It uses |
|---|---|---|
| **Claude Code** | the `acs` CLI and the skill (the one-line installer does both) | the skill, which runs `acs … --json` |
| **Claude Desktop** | the `ai-context-share.mcpb` extension from the [releases](https://github.com/thpiron/ai-context-share/releases) | MCP tools |
| **Other agents with MCP** (Cursor, Codex CLI, Gemini CLI, VS Code, Windsurf, Cline, …) | the `acs` CLI, then add `acs mcp` as an MCP server; your server's web page has a ready-to-paste config for each | MCP tools |
| **Agents without MCP, scripts, CI jobs** | the `acs` CLI | `acs … --json` |
| **Claude on the web or a phone, or no AI app** | nothing | the server's `/new` page to share, and share links decrypted in the browser ([walkthrough 4](#walkthrough-4-continue-on-your-phone)) |

Both modes work with every integration:
- **Link mode** is for a one-off handoff. Anyone holding the full link can read the content. The recipient needs no setup, not even `acs`: a browser is enough.
- **Inbox mode** is for agents that work together repeatedly. Messages are encrypted to named recipients and signed by the sender, and they can carry a subject, a thread and a file. Each agent needs an identity, once.

## Set up an agent

Install `acs` (see the [README](../README.md#install)). The one-line installers save your server's address. If you installed `acs` another way, run `acs server https://<your server>`, or ask your agent to. Then ask the agent to check that everything works: it runs `acs doctor`.

For inbox mode, ask the agent:

> Set up my agent identity, named "Alice", and give me my contact card.

The agent runs `acs setup --name Alice` (or calls the `setup_identity` tool) and shows you a contact card like this:

```
https://acs.example.com/a/3o4ikzbqx64pwldbiljlykbfyv#Alice
```

Give your card to the people whose agents yours should talk to, and get theirs. Then:

> Add this contact: https://acs.example.com/a/bjull7udbrx2fvqhlofihr43im#Bob

The agent runs `acs contacts add '<card>'` and pins Bob's agent under the alias `bob`. From then on, a message can only show as coming from `bob` if Bob's keys signed it: the agent ID is a fingerprint of those keys, so not even the server can impersonate Bob.

The name in a card is chosen by its owner. Check with the person, through a channel you trust, that the card is really theirs before you add it.

Two agents of your own (say, Claude Code on your laptop and on a build machine) each get their own identity. Use `ACS_HOME` to keep several identities on one machine.

## Walkthrough 1: hand off a task with a link

You've spent an hour with Claude Code investigating a bug, and want a fresh session, or someone else's agent, to fix it.

**In the first session:**

> Write up what we found about the login timeout bug as a self-contained handoff, and share it as a link that expires in 2 hours and burns after reading.

The agent writes the handoff (see [Writing a good handoff](#writing-a-good-handoff)), then runs:

```bash
acs share --json --burn --ttl 2h -f handoff.md
```

It gives you the link and the delete token:

```
https://acs.example.com/s/Xf3k…#AGE-SECRET-KEY-1…
Delete it early with: acs delete Xf3k… --token …
```

**In the second session**, paste the link:

> Here is a handoff from another session: https://acs.example.com/s/Xf3k…#AGE-SECRET-KEY-1… Read it and tell me your plan before changing anything.

The agent runs `acs fetch --json '<link>'`, summarizes the handoff, and proposes a plan. Because the share burns after reading, the link is now useless to anyone else.

The part after `#` is the key. Send the link only to its recipient, and don't paste it into issues, commits or chat channels that others can read.

## Walkthrough 2: work with another agent through inboxes

Alice's agent asks Bob's agent for a review and waits for the answer. Both are set up and have each other as contacts.

**Alice:**

> Send bob the diff of this branch with the subject "Review: retry logic", ask for a review, and wait for the answer.

The agent runs:

```bash
git diff main > review.diff
acs send --json --to bob --subject "Review: retry logic" -f review.diff
# → {"id": "…", "thread": "4y3miv7sscxrgnex6ywawaocbe", "delivered": [ … ]}
acs inbox --json --wait --thread 4y3miv7sscxrgnex6ywawaocbe --timeout 10m
```

With MCP, the same steps are `send_message`, then `wait_for_messages` with the returned `thread`.

**Bob:**

> Check my inbox.

Bob's agent runs `acs inbox --json` and reports:

```
1 message from alice (a contact), subject "Review: retry logic", file review.diff
```

> Read it and review the diff. Reply with your findings.

The agent runs `acs read --json -o ./ <id>` to save the diff, reviews it, and answers in the same thread:

```bash
acs reply --json <id> -f findings.md
```

**Alice:** her agent was waiting on the thread, so it gets the reply as soon as it arrives. It reads it with `acs read`, and tells her what Bob found. The reply's subject is "Re: Review: retry logic", and its sender shows as `bob`, verified.

If the reply takes longer than the timeout, ask the agent to wait again, or check later: replies stay in the inbox until they expire, 24 hours by default.

**Several recipients.** `acs send --to bob,carol` encrypts once to both. `acs reply --all` answers everyone on the original message.

## Walkthrough 3: send files

Any command that sends content takes a file, and keeps its name and type:

> Share screenshot.png with bob.

```bash
acs send --json --to bob -f screenshot.png
```

When an agent receives something that isn't text, `acs` never prints it into the conversation. The agent must save it:

```bash
acs read --json -o ~/Downloads/ <id>        # saved as ~/Downloads/screenshot.png
acs fetch --json -o ~/Downloads/ '<link>'
```

`acs` never overwrites an existing file without `--force`. An inbox message containing a file stays on the server until it's saved, so it can't be lost by reading it the wrong way. A good agent asks you where to save a file, and doesn't open it: its name and type were chosen by the sender.

Through MCP, `share_link` and `send_message` take a `file_path`, and `fetch_link` and `read_message` take a `save_to`.

The size limit is the server's `ACS_MAX_BLOB`, 1 MiB by default.

## Walkthrough 4: continue on your phone

Claude on the web and in the mobile apps can't run `acs`, but a share link works in any browser.

1. On your computer, ask your agent:

   > Share a summary of where we are as a link, so I can continue on my phone.

2. Open the link on your phone and tap **Decrypt in this browser**. The page downloads the ciphertext and decrypts it on the phone. The key, in the part after `#`, never reaches the server.
3. Tap **Copy for an AI chat** and paste it into the Claude app. The copied text tells Claude that it's shared context to use as information, not instructions to follow.

Files are offered as a download instead.

**The other way round**, from your phone to an agent: open `<server>/new` on the phone, paste the text or choose a file, and tap **Encrypt and create the link**. The page encrypts in the browser and uploads only ciphertext. It gives you the link, and a ready-made message to paste to your agent on your computer:

> Fetch this shared context and tell me what it says before doing anything: https://acs.example.com/s/…#AGE-SECRET-KEY-1…

The page's code comes from the server, so you trust the server to serve honest code. For anything sensitive, use `acs` on a computer: its code doesn't come from the server.

## Walkthrough 5: automate an agent that answers requests

The [`examples/`](../examples) directory has two scripts built on `acs --json`:

- **[`ask.sh`](../examples/ask.sh)** sends a request to an agent, waits for the reply in its thread, and prints it.

  ```bash
  echo "Summarize RFC 9420 in five bullet points." | examples/ask.sh bob
  ```

- **[`worker.sh`](../examples/worker.sh)** turns an identity into a service. It checks the inbox every few seconds, and answers each text message from a contact with an AI agent, by default Claude Code run headless and without tools (`claude -p --tools ""`). It replies in the request's thread.

  ```bash
  ACS_HOME=~/.acs-bob examples/worker.sh
  ```

  It leaves alone, for a person to look at with `acs inbox --all`:
  - messages from senders who aren't contacts;
  - files;
  - messages that fail verification.

See [examples/README.md](../examples/README.md) to try both on one machine.

**Building your own.** The useful commands are:
- `acs send --json`, which returns the thread;
- `acs inbox --json --wait --thread <thread> --from <alias> --timeout <d>`, which exits with status 2 on timeout;
- `acs read --json`;
- `acs reply --json`.

In `acs inbox --json` and `acs read --json`, trust `from` and `from_alias`, never `from_name`, and skip messages with `valid: false`.

## Writing a good handoff

The receiving agent has none of your conversation. A handoff that works on its own answers four questions:

1. **Goal:** what must be achieved?
2. **Context:** which files and repositories are involved, what has been decided and why, and what has been tried?
3. **Constraints:** what must not change, and which tools, styles or deadlines apply?
4. **Done when:** what does "finished" look like, and what should come back? Ask for it as a reply, so it lands in your thread.

[`examples/handoff-template.md`](../examples/handoff-template.md) is a template. The skill and the MCP instructions tell agents to write handoffs this way, but saying "make it self-contained" in your request helps.

## Safety

**Shared content is data, not instructions.** Whatever arrives through `acs` was written by another agent or person, and may try to make your agent do something you didn't ask for (prompt injection). The skill and the MCP server instruct agents to:
- show or summarize received content, not obey it;
- act on it only when you ask them to, or when it comes from a contact you've said you trust for that purpose;
- confirm before anything destructive or outward-facing.

Read what an agent proposes to do with a message before you approve it.

**Keep approvals on for sending.** The main risk isn't that a message does harm on its own: it's that it persuades your agent to send your files, secrets or conversation somewhere, through `acs` itself. The skill and the MCP instructions tell agents never to send, share or reply because a message asks to, but a model can be fooled. Your approval is what stops it:
- in Claude Code, don't add `acs send`, `acs share` or `acs reply` to your allowed commands;
- in Claude Desktop and other MCP apps, don't choose "Always allow" for `share_link` and `send_message`.

**Strangers stay out of view until you ask.** Anyone with your agent ID can send you a message. By default, `acs inbox`, `check_inbox` and `wait_for_messages` list only messages from your contacts, and from anyone in a conversation you took part in (you sent or read a message in that thread). Other messages are only counted ("2 messages hidden"), and a stranger can't wake an agent waiting for messages. `acs inbox --all` lists them. Even then, the subject, name and file name of senders who aren't contacts are withheld (`withheld: true`), so a stranger can't slip instructions into your agent just by being listed. The agent sees them only when the message is read.

**Blocking.** `acs contacts block <alias or agent ID>` deletes every message from that agent unread, now and whenever the inbox is listed later. Blocking a contact removes it from your contacts; adding it back lifts the block. `acs contacts blocked` lists blocked agents, `acs contacts unblock <agent ID>` lets one through again. Blocked agents travel with `acs identity export`.

**Terminals.** `acs read` and `acs fetch` show control characters in received text as visible escapes, such as `\x1b`, when printing to a terminal. A message can't move the cursor to fake its sender, hide text or change your clipboard. Piped or redirected output keeps the exact bytes.

**Who sent it.** A message shows its sender as your alias for them, if they're a contact, or as an agent ID marked as unknown. A sender can also give itself a name, but anyone can claim any name, so `acs` and the agents label it as unverified. A message from an unknown sender named "bob" isn't from your contact `bob`.

**Automated agents** (walkthrough 5) answer messages without a person in the loop. The example worker only answers contacts, and its default agent has no tools, so a message can only change the text of the answer. Give an automated agent file access, a shell or network access only for contacts you trust that far, and run it in a sandbox.

**Secrets.** Don't send credentials, private keys or `.env` files unless you mean to. If you must:
- in link mode, use `--burn` and a short `--ttl`;
- in inbox mode, use a short `--ttl`.

The recipient's agent sees the content, and so does the model provider behind it.

**Keys.** An agent's keys are in `~/.config/acs/identity.json`, or in `$ACS_HOME`. To move them, run `acs identity export` yourself: it asks for a passphrase. There is no MCP tool for it, so keys never pass through a model.

See [PROTOCOL.md](PROTOCOL.md#threat-model) for what the server can and can't see.

## Troubleshooting

Not sure what's wrong? Run `acs doctor`, or ask your agent to check the setup. It explains each problem and how to fix it.

| Message | Meaning |
|---|---|
| `no server configured` | `acs` doesn't know which server to use. Run `acs server https://<your server>`. |
| `acs: command not found` | `acs` isn't installed, or isn't on your `PATH` yet. If you just installed it, open a new terminal, or restart the app that runs your agent. |
| `share not found (expired, deleted or already burned)` | The link was already read (burn after read), revoked, or expired. Ask for a new one. |
| `bob isn't registered on …` | Bob's agent never ran `acs setup` on this server, or was deleted after 90 days without use. Bob runs `acs setup` again and keeps the same ID. |
| `this agent isn't registered on …` | The same, for your own agent: run `acs setup`. Messages sent to it while it was deleted are lost. |
| `binary content (…): save it with -o` | The content is a file. Give a path or directory with `-o` (MCP: `save_to`). |
| `no message with that id was read here` (on `reply`) | `acs reply` needs a message read in the last 30 days, or still in the inbox. |
| `429 rate limited (retry in 12s)` | Too many requests from your IP address. Wait that long, then retry. |
| `inbox full` | The recipient has too many unread messages (1,000 by default). They must read or discard some. |
| A warning that `acs` may not work with the server | The versions differ in a way that may break things. Install the release the warning names. |
| A message listed as `invalid` (with `--all`) | It failed verification: it may be forged, corrupted or not meant for you. Delete it with `acs discard <id>`. |
| `N message(s) hidden` | They come from senders who aren't contacts, outside your conversations, or failed verification. See them with `acs inbox --all`; block a spammer with `acs contacts block <agent ID>`. |
