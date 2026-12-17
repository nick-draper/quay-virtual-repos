# Development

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
scripts/                   check-base-tags.sh, check-manifests.sh, Quay team and permission setup through the API
docs/                      architecture, install, operations and reference guides
examples/                  sample configs, a Kustomize overlay, a minimal IDMS
.github/                   CI and release workflows, issue and pull request templates
test/                      end-to-end test, functional smoke test, k6 load test, pull-storm Job
```


## Everyday tasks

```bash
make help         # list every task
make build        # both binaries into ./bin
make test         # unit tests with the race detector
make cover        # the same with a coverage report (coverage.html)
make lint         # gofmt, vet, standard-library check, shellcheck, manifests
make e2e          # real registries + skopeo through the proxy, and the sync job
make check        # lint + test + e2e: what CI runs, minus the image build
make image        # proxy image;  make image-tools  for the tools image
make dist         # static release binaries and SHA256SUMS into ./dist
```

## Testing

| Level | What it proves | How |
|---|---|---|
| Unit | Lookup order, token exchange against a fake Quay, redirects, tag merging, read-only, hot reload, the 1.0.0 regression cases, sync planning | `make test` (also run inside every image build) |
| End to end | The real binary in front of a real registry, pulled with real skopeo; hot reload; the sync job including a tag mismatch | `make e2e` ([`test/e2e/e2e.sh`](../test/e2e/e2e.sh)) |
| Functional | A **deployed** instance against its real Quay, including logins | [`test/functional/smoke.sh`](../test/functional/smoke.sh), or `vrepo-smoke` in the tools pod |
| Load | Request latency and throughput, proxy compared with direct Quay | `test/load/pull.js` with k6 v2.4.0 |
| Pull storm | Cold image pulls across nodes through the IDMS | `test/load/vrepo-pull-storm-job.yaml` (set parallelism to your worker count) |

The end-to-end test uses a plain registry with no login, so Quay's token
login is covered by the unit tests and the functional test, not by `make e2e`.

CI (`.github/workflows/ci.yml`) runs lint, unit tests with coverage (the
total is shown in the job summary and must stay above a floor), the
end-to-end test and an image build on every pull request.

## Rules

Manifests use a `---` header, a `...` footer and are named
`<metadata.name>-<kind>.yaml`.


The Go code imports only the standard library (`make deps-check`). Images,
tools and actions are pinned; nothing uses `latest`.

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
