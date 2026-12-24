#!/usr/bin/env bash
# Copyright 2026 The quay-virtual-repos authors
# SPDX-License-Identifier: Apache-2.0

# Install or update quay-virtual-repos on a podman host, beside the Quay it
# fronts (RHEL 8, podman 4.0). Run as root from this directory:
#
#   sudo -i
#   cd .../deploy/podman-host
#   ./install.sh
#
# Safe to run again: it replaces the config, certificate copy and unit, then
# restarts the service. Edit quay-virtual-repos.env and config.json first.
#
# Environment:
#   TLS_CERT  certificate (full chain) to serve; it must cover HOST_FQDN from
#             quay-virtual-repos.env             [/etc/pki/tls/certs/registry.crt]
#   TLS_KEY   its private key                    [/etc/pki/tls/private/registry.key]
#   CA_BUNDLE CAs to trust for the registry
#                                                [/etc/pki/ca-trust/extracted/pem/tls-ca-bundle.pem]
#   AUTHFILE  podman auth file that can pull the image; unset = podman's default
set -euo pipefail

cd "$(dirname "$0")"
ETC=/etc/quay-virtual-repos
ENVFILE=/etc/sysconfig/quay-virtual-repos
UNIT=/etc/systemd/system/quay-virtual-repos.service
TLS_CERT=${TLS_CERT:-/etc/pki/tls/certs/registry.crt}
TLS_KEY=${TLS_KEY:-/etc/pki/tls/private/registry.key}
CA_BUNDLE=${CA_BUNDLE:-/etc/pki/ca-trust/extracted/pem/tls-ca-bundle.pem}

say()  { printf '\n== %s\n' "$*"; }
die()  { printf 'ERROR: %s\n' "$*" >&2; exit 1; }

[[ $EUID -eq 0 ]] || die "run as root (sudo -i), the same way the registry is run"
for f in config.json quay-virtual-repos.env quay-virtual-repos.service; do
  [[ -f $f ]] || die "$f not found next to install.sh"
done
for f in "$TLS_CERT" "$TLS_KEY" "$CA_BUNDLE"; do
  [[ -r $f ]] || die "cannot read $f (set TLS_CERT, TLS_KEY or CA_BUNDLE)"
done

# shellcheck disable=SC1091
source ./quay-virtual-repos.env
ADMIN_PORT=${ADMIN_LISTEN##*:}
ADMIN_URL=http://127.0.0.1:$ADMIN_PORT
: "${IMAGE:?IMAGE is not set in quay-virtual-repos.env}" "${LISTEN_PORT:?}" "${ADMIN_LISTEN:?}" "${HOST_FQDN:?}" "${INSTANCE_NAME:?INSTANCE_NAME is not set in quay-virtual-repos.env}"
[[ $IMAGE != *:latest && $IMAGE == *[:@]* ]] || die "IMAGE must name an exact tag or digest, never latest: $IMAGE"

say "Checking the certificate and key belong together"
cert_pub=$(openssl x509 -in "$TLS_CERT" -noout -pubkey | openssl sha256)
key_pub=$(openssl pkey -in "$TLS_KEY" -pubout | openssl sha256)
[[ $cert_pub == "$key_pub" ]] || die "certificate $TLS_CERT and key $TLS_KEY do not match"
openssl x509 -in "$TLS_CERT" -noout -subject -enddate

say "Checking the certificate covers $HOST_FQDN"
openssl x509 -in "$TLS_CERT" -noout -checkhost "$HOST_FQDN" | grep 'does match' >/dev/null \
  || die "certificate $TLS_CERT is not valid for $HOST_FQDN; get one that lists it and pass TLS_CERT= and TLS_KEY="

say "Checking $HOST_FQDN resolves to this host"
addr=$(getent hosts "$HOST_FQDN" | awk '{print $1; exit}')
[[ -n $addr ]] || die "$HOST_FQDN does not resolve on this host"
ip -o addr show | grep -w "$addr" >/dev/null \
  || die "$HOST_FQDN resolves to $addr, which is not an address of this host"
echo "$HOST_FQDN -> $addr"

say "Checking port $LISTEN_PORT is free"
if ss -ltn "sport = :$LISTEN_PORT" | grep LISTEN >/dev/null; then
  if systemctl is-active --quiet quay-virtual-repos; then
    echo "in use by the running quay-virtual-repos service (this is an update)"
  else
    ss -ltnp "sport = :$LISTEN_PORT"
    die "port $LISTEN_PORT is in use by something else; pick another in quay-virtual-repos.env BEFORE the IDMS is created"
  fi
fi

say "Pulling $IMAGE"
if ! podman image exists "$IMAGE"; then
  podman pull ${AUTHFILE:+--authfile "$AUTHFILE"} "$IMAGE"
fi
podman image inspect "$IMAGE" --format 'image id {{.Id}}  version label {{index .Config.Labels "version"}}'

say "Installing files into $ETC"
install -d -m 0750 -o root -g 0 "$ETC"
install -m 0640 -o root -g 0 config.json "$ETC/config.json"
install -m 0640 -o root -g root quay-virtual-repos.env "$ENVFILE"
install -m 0640 -o root -g 0 "$CA_BUNDLE" "$ETC/ca-bundle.pem"
install -m 0640 -o root -g 0 "$TLS_CERT" "$ETC/tls.crt"
# The container runs as UID 1001, group 0: the key is readable by group 0 only.
install -m 0640 -o root -g 0 "$TLS_KEY" "$ETC/tls.key"
install -m 0644 -o root -g root quay-virtual-repos.service "$UNIT"
cat > "$ETC/README" <<'TXT'
quay-virtual-repos, a virtual repository proxy in front of Quay.
  config.json   virtual repo map; edit and save, picked up within 10 seconds, no restart
  tls.crt/.key  copy of the host certificate; after a renewal run install.sh again
                (or copy the new files here; they are picked up within a minute)
  logs          journalctl -u quay-virtual-repos -f
  settings      /etc/sysconfig/quay-virtual-repos (image, ports, limits); restart after a change
  health        curl -s http://127.0.0.1:8445/readyz
  metrics       curl -s http://127.0.0.1:8445/metrics
TXT

say "Checking the config with the new image"
podman run --rm --pull never --network none --user 1001:0 --read-only --cap-drop ALL \
  -v "$ETC:/etc/quay-virtual-repos:ro,Z" "$IMAGE" \
  --check-config --config=/etc/quay-virtual-repos/config.json \
  --tls-cert=/etc/quay-virtual-repos/tls.crt --tls-key=/etc/quay-virtual-repos/tls.key \
  --ca-file=/etc/quay-virtual-repos/ca-bundle.pem

say "Opening port $LISTEN_PORT/tcp in firewalld"
if systemctl is-active --quiet firewalld; then
  firewall-cmd --quiet --permanent --add-port="$LISTEN_PORT/tcp"
  if [[ $ADMIN_LISTEN != 127.0.0.1:* && $ADMIN_LISTEN != localhost:* ]]; then
    echo "also opening $ADMIN_PORT/tcp for metrics"
    firewall-cmd --quiet --permanent --add-port="$ADMIN_PORT/tcp"
  fi
  firewall-cmd --quiet --reload
else
  echo "firewalld is not running; nothing to open"
fi

say "Starting the service"
systemctl daemon-reload
systemctl enable quay-virtual-repos >/dev/null
systemctl restart quay-virtual-repos

say "Waiting for it to report ready"
for i in $(seq 1 30); do
  if curl -fsS "$ADMIN_URL/readyz" >/dev/null 2>&1; then
    echo "ready"
    break
  fi
  sleep 2
  [[ $i -lt 30 ]] || { journalctl -u quay-virtual-repos -n 30 --no-pager; die "not ready after 60s; see the log above"; }
done

say "Checking the registry endpoint over TLS (expect HTTP 401 and a Basic challenge)"
curl -sS -o /dev/null -D - --cacert "$CA_BUNDLE" "https://${HOST_FQDN}:${LISTEN_PORT}/v2/" | grep -iE '^(HTTP|www-authenticate)'

say "Done. Version: $(curl -fsS "$ADMIN_URL/metrics" | sed -n 's/^quay_virtual_repos_build_info{.*version="\([^"]*\)"} 1/\1/p')"
