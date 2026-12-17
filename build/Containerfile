# Base images are pinned to exact tags; never use :latest.
# Run scripts/check-base-tags.sh on a connected host before each build to see
# whether newer tags exist, then bump these ARGs (or pass --build-arg).
ARG GO_TOOLSET_TAG=1.27.4-1797222830
ARG UBI_MINIMAL_TAG=9.9-1797315903
ARG SKOPEO_TAG=9.9-1797341472
# Where the three base images are pulled from. In a disconnected environment,
# copy them into your own registry first and pass, for example,
#   --build-arg BASE_REGISTRY=mirror.example.com:8443/ubi9
ARG BASE_REGISTRY=registry.access.redhat.com/ubi9
# Release version: stamped into both binaries (--version, build_info metric)
# and the image labels. Keep in step with the image tag. Named APP_VERSION,
# not VERSION: the go-toolset base image sets its own VERSION environment
# variable (the Go version), which would win inside RUN.
ARG APP_VERSION=1.0.0

# Two images from one Containerfile:
#   podman build .                  -> production image (last stage, minimal): the proxy
#   podman build --target tools .   -> proxy + quay-virtual-repos-sync + skopeo + smoke test.
#                                      This is the image the registry sync CronJob runs.

# ---------------------------------------------------------------------------
# Build stage. Stdlib-only Go: no module downloads, so this builds cleanly in
# a disconnected environment once the base images are mirrored.
FROM ${BASE_REGISTRY}/go-toolset:${GO_TOOLSET_TAG} AS build
ARG APP_VERSION
# Use the toolchain in the image; never try to download another one.
ENV GOTOOLCHAIN=local
# Not /opt/app-root/src: that is the toolset's home and holds its module
# cache, which `go vet ./...` would otherwise walk into.
WORKDIR /opt/app-root/build
COPY --chown=1001:0 go.mod ./
COPY --chown=1001:0 cmd/ ./cmd/
COPY --chown=1001:0 internal/ ./internal/
RUN go vet ./... && go test ./... && \
    CGO_ENABLED=0 go build -trimpath -ldflags="-s -w -X main.version=${APP_VERSION}" \
      -o /opt/app-root/quay-virtual-repos ./cmd/quay-virtual-repos && \
    CGO_ENABLED=0 go build -trimpath -ldflags="-s -w -X main.version=${APP_VERSION}" \
      -o /opt/app-root/quay-virtual-repos-sync ./cmd/quay-virtual-repos-sync

# ---------------------------------------------------------------------------
# Tools image: Red Hat's supported skopeo build, plus both binaries (static,
# so they run on any base) and the functional smoke test.
FROM ${BASE_REGISTRY}/skopeo:${SKOPEO_TAG} AS tools
ARG GO_TOOLSET_TAG
ARG SKOPEO_TAG
ARG APP_VERSION
LABEL name="quay-virtual-repos-tools" \
      version="${APP_VERSION}" \
      summary="quay-virtual-repos-sync, skopeo and the quay-virtual-repos smoke test" \
      base.go-toolset="${GO_TOOLSET_TAG}" \
      base.skopeo="${SKOPEO_TAG}"
COPY --from=build /opt/app-root/quay-virtual-repos /usr/local/bin/quay-virtual-repos
COPY --from=build /opt/app-root/quay-virtual-repos-sync /usr/local/bin/quay-virtual-repos-sync
COPY --chmod=0755 test/functional/smoke.sh /usr/local/bin/vrepo-smoke
# skopeo keeps its auth file under $HOME; give the arbitrary OpenShift UID a
# writable one.
ENV HOME=/tmp
USER 1001
ENTRYPOINT []
CMD ["/bin/bash"]

# ---------------------------------------------------------------------------
# Production image (default target: keep this stage last).
FROM ${BASE_REGISTRY}/ubi-minimal:${UBI_MINIMAL_TAG}
ARG GO_TOOLSET_TAG
ARG UBI_MINIMAL_TAG
ARG APP_VERSION
LABEL name="quay-virtual-repos" \
      version="${APP_VERSION}" \
      summary="Read-only virtual repository proxy for Red Hat Quay" \
      io.openshift.expose-services="8080:http" \
      base.go-toolset="${GO_TOOLSET_TAG}" \
      base.ubi-minimal="${UBI_MINIMAL_TAG}"
COPY --from=build /opt/app-root/quay-virtual-repos /usr/local/bin/quay-virtual-repos
USER 1001
EXPOSE 8080 8081
ENTRYPOINT ["/usr/local/bin/quay-virtual-repos"]
