# Quay Virtual Repositories

[![CI](https://github.com/nick-draper/quay-virtual-repos/actions/workflows/ci.yml/badge.svg?branch=main)](https://github.com/nick-draper/quay-virtual-repos/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/nick-draper/quay-virtual-repos?sort=semver)](https://github.com/nick-draper/quay-virtual-repos/releases)
[![Go version](https://img.shields.io/github/go-mod/go-version/nick-draper/quay-virtual-repos)](go.mod)
[![Dependencies: none](https://img.shields.io/badge/dependencies-standard%20library%20only-brightgreen)](docs/architecture.md#design-decisions)
[![License: Apache 2.0](https://img.shields.io/badge/license-Apache%202.0-blue)](LICENSE)

A small, read-only proxy that makes several Red Hat Quay organisations (orgs)
look like one repository path, so your OpenShift mirror sets never have to
change when you mirror a new operator version. It works with both kinds:
ImageDigestMirrorSet (IDMS) for pulls by digest and ImageTagMirrorSet (ITMS)
for pulls by tag.

![One virtual path in front of several Quay organisations](docs/diagrams/overview.svg)

## Why

Quay has no virtual repositories. On a disconnected cluster that leaves two
poor choices: mirror every operator version into one ever-growing org that
can never be cleaned up, or give each version its own org and edit the mirror
sets for every version. Removing or changing a line drains every node.

With this proxy:

- **One Quay org per version.** Retiring a version is deleting its org.
- **The mirror sets are written once.** They name a virtual path such as
  `redhat-operators`. Versions are an ordered list in a config file that the
  proxy reloads without a restart.
- **Quay stays in charge of access.** The proxy passes each client's own
  login through. It holds no images, and no login of its own unless you turn
  on `allowAnonymous`.

## What it is

| | |
|---|---|
| Read-only | Pushes, deletes and uploads are refused |
| Stateless | No image cache and no storage; it streams from the registry |
| Login pass-through | Each request is authorised by Quay with the client's own login |
| Hot reload | Add or retire a version by editing `config.json`; no restart |
| Fails cleanly | Every failure answer lets a node move on to its next mirror, if the mirror set lists one |
| Observable | One JSON log line per call, Prometheus metrics, alert rules, a Perses dashboard |
| No dependencies | Go standard library only; builds in a disconnected environment |

## What is in the box

| Part | What it is | Needed? |
|---|---|---|
| The proxy | One small Go binary and its image | Yes, this is the product |
| OpenShift deployment | Kustomize base, overlays and components | To run it on a cluster |
| Podman host deployment | systemd unit and install script | To run it on a RHEL host instead |
| Mirror set examples | An IDMS and an ITMS that name virtual paths | To point nodes at it |
| Monitoring | Call log, Prometheus metrics, alert rules, an untested Perses dashboard | Optional |
| Tools image and tests | skopeo, a smoke test for a deployed instance, an image test, load tests | Optional |
| Quay team setup script | Creates a read team in every org through the Quay API ([guide](docs/quay-setup.md)) | Optional helper |

Copying images from one registry to another is a separate project:
[quay-registry-sync](https://github.com/nick-draper/quay-registry-sync).

## Quick start

See it work on a laptop, with no Quay and no cluster. This starts a
throwaway registry, pushes two small images into two orgs and pulls them
through the proxy (needs Go, skopeo and docker or
podman):

```bash
git clone https://github.com/nick-draper/quay-virtual-repos
cd quay-virtual-repos
make e2e
```

A complete config file:

```json
{
  "upstream": "https://quay.apps.example.com",
  "virtualRepos": {
    "redhat-operators": ["redhat-operators-4.21", "redhat-operators-4.20"]
  },
  "streamBlobs": true,
  "allowAnonymous": false
}
```

Run the proxy against your registry and pull through it:

```bash
make build
bin/quay-virtual-repos --check-config --config config.json
bin/quay-virtual-repos --config config.json --listen :8080 --admin-listen :8081

skopeo inspect --tls-verify=false --creds 'USER:PASSWORD' \
  docker://localhost:8080/redhat-operators/SOME/REPO:TAG
```

## Install

| Where | Guide | Files |
|---|---|---|
| OpenShift | [docs/install-openshift.md](docs/install-openshift.md) | [`deploy/cluster/`](deploy/cluster/): Kustomize `base/`, `overlays/main` and `overlays/dev`, `components/` |
| RHEL host with podman | [docs/install-podman-host.md](docs/install-podman-host.md) | [`deploy/podman-host/`](deploy/podman-host/) |
| Mirror list | [docs/install-openshift.md, step 6](docs/install-openshift.md#6-mirror-sets-idms-and-itms) | [`deploy/idms/`](deploy/idms/) |
| Monitoring | [docs/monitoring.md](docs/monitoring.md) | [`deploy/cluster/components/monitoring/`](deploy/cluster/components/monitoring/), [`deploy/monitoring/`](deploy/monitoring/) |

Images are published to the GitHub container registry with each release,
signed, with an SBOM and build provenance
([how to verify](docs/releasing.md#verify-a-release)):

```
ghcr.io/nick-draper/quay-virtual-repos:1.1.0          the proxy
ghcr.io/nick-draper/quay-virtual-repos-tools:1.1.0    skopeo and the smoke test, for checking a deployment
```

Every image, tool and action in this repository is pinned to a version;
nothing uses `latest`.

## Documentation

| | |
|---|---|
| [Architecture](docs/architecture.md) | What it is, how a pull is served, failure behaviour and design decisions, with diagrams |
| [Configuration](docs/configuration.md) | `config.json`, name resolution, flags, logins and permissions |
| [Install on OpenShift](docs/install-openshift.md) | Deployment, pull secret, mirror sets, monitoring |
| [Install on a podman host](docs/install-podman-host.md) | A systemd service beside a Quay that runs on a host |
| [Quay team setup](docs/quay-setup.md) | Why the read login needs a team in every org, and the script that sets it up |
| [Monitoring](docs/monitoring.md) | Call log, metrics, alerts, dashboard, queries |
| [Operations](docs/operations.md) | Add or retire a version, upgrade, troubleshooting |
| [Development](docs/development.md) | Layout, build, tests |
| [Releasing](docs/releasing.md) | Cutting and verifying a release |
| [Examples](docs/examples/) | Sample configs and how names resolve |

## Repository layout

```
cmd/            the proxy (entry point)
internal/       config, registry handler, servers, metrics
build/          Containerfile for the two images, base image tag check
deploy/         cluster (Kustomize base, overlays, components), podman-host, idms,
                monitoring, smoke-test, quay-setup (team setup through the Quay API)
docs/           guides with diagrams, example configs
test/           end-to-end, functional smoke, load and pull-storm tests, manifest check
.github/        CI and release workflows, templates, contributing, security and conduct files
```

## Status

Version 1.1.0.

| Part | State |
|---|---|
| Proxy | Unit tests with the race detector, an end-to-end test against a real registry, a test of both images as hardened containers and a vulnerability check run in CI |
| Podman host deployment (systemd + podman) | Has run on a RHEL host with podman in front of a Red Hat Quay, with cluster nodes pulling through it. The login check has been seen refusing a wrong password |
| Cluster deployment | Has run on OpenShift 4.20 in front of a Red Hat Quay: pods behind the Route, and a worker node pulling a large image through it with the global pull secret. Not yet seen: an alert firing, the autoscaler adding pods |
| Perses dashboard | Syntax-checked only; not yet run on a live cluster |

For anything not yet seen on a live cluster, apply one step at a time and
check each result.

## Before you deploy

Read [Things to know](docs/operations.md#things-to-know) first. It covers the
two mistakes that cost the most time: a login that cannot read every org, and
a mirror set line that has to be changed later. Quay also has several kinds of
secret that are not interchangeable;
[Which Quay secret goes where](docs/quay-setup.md#which-quay-secret-goes-where)
saves a round of login errors.

## Contributing and security

Contributions are welcome: see [CONTRIBUTING.md](.github/CONTRIBUTING.md) and the
[code of conduct](.github/CODE_OF_CONDUCT.md). Report security problems privately as
described in [SECURITY.md](.github/SECURITY.md). Changes are recorded in
[CHANGELOG.md](CHANGELOG.md).

## Licence

[Apache License 2.0](LICENSE).

This is an independent project. It is not affiliated with, endorsed by or
supported by Red Hat. Red Hat, Red Hat Quay and OpenShift are trademarks of
Red Hat, Inc.
