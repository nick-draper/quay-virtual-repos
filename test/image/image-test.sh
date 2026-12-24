#!/usr/bin/env bash
# Copyright 2026 The quay-virtual-repos authors
# SPDX-License-Identifier: Apache-2.0

# Image test: the two built images, run the way the deployments run them.
#
# Starts a throwaway registry and the proxy image on a private network. The
# proxy container runs read-only, with every capability dropped, no new
# privileges and an arbitrary user id, as on OpenShift and in the systemd
# unit. The tools image pushes two small generated images and pulls them
# back through the proxy with its own skopeo, so both images are exercised.
#
# Needs: bash, tar, sha256sum and docker or podman. Build the images first:
#   make image image-tools && make image-test
#
# The registry here has no login. Quay's token login is covered by the unit
# tests and by test/functional/smoke.sh against a real Quay.
set -uo pipefail

ENGINE=${ENGINE:-docker}
IMAGE=${IMAGE:?IMAGE is not set, for example quay-virtual-repos:1.1.0}
TOOLS_IMAGE=${TOOLS_IMAGE:?TOOLS_IMAGE is not set, for example quay-virtual-repos-tools:1.1.0}
VERSION=${VERSION:?VERSION is not set, for example 1.1.0}
REGISTRY_IMAGE=${REGISTRY_IMAGE:-docker.io/library/registry:3.0.0}
RUN_UID=${RUN_UID:-1000680000}   # an id like the ones OpenShift assigns

NET=qvr-image-test-$$
WORK=$(mktemp -d)
chmod 755 "$WORK"
cleanup() {
  "$ENGINE" rm -f "$NET-src" "$NET-proxy" >/dev/null 2>&1
  "$ENGINE" network rm "$NET" >/dev/null 2>&1
  rm -rf "$WORK"
}
trap cleanup EXIT

PASS=0 FAIL=0
ok()  { echo "PASS  $1"; PASS=$((PASS+1)); }
bad() { echo "FAIL  $1"; FAIL=$((FAIL+1)); }
check() { local name=$1; shift; if "$@"; then ok "$name"; else bad "$name"; fi; }

# Run a command in the tools image, on the test network, as the test user.
tools() {
  "$ENGINE" run --rm --network "$NET" --user "$RUN_UID:0" --read-only --tmpfs /tmp \
    --cap-drop ALL --security-opt no-new-privileges -v "$WORK:/work:ro" "$TOOLS_IMAGE" "$@"
}
code() { tools curl -s -o /dev/null -w '%{http_code}' "$@"; }
wait_for() { # url, wanted status
  for _ in $(seq 1 30); do [[ $(code "$1") == "$2" ]] && return 0; sleep 1; done
  echo "timed out waiting for $1"; return 1
}

# A one-layer image as an OCI layout, made by hand so nothing is downloaded.
make_image() { # dir, text
  local dir=$1 text=$2 layer config manifest lsize csize msize
  mkdir -p "$dir/blobs/sha256" "$dir/rootfs"
  echo "$text" > "$dir/rootfs/hello.txt"
  tar -C "$dir/rootfs" --sort=name --mtime='2026-01-01 00:00:00' --owner=0 --group=0 --numeric-owner \
      -cf "$dir/layer.tar" hello.txt
  rm -rf "$dir/rootfs"
  layer=$(sha256sum "$dir/layer.tar" | cut -d' ' -f1); lsize=$(stat -c %s "$dir/layer.tar")
  mv "$dir/layer.tar" "$dir/blobs/sha256/$layer"
  printf '{"architecture":"amd64","os":"linux","config":{},"rootfs":{"type":"layers","diff_ids":["sha256:%s"]}}' \
    "$layer" > "$dir/config.json"
  config=$(sha256sum "$dir/config.json" | cut -d' ' -f1); csize=$(stat -c %s "$dir/config.json")
  mv "$dir/config.json" "$dir/blobs/sha256/$config"
  printf '{"schemaVersion":2,"mediaType":"application/vnd.oci.image.manifest.v1+json","config":{"mediaType":"application/vnd.oci.image.config.v1+json","digest":"sha256:%s","size":%s},"layers":[{"mediaType":"application/vnd.oci.image.layer.v1.tar","digest":"sha256:%s","size":%s}]}' \
    "$config" "$csize" "$layer" "$lsize" > "$dir/manifest.json"
  manifest=$(sha256sum "$dir/manifest.json" | cut -d' ' -f1); msize=$(stat -c %s "$dir/manifest.json")
  mv "$dir/manifest.json" "$dir/blobs/sha256/$manifest"
  echo '{"imageLayoutVersion":"1.0.0"}' > "$dir/oci-layout"
  printf '{"schemaVersion":2,"manifests":[{"mediaType":"application/vnd.oci.image.manifest.v1+json","digest":"sha256:%s","size":%s}]}' \
    "$manifest" "$msize" > "$dir/index.json"
  chmod -R a+rX "$dir"
  echo "sha256:$manifest"
}

echo "== The images themselves"
check "proxy image reports version $VERSION" bash -c '[[ $("$0" run --rm "$1" --version) == *"$2"* ]]' "$ENGINE" "$IMAGE" "$VERSION"
check "tools image carries the same proxy version" bash -c '[[ $("$0" run --rm "$1" quay-virtual-repos --version) == *"$2"* ]]' "$ENGINE" "$TOOLS_IMAGE" "$VERSION"
check "tools image has skopeo" "$ENGINE" run --rm "$TOOLS_IMAGE" skopeo --version
check "tools image has the smoke test" "$ENGINE" run --rm "$TOOLS_IMAGE" test -x /usr/local/bin/vrepo-smoke
check "proxy image runs as user 1001" test "$("$ENGINE" inspect -f '{{.Config.User}}' "$IMAGE")" = 1001
check "tools image runs as user 1001" test "$("$ENGINE" inspect -f '{{.Config.User}}' "$TOOLS_IMAGE")" = 1001
check "proxy image is labelled with its version" test "$("$ENGINE" inspect -f '{{index .Config.Labels "version"}}' "$IMAGE")" = "$VERSION"
check "tools image carries the licence and notice" "$ENGINE" run --rm "$TOOLS_IMAGE" test -s /licenses/LICENSE -a -s /licenses/NOTICE
"$ENGINE" create --name "$NET-proxy" "$IMAGE" >/dev/null
check "proxy image carries the licence and notice" bash -c '"$0" cp "$1:/licenses/LICENSE" "$2/LICENSE" && "$0" cp "$1:/licenses/NOTICE" "$2/NOTICE" && test -s "$2/LICENSE" -a -s "$2/NOTICE"' "$ENGINE" "$NET-proxy" "$WORK"
"$ENGINE" rm -f "$NET-proxy" >/dev/null

echo "== Setup"
"$ENGINE" network create "$NET" >/dev/null || { echo "cannot create a network"; exit 1; }
"$ENGINE" run -d --name "$NET-src" --network "$NET" --network-alias src "$REGISTRY_IMAGE" >/dev/null || { echo "registry did not start"; exit 1; }
wait_for http://src:5000/v2/ 200 || exit 1
OLD_DIGEST=$(make_image "$WORK/img-old" "version one")
NEW_DIGEST=$(make_image "$WORK/img-new" "version two")
push() { tools skopeo copy -q --preserve-digests --dest-tls-verify=false "oci:/work/$1" "docker://src:5000/$2"; }
push img-old team-old/apps/demo:1.0    || { echo "push failed"; exit 1; }
push img-old team-old/apps/demo:stable || { echo "push failed"; exit 1; }
push img-new team-new/apps/demo:2.0    || { echo "push failed"; exit 1; }
push img-new team-new/apps/demo:stable || { echo "push failed"; exit 1; }

mkdir "$WORK/etc"
cat > "$WORK/etc/config.json" <<JSON
{
  "upstream": "http://src:5000",
  "virtualRepos": { "apps": ["team-new", "team-old"] },
  "streamBlobs": true,
  "passThrough": true
}
JSON
chmod -R a+rX "$WORK/etc"
proxy_args=(--user "$RUN_UID:0" --read-only --cap-drop ALL --security-opt no-new-privileges
            -v "$WORK/etc:/etc/quay-virtual-repos:ro" "$IMAGE" --config=/etc/quay-virtual-repos/config.json)
check "config passes --check-config in the image" "$ENGINE" run --rm --network none "${proxy_args[@]}" --check-config
"$ENGINE" run -d --name "$NET-proxy" --network "$NET" --network-alias vrepo "${proxy_args[@]}" \
  --instance-name=image-test --drain-delay=0s >/dev/null || { echo "proxy did not start"; exit 1; }
wait_for http://vrepo:8081/readyz 200 || { "$ENGINE" logs "$NET-proxy"; exit 1; }

echo "== The proxy container, hardened"
check "runs with a read-only root file system" test "$("$ENGINE" inspect -f '{{.HostConfig.ReadonlyRootfs}}' "$NET-proxy")" = true
check "runs as the arbitrary user id" bash -c '[[ $("$0" top "$1" -o uid 2>/dev/null | tail -1 | tr -d " ") == "$2" ]] || [[ $("$0" inspect -f "{{.Config.User}}" "$1") == "$2:0" ]]' "$ENGINE" "$NET-proxy" "$RUN_UID"
check "healthz is 200" test "$(code http://vrepo:8081/healthz)" = 200
check "readyz is 200" test "$(code http://vrepo:8081/readyz)" = 200
check "ping without a login is 401" test "$(code http://vrepo:8080/v2/)" = 401
check "ping with a login is 200" test "$(code -u t:t http://vrepo:8080/v2/)" = 200
check "metrics are not on the registry port" test "$(code http://vrepo:8080/metrics)" != 200
check "metrics carry the version" bash -c 'grep -q "quay_virtual_repos_build_info{.*version=\"$1\"" <<<"$0"' "$(tools curl -s http://vrepo:8081/metrics)" "$VERSION"

echo "== Pulls through the proxy container"
digest_of() { tools skopeo inspect --tls-verify=false --creds t:t --format '{{.Digest}}' "docker://vrepo:8080/$1" 2>/dev/null; }
check "tag in both orgs resolves to the first org" test "$(digest_of apps/apps/demo:stable)" = "$NEW_DIGEST"
check "tag only in the second org is found" test "$(digest_of apps/apps/demo:1.0)" = "$OLD_DIGEST"
check "digest only in the second org is found" test "$(digest_of "apps/apps/demo@$OLD_DIGEST")" = "$OLD_DIGEST"
check "a plain org is served with passThrough" test "$(digest_of team-old/apps/demo:1.0)" = "$OLD_DIGEST"
layer=$(basename "$(find "$WORK/img-old/blobs/sha256" -type f -size +1k | head -1)")
check "full image pull, layer byte-identical" tools bash -c \
  'skopeo copy -q --src-tls-verify=false --src-creds t:t "docker://vrepo:8080/apps/apps/demo@$0" dir:/tmp/pulled && [[ $(sha256sum "/tmp/pulled/$1" | cut -d" " -f1) == "$1" ]]' "$OLD_DIGEST" "$layer"
push_refused() {
  ! tools skopeo copy -q --dest-tls-verify=false --dest-creds t:t oci:/work/img-new docker://vrepo:8080/apps/apps/demo:pushed 2>/dev/null
}
check "push through the proxy is refused" push_refused
check "the refused push left nothing in the registry" test "$(code http://src:5000/v2/team-new/apps/demo/manifests/pushed)" = 404
check "blob upload is 405" test "$(code -u t:t -X POST http://vrepo:8080/v2/apps/apps/demo/blobs/uploads/)" = 405

echo "== Reload and shutdown"
sed 's/"team-new", "team-old"/"team-old"/' "$WORK/etc/config.json" > "$WORK/etc/config.json.new" && mv "$WORK/etc/config.json.new" "$WORK/etc/config.json"
chmod a+r "$WORK/etc/config.json"
reloaded=1
for _ in $(seq 1 30); do [[ $(digest_of apps/apps/demo:stable) == "$OLD_DIGEST" ]] && { reloaded=0; break; }; sleep 1; done
check "a config edit is picked up without a restart" test "$reloaded" = 0
"$ENGINE" stop -t 20 "$NET-proxy" >/dev/null
check "stops cleanly on SIGTERM" test "$("$ENGINE" inspect -f '{{.State.ExitCode}}' "$NET-proxy")" = 0
check "wrote one JSON request line per call" bash -c '"$0" logs "$1" 2>&1 | grep -q "\"msg\":\"request\""' "$ENGINE" "$NET-proxy"

echo
echo "$PASS passed, $FAIL failed"
[[ $FAIL == 0 ]]
