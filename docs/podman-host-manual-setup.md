# Install on a podman host: step by step commands

These are the same actions `deploy/podman-host/install.sh` performs, written out so you can run and check each one. Nothing from the repository is needed on the host: the three files are created by the commands below. Run everything as root (`sudo -i`) on `mirror.example.com`, the same way the registry behind it runs.

Where a step has output to check, it says what you should see. On a rebuild, stop at the first one that does not match.

Paste one block at a time. A command that asks a question (a password, a login) is the last line of its block: answer it before you paste the next block. Many server terminals hand a pasted block to the shell one line at a time, and a waiting prompt then takes the next pasted line as its answer, without showing it when the prompt is a hidden one.

## 1. Settings

Set these once in the root shell. Every later step uses them, so if you open a new shell, run this block again.

```bash
IMAGE=mirror.example.com:8443/platform/quay-virtual-repos:1.1.0
HOST_FQDN=mirror.example.com
LISTEN_PORT=8444
ADMIN_PORT=8445
TLS_CERT=/etc/pki/tls/certs/registry.crt
TLS_KEY=/etc/pki/tls/private/registry.key
CA_BUNDLE=/etc/pki/ca-trust/extracted/pem/tls-ca-bundle.pem
ETC=/etc/quay-virtual-repos
```

`IMAGE` must be the exact name and tag you pushed. 

## 2. Checks before changing anything

```bash
# 2.1 Certificate and key belong together: the two hashes must be identical
openssl x509 -in $TLS_CERT -noout -pubkey | openssl sha256
openssl pkey -in $TLS_KEY -pubout | openssl sha256

# 2.2 Certificate covers the host name and is not about to expire
openssl x509 -in $TLS_CERT -noout -checkhost $HOST_FQDN     # "does match certificate"
openssl x509 -in $TLS_CERT -noout -subject -enddate

# 2.3 The name resolves to an address of this host
getent hosts $HOST_FQDN
ip -o addr show | grep -w "$(getent hosts $HOST_FQDN | awk '{print $1; exit}')"   # must print a line

# 2.4 Ports are free: both commands must print only the header line
ss -ltnp "sport = :$LISTEN_PORT"
ss -ltnp "sport = :$ADMIN_PORT"
```

## 3. Pull the image

```bash
podman login mirror.example.com:8443      # a user that can read platform
```

Answer the prompts. Then:

```bash
podman pull $IMAGE
podman run --rm --pull never $IMAGE --version          # must print 1.1.0
```

## 4. Config, certificate copy and CA bundle

```bash
install -d -m 0750 -o root -g 0 $ETC     # same as: mkdir -p, chown root:0, chmod 0750

cat > $ETC/config.json <<'EOF'
{
  "upstream": "https://mirror.example.com:8443",
  "virtualRepos": {
    "redhat-operators": [
      "redhat-operators-4.20"
    ],
    "platform-images": [
      "ubi9",
      "platform"
    ]
  },
  "streamBlobs": true,
  "allowAnonymous": false
}
EOF
chmod 0640 $ETC/config.json

install -m 0640 -o root -g 0 $CA_BUNDLE $ETC/ca-bundle.pem
install -m 0640 -o root -g 0 $TLS_CERT  $ETC/tls.crt
install -m 0640 -o root -g 0 $TLS_KEY   $ETC/tls.key
ls -l $ETC
```

The container runs as user 1001 in group 0, which is why the files are group 0 and mode 0640. With that mode, other users on the server cannot read the private key.

The fields in this example:

| Field | Meaning |
|---|---|
| `upstream` | The registry behind the proxy: the Quay on this host, on 8443 |
| `virtualRepos` | Each virtual name and the real orgs behind it, searched in the order listed. `redhat-operators` is the name that goes into the IDMS. `platform-images` is a second example, for base and platform images |
| `streamBlobs` | `true`: layers are streamed through the proxy, so nodes need no direct route or login to 8443 |
| `allowAnonymous` | `false`: every call must carry a login, which is passed through to the registry |

A saved change is picked up within 10 seconds with no restart. If the file has a mistake, the proxy logs an error and keeps the previous config. The login the nodes use (`READ_USER` below) must be in the `readers` team of every org listed.

Check the config with the image before installing the service. It must end without an error:

```bash
podman run --rm --pull never --network none --user 1001:0 --read-only --cap-drop ALL \
  -v $ETC:/etc/quay-virtual-repos:ro,Z $IMAGE \
  --check-config --config=/etc/quay-virtual-repos/config.json \
  --tls-cert=/etc/quay-virtual-repos/tls.crt --tls-key=/etc/quay-virtual-repos/tls.key \
  --ca-file=/etc/quay-virtual-repos/ca-bundle.pem
```

## 5. Settings file for the service

```bash
cat > /etc/sysconfig/quay-virtual-repos <<EOF
IMAGE=$IMAGE
HOST_FQDN=$HOST_FQDN
LISTEN_PORT=$LISTEN_PORT
ADMIN_LISTEN=127.0.0.1:$ADMIN_PORT
INSTANCE_NAME=main
MEMORY=1g
CPUS=2
EOF
chmod 0640 /etc/sysconfig/quay-virtual-repos
cat /etc/sysconfig/quay-virtual-repos
```

## 6. systemd unit

```bash
cat > /etc/systemd/system/quay-virtual-repos.service <<'EOF'
# quay-virtual-repos on a podman host, in front of the Quay on the same host.
# Installed as /etc/systemd/system/quay-virtual-repos.service.
#
# Written for RHEL 8 with podman 4.0 (no quadlet), run by root like the
# registry's own units. The proxy serves HTTPS itself with the host's
# certificate, so no nginx change is needed, and it reloads a renewed
# certificate without a restart.
[Unit]
Description=quay-virtual-repos (virtual repository proxy for Quay)
Wants=network-online.target
After=network-online.target quay-app.service
RequiresMountsFor=%t/containers

[Service]
Environment=PODMAN_SYSTEMD_UNIT=%n
EnvironmentFile=/etc/sysconfig/quay-virtual-repos
Restart=always
RestartSec=5
# The proxy waits up to 100s for running layer downloads when stopped.
TimeoutStopSec=130
ExecStartPre=/bin/rm -f %t/%n.ctr-id
ExecStart=/usr/bin/podman run \
    --cidfile=%t/%n.ctr-id \
    --cgroups=no-conmon \
    --rm \
    --sdnotify=conmon \
    --replace \
    -d \
    --name quay-virtual-repos \
    --pull never \
    --network host \
    --user 1001:0 \
    --read-only \
    --cap-drop ALL \
    --security-opt no-new-privileges \
    --memory ${MEMORY} \
    --cpus ${CPUS} \
    --stop-timeout 120 \
    --log-driver journald \
    -v /etc/quay-virtual-repos:/etc/quay-virtual-repos:ro,Z \
    ${IMAGE} \
    --instance-name=${INSTANCE_NAME} \
    --config=/etc/quay-virtual-repos/config.json \
    --listen=:${LISTEN_PORT} \
    --admin-listen=${ADMIN_LISTEN} \
    --tls-cert=/etc/quay-virtual-repos/tls.crt \
    --tls-key=/etc/quay-virtual-repos/tls.key \
    --ca-file=/etc/quay-virtual-repos/ca-bundle.pem
ExecStop=/usr/bin/podman stop --ignore --cidfile=%t/%n.ctr-id
ExecStopPost=/usr/bin/podman rm -f --ignore --cidfile=%t/%n.ctr-id
Type=notify
NotifyAccess=all

[Install]
WantedBy=multi-user.target
EOF
chmod 0644 /etc/systemd/system/quay-virtual-repos.service
systemd-analyze verify /etc/systemd/system/quay-virtual-repos.service   # nothing about this unit = fine
```

The `'EOF'` in quotes matters: it keeps `${MEMORY}`, `%t` and the other placeholders exactly as written.

## 7. Firewall

Skip this step if `firewalld` is not running.

```bash
systemctl is-active firewalld      # if "inactive", skip the rest of this step
firewall-cmd --permanent --add-port=$LISTEN_PORT/tcp
firewall-cmd --permanent --add-port=$ADMIN_PORT/tcp     # only with ADMIN_LISTEN=:$ADMIN_PORT, for a Prometheus off this host
firewall-cmd --reload
firewall-cmd --list-ports
```

## 8. Start

```bash
systemctl daemon-reload
systemctl enable --now quay-virtual-repos
systemctl status quay-virtual-repos --no-pager       # active (running)
journalctl -u quay-virtual-repos -n 30 --no-pager
```

## 9. Verify

```bash
# 9.1 Ready
curl -fsS http://127.0.0.1:$ADMIN_PORT/readyz; echo

# 9.2 Version and instance name: expect version="1.1.0"
curl -fsS http://127.0.0.1:$ADMIN_PORT/metrics | grep build_info

# 9.3 Registry endpoint over TLS: expect HTTP 401 and a www-authenticate line
curl -sS -o /dev/null -D - --cacert $CA_BUNDLE https://$HOST_FQDN:$LISTEN_PORT/v2/ | grep -iE '^(HTTP|www-authenticate)'

# 9.4 A real pull through the virtual path, as the read user. Nothing to edit:
#     it asks for the password once and picks an existing tag by itself.
MIRROR=mirror.example.com:8443
ORG=redhat-operators-4.20
REPO=quay/quay-rhel9
read -s -p 'Password for READ_USER: ' PW; echo
```

Type the password at the prompt and press Enter before you paste anything else. Then:

```bash
TAG=$(skopeo list-tags --creds "READ_USER:$PW" docker://$MIRROR/$ORG/$REPO \
      | sed -n '/"Tags"/,$p' | grep -o '"[^"]*"' | sed -n 2p | tr -d '"')
echo "tag: $TAG"                      # must show a tag
D=$(skopeo inspect --creds "READ_USER:$PW" --format '{{.Digest}}' docker://$MIRROR/$ORG/$REPO:$TAG)
echo "digest: $D"                     # must show sha256: and 64 characters
skopeo copy --src-creds "READ_USER:$PW" \
  docker://mirror.example.com:8444/redhat-operators/$REPO@$D dir:/tmp/bk-test && rm -rf /tmp/bk-test

# 9.5 One "request" line per call, with "proxy":"main" and "result":"hit"
journalctl -u quay-virtual-repos -n 5 --no-pager
```

If the read login is an application token, write `\$app` in place of `READ_USER` in the three skopeo commands of 9.4 and give the token as the password. Inside the double quotes the backslash stops the shell from expanding `$app`.

```bash
# 9.6 The proxy checks a login with the registry: the first must fail, the second succeed
podman login mirror.example.com:8444 -u READ_USER -p 'definitely-wrong'
podman login mirror.example.com:8444 -u READ_USER
```

A wrong password does not always look like one through the proxy. After a failed login with an account name and password, Quay answers 429 to every login for that account for a short time (half a second after one failure). The proxy asks for one token per org, so the first org answers 401 and the others 429, and on a virtual repo with more than one org version 1.0.0 reports that as `502 Bad Gateway`, with `token request: unexpected status 429` in the journal. Version 1.1.0 and later answer 401. On that 502, check the password first, straight at the registry. The first two commands of 9.4 do so, and `podman login` in 9.6 asks for one token only, so both show a wrong password plainly. The second login of 9.6, with the right password, also clears Quay's count of failed logins.

How 9.4 tests the virtual repo: the first two skopeo commands go straight to the registry on 8443 with the real org name, only to find the digest of an image that exists. The `skopeo copy` then asks the proxy on 8444 for `redhat-operators/...@sha256:...`. No org called `redhat-operators` exists, so the copy can only succeed if the proxy resolved the virtual name to the real org. It pulls by digest because that is how cluster nodes pull through an IDMS.

## Later changes

| Change | Commands |
|---|---|
| Virtual repo list | Edit `$ETC/config.json` and save. No restart. |
| New image version | Pull it, change `IMAGE=` in `/etc/sysconfig/quay-virtual-repos`, `systemctl restart quay-virtual-repos` |
| Certificate renewed | Repeat the two `install` lines for `tls.crt` and `tls.key` in step 4. Picked up within a minute, no restart. |
| Stop | `systemctl stop quay-virtual-repos` |

## Remove

```bash
systemctl disable --now quay-virtual-repos
rm -f /etc/systemd/system/quay-virtual-repos.service /etc/sysconfig/quay-virtual-repos
rm -rf /etc/quay-virtual-repos
systemctl daemon-reload
firewall-cmd --permanent --remove-port=8444/tcp --remove-port=8445/tcp && firewall-cmd --reload
```

Do not remove it once `mirror.example.com:8444` is in the IDMS. Taking a mirror line out of the IDMS drains nodes, so the service has to stay for as long as the line is there.
