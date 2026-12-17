# Documentation

| Guide | Read it when |
|---|---|
| [Architecture](architecture.md) | You want to know what it is, how a pull is served, and why it is built this way. Diagrams |
| [Configuration](configuration.md) | You are writing `config.json`, setting flags, or sorting out logins and permissions |
| [Install on OpenShift](install-openshift.md) | You are deploying the main instance, the pull secret, the IDMS, the sync job and monitoring |
| [Install on a podman host](install-podman-host.md) | You are deploying the backup instance beside a mirror registry |
| [Backup instance, step by step](backup-instance-manual-setup.md) | You want every command for the backup instance, with nothing to download |
| [Registry sync](sync.md) | You run two registries and need them to hold the same images |
| [Monitoring](monitoring.md) | You want the call log fields, metrics, alerts, dashboard and queries |
| [Operations](operations.md) | You are adding or retiring a version, changing config, upgrading, or troubleshooting |
| [Development](development.md) | You are building, testing or changing the code |
| [Releasing](releasing.md) | You are cutting a release or verifying one |

Example configs are in [`examples/`](examples/).
