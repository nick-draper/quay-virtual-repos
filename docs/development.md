# Development

## Layout

```
cmd/quay-virtual-repos/   proxy: flags and environment variables
internal/server/           HTTP servers, TLS with certificate reload, graceful shutdown
internal/config/           config file parsing, validation and hot reload
internal/oci/              registry (v2) handler: lookup order, token exchange, streaming
internal/metrics/          Prometheus text exporter (stdlib only)
deploy/cluster/base/       on OpenShift: Deployment, Service, Route, PDB, HPA, NetworkPolicy
deploy/cluster/components/ opt-in parts: monitoring (ServiceMonitor, alert rules)
deploy/cluster/overlays/   main (proxy + monitoring) and dev (proxy only, two pods): your values go here
deploy/podman-host/        on a RHEL host: systemd unit, env file, config, install.sh (RHEL 8, podman 4.0)
deploy/idms/               IDMS and ITMS examples with version-free paths
deploy/monitoring/perses/  Perses datasource and dashboard (v1alpha1 and v1alpha2 variants)
deploy/smoke-test/         throwaway pod for the smoke test
build/                     Containerfile (proxy and tools images), check-base-tags.sh
deploy/quay-setup/         Quay team and permission setup through the API
docs/                      architecture, install, operations and reference guides, example configs
.github/                   CI and release workflows, templates, CONTRIBUTING, SECURITY, CODE_OF_CONDUCT
test/                      check-manifests.sh, end-to-end test, functional smoke test, k6 load test, pull-storm Job
```


## Everyday tasks

```bash
make help         # list every task
make build        # the binary into ./bin
make test         # unit tests with the race detector
make cover        # the same with a coverage report (coverage.html)
make lint         # gofmt, vet, standard-library check, shellcheck, manifests
make e2e          # a real registry + real skopeo through the proxy
make check        # lint + test + e2e: what CI runs, minus the image build
make image        # proxy image;  make image-tools  for the tools image
make dist         # static release binaries and SHA256SUMS into ./dist
make diagrams     # redraw docs/diagrams/*.svg from docs/diagrams/diagrams.py
```

## Diagrams

The diagrams are SVG files in `docs/diagrams/`, drawn by one standard-library
Python script so they share a single look. To change a diagram, edit its
function in `docs/diagrams/diagrams.py`, run `make diagrams`, and commit the
script and the SVG together.

The script checks its own layout: it fails when cards overlap, a label sits on
a card or an arrowhead, a connector runs through a card, or text does not fit
its card.

## Testing

| Level | What it proves | How |
|---|---|---|
| Unit | Lookup order, token exchange against a fake Quay, redirects, tag merging, read-only, hot reload, the 1.0.0 regression cases, the metrics exporter | `make test` (also run inside every image build) |
| End to end | The real binary in front of a real registry, pulled with real skopeo; hot reload | `make e2e` ([`test/e2e/e2e.sh`](../test/e2e/e2e.sh)) |
| Image | Both built images, run read-only with every capability dropped and an arbitrary user id: version, licence files, health, pulls and a refused push through the proxy container, hot reload, clean stop | `make image image-tools image-test` ([`test/image/image-test.sh`](../test/image/image-test.sh)) |
| Functional | A **deployed** instance against its real Quay, including logins | [`test/functional/smoke.sh`](../test/functional/smoke.sh), or `vrepo-smoke` in the tools pod |
| Load | Request latency and throughput, proxy compared with direct Quay | `test/load/pull.js` with k6 v2.4.0 |
| Pull storm | Cold image pulls across nodes through the IDMS | `test/load/vrepo-pull-storm-job.yaml` (set parallelism to your worker count) |

The end-to-end test uses a plain registry with no login, so Quay's token
login is covered by the unit tests and the functional test, not by `make e2e`.

CI (`.github/workflows/ci.yml`) runs lint, unit tests with coverage (the
total is shown in the job summary and must stay above a floor), the
end-to-end test, an image build and the image test on every pull request.
`.github/workflows/vulncheck.yml` runs `make vulncheck` (govulncheck) on every
pull request and once a week.

## Rules

Manifests hold one object per file, with a `---` header and a `...` footer.

Under `deploy/cluster`, every file sits at one predictable path:

```
<root>/<section>/<group>/<kind>/<kind>-<name>.yaml

root      base/, overlays/<env>/ or components/<name>/, each with a kustomization.yaml
section   the kustomization field that lists the file: resources, patches, generators
group     cluster, workload, network, security, observability ...
kind      the kind in kebab case: deployment, network-policy, cron-job
```

For example `base/resources/workload/deployment/deployment-quay-virtual-repos.yaml`
and `overlays/main/patches/network/route/route-quay-virtual-repos.yaml`.
Manifests outside `deploy/cluster` (applied one by one with `oc apply -f`) are
named `<metadata.name>-<kind>.yaml`. `make manifests` checks all of this.

The Go code imports only the standard library (`make deps-check`). Images,
tools and actions are pinned; nothing uses `latest`.

## Build

| Component | Pinned to | Where |
|---|---|---|
| Base image registry | `registry.access.redhat.com/ubi9` (in a disconnected environment pass `--build-arg BASE_REGISTRY=<your registry>/ubi9`) | `ARG BASE_REGISTRY` in `build/Containerfile` |
| Builder image | `ubi9/go-toolset:1.27.5-1798007849` | `ARG GO_TOOLSET_TAG` in `build/Containerfile` |
| Runtime image | `ubi9/ubi-minimal:9.9-1798010985` | `ARG UBI_MINIMAL_TAG` in `build/Containerfile` |
| Tools image base | `ubi9/skopeo:9.9-1797957347` | `ARG SKOPEO_TAG` in `build/Containerfile` |
| Go toolchain | `go1.27.5` for the tests and the release binaries. The images use the Go version of the builder image (`GOTOOLCHAIN=local`, never downloads), so keep the two in step | `toolchain` line in `go.mod` |
| Release version | `1.1.0` | `ARG APP_VERSION` in `build/Containerfile`; `images:` in the `kustomization.yaml` files under `deploy/cluster`; `IMAGE` in `deploy/podman-host/quay-virtual-repos.env` |

| Image | Build target | Contents | Use |
|---|---|---|---|
| `quay-virtual-repos:1.1.0` | default (last stage) | proxy on `ubi-minimal` | the proxy |
| `quay-virtual-repos-tools:1.1.0` | `--target tools` | proxy, `skopeo`, `vrepo-smoke` | tools pod |

Build on the connected build server. `go vet` and all tests run inside the
build, so a failing test stops it:

```bash
./build/check-base-tags.sh          # pinned vs newest tags; bump the ARGs if newer
podman build --platform linux/amd64 \
  -t mirror.example.com:8443/platform/quay-virtual-repos:1.1.0 -f build/Containerfile .
podman build --platform linux/amd64 --target tools \
  -t mirror.example.com:8443/platform/quay-virtual-repos-tools:1.1.0 -f build/Containerfile .
podman run --rm mirror.example.com:8443/platform/quay-virtual-repos:1.1.0 --version   # 1.1.0
```

For a disconnected environment, export the two images (`podman save --format
oci-archive`), carry them across with their `sha256sum`, and `skopeo copy` them
into your registry. Step-by-step commands for a podman host are in
`docs/podman-host-manual-setup.md`.
