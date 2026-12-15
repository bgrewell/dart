#!/bin/sh
# Starts the fixture app in the background on this node, and records its
# pid. Refuses to start a second copy.
#
# Input (JSON on stdin): {"binary", "state_dir" (both absolute), "listen",
#   "max_deployments", "ready_after", "clock", "token", and optionally
#   "admin_password" and "disabled_password"}
# Output (JSON on stdout): {"pid": 1234, "data": "/abs/data.json",
#   "log": "/abs/app.log"}
# Values must not contain '"', ',' or '}': the input is read with sed, so
# the script needs nothing but a POSIX shell.
set -eu

input=$(cat)
field() {
	printf '%s' "$input" | sed -n "s/.*\"$1\":\"\{0,1\}\([^\",}]*\)\"\{0,1\}[,}].*/\1/p"
}
binary=$(field binary)
state_dir=$(field state_dir)
listen=$(field listen)
max=$(field max_deployments)
ready_after=$(field ready_after)
clock=$(field clock)
token=$(field token)
admin_password=$(field admin_password)
disabled_password=$(field disabled_password)

for p in "$binary" "$state_dir"; do
	case "$p" in
	/*) ;;
	*)
		echo "$p is not an absolute path: this script runs in a directory of its own" >&2
		exit 2
		;;
	esac
done
mkdir -p "$state_dir"
if [ ! -x "$binary" ]; then
	echo "no fixture app at $binary: build it with make fixture-app" >&2
	exit 1
fi

pidfile="$state_dir/fixture-app.pid"
if [ -f "$pidfile" ] && kill -0 "$(cat "$pidfile")" 2>/dev/null; then
	echo "the fixture app is already running (pid $(cat "$pidfile")): stop it first" >&2
	exit 1
fi

set -- --listen "$listen" --data "$state_dir/data.json"
[ -n "$max" ] && set -- "$@" --max-deployments "$max"
[ -n "$ready_after" ] && set -- "$@" --ready-after "$ready_after"
[ -n "$clock" ] && set -- "$@" --clock "$clock"

# The token and passwords go in the environment, not on the command line,
# where any user could read them. The app's own output goes to its log,
# so DART is not left waiting on it
FIXTURE_TOKEN="$token" FIXTURE_ADMIN_PASSWORD="$admin_password" FIXTURE_DISABLED_PASSWORD="$disabled_password" nohup "$binary" "$@" >"$state_dir/app.log" 2>&1 </dev/null &
pid=$!
echo "$pid" >"$pidfile"
sleep 0.2
if ! kill -0 "$pid" 2>/dev/null; then
	echo "the fixture app exited at once:" >&2
	cat "$state_dir/app.log" >&2
	rm -f "$pidfile"
	exit 1
fi
printf '{"pid": %s, "data": "%s", "log": "%s"}\n' "$pid" "$state_dir/data.json" "$state_dir/app.log"
