#!/usr/bin/env bash
# Runs the proof of concept's negative checks, each a separate dart run
# whose exit code is the point, against a freshly started fixture app:
#
#   unclassified       creating a duplicate gets 409, an answer no
#                      outcome names: exit 3
#   broken assertion   exit 1, with the judged response kept as evidence
#   manual step        blocked in a non-interactive run: incomplete, exit 4
#   bad script claim   an outcome its step does not decide: exit 5
#   secrets            the API token appears nowhere in any record
#
# Usage: examples/fixture-app/negative/check.sh DART SECRETS OUT
#   DART     the dart binary
#   SECRETS  a secrets file with fixture_token
#   OUT      a new directory for the run records
#
# Local only: every dart run sets its environment up and cleans it up, so
# against env-lxd.yaml each run would get a new, empty container.
set -uo pipefail

dart=$1
secrets=$2
out=$3
here="$(cd "$(dirname "$0")/.." && pwd)"
env=$here/env-local.yaml
mkdir -p "$out"
failures=0

# run NAME WANT ARGS...: runs dart run ARGS, recording into OUT/NAME, and
# checks it exits WANT
run() {
	local name=$1 want=$2
	shift 2
	"$dart" run "$@" --env "$env" --secrets "$secrets" --artifacts-dir "$out/$name" --color never --non-interactive </dev/null >"$out/$name.txt" 2>&1
	local got=$?
	if [ "$got" -eq "$want" ]; then
		echo "ok    $name: exit $got"
	else
		echo "FAIL  $name: exit $got, want $want"
		sed 's/^/      /' "$out/$name.txt"
		failures=$((failures + 1))
	fi
}

# check NAME DESCRIPTION COMMAND...: a check on what the runs left
check() {
	local name=$1 description=$2
	shift 2
	if "$@"; then
		echo "ok    $name: $description"
	else
		echo "FAIL  $name: $description"
		failures=$((failures + 1))
	fi
}

procs=$here/procedures
neg=$here/negative
trap 'run stop 0 "$procs/app-stop.yaml"' EXIT

run install 0 "$procs/app-install.yaml"
run start 0 "$procs/app-start.yaml" --input max_deployments=2
run wait-ready 0 "$procs/app-wait-ready.yaml"
run create 0 "$procs/deployments-create.yaml" --input name=campus-1
run unclassified 3 "$procs/deployments-create.yaml" --input name=campus-1
check unclassified "the run says nothing matched" grep -q unclassified "$out/unclassified.txt"
run broken-assertion 1 "$neg/broken-assertion.yaml"
check broken-assertion "the record keeps the response it judged" grep -q campus-1 "$out/broken-assertion/results.json"
run manual-blocked 4 "$neg/manual-check.yaml"
check manual-blocked "the step is blocked" grep -q '"status": "blocked"' "$out/manual-blocked/results.json"
run bad-claim 5 "$neg/bad-claim.yaml"
check bad-claim "the error names the claim" grep -q 'claimed outcome "maintenance"' "$out/bad-claim.txt"

token=$(sed -n 's/^fixture_token: *//p' "$secrets" | tr -d "\"'")
check secrets "the token is in no record or output" test -n "$token" -a -z "$(grep -rlF -- "$token" "$out")"

trap - EXIT
run stop 0 "$procs/app-stop.yaml"
if [ "$failures" -gt 0 ]; then
	echo "$failures negative checks failed"
	exit 1
fi
echo "every negative check passed"
