# Architecture

`quay-virtual-repos` is a reverse proxy for the container registry API (OCI
distribution, `/v2/`). It is read-only, keeps no images, and passes each
client's own login through to the registry behind it. Its one job is to make
several real Quay organisations look like one repository path.

- [The problem it solves](#the-problem-it-solves)
- [Where it runs](#where-it-runs)
- [How a pull is served](#how-a-pull-is-served)
- [What happens when something fails](#what-happens-when-something-fails)
- [Inside the process](#inside-the-process)
- [Design decisions](#design-decisions)
- [Limits](#limits)

## The problem it solves

On a disconnected OpenShift cluster, nodes find mirrored images through mirror
sets: an ImageDigestMirrorSet (IDMS) for pulls by digest and an
ImageTagMirrorSet (ITMS) for pulls by tag. The proxy serves both. Operator
images are pulled by digest, so the rest of this guide speaks of the IDMS.

If each operator version is mirrored into its own Quay org, the IDMS has to name that org, so every new version means an IDMS
change, and removing or changing an IDMS line makes the Machine Config
Operator drain every node.

Other registries solve this with a *virtual repository*: one stable name that
resolves against an ordered list of real repositories. Quay has no such
feature. This proxy adds it in front of Quay:

![Without the proxy every version changes the IDMS; with it the IDMS never changes](diagrams/problem.svg)

With the proxy in front:

- **One Quay org per operator version.** Retiring a version is deleting its
  org.
- **The mirror sets never change for a new version.** Versions are an ordered list
  in the proxy's config file, which is reloaded without a restart.

## Where it runs

One instance fronts exactly one registry. It is the same image either way:

![The proxy on OpenShift, between the nodes and the cluster Quay](diagrams/layout.svg)

| | On OpenShift | On a podman host |
|---|---|---|
| Runs as | a Deployment in namespace `quay-virtual-repos` | a systemd service that runs one container |
| Deploy files | `deploy/cluster/` (Kustomize base, overlays, components) | `deploy/podman-host/` |
| Upstream | the cluster's Quay | the Quay on that host |
| TLS | Route (edge) | the proxy itself, with the host certificate |
| Config change | edit the overlay's `config.json`, `oc apply -k` | edit `/etc/quay-virtual-repos/config.json` |

### More than one instance

![Two instances in front of two registries, as the first and second mirror](diagrams/instances.svg)

Nothing stops you running a second instance in front of a second registry and
listing both in the IDMS. The instances do not know about each other: the
node walks its mirror list and tries the next one when the first errors or
does not have the image. Give each instance the same virtual names, and its
own `--instance-name` so logs and metrics tell them apart.

## How a pull is served

![Sequence of requests for one image pull](diagrams/pull-sequence.svg)

1. Clients ping `/v2/` and get a Basic challenge, so CRI-O sends its pull
   secret credentials on every request. A ping that carries a login, as
   `podman login` sends, is checked with Quay.
2. For each candidate repo, the proxy exchanges the client's own credentials
   at Quay's `/v2/auth` for a pull token scoped to that repo. Quay stays the
   authority on who can pull what. Tokens are cached briefly, keyed by a hash
   of the credentials and scope. Concurrent requests for the same token share
   one request to Quay. A login that Quay refuses is remembered for 10
   seconds for everything it asks for: a wrong password costs one request to
   Quay, comes back as 401, and a node with a bad pull secret cannot hammer
   Quay's login. When Quay answers 429, the proxy waits and asks again, up to
   four times, unless the login is known to be refused or Quay asks for a
   wait of more than three seconds.
3. **Manifests and referrers**: candidates are tried in order and the first
   hit is returned as-is. A tag that exists in several orgs resolves to the
   first org listed, so list newest first.
4. **Blobs**: with `streamBlobs: true`, the proxy follows Quay's storage
   redirect itself and streams the layer. Use it when nodes cannot reach or
   log in to the registry's storage directly. With `false`, a redirect to
   external object storage is handed to the client instead. The Quay token is
   only ever sent to Quay's `/v2/` API.
5. **Tags list**: merged across all candidate orgs.
6. Pushes, deletes, uploads and `_catalog` are rejected; the proxy is read-only.

## What happens when something fails

Every failure answer is one a node treats as "try the next mirror". The
longest wait is a stalled layer stream, which is cut after 2 minutes.

![A node moves to the next mirror on any error](diagrams/failover.svg)

| Situation | Answer |
|---|---|
| No org has the content | 404 |
| Registry unreachable or erroring | 502 |
| Registry unreachable (no answer at all) | 502 after the first org. The other orgs are the same registry, so they are not asked |
| A tag list that cannot be read to its end | 502 (never a part of the list) |
| A **tag** lookup where an earlier org errored | 502 (never an older org's copy of that tag) |
| A **digest** lookup where an earlier org answered with an error | served from a later org that has it |
| Every token request refused (bad credentials) | 401 |
| More than `max-in-flight` requests at once | 503 with `Retry-After` |
| Layer stream with no bytes moving for 2 minutes | connection closed |

On the cluster, `/readyz` asks the registry every time. When the registry is
down all pods go not-ready, the Route answers 503 at once, and nodes move on
to their next mirror without waiting for timeouts.

## Inside the process

![Components inside the proxy process](diagrams/internals.svg)

| Package | Role |
|---|---|
| `cmd/quay-virtual-repos` | flags and environment variables |
| `internal/server` | HTTP servers, TLS with certificate reload, graceful shutdown, `--check-config` |
| `internal/config` | config file parsing, validation and hot reload |
| `internal/oci` | registry handler: lookup order, token exchange, redirects, streaming |
| `internal/metrics` | Prometheus text exporter |

## Design decisions

| Decision | Why |
|---|---|
| Standard library only | `go build` needs no module downloads, so the image builds in a disconnected environment; nothing third-party to track for vulnerabilities |
| No image cache, no storage | Nothing to size, back up or invalidate; Quay stays the only copy of the data. The proxy holds a few megabytes of tokens and digest locations |
| Login pass-through | Quay stays the authority on who can pull what. The proxy has no credentials of its own unless you turn on `allowAnonymous` |
| Read-only | A node's pull secret can never be used to change registry content through this path |
| One upstream per instance | The proxy passes the client's login to one registry and holds none of its own. A second registry gets its own instance, and the node's mirror list chooses between them |
| Tag lookups stop at the first error | Serving an older org's copy of a tag when the newer org is briefly failing would silently run the wrong version |
| Separate admin port | `/metrics` and `/readyz` have no login, so they must never be reachable through the public Route. `/healthz` says only that the process is up and is on both ports |

## Limits

- Read-only. Mirror into the real orgs with oc-mirror.
- One upstream registry per instance (by design: run one instance per registry).
- The token endpoint that Quay names in its `/v2/` challenge is trusted with
  the client's login, as every registry client trusts it. The proxy refuses
  one that steps down from https to http.
- `_catalog` isn't supported. Referrers return the first org's answer; they aren't merged.
- It does not copy images between registries. That is [quay-registry-sync](https://github.com/nick-draper/quay-registry-sync).
