# Releasing

A release is made by pushing a version tag. The
[release workflow](../.github/workflows/release.yml) does the rest.

## Steps

1. Run `build/check-base-tags.sh` on a connected host and bump the base
   image `ARG`s in the `build/Containerfile` if newer tags exist.
2. Set the new version in the places that carry it: `ARG APP_VERSION` in the
   `build/Containerfile`, `VERSION` in the `Makefile`, `newTag` in the
   `kustomization.yaml` files under `deploy/cluster`, `IMAGE` in
   `deploy/mirror-registry/quay-virtual-repos.env`.
3. In `CHANGELOG.md`, rename "Unreleased" to the new version with today's
   date, add a fresh empty "Unreleased" above it and update the links at the
   bottom.
4. Open a pull request, let CI pass, merge.
5. Tag the merge commit and push the tag:

   ```bash
   git tag v1.0.0
   git push origin v1.0.0
   ```

The workflow refuses to continue if the tag does not match the version in the
`build/Containerfile` or `CHANGELOG.md` has no section for it. Then it:

- runs vet and the unit tests
- builds static binaries for linux/amd64 and linux/arm64 with `SHA256SUMS`
- pushes `ghcr.io/nick-draper/quay-virtual-repos:VERSION` and
  `ghcr.io/nick-draper/quay-virtual-repos-tools:VERSION` (linux/amd64, exact
  version tag only, never `latest`)
- attaches an SBOM and build provenance to each image
- signs each image with cosign, keyless, using the workflow's GitHub identity
- creates the GitHub release with the changelog section, the image digests
  and the binaries

Packages published from a private repository start private. Change their
visibility under the repository's **Packages** when you want them public.

## Verify a release

Signature (cosign 3):

```bash
cosign verify ghcr.io/nick-draper/quay-virtual-repos:1.0.0 \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  --certificate-identity-regexp '^https://github.com/nick-draper/quay-virtual-repos/\.github/workflows/release\.yml@refs/tags/v'
```

SBOM and provenance:

```bash
docker buildx imagetools inspect ghcr.io/nick-draper/quay-virtual-repos:1.0.0 --format '{{ json .SBOM }}'
docker buildx imagetools inspect ghcr.io/nick-draper/quay-virtual-repos:1.0.0 --format '{{ json .Provenance }}'
```

Binaries:

```bash
sha256sum -c SHA256SUMS
```

Deploy by digest where you can: the release notes list both image digests.
