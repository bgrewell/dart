#!/bin/sh
# Polls the fixture app's health endpoint on this node until it answers
# 200, then reports when and after how many tries. Exits 1 if the app is
# not ready within wait_seconds, so DART can retry.
#
# Input (JSON on stdin): {"url": "http://127.0.0.1:8088/api/health",
#   "wait_seconds": 20}
# Output (JSON on stdout):
#   {"status": "ok", "ready_at": "2026-12-15T05:00:03Z", "attempts": 4}
set -eu

input=$(cat)
field() {
	printf '%s' "$input" | sed -n "s/.*\"$1\":\"\{0,1\}\([^\",}]*\)\"\{0,1\}[,}].*/\1/p"
}
url=$(field url)
wait_seconds=$(field wait_seconds)
: "${wait_seconds:=20}"

# The status of a GET, with whichever client the node has
status() {
	if command -v curl >/dev/null 2>&1; then
		curl -s -o /dev/null -w '%{http_code}' --max-time 2 "$1" || true
	elif command -v wget >/dev/null 2>&1; then
		wget -q -T 2 -O /dev/null -S "$1" 2>&1 | sed -n 's/^ *HTTP\/[0-9.]* \([0-9]*\).*/\1/p' | tail -1
	else
		python3 -c 'import sys, urllib.request
try: print(urllib.request.urlopen(sys.argv[1], timeout=2).status)
except Exception as e: print(getattr(e, "code", 0))' "$1"
	fi
}

attempts=0
start=$(date +%s)
while :; do
	attempts=$((attempts + 1))
	code=$(status "$url")
	if [ "$code" = 200 ]; then
		break
	fi
	if [ $(($(date +%s) - start)) -ge "$wait_seconds" ]; then
		echo "not ready after ${wait_seconds}s ($attempts tries, last status ${code:-none})" >&2
		exit 1
	fi
	echo "try $attempts: status ${code:-none}" >&2
	sleep 0.5
done
printf '{"status": "ok", "ready_at": "%s", "attempts": %d}\n' "$(date -u +%Y-%m-%dT%H:%M:%SZ)" "$attempts"
