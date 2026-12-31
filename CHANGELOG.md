# Changelog

All notable changes to this project are recorded here. The format follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/) and the project uses
[Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

### Fixed

- When the registry cannot be reached at all, a pull by digest and a tag
  listing give up after the first org and answer 502. They asked every org
  of the virtual repository first. The orgs are the same registry, so each
  further try only made the client wait again, by up to a full timeout,
  before it could use its next mirror. An org that answers with an error
  status is still skipped for a digest, as before.
- A tag list's next-page link that cannot be followed makes the listing
  answer 502. The link was left out, which cut the merged tag list short
  and still answered 200.

## [1.1.0] - 2026-12-24

First release published as images and binaries.

### Added

- `passThrough` config setting (default `false`): a name that matches no
  virtual repo is fetched from the same path in the registry, so one host
  name serves virtual repos and plain orgs. Metrics and logs show these
  requests with `virtual=""`.
- The proxy waits and asks again when the registry answers 429 Too Many
  Requests: up to four more attempts over about four seconds. A
  `Retry-After` of up to three seconds is honoured; a longer one is not
  waited for, and the refusal goes back at once so the client can move to
  its next mirror. Quay answers 429 when it limits how fast one login may
  ask for tokens (`FEATURE_RATE_LIMITS`), and to every password login for an
  account for a moment after a failed login. Either could fail a pull or a
  tag listing with 502. Counted in
  `quay_virtual_repos_events_total{event="rate_limit_retry"}`.
- `docs/quay-setup.md`: why the read login needs a team in every org, what
  the setup script does and how to run it, with a diagram.
- An ImageTagMirrorSet (ITMS) example, and docs on using the proxy with both
  kinds of mirror set. Creating an ITMS drains nodes; creating an IDMS does not.
- The release workflow can also publish both images to Docker Hub, with the
  same digests and signatures. It is off until the `DOCKERHUB_USERNAME`
  variable and the `DOCKERHUB_TOKEN` secret are set.
- `make image-test` runs both built images as hardened containers (read-only,
  no capabilities, an arbitrary user id) and pulls through the proxy
  container. CI runs it on every pull request.
- The release workflow runs as a dry run on pull requests that touch the
  build, and checks the version in every file that carries it.
- The images and the release downloads carry `LICENSE`, `NOTICE` and the Go
  licence. Source files carry a licence header.
- The Deployment sets no `replicas`, so the autoscaler owns the pod count
  and applying the manifests again never scales it back.
- `--check-config` and the `config loaded` log line show `passThrough`.
- The smoke test checks certificates. `INSECURE=1` turns that off, and
  `PASSTHROUGH=1` tells it the proxy serves plain orgs.
- A diagram of two instances in front of two registries, in the
  architecture guide.
- `make vulncheck` runs govulncheck, on every pull request, before a release
  and once a week.
- Apache 2.0 licence, security policy, contributing guide and code of conduct.
- `Makefile` with build, test, coverage, lint, end-to-end and image tasks.
- CI workflow: formatting, vet, standard-library check, unit tests with the
  race detector and coverage, shellcheck, manifest checks, an end-to-end test
  with real registries and skopeo, and an image build.
- Release workflow: on a version tag, publishes both images to the GitHub
  container registry, signs them with cosign, attaches an SBOM and build
  provenance, and creates a GitHub release with static binaries.
- `test/e2e/e2e.sh`: end-to-end test of the proxy with a real registry.
- `docs/examples/`: a minimal and a multi-version config; a minimal IDMS in
  `deploy/idms/`.
- `docs/`: architecture with diagrams, configuration, installation on
  OpenShift and on a podman host, monitoring, operations, development
  and release guides. Ten SVG diagrams in `docs/diagrams/`, drawn by
  `docs/diagrams/diagrams.py` (`make diagrams`).
- `test/check-manifests.sh`: checks the manifest file rules.

### Removed

- The Quay team setup script no longer creates a `writers` team. That team
  was for the sync job; the proxy only needs the read team. Usage is now
  `quay-all-orgs-setup.sh READ_USER [orgs]`.
- The main and backup instance design is no longer part of this project.
  The docs, diagrams and manifests now describe one instance in front of one
  registry, on OpenShift or on a podman host. Running a second instance is
  still possible and is covered by one short note in the architecture guide.
  Removed with it: `deploy/monitoring/backup/`, the fallback panels of the
  Perses dashboard, the second and third mirror lines in the IDMS examples,
  and the sync steps in the install and operations guides.
- The registry sync job moved to its own project,
  [quay-registry-sync](https://github.com/nick-draper/quay-registry-sync). Gone from here:
  `cmd/quay-virtual-repos-sync`, `internal/regsync`, the sync CronJob, the
  `RegistrySyncFailed` and `RegistrySyncStale` alerts and `docs/sync.md`. The
  tools image no longer carries the sync binary. In the new project the
  binary is `quay-registry-sync`, `--vrepo-config` is `--proxy-config` and
  `--namespaces` is `--orgs`.
- `deploy/quay-setup/quay-org-setup.sh`: `quay-all-orgs-setup.sh` does the
  same for one org or all of them.

### Changed

- The six alerts are named `QuayVirtualRepos...` in place of
  `RegistryProxy...`, and the namespace display name is "Quay Virtual
  Repositories". Update any alert routing that matches on the old names.
- **Behaviour change:** the `/v2/` ping now checks a login with Quay.
  `podman login` against the proxy used to report success for any username
  and password; it now answers 401 for a login Quay refuses and 502 when
  Quay cannot be reached. A ping without a login is unchanged (401 with a
  Basic challenge), so pulls from nodes behave as before.
- Config and TLS certificate changes are detected by file content instead of
  modification time and size, so an edit of the same size is never missed.
- `--tls-cert` without `--tls-key` exits 1 (was 2).
- `--help` lists the two variables that have no flag,
  `QUAY_VREPOS_QUAY_USERNAME` and `QUAY_VREPOS_QUAY_PASSWORD`.
- Code layout: `internal/oci/proxy.go` is split by concern, the listener
  wiring moved from `main.go` to a tested `internal/server` package, and the
  lookup rule is separate from HTTP response writing.
- `deploy/tools` is now `deploy/smoke-test`, which is what its pod is for.
- `deploy/mirror-registry` is now `deploy/podman-host`, which is what it
  deploys to.
- `deploy/cluster` now follows the base and overlays layout. The proxy is
  `deploy/cluster/base`; the ServiceMonitor and alert rules are an opt-in
  component under `deploy/cluster/components/`;
  `deploy/cluster/overlays/main` (proxy, monitoring) and
  `deploy/cluster/overlays/dev` (proxy only, two pods) hold the site values.
  Inside each root, files sit at `<section>/<group>/<kind>/<kind>-<name>.yaml`.
  `deploy/sync` is gone (see "Removed").
- Nine objects were renamed so each name ends with its kind:
  ServiceAccount `quay-virtual-repos-service-account`, ConfigMap
  `trusted-ca-config-map`, Service `quay-virtual-repos-service`, Route
  `quay-virtual-repos-route`, and the PodDisruptionBudget,
  HorizontalPodAutoscaler, NetworkPolicy, ServiceMonitor and PrometheusRule
  with their kind as suffix. The Namespace and Deployment keep their
  names. The optional Secret for anonymous pulls is now
  `quay-virtual-repos-quay-login-secret`. Nothing else in the rendered
  objects changed. An existing deployment must delete the old objects.
- The `Containerfile` and `check-base-tags.sh` moved to `build/`. Build with
  `make image`, or `podman build -f build/Containerfile .` from the repository
  root.
- Fewer top-level folders: `scripts/` is gone (Quay team setup scripts are in
  `deploy/quay-setup/`), and the contributing, security and conduct files
  are in `.github/`.
- The README is now a short overview that links to `docs/`.
- `test/load/pull-storm-job.yaml` is now `test/load/vrepo-pull-storm-job.yaml`
  so it follows the manifest file rules.
- Docs, after the first deployment on a live OpenShift 4.20 cluster in front
  of a Red Hat Quay. The install guide has the pull secret checks and the
  node pull test that were run, and a tested overlay for sites that prefix
  every object name. The Quay setup guide lists which kind of Quay secret
  works where (application tokens and `$app`, OAuth tokens for the API only),
  creates orgs through the API, and explains `insufficient_scope` and
  `authentication required`. Troubleshooting gained the 502 on every layer
  when Quay's own storage proxy cannot resolve a short storage host name, and
  the 502 that version 1.0.0 gives for a wrong password, because Quay answers
  429 for a moment after a failed login. In every guide a command that asks a
  question now ends its block, so a pasted block cannot feed the next line to
  a waiting prompt, and the copy of the pull secret is written `\cp`, because
  root's `cp` on RHEL asks before it overwrites. The status tables say what
  has now run on a live cluster.

### Security

Found by a review before the first release. None is known to have been used.

- On a podman host the metrics port now listens on `127.0.0.1` by default.
  Set `ADMIN_LISTEN=:8445` to let a Prometheus on another host scrape it.
- The Quay setup script passes the OAuth token to curl in a private file,
  so it no longer shows in the host's process list.

- With `passThrough`, a made-up org name in a request became a metric series
  of its own, so anyone who could reach the proxy could grow its memory and
  its `/metrics` output without limit. The `org` label now names an org only
  once Quay has served something from it.
- A `/v2/` ping with a login asked Quay outside the in-flight limit. It now
  counts against the limit, except for a login Quay has already answered
  for, which is served from memory.
- When following a storage redirect failed, the pre-signed storage URL was
  written to the log with its signature. The query is no longer logged.
- A token endpoint that steps down from https to http is refused, so a login
  is never sent in clear text because the registry named such an address.
  The Quay token is no longer sent to an http address on the registry's
  host when the registry itself is https.
- The release workflow named `sigstore/cosign-installer@v4`, a tag that does
  not exist, so the first release would have failed. Every action is now
  pinned to a commit.

### Fixed

- A `304` or `416` from storage, in answer to the client's own
  `If-None-Match` or `Range` header on a layer, came back as 502.
- A config file that could not be read was logged every 10 seconds and not
  counted in `quay_virtual_repos_config_reload_failures_total`. It is now
  counted and logged once, like a file that cannot be parsed.
- `POST`, `PUT` and `DELETE` on `/v2/` answered 200. They now answer 405.
- An `upstream` with a path in it was accepted. It is now rejected.
- The images and the release binaries are built with Go 1.27.5, which fixes
  four standard library vulnerabilities that the proxy's code reaches:
  GO-2026-7038, GO-2026-7049, GO-2026-7051 and GO-2026-7052. The base images
  are the newest UBI 9.9 builds.
- A wrong password for an account that exists came back as 502, not 401, on
  a virtual repository with more than one org. Quay answers 401 for the
  first org and then, while it blocks the account for a moment after the
  failed login, 429 for the others. The proxy also sent the refused password
  once per org, and Quay counts each as one more failed login. A login that
  Quay refuses is now remembered for 10 seconds for every org, so a wrong
  password costs one request to Quay and comes back as 401, and a request
  that meets the block for a login already refused is not sent again.
- Shell scripts that piped into `grep -q` under `pipefail` could report a
  false failure when the output was large (the smoke test's metrics checks,
  the Quay team setup scripts, `install.sh`). Found by shellcheck.

## 1.0.0 - 2026-12-17

First public version. It was not tagged, and no images were published for it.

### Fixed

Each fix has a regression test in `internal/oci/v1_test.go`.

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
- Bad config fields that were accepted: non-URL upstreams, invalid or
  duplicate org names.

### Added

- Token request sharing and short negative caching, digest location cache,
  in-flight limit, stream idle timeout.
- Native TLS with certificate reload, separate admin port, `--check-config`,
  version stamping.
- Latency, abort and in-flight metrics, one JSON `request` log line per call,
  alert rules, Perses dashboard.
- NetworkPolicy, HorizontalPodAutoscaler, PodDisruptionBudget.
- The mirror registry (podman + systemd) deployment.
- `quay-virtual-repos-sync`, the registry compare and sync job.

[Unreleased]: https://github.com/nick-draper/quay-virtual-repos/compare/v1.1.0...HEAD
[1.1.0]: https://github.com/nick-draper/quay-virtual-repos/releases/tag/v1.1.0
