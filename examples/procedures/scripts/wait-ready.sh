#!/bin/sh
# Waits until a file exists or a TCP port on this host accepts
# connections, then reports when.
#
# Input (JSON on stdin): {"file": "...", "port": 8000, "wait_seconds": 30}
# Give file or port. Output (JSON on stdout):
#   {"ready_at": "2026-01-01T00:00:00Z", "pending": 0}
# or, when the wait runs out, {"ready_at": null, "pending": 1}.
# Progress goes to stderr, which DART keeps in the run record.
set -eu

input=$(cat)
field() {
	# The value of a top-level string or number field; DART writes the
	# input as compact JSON
	printf '%s' "$input" | sed -n "s/.*\"$1\":\"\{0,1\}\([^\",}]*\)\"\{0,1\}[,}].*/\1/p"
}
file=$(field file)
port=$(field port)
wait_seconds=$(field wait_seconds)
: "${wait_seconds:=30}"

ready() {
	if [ -n "$file" ]; then
		[ -e "$file" ]
	elif [ -n "$port" ]; then
		# No nc or bash needed: a shell redirection to /dev/tcp is not
		# portable, so try the port with whatever is there
		if command -v nc >/dev/null 2>&1; then
			nc -z 127.0.0.1 "$port" 2>/dev/null
		else
			(exec 3<>"/dev/tcp/127.0.0.1/$port") 2>/dev/null
		fi
	else
		echo "give file or port" >&2
		exit 2
	fi
}

waited=0
while ! ready; do
	if [ "$waited" -ge "$wait_seconds" ]; then
		echo "not ready after ${wait_seconds}s" >&2
		echo '{"ready_at": null, "pending": 1}'
		exit 0
	fi
	echo "waiting (${waited}s)" >&2
	sleep 1
	waited=$((waited + 1))
done
printf '{"ready_at": "%s", "pending": 0}\n' "$(date -u +%Y-%m-%dT%H:%M:%SZ)"
