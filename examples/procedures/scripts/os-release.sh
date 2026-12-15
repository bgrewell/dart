#!/bin/sh
# Reports the target's OS as JSON, from /etc/os-release.
. /etc/os-release
printf '{"id": "%s", "codename": "%s"}\n' "$ID" "$VERSION_CODENAME"
