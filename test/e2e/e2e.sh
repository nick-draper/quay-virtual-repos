#!/usr/bin/env bash
# End-to-end test: real registries, the real proxy binary and real skopeo.
#
# Starts two throwaway registries (CNCF Distribution), pushes two small
# generated images into two orgs, runs quay-virtual-repos in front of the
# first registry and pulls through it, then runs quay-virtual-repos-sync from
# the first registry to the second. Nothing is downloaded except the registry
# image (when docker or podman is used to run it).
#
# Needs: bash, curl, skopeo, sha256sum, tar, and either
#   - a container engine (docker or podman), or
#   - REGISTRY_BIN=/path/to/registry (a Distribution v3 binary).
#
# Usage: make e2e        (builds ./bin first)
#        BIN_DIR=./bin test/e2e/e2e.sh
#
# The registries here have no login, so this test proves routing, lookup
# order, streaming, read-only behaviour and the sync job. Quay's token login
# is covered by the unit tests (a fake Quay) and by test/functional/smoke.sh
# against a real Quay.
set -uo pipefail

BIN_DIR=${BIN_DIR:-./bin}
REGISTRY_IMAGE=${REGISTRY_IMAGE:-docker.io/library/registry:3.0.0}
REGISTRY_BIN=${REGISTRY_BIN:-}
ENGINE=${ENGINE:-}
SRC_PORT=${SRC_PORT:-5001}
DST_PORT=${DST_PORT:-5002}
PROXY_PORT=${PROXY_PORT:-5080}
ADMIN_PORT=${ADMIN_PORT:-5081}

PROXY="$BIN_DIR/quay-virtual-repos"
SYNC="$BIN_DIR/quay-virtual-repos-sync"
[[ -x $PROXY && -x $SYNC ]] || { echo "build first: make build (looked in $BIN_DIR)"; exit 2; }
for t in curl skopeo sha256sum tar; do
  command -v "$t" >/dev/null || { echo "missing tool: $t"; exit 2; }
done
if [[ -z $REGISTRY_BIN && -z $ENGINE ]]; then
  if command -v docker >/dev/null && docker info >/dev/null 2>&1; then ENGINE=docker
  elif command -v podman >/dev/null; then ENGINE=podman
  else echo "need docker, podman or REGISTRY_BIN"; exit 2; fi
fi

WORK=$(mktemp -d)
PIDS=() CONTAINERS=()
cleanup() {
  for p in "${PIDS[@]:-}"; do [[ -n $p ]] && kill "$p" 2>/dev/null; done
  for c in "${CONTAINERS[@]:-}"; do [[ -n $c ]] && "$ENGINE" rm -f "$c" >/dev/null 2>&1; done
  rm -rf "$WORK"
}
trap cleanup EXIT

PASS=0 FAIL=0
ok()  { echo "PASS  $1"; PASS=$((PASS+1)); }
bad() { echo "FAIL  $1"; FAIL=$((FAIL+1)); }
check() { local name=$1; shift; if "$@"; then ok "$name"; else bad "$name"; fi; }
code() { curl -s -o /dev/null -w '%{http_code}' "$@"; }
wait_for() { # url, wanted status
  for _ in $(seq 1 60); do [[ $(code "$1") == "$2" ]] && return 0; sleep 0.5; done
  echo "timed out waiting for $1"; return 1
}

start_registry() { # name, port
  local name=$1 port=$2
  if [[ -n $REGISTRY_BIN ]]; then
    mkdir -p "$WORK/$name"
    cat > "$WORK/$name.yml" <<YML
version: 0.1
log: {level: error}
storage:
  filesystem: {rootdirectory: $WORK/$name}
  delete: {enabled: true}
http:
  addr: 127.0.0.1:$port
YML
    "$REGISTRY_BIN" serve "$WORK/$name.yml" >"$WORK/$name.log" 2>&1 &
    PIDS+=($!)
  else
    local id
    id=$("$ENGINE" run -d --rm -p "127.0.0.1:$port:5000" "$REGISTRY_IMAGE") || return 1
    CONTAINERS+=("$id")
  fi
  wait_for "http://127.0.0.1:$port/v2/" 200
}

# A one-layer image as an OCI layout, made by hand so the test needs no pull.
make_image() { # dir, text
  local dir=$1 text=$2 layer config manifest
  mkdir -p "$dir/blobs/sha256" "$dir/rootfs"
  echo "$text" > "$dir/rootfs/hello.txt"
  tar -C "$dir/rootfs" --sort=name --mtime='2026-01-01 00:00:00' --owner=0 --group=0 --numeric-owner \
      -cf "$dir/layer.tar" hello.txt
  rm -rf "$dir/rootfs"
  layer=$(sha256sum "$dir/layer.tar" | cut -d' ' -f1)
  local lsize; lsize=$(stat -c %s "$dir/layer.tar")
  mv "$dir/layer.tar" "$dir/blobs/sha256/$layer"
  printf '{"architecture":"amd64","os":"linux","config":{},"rootfs":{"type":"layers","diff_ids":["sha256:%s"]}}' \
    "$layer" > "$dir/config.json"
  config=$(sha256sum "$dir/config.json" | cut -d' ' -f1)
  local csize; csize=$(stat -c %s "$dir/config.json")
  mv "$dir/config.json" "$dir/blobs/sha256/$config"
  printf '{"schemaVersion":2,"mediaType":"application/vnd.oci.image.manifest.v1+json","config":{"mediaType":"application/vnd.oci.image.config.v1+json","digest":"sha256:%s","size":%s},"layers":[{"mediaType":"application/vnd.oci.image.layer.v1.tar","digest":"sha256:%s","size":%s}]}' \
    "$config" "$csize" "$layer" "$lsize" > "$dir/manifest.json"
  manifest=$(sha256sum "$dir/manifest.json" | cut -d' ' -f1)
  local msize; msize=$(stat -c %s "$dir/manifest.json")
  mv "$dir/manifest.json" "$dir/blobs/sha256/$manifest"
  echo '{"imageLayoutVersion":"1.0.0"}' > "$dir/oci-layout"
  printf '{"schemaVersion":2,"manifests":[{"mediaType":"application/vnd.oci.image.manifest.v1+json","digest":"sha256:%s","size":%s}]}' \
    "$manifest" "$msize" > "$dir/index.json"
  echo "sha256:$manifest"
}
push() { skopeo copy -q --preserve-digests --dest-tls-verify=false "oci:$1" "docker://$2"; }
digest_of() { skopeo inspect --tls-verify=false --creds e2e:e2e --format '{{.Digest}}' "docker://$1" 2>/dev/null; }

SRC=127.0.0.1:$SRC_PORT DST=127.0.0.1:$DST_PORT VREPO=127.0.0.1:$PROXY_PORT ADMIN=127.0.0.1:$ADMIN_PORT
ACCEPT='application/vnd.oci.image.index.v1+json,application/vnd.oci.image.manifest.v1+json'

echo "== Setup"
start_registry src "$SRC_PORT" || { echo "source registry did not start"; exit 1; }
start_registry dst "$DST_PORT" || { echo "destination registry did not start"; exit 1; }
OLD_DIGEST=$(make_image "$WORK/img-old" "version one")
NEW_DIGEST=$(make_image "$WORK/img-new" "version two")
# team-old has 1.0 and stable; team-new has 2.0 and its own stable.
push "$WORK/img-old" "$SRC/team-old/apps/demo:1.0"    || { echo "push failed"; exit 1; }
push "$WORK/img-old" "$SRC/team-old/apps/demo:stable" || { echo "push failed"; exit 1; }
push "$WORK/img-new" "$SRC/team-new/apps/demo:2.0"    || { echo "push failed"; exit 1; }
push "$WORK/img-new" "$SRC/team-new/apps/demo:stable" || { echo "push failed"; exit 1; }

cat > "$WORK/config.json" <<JSON
{
  "upstream": "http://$SRC",
  "virtualRepos": { "apps": ["team-new", "team-old"] },
  "streamBlobs": true,
  "allowAnonymous": false
}
JSON
check "config passes --check-config" "$PROXY" --check-config --config "$WORK/config.json"
"$PROXY" --config "$WORK/config.json" --listen "127.0.0.1:$PROXY_PORT" --admin-listen "127.0.0.1:$ADMIN_PORT" \
  --instance-name e2e --drain-delay 0s >"$WORK/proxy.log" 2>&1 &
PIDS+=($!)
wait_for "http://$ADMIN/readyz" 200 || { cat "$WORK/proxy.log"; exit 1; }

echo "== Protocol"
check "ping without a login is 401"      test "$(code "http://$VREPO/v2/")" = 401
check "ping with a login is 200"         test "$(code -u e2e:e2e "http://$VREPO/v2/")" = 200
check "readyz is 200"                    test "$(code "http://$ADMIN/readyz")" = 200
check "admin paths are not on the registry port" test "$(code "http://$VREPO/metrics")" != 200

echo "== Lookup order"
m() { code -u e2e:e2e -H "Accept: $ACCEPT" "http://$VREPO/v2/apps/apps/demo/manifests/$1"; }
check "digest only in the second org is found" test "$(m "$OLD_DIGEST")" = 200
check "digest only in the first org is found"  test "$(m "$NEW_DIGEST")" = 200
check "tag in both orgs resolves to the first org" test "$(digest_of "$VREPO/apps/apps/demo:stable")" = "$NEW_DIGEST"
check "tag only in the second org is found"    test "$(digest_of "$VREPO/apps/apps/demo:1.0")" = "$OLD_DIGEST"
check "unknown digest is 404" test "$(m "sha256:$(printf '0%.0s' {1..64})")" = 404
check "unknown virtual repo is 404" test "$(code -u e2e:e2e "http://$VREPO/v2/nothing/demo/manifests/1.0")" = 404
tags=$(curl -s -u e2e:e2e "http://$VREPO/v2/apps/apps/demo/tags/list")
check "tag list is merged across orgs" bash -c 'for t in 1.0 2.0 stable; do grep -q "\"$t\"" <<<"$0" || exit 1; done' "$tags"

echo "== Layers"
if skopeo copy -q --src-tls-verify=false --src-creds e2e:e2e "docker://$VREPO/apps/apps/demo@$OLD_DIGEST" "dir:$WORK/pulled" 2>"$WORK/err"; then
  ok "full image pull through the proxy"
else
  bad "full image pull: $(tail -1 "$WORK/err")"
fi
layer=$(find "$WORK/img-old/blobs/sha256" -type f -size +1k | head -1)
check "pulled layer is byte-identical" test -n "$layer" -a -f "$WORK/pulled/$(basename "$layer")"
check "pulled layer checksum matches" bash -c '[[ $(sha256sum "$0" | cut -d" " -f1) == "$(basename "$0")" ]]' "$WORK/pulled/$(basename "$layer")"

echo "== Read-only"
check "blob upload is refused" test "$(code -u e2e:e2e -X POST "http://$VREPO/v2/apps/apps/demo/blobs/uploads/")" = 405
check "manifest delete is refused" test "$(code -u e2e:e2e -X DELETE "http://$VREPO/v2/apps/apps/demo/manifests/$OLD_DIGEST")" = 405
check "catalog is refused" test "$(code -u e2e:e2e "http://$VREPO/v2/_catalog")" != 200
check "image is still in the registry" test "$(digest_of "$SRC/team-old/apps/demo:1.0")" = "$OLD_DIGEST"

echo "== Metrics and log"
metrics=$(curl -s "http://$ADMIN/metrics")
check "hit counter is exported"      grep -q 'quay_virtual_repos_results_total{.*result="hit"' <<<"$metrics"
check "serving org is recorded"      grep -q 'quay_virtual_repos_upstream_total{.*org="team-new".*result="hit"' <<<"$metrics"
check "instance name is on the series" grep -q 'proxy="e2e"' <<<"$metrics"
check "request log lines are written" grep -q '"msg":"request"' "$WORK/proxy.log"

echo "== Hot reload"
cat > "$WORK/config.json" <<JSON
{
  "upstream": "http://$SRC",
  "virtualRepos": { "apps": ["team-old"] },
  "streamBlobs": true,
  "allowAnonymous": false
}
JSON
reloaded=1
for _ in $(seq 1 40); do
  [[ $(digest_of "$VREPO/apps/apps/demo:stable") == "$OLD_DIGEST" ]] && { reloaded=0; break; }
  sleep 1
done
check "retiring an org takes effect without a restart" test "$reloaded" = 0

echo "== Sync"
cat > "$WORK/sync.json" <<JSON
{ "upstream": "http://$SRC", "virtualRepos": { "apps": ["team-new", "team-old"] }, "streamBlobs": true, "allowAnonymous": false }
JSON
"$SYNC" --mode compare --insecure --source "http://$SRC" --dest "http://$DST" --vrepo-config "$WORK/sync.json" >"$WORK/sync1.log" 2>&1
check "compare reports differences (exit 2)" test $? = 2
"$SYNC" --mode sync --insecure --source "http://$SRC" --dest "http://$DST" --vrepo-config "$WORK/sync.json" \
  --report "$WORK/report.json" >"$WORK/sync2.log" 2>&1
rc=$?
check "sync copies everything (exit 0)" test $rc = 0
[[ $rc == 0 ]] || tail -20 "$WORK/sync2.log"
check "digests are identical on the destination" test "$(digest_of "$DST/team-new/apps/demo:2.0")" = "$NEW_DIGEST"
check "second org was copied too" test "$(digest_of "$DST/team-old/apps/demo:1.0")" = "$OLD_DIGEST"
"$SYNC" --mode compare --insecure --source "http://$SRC" --dest "http://$DST" --vrepo-config "$WORK/sync.json" >"$WORK/sync3.log" 2>&1
check "compare is clean after the sync (exit 0)" test $? = 0
# A tag that points at different images on the two sides must be flagged and left alone.
push "$WORK/img-old" "$DST/team-new/apps/demo:2.0" || bad "could not create the mismatch"
"$SYNC" --mode sync --insecure --source "http://$SRC" --dest "http://$DST" --vrepo-config "$WORK/sync.json" >"$WORK/sync4.log" 2>&1
check "tag mismatch fails the run (exit 3)" test $? = 3
check "tag mismatch is logged" grep -q 'tag mismatch' "$WORK/sync4.log"
check "mismatched tag is not replaced" test "$(digest_of "$DST/team-new/apps/demo:2.0")" = "$OLD_DIGEST"

echo
echo "passed: $PASS   failed: $FAIL"
if [[ $FAIL != 0 ]]; then
  echo "--- proxy log (last 30 lines)"; tail -30 "$WORK/proxy.log"
  exit 1
fi
