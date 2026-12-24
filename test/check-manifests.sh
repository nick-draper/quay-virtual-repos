#!/usr/bin/env bash
# Copyright 2026 The quay-virtual-repos authors
# SPDX-License-Identifier: Apache-2.0

# Checks the repository's rules for Kubernetes manifests:
#   - the file starts with "---" and ends with "..."
#   - one object per file
#   - under deploy/cluster (Kustomize base, overlays, components) the file is
#     <section>/<group>/<kind>/<kind>-<name>.yaml, where <name> is
#     metadata.name without a trailing -<kind>, and a resource's name ends
#     with its kind unless the kind creates pods or is a Namespace
#   - elsewhere the file is named <metadata.name>-<kind in kebab case>.yaml
#   - no image uses the "latest" tag
# kustomization.yaml files are only checked for the header, footer and tag.
# Needs: bash, grep, sed, awk. Run from the repository root: make manifests
set -uo pipefail

fail=0
err() { echo "ERROR  $1: $2"; fail=1; }

kebab() {
  sed -E 's/([a-z0-9])([A-Z])/\1-\2/g; s/([A-Z]+)([A-Z][a-z])/\1-\2/g' <<<"$1" | tr '[:upper:]' '[:lower:]'
}

while IFS= read -r f; do
  [[ $(head -1 "$f") == "---" ]] || err "$f" 'first line must be "---"'
  [[ $(tail -1 "$f") == "..." ]] || err "$f" 'last line must be "..."'
  [[ $(grep -c '^---$' "$f") == 1 ]] || err "$f" "one object per file"
  if grep -Eq '^\s*-?\s*image:\s*\S+:latest\s*$|newTag:\s*"?latest"?\s*$' "$f"; then
    err "$f" "an image uses the latest tag"
  fi
  [[ $(basename "$f") == kustomization.yaml ]] && continue
  kind=$(awk '/^kind:/ {print $2; exit}' "$f")
  name=$(awk '/^metadata:/ {m=1; next} m && /^  name:/ {print $2; exit} m && /^[^ ]/ {exit}' "$f")
  if [[ -z $kind || -z $name ]]; then
    err "$f" "could not read kind and metadata.name"
    continue
  fi
  k=$(kebab "$kind")
  if [[ $f == deploy/cluster/* ]]; then
    want="$k-${name%-"$k"}.yaml"
    [[ $(basename "$f") == "$want" ]] || err "$f" "expected file name $want"
    [[ $(basename "$(dirname "$f")") == "$k" ]] || err "$f" "expected to sit in a folder named $k"
    case $kind in
      Namespace|Deployment|CronJob|Job|StatefulSet|DaemonSet|Pod) ;;
      *) [[ $name == *-"$k" ]] || err "$f" "$kind name must end with -$k" ;;
    esac
  else
    want="$name-$k.yaml"
    [[ $(basename "$f") == "$want" ]] || err "$f" "expected file name $want"
  fi
done < <(find deploy test -name '*.yaml' | sort)

[[ $fail == 0 ]] && echo "manifests ok"
exit $fail
