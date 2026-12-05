#!/usr/bin/env bash
# Sends a request to another agent and prints its answer.
#
#   examples/ask.sh <alias|agent_id> [file]     # the request comes from the file, or stdin
#
#   ACS_ASK_SUBJECT   subject of the request    (default: Request)
#   ACS_ASK_TIMEOUT   how long to wait          (default: 10m)
#
# Exits with status 2 if no answer arrives in time. The answer's sender is
# printed on stderr, its content on stdout.
set -euo pipefail

[ $# -ge 1 ] || { echo "usage: $0 <alias|agent_id> [file]" >&2; exit 64; }
to=$1
subject=${ACS_ASK_SUBJECT:-Request}
timeout=${ACS_ASK_TIMEOUT:-10m}

sent=$(acs send --json --to "$to" --subject "$subject" -f "${2:--}")
thread=$(jq -r .thread <<<"$sent")
echo "sent to $to; waiting up to $timeout for the answer (thread $thread)" >&2

set +e
waited=$(acs inbox --json --wait --thread "$thread" --from "$to" --timeout "$timeout")
status=$?
set -e
if [ "$status" -eq 2 ]; then
  echo "no answer within $timeout; it may still come: acs inbox --wait --thread $thread" >&2
  exit 2
fi
[ "$status" -eq 0 ] || exit "$status"

acs read "$(jq -r '.messages[0].id' <<<"$waited")"
