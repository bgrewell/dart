#!/usr/bin/env bash
# Runs `dart --check` against every example that is a complete suite (a file
# with a top-level `suite:` key). Fragments loaded through !!load_from are
# skipped, because they are not meant to be checked on their own.
#
# Usage: scripts/check-examples.sh [path-to-dart-binary]
set -euo pipefail

dart_bin="${1:-bin/dart}"
root="$(cd "$(dirname "$0")/.." && pwd)"
cd "$root"

if [[ ! -x "$dart_bin" ]]; then
  echo "dart binary not found at $dart_bin (build it with: go build -o bin/dart ./cmd/dart)" >&2
  exit 2
fi

# Examples that --check cannot load on a machine other than the author's,
# because they name host-specific files.
skip=(
  examples/ssh/ssh.yaml # reads a private key from a fixed path under /home
)

is_skipped() {
  local f
  for f in "${skip[@]}"; do
    [[ "$1" == "$f" ]] && return 0
  done
  return 1
}

checked=0
failed=0
skipped=0
while IFS= read -r -d '' file; do
  if ! grep -q '^suite:' "$file"; then
    continue
  fi
  if is_skipped "$file"; then
    skipped=$((skipped + 1))
    echo "skip  $file"
    continue
  fi
  checked=$((checked + 1))
  if output="$("$dart_bin" --check --color never -c "$file" 2>&1)"; then
    echo "ok    $file"
  else
    failed=$((failed + 1))
    echo "FAIL  $file"
    echo "$output" | sed 's/^/      /'
  fi
done < <(find examples -type f \( -name '*.yaml' -o -name '*.yml' \) -print0 | LC_ALL=C sort -z)

echo "checked $checked example suites, $failed failed, $skipped skipped"
if [[ "$checked" -eq 0 ]]; then
  echo "no example suites found" >&2
  exit 1
fi
[[ "$failed" -eq 0 ]]
