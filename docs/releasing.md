# Releasing

A release is made by pushing a version tag. The
[release workflow](../.github/workflows/release.yml) does the rest.

## Steps

1. Run `build/check-base-tags.sh` on a connected host and bump the base
   image `ARG`s in the `build/Containerfile` if newer tags exist.
2. Set the new version in the places that carry it. `git grep -n 'OLD\.VERSION'`
   finds them all:
   - `ARG APP_VERSION` in `build/Containerfile` and `VERSION` in the `Makefile`
   - `newTag` in the three `kustomization.yaml` files under `deploy/cluster`,
     and the `?ref=` example in `overlays/main`
   - `IMAGE` in `deploy/podman-host/quay-virtual-repos.env` and the image in
     `deploy/smoke-test/quay-virtual-repos-tools-pod.yaml`
   - `README.md` (image names and "Status"), `docs/install-openshift.md`,
     `docs/development.md`, `docs/podman-host-manual-setup.md`, this file and
     the bug report template
3. In `CHANGELOG.md`, rename "Unreleased" to the new version with today's
   date, add a fresh empty "Unreleased" above it and update the links at the
   bottom.
4. Open a pull request, let CI pass, merge. A pull request that touches the
   build or the release workflow also runs the release as a dry run: every
   step except the pushes, the signatures and the GitHub release.
5. Tag the merge commit and push the tag:

   ```bash
   git tag v1.1.0
   git push origin v1.1.0
   ```

The workflow refuses to continue if the tag does not match the version in the
`build/Containerfile`, the `Makefile`, the deploy files, the README or the
install guide, or `CHANGELOG.md` has no section for it. Then it:

- runs vet, the unit tests and the vulnerability check
- builds static binaries for linux/amd64 and linux/arm64 with `SHA256SUMS`
- pushes `ghcr.io/nick-draper/quay-virtual-repos:VERSION` and
  `ghcr.io/nick-draper/quay-virtual-repos-tools:VERSION` (linux/amd64, exact
  version tag only, never `latest`)
- pushes the same two images to Docker Hub, if that is set up (see below)
- attaches an SBOM and build provenance to each image
- signs each image in each registry with cosign, keyless, using the
  workflow's GitHub identity
- creates the GitHub release with the changelog section, the image digests
  and the binaries

A package is private when it is first published, even from a public
repository. After the first release, open each of the two packages under the
repository's **Packages**, choose **Package settings** and set the visibility
to public. Later versions keep that setting.

### Docker Hub

Docker Hub is optional and off until both of these exist under the
repository's **Settings**, **Secrets and variables**, **Actions**:

| Kind | Name | Value |
|---|---|---|
| Variable | `DOCKERHUB_USERNAME` | the Docker Hub account or organisation that owns the images |
| Secret | `DOCKERHUB_TOKEN` | a Docker Hub access token for it with read and write access |

The images are then also pushed as
`docker.io/DOCKERHUB_USERNAME/quay-virtual-repos:VERSION` and
`docker.io/DOCKERHUB_USERNAME/quay-virtual-repos-tools:VERSION`, with the same
digests, signatures, SBOM and provenance as on ghcr.io. Docker Hub creates
the two repositories on the first push, as public ones unless the account's
default is private.

## Verify a release

Signature (cosign 3):

```bash
cosign verify ghcr.io/nick-draper/quay-virtual-repos:1.1.0 \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  --certificate-identity-regexp '^https://github.com/nick-draper/quay-virtual-repos/\.github/workflows/release\.yml@refs/tags/v'
```

SBOM and provenance:

```bash
docker buildx imagetools inspect ghcr.io/nick-draper/quay-virtual-repos:1.1.0 --format '{{ json .SBOM }}'
docker buildx imagetools inspect ghcr.io/nick-draper/quay-virtual-repos:1.1.0 --format '{{ json .Provenance }}'
```

Binaries:

```bash
sha256sum -c SHA256SUMS
```

The same commands work for the Docker Hub copies: put the Docker Hub image
name in place of the ghcr.io one.

Deploy by digest where you can: the release notes list both image digests.
