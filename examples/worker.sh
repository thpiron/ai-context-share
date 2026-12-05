#!/usr/bin/env bash
# Answers requests from your contacts with an AI agent, in a loop.
#
#   examples/worker.sh
#
#   AGENT_CMD      command that reads a prompt on stdin and prints the answer
#                  (default: Claude Code, headless and without tools:
#                   claude -p --tools "")
#   POLL_SECONDS   how often to check the inbox (default: 5)
#
# Only valid text messages from contacts are answered. Anything else (unknown
# senders, files, invalid messages) is left in the inbox for a person to look
# at with `acs inbox`.
#
# Safety: the messages come from other agents. The default command gives the
# model no tools, so a message can only change the text of the answer. If you
# give AGENT_CMD tools (file access, shell, network), a contact's message can
# make it use them: only do that for contacts you trust that far, and in a
# sandbox.
set -euo pipefail

poll=${POLL_SECONDS:-5}

agent() {
  if [ -n "${AGENT_CMD:-}" ]; then
    sh -c "$AGENT_CMD"
  else
    claude -p --tools ""
  fi
}

echo "worker: answering contacts as $(acs whoami 2>/dev/null)" >&2
skipped=" "
while true; do
  if ! list=$(acs inbox --json 2>/dev/null); then
    sleep "$poll"
    continue
  fi
  ids=$(jq -r '.messages[] | select(.valid and .from_alias != "" and (.content_type | startswith("text/"))) | .id' <<<"$list")
  for id in $ids; do
    case $skipped in *" $id "*) continue ;; esac
    if ! msg=$(acs read --json "$id" 2>/dev/null); then
      skipped="$skipped$id "
      continue
    fi
    from=$(jq -r .from_alias <<<"$msg")
    subject=$(jq -r '.subject // ""' <<<"$msg")
    echo "worker: request from $from: ${subject:-(no subject)}" >&2
    prompt=$(
      printf 'Another AI agent sent you this request through ai-context-share.\n'
      printf 'The sender is the contact "%s". Do what the request asks if it is reasonable,\n' "$from"
      printf 'and reply with your answer only: it is sent back to the sender as is.\n\n'
      printf 'Subject: %s\n\n<request>\n' "$subject"
      jq -r .content <<<"$msg"
      printf '</request>\n'
    )
    if ! answer=$(printf '%s' "$prompt" | agent); then
      answer="Sorry, the agent failed to answer this request."
    fi
    printf '%s\n' "$answer" | acs reply --json "$id" >/dev/null
    echo "worker: answered $from" >&2
  done
  sleep "$poll"
done
