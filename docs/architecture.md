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

```mermaid
flowchart LR
    subgraph before [Without the proxy]
        direction LR
        N1[Node] -- "IDMS names<br/>pipelines-1-19" --> Q1[(Quay org<br/>pipelines-1-19)]
        N1 -. "new version =<br/>IDMS change" .-> Q2[(Quay org<br/>pipelines-1-20)]
    end
    subgraph after [With the proxy]
        direction LR
        N2[Node] -- "IDMS names<br/>redhat-operators<br/>(never changes)" --> P[quay-virtual-repos]
        P -- "1st" --> O2[(pipelines-1-20)]
        P -- "2nd" --> O1[(pipelines-1-19)]
    end
```

So:

- **One Quay org per operator version; retiring a version is deleting its org.**
- **The IDMS never changes for a new version.** Versions are an ordered list
  in the proxy's config file, which is reloaded without a restart.

## Production layout: two instances, two registries

One instance fronts exactly one registry. Production runs two instances of
the same image and the IDMS lists both. An existing registry can stay as an
optional third mirror while you migrate.

```mermaid
flowchart TB
    subgraph cluster [OpenShift cluster]
        nodes["CRI-O on every node<br/>IDMS with version-free paths"]
        subgraph ns [namespace quay-virtual-repos]
            route["Route<br/>registry.apps.example.com"]
            main["MAIN instance<br/>Deployment, 3 pods, HPA, PDB"]
            sync["quay-virtual-repos-sync<br/>CronJob, weekly + by hand"]
        end
        quay[("Cluster registry<br/>Quay operator")]
        prom["Monitoring<br/>Prometheus, Perses dashboard"]
    end
    subgraph host [Mirror registry host: RHEL, podman, systemd]
        backup["BACKUP instance<br/>:8444 TLS, admin :8445"]
        mirror[("Mirror registry<br/>Quay, :8443")]
    end
    legacy[("Optional third mirror<br/>existing registry")]

    nodes -- "1st mirror" --> route --> main --> quay
    nodes -- "2nd mirror" --> backup --> mirror
    nodes -. "3rd mirror" .-> legacy
    sync -- "reads" --> quay
    sync -- "copies what is missing" --> mirror
    prom -. "scrapes :8081" .-> main
    prom -. "scrapes :8445" .-> backup
```

| | Main | Backup |
|---|---|---|
| Runs on | OpenShift, namespace `quay-virtual-repos` | mirror registry host, systemd + podman |
| Deploy files | `deploy/cluster/` (Kustomize base, overlays, components) | `deploy/mirror-registry/` |
| Upstream | cluster registry (Quay operator) | mirror registry |
| TLS | Route (edge) | the proxy itself, with the host certificate |
| Config change | edit the overlay's `config.json`, `oc apply -k` | edit `/etc/quay-virtual-repos/config.json` |

A node tries the main instance first. If it answers with an error (cluster
registry down, proxy pods not ready, image not there), the node tries the
backup by itself. The backup does not depend on the cluster at all, which
matters because the cluster registry's own images are pulled through this
path.

**Keep the two `config.json` files in step**: same virtual names, same org
names. The sync job keeps the *images* aligned; the config files are yours.

A single instance in front of a single registry also works. The second
instance and the sync job are there for resilience.

## How a pull is served

```mermaid
sequenceDiagram
    autonumber
    participant N as Node (CRI-O)
    participant P as quay-virtual-repos
    participant Q as Quay
    participant S as Object storage

    N->>P: GET /v2/
    P-->>N: 401, WWW-Authenticate: Basic
    N->>P: GET /v2/redhat-operators/app/manifests/sha256:abc (Basic login)
    Note over P: redhat-operators = [org-new, org-old]
    P->>Q: GET /v2/auth, scope org-new/app:pull (the node's login)
    Q-->>P: token
    P->>Q: GET /v2/org-new/app/manifests/sha256:abc
    Q-->>P: 404
    P->>Q: token for org-old/app, then GET the manifest
    Q-->>P: 200 manifest
    P-->>N: 200 manifest (unchanged)
    Note over P: remembers that sha256:abc lives in org-old
    N->>P: GET /v2/redhat-operators/app/blobs/sha256:layer
    P->>Q: GET /v2/org-old/app/blobs/sha256:layer
    Q-->>P: 302 to storage
    P->>S: GET layer (no Quay token sent)
    S-->>P: bytes
    P-->>N: bytes, streamed
```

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

```mermaid
flowchart TD
    A[Node needs an image by digest] --> B{Main instance answers 200?}
    B -- yes --> Z[Pulled through main]
    B -- "404, 502, 503<br/>or no answer" --> C{Backup instance answers 200?}
    C -- yes --> Y[Pulled through backup]
    C -- no --> D{Third mirror listed<br/>and has it?}
    D -- yes --> X[Pulled from the third mirror]
    D -- no --> E[Source registry, or the pull fails]
```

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

```mermaid
flowchart LR
    client([client]) --> reg["registry port :8080<br/>internal/oci"]
    reg --> cfg["config store<br/>internal/config<br/>hot reload every 10s"]
    reg --> tok["token source<br/>shared requests, short cache,<br/>10s negative cache"]
    reg --> loc["digest location cache"]
    reg --> up([upstream registry])
    reg --> met["metrics<br/>internal/metrics"]
    admin["admin port :8081<br/>/metrics /healthz /readyz"] --> met
    admin --> up
```

| Package | Role |
|---|---|
| `cmd/quay-virtual-repos` | flags, HTTP servers, TLS with certificate reload, graceful shutdown |
| `cmd/quay-virtual-repos-sync` | sync job: flags, report, exit codes |
| `internal/config` | config file parsing, validation and hot reload |
| `internal/oci` | registry handler: lookup order, token exchange, redirects, streaming |
| `internal/regsync` | registry compare and copy planning; runs skopeo |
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
- The sync job does not create orgs and does not delete anything.
