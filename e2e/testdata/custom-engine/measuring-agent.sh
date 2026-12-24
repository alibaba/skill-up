#!/bin/bash
# custom-engine/measuring-agent.sh — a deterministic mock for a Custom Engine
# that reports runtime measurements. It prints the SessionResult stored next
# to this script, which carries one valid scalar, one scalar with an invalid
# unit, and one series with a missing point. The HTTP transport test serves
# the same file, so both transports are checked against one fixture.
set -euo pipefail

INPUT_FILE="${1:-}"
if [[ -z "$INPUT_FILE" || ! -f "$INPUT_FILE" ]]; then
  echo "measuring-agent.sh: SessionInput file not provided or missing (got: '${INPUT_FILE:-}')" >&2
  exit 1
fi

cat "$(dirname "$0")/measured-session-result.json"
