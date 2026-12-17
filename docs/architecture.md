# Architecture

`quay-virtual-repos` is a reverse proxy for the container registry API (OCI
distribution, `/v2/`). It is read-only, keeps no images, and passes each
client's own login through to the registry behind it. Its one job is to make
several real Quay organisations look like one repository path.

- [The problem it solves](#the-problem-it-solves)
- [Production layout](#production-layout-two-instances-two-registries)
- [How a pull is served](#how-a-pull-is-served)
- [What happens when something fails](#what-happens-when-something-fails)
- [Inside the process](#inside-the-process)
- [Design decisions](#design-decisions)
- [Limits](#limits)

## The problem it solves

On a disconnected OpenShift cluster, nodes find mirrored images through an
ImageDigestMirrorSet (IDMS). If each operator version is mirrored into its own
Quay org, the IDMS has to name that org, so every new version means an IDMS
change, and removing or changing an IDMS line makes the Machine Config
Operator drain every node.

Other registries solve this with a *virtual repository*: one stable name that
resolves against an ordered list of real repositories. Quay has no such
feature. This proxy adds it in front of Quay:

![Without the proxy every version changes the IDMS; with it the IDMS never changes](diagrams/problem.svg)

So:

- **One Quay org per operator version; retiring a version is deleting its org.**
- **The IDMS never changes for a new version.** Versions are an ordered list
  in the proxy's config file, which is reloaded without a restart.

## Production layout: two instances, two registries

One instance fronts exactly one registry. Production runs two instances of
the same image and the IDMS lists both. An existing registry can stay as an
optional third mirror while you migrate.

![Production layout: main instance on the cluster, backup instance on the mirror registry host, a sync job between the registries](diagrams/layout.svg)

| | Main | Backup |
|---|---|---|
| Runs on | OpenShift, namespace `quay-virtual-repos` | mirror registry host, systemd + podman |
| Deploy files | `deploy/cluster/` (Kustomize base, overlays, components) | `deploy/podman-host/` |
| Upstream | cluster registry (Quay operator) | mirror registry |
| TLS | Route (edge) | the proxy itself, with the host certificate |
| Config change | edit the overlay's `config.json`, `oc apply -k` | edit `/etc/quay-virtual-repos/config.json` |

A node tries the main instance first. If it answers with an error (cluster
registry down, proxy pods not ready, image not there), the node tries the
backup by itself. The backup does not depend on the cluster at all, which
matters because the cluster registry's own images are pulled through this
path.

**Keep the two `config.json` files in step**: same virtual names, same org
names. Keeping the *images* aligned is a separate job,
[quay-registry-sync](https://github.com/nick-draper/quay-registry-sync), which can read the org list straight from
the proxy config. The config files are yours.

A single instance in front of a single registry also works. The second
instance and the registry sync are there for resilience.

## How a pull is served

![Sequence of requests for one image pull](diagrams/pull-sequence.svg)

1. Clients ping `/v2/` and get a **Basic** challenge, so CRI-O sends its pull
   secret credentials on every request.
2. For each candidate repo, the proxy exchanges **the client's own
   credentials** at Quay's `/v2/auth` for a pull token scoped to that repo.
   Quay stays the authority on who can pull what. Tokens are cached briefly,
   keyed by a hash of the credentials and scope; concurrent requests for the
   same token share one request to Quay; a refused login is remembered for 10
   seconds so a node with a bad pull secret cannot hammer Quay.
3. **Manifests and referrers**: candidates are tried in order and the first
   hit is returned as-is. A tag that exists in several orgs resolves to the
   first org listed, so list newest first.
4. **Blobs** (`streamBlobs: true`, use it when nodes cannot reach or log in to the registry's storage directly): the
   proxy follows Quay's storage redirect itself and streams the layer. With
   `false`, a redirect to external object storage is handed to the client
   instead. The Quay token is only ever sent to Quay's `/v2/` API.
5. **Tags list**: merged across all candidate orgs.
6. Pushes, deletes, uploads and `_catalog` are rejected; the proxy is read-only.

## What happens when something fails

Every failure answer is chosen so that the node moves on to its next mirror.

![A node moves to the next mirror on any error](diagrams/failover.svg)

| Situation | Answer |
|---|---|
| No org has the content | 404 |
| Registry unreachable or erroring | 502 |
| A **tag** lookup where an earlier org errored | 502 (never an older org's copy of that tag) |
| A **digest** lookup where an earlier org errored | served from a later org that has it |
| Every token request refused (bad credentials) | 401 |
| More than `max-in-flight` requests at once | 503 with `Retry-After` |
| Layer stream with no bytes moving for 2 minutes | connection closed |

On the cluster, `/readyz` asks the registry every time. When the registry is
down all pods go not-ready, the Route answers 503 at once, and nodes use the
backup without waiting for timeouts.

## Inside the process

![Components inside the proxy process](diagrams/internals.svg)

| Package | Role |
|---|---|
| `cmd/quay-virtual-repos` | flags, HTTP servers, TLS with certificate reload, graceful shutdown |
| `internal/config` | config file parsing, validation and hot reload |
| `internal/oci` | registry handler: lookup order, token exchange, redirects, streaming |
| `internal/metrics` | Prometheus text exporter |

## Design decisions

| Decision | Why |
|---|---|
| Standard library only | `go build` needs no module downloads, so the image builds in a disconnected environment; nothing third-party to track for vulnerabilities |
| No cache, no storage | Nothing to size, back up or invalidate; Quay stays the only copy of the data. The proxy holds a few megabytes of tokens and digest locations |
| Login pass-through | Quay stays the authority on who can pull what. The proxy has no credentials of its own unless you turn on `allowAnonymous` |
| Read-only | A node's pull secret can never be used to change registry content through this path |
| One upstream per instance | Each instance can only be as available as its registry, so two registries get two independent instances and the node's own mirror list does the failover |
| Tag lookups stop at the first error | Serving an older org's copy of a tag when the newer org is briefly failing would silently run the wrong version |
| Separate admin port | Metrics and health must never be reachable through the public Route |

## Limits

- Read-only. Mirror into the real orgs with oc-mirror.
- One upstream registry per instance (by design: run one instance per registry).
- `_catalog` isn't supported. Referrers return the first org's answer; they aren't merged.
- It does not copy images between registries. That is [quay-registry-sync](https://github.com/nick-draper/quay-registry-sync).
