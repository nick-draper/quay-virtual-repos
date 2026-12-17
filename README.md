# quay-virtual-repos 1.0.0

A read-only, JFrog-style **virtual repository** in front of Red Hat Quay, plus
a job that keeps a main and a backup registry in sync.

Quay has no virtual repos. `quay-virtual-repos` exposes one namespace (for
example `redhat-operators`) and resolves every pull against an ordered list of
real Quay orgs (for example `pipelines-1-20`, then `pipelines-1-19`). So:

- **One Quay org per operator version; retiring a version is deleting its org.**
- **The IDMS never changes for a new version**, so version changes never
  cause a MachineConfig rollout or node drain.

## Production layout: two instances, two registries

One instance fronts exactly one registry. Production runs two instances of the
same image, and the IDMS lists both. An existing registry can stay as an optional third mirror while you migrate:

```
                      ┌─ 1st mirror ─▶ MAIN instance (3 pods, Route)          ──▶ cluster registry
CRI-O on the nodes ───┤                registry.apps.example.com     (Quay operator)
(IDMS, version-free)   │
                      └─ 2nd mirror ─▶ BACKUP instance (podman, RHEL 8 host)   ──▶ mirror registry
                                       mirror.example.com:8444          (same host, :8443)

quay-virtual-repos-sync (CronJob, weekly): cluster registry ──copies what is missing──▶ mirror registry
```

| | Main | Backup |
|---|---|---|
| Runs on | OpenShift, namespace `quay-virtual-repos` | mirror registry host, systemd + podman |
| Deploy files | `deploy/cluster/` | `deploy/mirror-registry/` |
| Upstream | cluster registry (Quay operator) | mirror registry |
| TLS | Route (edge) | the proxy itself, with the host certificate |
| Config change | edit `config.json`, `oc apply -k` | edit `/etc/quay-virtual-repos/config.json` |

A node tries the main instance first. If it answers with an error (cluster
registry down, proxy pods not ready, image not there), the node tries the
backup by itself. The backup does not depend on the cluster at all, which
matters because the cluster registry's own images are pulled through this path.

**Keep the two `config.json` files in step**: same virtual names, same org
names. The sync job keeps the *images* aligned; the config files are yours.

## How it works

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

Answers when things go wrong (each lets the node move to its next mirror):

| Situation | Answer |
|---|---|
| No org has the content | 404 |
| Registry unreachable or erroring | 502 |
| A **tag** lookup where an earlier org errored | 502 (never an older org's copy of that tag) |
| A **digest** lookup where an earlier org errored | served from a later org that has it |
| Every token request refused (bad credentials) | 401 |
| More than `max-in-flight` requests at once | 503 with `Retry-After` |
| Layer stream with no bytes moving for 2 minutes | connection closed |

It uses only the Go standard library, so `go build` needs no module downloads
in a disconnected environment.

## Configuration

`config.json` (ConfigMap `quay-virtual-repos-config` on the cluster,
`/etc/quay-virtual-repos/config.json` on the mirror registry host):

| Field | Meaning |
|---|---|
| `upstream` | Registry base URL, `https://host[:port]` |
| `virtualRepos` | Virtual namespace → ordered list of Quay orgs. Longest prefix wins. |
| `streamBlobs` | `true`: proxy streams layers. `false`: relay redirects to external object storage. |
| `allowAnonymous` | Let clients pull without credentials; the proxy then uses `QUAY_VREPOS_QUAY_USERNAME`/`_PASSWORD`. |

The file is **hot-reloaded** (polled every 10s). A broken file is logged once,
counted in `quay_virtual_repos_config_reload_failures_total`, and ignored: the last
good config keeps serving. Check a file before rolling it out:

```bash
quay-virtual-repos --check-config --config config.json
```

| Flag | Environment | Default | |
|---|---|---|---|
| `--listen` | `QUAY_VREPOS_LISTEN` | `:8080` | registry port (clients) |
| `--admin-listen` | `QUAY_VREPOS_ADMIN_LISTEN` | `:8081` | `/metrics`, `/healthz`, `/readyz`; never put this on a Route |
| `--config` | `QUAY_VREPOS_CONFIG` | `/etc/quay-virtual-repos/config.json` | |
| `--tls-cert`, `--tls-key` | `QUAY_VREPOS_TLS_CERT`, `_TLS_KEY` | none | serve HTTPS directly; a renewed file is picked up within a minute |
| `--ca-file` | `QUAY_VREPOS_CA_FILE` | none | extra CAs for the upstream |
| `--max-in-flight` | `QUAY_VREPOS_MAX_IN_FLIGHT` | `1024` | concurrent registry requests before 503 |
| `--stream-idle-timeout` | `QUAY_VREPOS_STREAM_IDLE_TIMEOUT` | `2m` | |
| `--drain-delay` | `QUAY_VREPOS_DRAIN_DELAY` | `5s` | not-ready time before listeners close on SIGTERM |
| `--shutdown-grace` | `QUAY_VREPOS_SHUTDOWN_GRACE` | `100s` | wait for running downloads on SIGTERM |
| `--log-level` | `QUAY_VREPOS_LOG_LEVEL` | `info` | `debug` also logs every layer |
| `--check-config`, `--version` | | | validate files and exit; print version |

`/readyz` asks the upstream registry every time, so "ready" means the registry
answers now.

## Registry sync (`quay-virtual-repos-sync`)

Compares two registries and copies what the destination is missing, with
`skopeo copy --all --preserve-digests`, so digests are identical on both and a
node can pull the same image from either. It is in the tools image and runs as
the `quay-virtual-repos-sync` CronJob (`deploy/sync/`).

- **Scope**: every org named in the proxy's `config.json` (`--vrepo-config`),
  plus `--namespaces`. Add a version to the proxy config and the next run
  copies it to the backup.
- **One-way by default**: the cluster registry is the source, the mirror
  registry the destination. Missing tags are copied.
- **Adds only, never replaces.** A tag that exists on both but points at
  different images is logged as a `tag mismatch` warning with both digests and
  left alone; the run then exits 3, so the job shows Failed and the
  `RegistrySyncFailed` alert fires. (`--overwrite-changed` exists for a
  deliberate manual repair; the CronJob does not set it.)
- **Never deletes.** Tags only on the destination are logged as `extra`.
- **`--two-way`**: also copies destination-only images back to the source.
  A tag that differs is a `conflict`: reported, never overwritten.
- **`--mode compare`**: report only. Exit code 2 when the registries differ.
- Exit codes: `0` in sync, `1` run failed, `2` compare found differences,
  `3` sync left differences (failed copies or tag mismatches).
- Tags that are a 64-character hex digest (this project's convention for
  untagged images) are matched by name, with no manifest requests.
- Repository discovery uses the registry catalog (`/v2/_catalog`). If a
  registry does not offer one to the sync user, give `--repos-file`.
- Orgs are not created: create a new version's org on **both** registries.

```bash
# what would be copied, without copying
quay-virtual-repos-sync --mode compare --source https://main --dest https://backup:8443 \
  --vrepo-config config.json --report report.json
```

Credentials come from `SYNC_SOURCE_USERNAME`, `SYNC_SOURCE_PASSWORD`,
`SYNC_DEST_USERNAME`, `SYNC_DEST_PASSWORD`. The source user needs read on
every synced org; the destination user needs write and repository-create.

## Build

Every image and toolchain is pinned to a specific version; nothing uses `latest`.

| Component | Pinned to | Where |
|---|---|---|
| Base image registry | `registry.access.redhat.com/ubi9` (in a disconnected environment pass `--build-arg BASE_REGISTRY=<your registry>/ubi9`) | `ARG BASE_REGISTRY` in `Containerfile` |
| Builder image | `ubi9/go-toolset:1.27.4-1797222830` | `ARG GO_TOOLSET_TAG` in `Containerfile` |
| Runtime image | `ubi9/ubi-minimal:9.9-1797315903` | `ARG UBI_MINIMAL_TAG` in `Containerfile` |
| Tools image base | `ubi9/skopeo:9.9-1797341472` | `ARG SKOPEO_TAG` in `Containerfile` |
| Go toolchain | `go1.27.4` (`GOTOOLCHAIN=local`, never downloads) | `toolchain` line in `go.mod` |
| Release version | `1.0.0` | `ARG APP_VERSION` in `Containerfile`; `images:` in the two `kustomization.yaml`; `IMAGE` in `deploy/mirror-registry/quay-virtual-repos.env` |

| Image | Build target | Contents | Use |
|---|---|---|---|
| `quay-virtual-repos:1.0.0` | default (last stage) | proxy on `ubi-minimal` | both proxy instances |
| `quay-virtual-repos-tools:1.0.0` | `--target tools` | proxy, `quay-virtual-repos-sync`, `skopeo`, `vrepo-smoke` | sync CronJob, tools pod |

On the connected build server (`go vet` and all tests run inside the build, so
a failing test stops it):

```bash
./scripts/check-base-tags.sh          # pinned vs newest tags; bump the ARGs if newer
podman build --platform linux/amd64 \
  -t mirror.example.com:8443/platform/quay-virtual-repos:1.0.0 -f Containerfile .
podman build --platform linux/amd64 --target tools \
  -t mirror.example.com:8443/platform/quay-virtual-repos-tools:1.0.0 -f Containerfile .
podman run --rm mirror.example.com:8443/platform/quay-virtual-repos:1.0.0 --version   # 1.0.0
```

For a disconnected environment, export the two images (`podman save --format
oci-archive`), carry them across with their `sha256sum`, and `skopeo copy` them
into your registry. Step-by-step commands for the backup instance are in
`docs/backup-instance-manual-setup.md`.

## Layout

```
cmd/quay-virtual-repos/   proxy: flags, HTTP servers, TLS, graceful shutdown
cmd/quay-virtual-repos-sync/   sync job: flags, report, exit codes
internal/config/           config file parsing, validation and hot reload
internal/oci/              registry (v2) handler: lookup order, token exchange, streaming
internal/regsync/          registry compare and copy planning; skopeo runner
internal/metrics/          Prometheus text exporter (stdlib only)
deploy/cluster/            MAIN instance: Kustomize (Deployment, Service, Route, PDB, HPA, NetworkPolicy)
deploy/mirror-registry/    BACKUP instance: systemd unit, env file, config, install.sh (RHEL 8, podman 4.0)
deploy/sync/               quay-virtual-repos-sync CronJob
deploy/idms/               IDMS listing both instances by version-free paths
deploy/monitoring/         ServiceMonitor and alert rules (needs user workload monitoring)
deploy/monitoring/backup/  scrape the backup instance from the cluster (Service + Endpoints + ServiceMonitor)
deploy/monitoring/perses/  Perses datasource and dashboard (v1alpha1 and v1alpha2 variants)
deploy/tools/              throwaway tools pod
scripts/                   check-base-tags.sh, Quay team and permission setup through the API
docs/                      manual setup of the backup instance
test/                      functional smoke test, k6 load test, pull-storm Job
```

Manifests use a `---` header, a `...` footer and are named
`<metadata.name>-<kind>.yaml`.

```bash
go vet ./... && go test -race ./...
go list -deps -f '{{if not .Standard}}{{.ImportPath}}{{end}}' ./...   # only this repo's packages
```

## Version lifecycle (example: Pipelines 1.19 → 1.20)

| Step | Action | Nodes touched? |
|---|---|---|
| 1. Mirror | Create org `pipelines-1-20` on **both** registries with the read team, then `oc-mirror` 1.20 into the cluster registry | No |
| 2. Publish | Add `"pipelines-1-20"` to the **front** of the list in **both** `config.json` files | No |
| 3. Sync | Run the sync job by hand (the schedule is weekly); check its summary shows `failed: 0` | No |
| 4. Upgrade | CatalogSource → the 1.20 catalog (point it directly at a registry tag), Subscription → `pipelines-1.20`, approve the InstallPlan | No |
| 5. Retire (soft) | Remove `"pipelines-1-19"` from both `config.json` files. Reversible. | No |
| 6. Soak | Restart operator pods, run a PipelineRun, watch the metric below and pull events | No |
| 7. Delete | Delete the org `pipelines-1-19` on both registries | No |

Is 1.19 still in use? Before step 5:

```promql
sum by (org) (increase(quay_virtual_repos_upstream_total{virtual="redhat-operators",result="hit"}[7d]))
```

## Call log

Every call to the registry port writes one JSON line named `request`
(`oc logs deploy/quay-virtual-repos`, or `journalctl -u quay-virtual-repos`
on the mirror registry host):

```json
{"level":"INFO","msg":"request","proxy":"main","kind":"manifest","result":"not_found","status":404,
 "method":"GET","virtual":"redhat-operators","repo":"rhel9/postgresql-15","ref":"sha256:...",
 "tried":1,"bytes":0,"ms":41,"client":"10.128.2.1","agent":"cri-o/1.33"}
```

| Field | Meaning |
|---|---|
| `proxy` | which instance wrote the line: `main` (registry.apps, first IDMS mirror) or `backup` (mirror registry host, second IDMS mirror). Set with `--instance-name` |
| `kind` | `manifest`, `blob`, `tags`, `ping`, `other` |
| `result` | `hit`, `not_found`, `auth`, `upstream_error`, `shed`, `read_only`, `bad_request`, `aborted` |
| `org` | the Quay org that served a hit |
| `tried` | how many orgs were asked |
| `bytes`, `ms` | body bytes sent and time to the last byte |

A fallback shows as a `not_found` or `upstream_error` manifest line on `main`
followed by a `hit` for the same `repo` and `ref` on `backup`. When the main
instance is unreachable there is no line on `main` at all; any manifest line
on `backup` means a node fell back.

The proxy sees single requests, not whole pulls. An image pull is one or two
manifest requests and then its layers in parallel, so "pull time" is read as
manifest time (health of the lookup) and layer time and throughput (transfer).

## Dashboard (Perses)

`deploy/monitoring/perses/` has a `PersesDatasource` (Thanos Querier) and a
`PersesDashboard` with eleven panels: lookups by mirror, fallback share, images
the main registry did not have, lookups that fell through to the third mirror, outcomes, manifest and layer p50/p95,
throughput, in-flight, errors, hits by org. It needs the Cluster Observability
Operator with Perses enabled. Apply the dashboard variant that matches
`oc api-resources --api-group=perses.dev`. The backup only appears on it once
`deploy/monitoring/backup/` is applied. These manifests have not been run on
a cluster yet.

## Metrics (admin port)

Every series carries `proxy="<instance name>"`.


| Metric | Use |
|---|---|
| `quay_virtual_repos_results_total{virtual,kind,result}` | outcome of every client call: hit, not_found, auth, upstream_error, shed, read_only, bad_request, aborted |
| `quay_virtual_repos_upstream_total{virtual,org,kind,result}` | which org served each pull; `result` is hit, miss, auth_denied or error |
| `quay_virtual_repos_requests_total{kind,code}` | client responses by status |
| `quay_virtual_repos_request_duration_seconds{kind}` | histogram, including streamed layers |
| `quay_virtual_repos_in_flight_requests`, `quay_virtual_repos_response_bytes_total` | load |
| `quay_virtual_repos_aborted_total{kind}` | responses cut off mid-body |
| `quay_virtual_repos_events_total{event}` | `shed`, `token_retry` |
| `quay_virtual_repos_config_reload_failures_total`, `..._last_reload_success_timestamp_seconds` | config health |
| `quay_virtual_repos_build_info{version}` | running version |

## Limits

- Read-only. Mirror into the real orgs with oc-mirror.
- One upstream registry per instance (by design: run one instance per registry).
- `_catalog` isn't supported. Referrers return the first org's answer; they aren't merged.
- The sync job does not create orgs and does not delete anything.

## Things to know before you deploy

- **`podman login` to the proxy accepts any username and password.** The proxy
  only checks that a login was sent; Quay checks it on the first real pull.
  Prove a login against the registry behind the proxy first, then use the same
  one for the proxy host in the pull secret.
- A pull secret is matched on host and port, so the proxy and the registry
  behind it are separate entries even on the same host.
- The login a node uses must be able to read every org listed in
  `config.json`. Quay answers "not found" for an org the login cannot read,
  so a missing permission looks like a missing image.
  `scripts/quay-all-orgs-setup.sh` creates a `readers` and a `writers` team
  with default permissions in each org through the Quay API.
- All workloads set both the pod-level and the container-level
  `securityContext` (`runAsNonRoot`, `seccompProfile: RuntimeDefault`). On
  OpenShift a pod created directly by a cluster admin can be matched to an SCC
  that fills an empty pod-level seccomp field with `Unconfined`, which then
  violates the baseline Pod Security profile.
- IDMS changes on OpenShift 4.20: adding a source or adding mirrors to a
  source does not drain nodes; removing or changing one does. Choose the
  proxy host names once.

## Status

This is an independent project. It is not affiliated with, endorsed by or
supported by Red Hat. Red Hat and Quay are trademarks of Red Hat, Inc.

Version 1.0.0. The unit suite runs with the race detector. The backup
instance (systemd + podman on RHEL 8.6, podman 4.0.2) has run against Quay
3.12 with cluster nodes pulling through it. The cluster deployment, the sync
job, the Perses dashboard and the scrape of the backup instance have been
syntax-checked but not yet run on a live cluster. Treat those as untested.

## Testing

| Level | What | How |
|---|---|---|
| Unit | Lookup order, auth, redirects, tags, read-only, hot reload, the 1.0.0 regression cases, sync planning | `go test -race ./...` (also run inside every image build) |
| Functional | A deployed instance against its real registry | `test/functional/smoke.sh`, or `vrepo-smoke` in the tools pod |
| Load | Request latency and throughput, proxy compared with direct Quay | `test/load/pull.js` with k6 v2.4.0 |
| Pull storm | Cold image pulls across nodes through the IDMS | `test/load/pull-storm-job.yaml` (set parallelism to your worker count) |

## Changes in 1.0.0

Fixes (each has a regression test in `internal/oci/v1_test.go`):

- A 5xx from the registry on the proxy's first request was cached forever as
  "no login needed"; every image then looked missing until the pod restarted.
- `/readyz` stayed "ready" forever after one success. It now asks every time.
- A tag could silently resolve to an older org when the newer org errored.
  The merged tag list could silently omit an org.
- The process exited as soon as shutdown started, cutting running downloads.
- `HEAD` on a blob failed with 502 against real object storage.
- The Quay token was sent to Quay's storage-proxy URL (`FEATURE_PROXY_STORAGE`).
- A token rejected by Quay made the image look missing; it is now refreshed once.
- `/metrics` and `/readyz` were reachable through the public Route.
- Bad config fields that were accepted: non-URL upstreams, invalid or duplicate org names.

Added: token request sharing and short negative caching, digest location
cache, in-flight limit, stream idle timeout, native TLS with certificate
reload, admin port, `--check-config`, version stamping, latency/abort/in-flight
metrics, alert rules, NetworkPolicy, HPA, the mirror registry deployment, and
`quay-virtual-repos-sync`.
