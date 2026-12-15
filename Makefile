.PHONY: all build test lint clean install-tools help desktop-dev desktop-build

GOBIN ?= $(shell go env GOPATH)/bin
GOCMD = $(shell which go || echo /home/marty/go-sdk/go/bin/go)
LDFLAGS = -trimpath -ldflags="-s -w"
BINDIR = bin

all: build

build: ## Build all three binaries
	@mkdir -p $(BINDIR)
	$(GOCMD) build $(LDFLAGS) -o $(BINDIR)/free-llm-proxy ./cmd/free-llm-proxy
	$(GOCMD) build $(LDFLAGS) -o $(BINDIR)/free-llm-scan ./cmd/free-llm-scan
	$(GOCMD) build $(LDFLAGS) -o $(BINDIR)/free-llm-bench ./cmd/free-llm-bench
	@echo "Built: $(BINDIR)/free-llm-proxy, $(BINDIR)/free-llm-scan, $(BINDIR)/free-llm-bench"

build-proxy: ## Build only the proxy binary
	@mkdir -p $(BINDIR)
	$(GOCMD) build $(LDFLAGS) -o $(BINDIR)/free-llm-proxy ./cmd/free-llm-proxy

build-scan: ## Build only the scan binary
	@mkdir -p $(BINDIR)
	$(GOCMD) build $(LDFLAGS) -o $(BINDIR)/free-llm-scan ./cmd/free-llm-scan

build-bench: ## Build only the bench binary
	@mkdir -p $(BINDIR)
	$(GOCMD) build $(LDFLAGS) -o $(BINDIR)/free-llm-bench ./cmd/free-llm-bench

desktop-dev: ## Run the Tauri desktop app in development
	npm run desktop:dev

desktop-build: ## Build the Tauri desktop app
	npm run desktop:build

test: ## Run unit tests
	$(GOCMD) test ./... -count=1

test-verbose: ## Run unit tests with verbose output
	$(GOCMD) test -v ./... -count=1

test-integration: ## Run integration tests (requires API keys)
	$(GOCMD) test -tags=integration ./... -count=1

bench-failover: ## End-to-end failover benchmark: TTFT when the first provider 429s or stalls (FAILOVER_BENCH_N, _CONC, _TIMEOUT, _FIRST_TOKEN, _OUT)
	FAILOVER_BENCH=1 $(GOCMD) test ./pkg/proxy -run '^TestFailoverBenchmark$$' -count=1 -v

vet: ## Run go vet
	$(GOCMD) vet ./...

lint: ## Run golangci-lint (install with: go install github.com/golangci/golangci-lint/cmd/golangci-lint@latest)
	@which golangci-lint > /dev/null 2>&1 || (echo "golangci-lint not found; run: go install github.com/golangci/golangci-lint/cmd/golangci-lint@latest" && exit 1)
	golangci-lint run ./...

install-tools: ## Install development tools
	$(GOCMD) install github.com/golangci/golangci-lint/cmd/golangci-lint@latest

clean: ## Remove build artifacts
	rm -rf $(BINDIR)
	$(GOCMD) clean -cache

tidy: ## Tidy go.mod and go.sum
	$(GOCMD) mod tidy

size: build ## Show binary sizes
	@ls -lh $(BINDIR)/free-llm-*

help: ## Display this help
	@grep -E '^[a-zA-Z_-]+:.*?## .*$$' $(MAKEFILE_LIST) | awk 'BEGIN {FS = ":.*?## "}; {printf "\033[36m%-20s\033[0m %s\n", $$1, $$2}'
