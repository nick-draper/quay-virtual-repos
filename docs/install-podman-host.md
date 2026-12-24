# Install on a podman host

Use this when your Quay runs on a host and not on a cluster (a mirror
registry, for example). The proxy runs beside it as a systemd service that
runs one podman container, and serves HTTPS itself with the host's
certificate.

Proven on a RHEL host with podman in front of a Red Hat Quay: the login
check refuses a wrong password and accepts the right one, and tag lists
through a virtual repo with several orgs work.

![The proxy as a systemd service beside Quay on the same host](diagrams/podman-host.svg)

Either way below produces the same result.

| Way | Use it when |
|---|---|
| [Step-by-step commands](podman-host-manual-setup.md) | You want to see and run every command yourself. The guide is self-contained: it needs nothing from this repository on the host |
| `deploy/podman-host/install.sh` | You have the repository on the host and want one command. Edit `quay-virtual-repos.env` and `config.json` first, then run `./install.sh` as root. Safe to run again |

## What ends up on the host

| Path | What |
|---|---|
| `/etc/systemd/system/quay-virtual-repos.service` | the unit |
| `/etc/sysconfig/quay-virtual-repos` | image, host name, ports, memory and CPU limits |
| `/etc/quay-virtual-repos/config.json` | the virtual repo map (hot-reloaded) |
| `/etc/quay-virtual-repos/tls.crt`, `tls.key` | a copy of the host certificate, readable by the container user |
| `/etc/quay-virtual-repos/ca-bundle.pem` | CAs to trust for the registry |

## Ports

| Port | Purpose | Open to |
|---|---|---|
| 8444 | registry API over TLS; this host:port goes into the IDMS | cluster nodes |
| 8445 | metrics and health, plain HTTP, no login | this host only by default. Set `ADMIN_LISTEN=:8445` to let your Prometheus scrape it |

This guide assumes the registry already uses 8443, so the proxy takes 8444
and 8445. Choose the port once: it is part of the name in the IDMS.

## After installing

- Add a pull secret entry for exactly `HOST:8444` (see
  [install on OpenShift, step 5](install-openshift.md#5-pull-secret)).
- When the host certificate is renewed, copy it to
  `/etc/quay-virtual-repos/tls.crt` and `tls.key` again. The proxy picks up
  the new files within a minute, with no restart.
- Day-to-day: `systemctl status quay-virtual-repos`,
  `journalctl -u quay-virtual-repos -f`,
  `curl -s http://127.0.0.1:8445/readyz`.
- If this proxy stands in front of a backup registry and should serve the
  same virtual repos as a first proxy, the list does not have to be copied by
  hand. [quay-registry-sync](https://github.com/nick-draper/quay-registry-sync)
  can push the first proxy's config to the backup registry after each clean
  sync (`--publish-proxy-config`), and a timer on this host can read it back
  and write its `virtualRepos` into `config.json`. That project's reference
  has the commands; the timer itself is yours to write.
