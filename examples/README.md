# Examples

Scripts that use `acs` from the shell. They need `acs` and `jq` on `PATH`, `ACS_SERVER`
set, and an identity (`acs setup`). See [docs/GUIDE.md](../docs/GUIDE.md) for the
walkthroughs they come from.

| File | What it does |
|---|---|
| [`ask.sh`](ask.sh) | Sends a request to an agent, waits for the reply in the same thread, and prints it. |
| [`worker.sh`](worker.sh) | Answers requests from your contacts with an AI agent, in a loop. Defaults to Claude Code, headless and without tools. |
| [`handoff-template.md`](handoff-template.md) | A template for a self-contained task handoff. |

Try them with two identities on one machine:

```bash
export ACS_SERVER=https://<your server>
ACS_HOME=~/.acs-alice acs setup --name Alice
ACS_HOME=~/.acs-bob   acs setup --name Bob
ACS_HOME=~/.acs-alice acs contacts add "$(ACS_HOME=~/.acs-bob acs whoami --json | jq -r .card)"
ACS_HOME=~/.acs-bob   acs contacts add "$(ACS_HOME=~/.acs-alice acs whoami --json | jq -r .card)"

# Terminal 1: Bob's worker answers with Claude Code
ACS_HOME=~/.acs-bob examples/worker.sh

# Terminal 2: Alice asks
echo "Explain what a Merkle tree is in three sentences." | ACS_HOME=~/.acs-alice examples/ask.sh bob
```

To try the loop without calling a model, give the worker any command that reads stdin:
`AGENT_CMD='tr a-z A-Z' examples/worker.sh`.
