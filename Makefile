BINARY   := torqbit
PKG      := github.com/torqbit/torqbit
VERSION  ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
COMMIT   ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo none)
DATE     ?= $(shell date -u +%Y-%m-%dT%H:%M:%SZ)
IMAGE    ?= ghcr.io/torqbit/torqbit
PLATFORMS ?= linux/amd64,linux/arm64
LDFLAGS  := -s -w -X main.version=$(VERSION) -X main.commit=$(COMMIT) -X main.date=$(DATE)

.PHONY: all build test test-short cover lint fmt tidy vet demo run-proxy docker-build docker-push helm-lint clean help

all: lint test build ## Lint, test and build

build: ## Build a static binary into ./bin
	CGO_ENABLED=0 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/$(BINARY) ./cmd/torqbit

test: ## Run all tests with the race detector
	go test -race -count=1 ./...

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
	docker build --build-arg VERSION=$(VERSION) --build-arg COMMIT=$(COMMIT) --build-arg DATE=$(DATE) -t $(IMAGE):$(VERSION) .

docker-push: ## Build and push a multi-arch image
	docker buildx build --platform $(PLATFORMS) --build-arg VERSION=$(VERSION) --build-arg COMMIT=$(COMMIT) --build-arg DATE=$(DATE) -t $(IMAGE):$(VERSION) --push .

helm-lint: ## Lint the Helm chart
	helm lint deploy/helm/torqbit

clean: ## Remove build output
	rm -rf bin coverage.out coverage.html

help: ## Show targets
	@grep -E '^[a-zA-Z_-]+:.*?## ' $(MAKEFILE_LIST) | awk 'BEGIN {FS = ":.*?## "}; {printf "  %-14s %s\n", $$1, $$2}'
