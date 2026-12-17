# Install the backup instance on a podman host

The backup instance runs beside the mirror registry on its own host, as a
systemd service that runs one podman container. It serves HTTPS itself with
the host's certificate and does not depend on the cluster in any way.

Proven on RHEL 8.6 with podman 4.0.2 against Quay 3.12.

```mermaid
flowchart LR
    nodes["Cluster nodes"] -- ":8444 HTTPS" --> proxy
    subgraph host [Mirror registry host]
        proxy["quay-virtual-repos.service<br/>podman, host network, user 1001"]
        files["/etc/quay-virtual-repos/<br/>config.json, tls.crt, tls.key, ca-bundle.pem"]
        reg[("Mirror registry :8443")]
        proxy --> reg
        files -.-> proxy
    end
    prom["Cluster monitoring"] -. ":8445 metrics" .-> proxy
```

There are two ways to install it. They produce the same result.

| Way | Use it when |
|---|---|
| [Step-by-step commands](backup-instance-manual-setup.md) | You want to see and run every command yourself. The guide is self-contained: it needs nothing from this repository on the host |
| `deploy/mirror-registry/install.sh` | You have the repository on the host and want one command. Edit `quay-virtual-repos.env` and `config.json` first, then run `./install.sh` as root. Safe to run again |

## What ends up on the host

| Path | What |
|---|---|
| `/etc/systemd/system/quay-virtual-repos.service` | the unit |
| `/etc/sysconfig/quay-virtual-repos` | image, host name, ports, memory and CPU limits |
| `/etc/quay-virtual-repos/config.json` | the virtual repo map (hot-reloaded) |
| `/etc/quay-virtual-repos/tls.crt`, `tls.key` | a copy of the host certificate, readable by the container user |
| `/etc/quay-virtual-repos/ca-bundle.pem` | CAs to trust for the mirror registry |

## Ports

| Port | Purpose | Open to |
|---|---|---|
| 8444 | registry API over TLS; this host:port goes into the IDMS | cluster nodes |
| 8445 | metrics and health, plain HTTP, no login | cluster monitoring only, or bind it to `127.0.0.1` |

8443 is assumed to be the mirror registry itself, so the proxy listens beside
it. Choose the port once: it is part of the name in the IDMS.

## After installing

- Add a pull secret entry for exactly `HOST:8444` (see
  [install on OpenShift, step 5](install-openshift.md#5-pull-secret)).
- Keep `config.json` in step with the main instance's.
- When the host certificate is renewed, copy it to
  `/etc/quay-virtual-repos/tls.crt` and `tls.key` again. The proxy picks up
  the new files within a minute, with no restart.
- Day-to-day: `systemctl status quay-virtual-repos`,
  `journalctl -u quay-virtual-repos -f`,
  `curl -s http://127.0.0.1:8445/readyz`.
