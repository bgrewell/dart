#!/bin/sh
# Stops the fixture app started by start.sh, through its pid file, and
# waits for it to exit. Stopping an app that is not running is not an
# error, so this is safe to run as cleanup.
#
# Input (JSON on stdin): {"state_dir": "..."}
# Output (JSON on stdout): {"stopped": true, "pid": 1234}
#   or {"stopped": false, "pid": null} when nothing was running.
set -eu

input=$(cat)
field() {
	printf '%s' "$input" | sed -n "s/.*\"$1\":\"\{0,1\}\([^\",}]*\)\"\{0,1\}[,}].*/\1/p"
}
state_dir=$(field state_dir)
pidfile="$state_dir/fixture-app.pid"

if [ ! -f "$pidfile" ]; then
	echo '{"stopped": false, "pid": null}'
	exit 0
fi
pid=$(cat "$pidfile")
if ! kill -0 "$pid" 2>/dev/null; then
	rm -f "$pidfile"
	echo '{"stopped": false, "pid": null}'
	exit 0
fi
kill "$pid"
waited=0
while kill -0 "$pid" 2>/dev/null; do
	if [ "$waited" -ge 50 ]; then
		echo "pid $pid ignored SIGTERM for 5s: killing it" >&2
		kill -9 "$pid" 2>/dev/null || true
		break
	fi
	sleep 0.1
	waited=$((waited + 1))
done
rm -f "$pidfile"
printf '{"stopped": true, "pid": %s}\n' "$pid"
