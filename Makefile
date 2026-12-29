BINARY   := torqbit
PKG      := github.com/torqbit/torqbit
VERSION  ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
COMMIT   ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo none)
DATE     ?= $(shell date -u +%Y-%m-%dT%H:%M:%SZ)
IMAGE    ?= ghcr.io/torqbit/torqbit
PLATFORMS ?= linux/amd64,linux/arm64
LDFLAGS  := -s -w -X main.version=$(VERSION) -X main.commit=$(COMMIT) -X main.date=$(DATE)

GET_DOMAIN ?= get.torqbit.com

.PHONY: all ui test-ui build dist release site test boundary generate test-short cover lint fmt tidy vet demo run-proxy docker-build docker-push docker-check helm-lint clean help

all: lint test build ## Lint, test and build

ui: web/node_modules/.package-lock.json ## Build the web interface into web/dist (needs Node.js 22.18+)
	cd web && npm run build

web/node_modules/.package-lock.json: web/package.json web/package-lock.json
	@command -v npm >/dev/null || (echo "Node.js 22.18+ is required for the web interface; 'go build ./cmd/torqbit' builds without it"; exit 1)
	cd web && npm ci --include=dev --no-fund --no-audit
	@touch $@

test-ui: ui ## Test the web interface and that it is embedded
	cd web && npm test
	go test -tags ui -count=1 ./web

build: ui ## Build a static binary for this machine into ./bin
	CGO_ENABLED=0 go build -tags ui -trimpath -ldflags "$(LDFLAGS)" -o bin/$(BINARY) ./cmd/torqbit

dist: ui ## Cross-compile macOS, Linux and Windows archives + checksums into ./dist
	VERSION=$(VERSION) COMMIT=$(COMMIT) DATE=$(DATE) scripts/build.sh

release: ui ## Build and publish a GitHub release: make release VERSION=v1.2.0
	@case "$(VERSION)" in v[0-9]*) ;; *) echo "usage: make release VERSION=v1.2.0"; exit 1 ;; esac
	@test -z "$$(git status --porcelain)" || (echo "working tree is not clean; commit first"; exit 1)
	@command -v gh >/dev/null || (echo "the GitHub CLI (gh) is required"; exit 1)
	VERSION=$(VERSION) COMMIT=$(COMMIT) DATE=$(DATE) scripts/build.sh
	gh release create $(VERSION) dist/* --title "torqbit $(VERSION)" --generate-notes --target "$$(git rev-parse HEAD)"

site: ## Assemble the static site for https://$(GET_DOMAIN) into ./_site
	rm -rf _site
	mkdir -p _site
	cp scripts/install.sh _site/install.sh
	cp scripts/install.sh _site/index.html
	cp scripts/install.ps1 _site/install.ps1
	echo "$(GET_DOMAIN)" > _site/CNAME
	touch _site/.nojekyll
	@echo "Publish ./_site at https://$(GET_DOMAIN) (see README: Hosting the installer)"

test: ## Run all tests with the race detector
	go test -race -count=1 ./...

boundary: ## Check that open-source code does not import ee/
	go test -count=1 ./internal/boundary

generate: ## Regenerate the API server and TypeScript types from api/openapi.yaml
	go run github.com/oapi-codegen/oapi-codegen/v2/cmd/oapi-codegen@v2.9.0 -config api/oapi-codegen.yaml api/openapi.yaml
	npx --yes openapi-typescript@7.13.0 api/openapi.yaml -o web/src/api/schema.ts

test-short: ## Run tests without the race detector
	go test ./...

cover: ## Write coverage.html
	go test -coverprofile=coverage.out ./...
	go tool cover -html=coverage.out -o coverage.html

vet: ## go vet
	go vet ./...

lint: vet ## Run golangci-lint if installed, otherwise go vet + gofmt check
	@if command -v golangci-lint >/dev/null 2>&1; then golangci-lint run ./...; \
	else echo "golangci-lint not installed; ran go vet"; fi
	@test -z "$$(gofmt -l .)" || (echo "gofmt needed on:"; gofmt -l .; exit 1)

fmt: ## Format code
	gofmt -w .

tidy: ## go mod tidy
	go mod tidy

demo: ## Run the demo audit with patches
	go run ./cmd/torqbit audit --demo --generate-patches

run-proxy: ## Run the gateway with ./quotas.yaml
	go run ./cmd/torqbit proxy --config quotas.yaml

docker-build: ## Build the container image for the local platform
	docker build --build-arg VERSION=$(VERSION) --build-arg COMMIT=$(COMMIT) --build-arg DATE=$(DATE) -t $(IMAGE):$(VERSION:v%=%) .

docker-push: ## Build and push a multi-arch image (the Release workflow does this too)
	docker buildx build --platform $(PLATFORMS) --build-arg VERSION=$(VERSION) --build-arg COMMIT=$(COMMIT) --build-arg DATE=$(DATE) -t $(IMAGE):$(VERSION:v%=%) --push .

docker-check: docker-build ## Check the container image with the restrictions of the Helm chart
	scripts/check-image.sh $(IMAGE):$(VERSION:v%=%) $(VERSION)

helm-lint: ## Lint and test the Helm chart (needs helm, but no cluster)
	helm lint --strict deploy/helm/torqbit
	go test -count=1 ./deploy/helm

clean: ## Remove build output
	rm -rf bin dist web/dist _site coverage.out coverage.html

help: ## Show targets
	@grep -E '^[a-zA-Z_-]+:.*?## ' $(MAKEFILE_LIST) | awk 'BEGIN {FS = ":.*?## "}; {printf "  %-14s %s\n", $$1, $$2}'
