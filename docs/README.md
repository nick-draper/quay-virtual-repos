# Documentation

| Guide | Read it when |
|---|---|
| [Architecture](architecture.md) | You want to know what it is, how a pull is served, and why it is built this way, with diagrams |
| [Configuration](configuration.md) | You are writing `config.json`, setting flags, or sorting out logins and permissions |
| [Install on OpenShift](install-openshift.md) | You are deploying it on a cluster, with the pull secret, the mirror sets and monitoring |
| [Install on a podman host](install-podman-host.md) | You are running it as a systemd service beside a Quay on a RHEL host |
| [Podman host, step by step](podman-host-manual-setup.md) | You want every command for the podman host install, with nothing to download |
| [Quay team setup](quay-setup.md) | You are giving the read login access to the orgs, or a pull answers "not found" for an image that exists |
| [Monitoring](monitoring.md) | You want the call log fields, metrics, alerts, dashboard and queries |
| [Operations](operations.md) | You are adding or retiring a version, changing config, upgrading, or troubleshooting |
| [Development](development.md) | You are building, testing or changing the code |
| [Releasing](releasing.md) | You are cutting a release or verifying one |

Example configs are in [`examples/`](examples/).
