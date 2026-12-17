# quay-virtual-repos: common tasks. `make help` lists them.
VERSION      ?= 1.0.0
IMAGE        ?= quay-virtual-repos
TOOLS_IMAGE  ?= quay-virtual-repos-tools
ENGINE       ?= $(shell command -v podman >/dev/null 2>&1 && echo podman || echo docker)
BASE_REGISTRY ?= registry.access.redhat.com/ubi9
KUSTOMIZE    ?= $(shell command -v kustomize >/dev/null 2>&1 && echo "kustomize build" || echo "kubectl kustomize")
LDFLAGS      := -s -w -X main.version=$(VERSION)
DIST_PLATFORMS := linux/amd64 linux/arm64

.DEFAULT_GOAL := help
.PHONY: diagrams help build test cover fmt fmt-check vet lint deps-check shellcheck manifests e2e image image-tools dist clean check

help: ## Show this help
	@grep -E '^[a-z0-9-]+:.*## ' $(MAKEFILE_LIST) | awk -F ':.*## ' '{printf "  %-14s %s\n", $$1, $$2}'

build: ## Build both binaries into ./bin
	CGO_ENABLED=0 go build -trimpath -ldflags="$(LDFLAGS)" -o bin/ ./cmd/...

test: ## Unit tests with the race detector
	go test -race ./...

cover: ## Unit tests with a coverage report (coverage.out, coverage.html)
	go test -race -covermode=atomic -coverprofile=coverage.out ./...
	go tool cover -func=coverage.out | tail -1
	go tool cover -html=coverage.out -o coverage.html

fmt: ## Format the Go code
	gofmt -w cmd internal

fmt-check: ## Fail if any Go file is not gofmt-formatted
	@out=$$(gofmt -l cmd internal); if [ -n "$$out" ]; then echo "not formatted:"; echo "$$out"; exit 1; fi

vet: ## go vet
	go vet ./...

deps-check: ## Fail if anything outside the standard library is imported
	@out=$$(go list -deps -f '{{if not .Standard}}{{.ImportPath}}{{end}}' ./... | grep -v '^github.com/nick-draper/quay-virtual-repos' || true); \
	if [ -n "$$out" ]; then echo "non-standard-library imports:"; echo "$$out"; exit 1; fi

shellcheck: ## Lint the shell scripts
	shellcheck -S warning build/*.sh deploy/quay-setup/*.sh test/*.sh test/functional/*.sh test/e2e/*.sh deploy/mirror-registry/install.sh

manifests: ## Render every kustomization and check the YAML file rules
	$(KUSTOMIZE) deploy/cluster/base >/dev/null
	$(KUSTOMIZE) deploy/cluster/overlays/main >/dev/null
	$(KUSTOMIZE) deploy/cluster/overlays/dev >/dev/null
	test/check-manifests.sh

lint: fmt-check vet deps-check shellcheck manifests ## All static checks

e2e: build ## End-to-end test with real registries and skopeo (see test/e2e/e2e.sh)
	BIN_DIR=./bin test/e2e/e2e.sh

check: lint test e2e ## Everything CI runs, except the image build

image: ## Build the proxy image
	$(ENGINE) build --platform linux/amd64 --build-arg BASE_REGISTRY=$(BASE_REGISTRY) \
	  --build-arg APP_VERSION=$(VERSION) -t $(IMAGE):$(VERSION) -f build/Containerfile .

image-tools: ## Build the tools image (sync job, skopeo, smoke test)
	$(ENGINE) build --platform linux/amd64 --target tools --build-arg BASE_REGISTRY=$(BASE_REGISTRY) \
	  --build-arg APP_VERSION=$(VERSION) -t $(TOOLS_IMAGE):$(VERSION) -f build/Containerfile .

dist: ## Static release binaries and checksums into ./dist
	@mkdir -p dist
	@for p in $(DIST_PLATFORMS); do \
	  os=$${p%/*}; arch=$${p#*/}; \
	  for b in quay-virtual-repos quay-virtual-repos-sync; do \
	    echo "building $$b $$os/$$arch"; \
	    CGO_ENABLED=0 GOOS=$$os GOARCH=$$arch go build -trimpath -ldflags="$(LDFLAGS)" \
	      -o dist/$$b-$(VERSION)-$$os-$$arch ./cmd/$$b || exit 1; \
	  done; \
	done
	@cd dist && sha256sum quay-virtual-repos-* > SHA256SUMS && cat SHA256SUMS

diagrams: ## Redraw the SVG diagrams in docs/diagrams (needs python3)
	python3 docs/diagrams/diagrams.py

clean: ## Remove build output
	rm -rf bin dist coverage.out coverage.html
