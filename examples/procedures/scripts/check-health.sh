#!/bin/sh
# Reports a service's health from its status file, and claims the
# degraded outcome when the service says it is degraded.
#
# Input (JSON on stdin): {"status_file": "..."}
# Output (JSON on stdout): {"mode": "read-write"} when healthy, or
# {"outcome": "degraded", "mode": "read-only"} when degraded.
set -eu

input=$(cat)
status_file=$(printf '%s' "$input" | sed -n 's/.*"status_file":"\([^"]*\)".*/\1/p')
status=$(cat "$status_file")
echo "status: $status" >&2
case "$status" in
ok) echo '{"mode": "read-write"}' ;;
degraded) echo '{"outcome": "degraded", "mode": "read-only"}' ;;
*)
	echo "unknown status: $status" >&2
	exit 1
	;;
esac
