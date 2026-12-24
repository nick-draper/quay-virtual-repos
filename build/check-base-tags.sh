#!/usr/bin/env bash
# Copyright 2026 The quay-virtual-repos authors
# SPDX-License-Identifier: Apache-2.0

# Show the newest specific tags for the base images, next to the tags pinned
# in the Containerfile. Run on a connected host with skopeo installed.
# Floating tags (latest, 9.9, 1.26, *-source) are ignored on purpose.
#
# Environment:
#   TIMEOUT   per-image timeout for listing tags (default 120s)
set -euo pipefail

cd "$(dirname "$0")/.."
TIMEOUT=${TIMEOUT:-120s}
REGISTRY=registry.access.redhat.com

pinned() { sed -n "s/^ARG $1=//p" build/Containerfile; }

newest() {
  local repo=$1 pattern=$2 tags
  printf 'Checking %s/%s ... ' "$REGISTRY" "$repo" >&2
  if ! tags=$(skopeo --command-timeout "$TIMEOUT" list-tags "docker://$REGISTRY/$repo" 2>/tmp/check-base-tags.err); then
    echo "FAILED" >&2
    echo "  $(tail -1 /tmp/check-base-tags.err)" >&2
    echo "  Check network access to $REGISTRY, and HTTPS_PROXY if this host uses a proxy." >&2
    exit 1
  fi
  echo "ok" >&2
  # Tags are one per line in skopeo's JSON; keep exact tags only.
  printf '%s\n' "$tags" | tr -d ' ",' | grep -E "$pattern" | sort -V | tail -1
}

go_pin=$(pinned GO_TOOLSET_TAG)
ubi_pin=$(pinned UBI_MINIMAL_TAG)
sko_pin=$(pinned SKOPEO_TAG)
go_new=$(newest ubi9/go-toolset   '^[0-9]+\.[0-9]+\.[0-9]+-[0-9]+$')
ubi_new=$(newest ubi9/ubi-minimal '^[0-9]+\.[0-9]+-[0-9]+$')
sko_new=$(newest ubi9/skopeo      '^[0-9]+\.[0-9]+-[0-9]+$')

echo
printf '%-18s %-26s %-26s\n' IMAGE PINNED NEWEST
printf '%-18s %-26s %-26s\n' go-toolset  "$go_pin"  "$go_new"
printf '%-18s %-26s %-26s\n' ubi-minimal "$ubi_pin" "$ubi_new"
printf '%-18s %-26s %-26s\n' skopeo      "$sko_pin" "$sko_new"

if [[ "$go_pin" != "$go_new" || "$ubi_pin" != "$ubi_new" || "$sko_pin" != "$sko_new" ]]; then
  echo
  echo "Newer tags exist. Update the ARGs in build/Containerfile (and the toolchain"
  echo "line in go.mod if the Go version changed), or build with:"
  echo "  --build-arg GO_TOOLSET_TAG=$go_new --build-arg UBI_MINIMAL_TAG=$ubi_new \\"
  echo "  --build-arg SKOPEO_TAG=$sko_new"
else
  echo
  echo "All pins are current."
fi
