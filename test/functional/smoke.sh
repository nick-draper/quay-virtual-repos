#!/usr/bin/env bash
# Copyright 2026 The quay-virtual-repos authors
# SPDX-License-Identifier: Apache-2.0

# Functional smoke test against a running quay-virtual-repos and real Quay.
# Needs: bash, curl, skopeo. Run from any host that trusts the Route cert,
# or from the tools image: vrepo-smoke
#
# Required environment:
#   VREPO      proxy host, e.g. registry.apps.example.com
#   QUAY       Quay host, e.g. quay.example.com
#   CREDS      user:password with read on every version org
#   VIRTUAL    virtual repo path, e.g. redhat-operators/openshift-pipelines/pipelines-controller-rhel9
#   OLD_ORG    older org, e.g. pipelines-1-19
#   NEW_ORG    newer org, e.g. pipelines-1-20
#   OLD_DIGEST a manifest digest that exists ONLY in OLD_ORG
#   NEW_DIGEST a manifest digest that exists ONLY in NEW_ORG
#   TAG        a tag that exists in BOTH orgs (checks lookup order)
# Optional:
#   METRICS    admin base URL for the metrics checks, e.g.
#              http://quay-virtual-repos-service.quay-virtual-repos.svc:8081 (cluster)
#              or http://127.0.0.1:8445 (podman host)
#   PASSTHROUGH 1 when the proxy runs with "passThrough": true, so a real org
#              path is expected to be served and not refused.
#   INSECURE   1 turns certificate checking off for the curl calls. The login
#              is sent on those calls, so use it only on a network you trust.
#              Better: make the host trust the Route's certificate.
#   VREPO may include a port, e.g. mirror.example.com:8444
set -uo pipefail

: "${VREPO:?}" "${QUAY:?}" "${CREDS:?}" "${VIRTUAL:?}" "${OLD_ORG:?}" "${NEW_ORG:?}"
: "${OLD_DIGEST:?}" "${NEW_DIGEST:?}" "${TAG:?}"

REST=${VIRTUAL#*/}                      # path after the virtual namespace
PASS=0 FAIL=0
ok()   { echo "PASS  $1"; PASS=$((PASS+1)); }
bad()  { echo "FAIL  $1"; FAIL=$((FAIL+1)); }
CURL=(curl -s)
[[ ${INSECURE:-0} == 1 ]] && CURL+=(-k)
code() { "${CURL[@]}" -o /dev/null -w '%{http_code}' "$@"; }
digest_of() { skopeo inspect --creds "$CREDS" --format '{{.Digest}}' "docker://$1" 2>/dev/null; }

ACCEPT='application/vnd.oci.image.index.v1+json,application/vnd.oci.image.manifest.v1+json,application/vnd.docker.distribution.manifest.list.v2+json,application/vnd.docker.distribution.manifest.v2+json'

echo "== Protocol and auth"
[[ $(code "https://$VREPO/v2/") == 401 ]] && ok "ping without credentials is 401" || bad "ping without credentials"
"${CURL[@]}" -I "https://$VREPO/v2/" | grep -i '^www-authenticate: basic' >/dev/null && ok "challenge is Basic" || bad "challenge is not Basic"
[[ $(code -u "$CREDS" "https://$VREPO/v2/") == 200 ]] && ok "ping with credentials is 200" || bad "ping with credentials"
[[ $(code -u "baduser:badpass" -H "Accept: $ACCEPT" "https://$VREPO/v2/$VIRTUAL/manifests/$OLD_DIGEST") == 401 ]] \
  && ok "bad credentials are 401" || bad "bad credentials not rejected"

echo "== Lookup order"
[[ $(code -u "$CREDS" -H "Accept: $ACCEPT" "https://$VREPO/v2/$VIRTUAL/manifests/$OLD_DIGEST") == 200 ]] \
  && ok "digest only in $OLD_ORG is found" || bad "digest only in $OLD_ORG"
[[ $(code -u "$CREDS" -H "Accept: $ACCEPT" "https://$VREPO/v2/$VIRTUAL/manifests/$NEW_DIGEST") == 200 ]] \
  && ok "digest only in $NEW_ORG is found" || bad "digest only in $NEW_ORG"
via_proxy=$(digest_of "$VREPO/$VIRTUAL:$TAG")
direct_new=$(digest_of "$QUAY/$NEW_ORG/$REST:$TAG")
[[ -n "$via_proxy" && "$via_proxy" == "$direct_new" ]] \
  && ok "tag '$TAG' resolves to $NEW_ORG (first in list)" || bad "tag '$TAG' resolved to $via_proxy, expected $direct_new"
missing="sha256:$(printf '0%.0s' {1..64})"
[[ $(code -u "$CREDS" -H "Accept: $ACCEPT" "https://$VREPO/v2/$VIRTUAL/manifests/$missing") == 404 ]] \
  && ok "unknown digest is 404" || bad "unknown digest"

echo "== Layers (storage redirect or streaming)"
tmp=$(mktemp -d)
if skopeo copy -q --src-creds "$CREDS" "docker://$VREPO/$VIRTUAL@$OLD_DIGEST" "dir:$tmp/img" 2>"$tmp/err"; then
  ok "full image copy through proxy (all layers)"
else
  bad "full image copy: $(tail -1 "$tmp/err")"
  echo "      If this is a TLS or connection error to the storage host, set streamBlobs: true."
fi
rm -rf "$tmp"

echo "== Tags"
tags=$(skopeo list-tags --creds "$CREDS" "docker://$VREPO/$VIRTUAL" 2>/dev/null |
  sed -n '/"Tags"/,/]/p' | grep -v '"Tags"' | grep -c '^[[:space:]]*"')
[[ "${tags:-0}" -gt 0 ]] && ok "merged tag list returned $tags tags" || bad "tag list"

echo "== Read-only"
[[ $(code -u "$CREDS" -X PUT "https://$VREPO/v2/$VIRTUAL/manifests/smoke-test") == 405 ]] \
  && ok "manifest push rejected (405)" || bad "manifest push not rejected"
[[ $(code -u "$CREDS" -X POST "https://$VREPO/v2/$VIRTUAL/blobs/uploads/") == 405 ]] \
  && ok "blob upload rejected (405)" || bad "blob upload not rejected"
if [[ ${PASSTHROUGH:-0} == 1 ]]; then
  [[ $(code -u "$CREDS" -H "Accept: $ACCEPT" "https://$VREPO/v2/$OLD_ORG/$REST/manifests/$OLD_DIGEST") == 200 ]] \
    && ok "real org path is served (passThrough)" || bad "real org path not served with passThrough"
else
  [[ $(code -u "$CREDS" -H "Accept: $ACCEPT" "https://$VREPO/v2/$OLD_ORG/$REST/manifests/$OLD_DIGEST") == 404 ]] \
    && ok "real org path not reachable through proxy" || bad "real org path reachable"
fi

echo "== Metrics and admin endpoints"
[[ $(code "https://$VREPO/metrics") == 404 ]] \
  && ok "metrics are not exposed on the registry port" || bad "metrics reachable on the registry port"
if [[ -n "${METRICS:-}" ]]; then
  curl -s "$METRICS/metrics" | grep "org=\"$OLD_ORG\".*result=\"hit\"" >/dev/null \
    && ok "metrics record hits per org" || bad "metrics missing per-org hits"
  curl -s "$METRICS/metrics" | grep '^quay_virtual_repos_build_info' >/dev/null \
    && ok "version: $(curl -s "$METRICS/metrics" | sed -n 's/^quay_virtual_repos_build_info{.*version="\([^"]*\)"} 1/\1/p')" || bad "no build info"
fi

echo
echo "Passed: $PASS  Failed: $FAIL"
[[ $FAIL -eq 0 ]]
