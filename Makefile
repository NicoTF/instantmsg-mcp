SHELL := /bin/sh

GO ?= go
BINDIR ?= bin
IMAGE ?= msgmcp:local
BASE ?= main

VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
COMMIT ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo unknown)
DATE ?= $(shell date -u +%Y-%m-%dT%H:%M:%SZ)

LDFLAGS := -s -w \
	-X github.com/NicoTF/instantmsg-mcp/internal/version.Version=$(VERSION) \
	-X github.com/NicoTF/instantmsg-mcp/internal/version.Commit=$(COMMIT) \
	-X github.com/NicoTF/instantmsg-mcp/internal/version.Date=$(DATE)

.PHONY: help build test test-race test-integration test-conformance lint fmt proto proto-check \
	proto-lint proto-format proto-breaking vuln docker-build up down logs clean secrets-init \
	backup restore backup-check release-check

help: ## Show available targets
	@grep -E '^[a-zA-Z_-]+:.*?## ' $(MAKEFILE_LIST) | sort | awk 'BEGIN {FS = ":.*?## "}; {printf "  %-16s %s\n", $$1, $$2}'

build: ## Build bin/msgmcp
	@mkdir -p $(BINDIR)
	CGO_ENABLED=0 $(GO) build -trimpath -ldflags "$(LDFLAGS)" -o $(BINDIR)/msgmcp ./cmd/msgmcp

test: ## Run unit tests
	$(GO) test ./...

test-race: ## Run unit tests with the race detector
	$(GO) test -race -count=1 ./...

test-integration: ## Run Postgres integration tests (requires MSGMCP_TEST_DATABASE_URL)
	@test -n "$$MSGMCP_TEST_DATABASE_URL" || { echo "MSGMCP_TEST_DATABASE_URL is required" >&2; exit 1; }
	CGO_ENABLED=1 $(GO) test -race -count=1 ./internal/db/... ./internal/connector/persistence/... ./internal/connector/telegram/... ./internal/connector/whatsapp/... ./internal/audit/... ./internal/policy/... ./internal/store/... ./internal/ingest/... ./internal/gateway/...

test-conformance: ## Run the official MCP conformance suite (requires Node/npx)
	MSGMCP_CONFORMANCE_REQUIRED=1 $(GO) test -tags=conformance -count=1 -run TestMCPProtocolConformance -v ./internal/gateway

lint: ## Run go vet and check gofmt
	$(GO) vet ./...
	@files="$$(gofmt -l cmd internal pkg)"; \
	if [ -n "$$files" ]; then echo "gofmt needed:" >&2; echo "$$files" >&2; exit 1; fi

fmt: ## Format Go sources
	gofmt -w cmd internal pkg

proto: ## Format, lint and regenerate the gRPC contract
	$(GO) tool buf format -w
	$(GO) tool buf lint
	$(GO) tool buf generate

proto-check: ## Verify protobuf formatting, lint and generated-code drift
	$(GO) tool buf format --diff --exit-code
	$(GO) tool buf lint
	$(GO) tool buf generate
	git diff --exit-code -- gen

proto-lint: ## Lint the protobuf contract
	$(GO) tool buf lint

proto-format: ## Check protobuf formatting
	$(GO) tool buf format --diff --exit-code

proto-breaking: ## Check protobuf breaking changes against BASE (default main)
	$(GO) tool buf breaking --against ".git#branch=$(BASE)"

vuln: ## Run govulncheck
	$(GO) run golang.org/x/vuln/cmd/govulncheck@v1.10.0 ./...

docker-build: ## Build the container image
	docker build -t $(IMAGE) .

up: ## Start postgres, migrations and gateway
	docker compose up --build -d

secrets-init: ## Generate Docker secret files for compose.secrets.yaml
	./deploy/secrets.sh

down: ## Stop the compose stack
	docker compose down

logs: ## Follow compose logs
	docker compose logs -f

backup: ## Create an age-encrypted database backup in ./backups
	./deploy/backup.sh

restore: ## Restore an archive: make restore ARCHIVE=backups/msgmcp-....tar.age
	@test -n "$(ARCHIVE)" || { echo "ARCHIVE is required" >&2; exit 1; }
	./deploy/restore.sh "$(ARCHIVE)"

backup-check: ## Syntax-check the backup and restore scripts
	sh -n deploy/backup.sh
	sh -n deploy/restore.sh
	sh -n deploy/secrets.sh

release-check: ## Build a local 1.0.0 binary and print its version
	$(MAKE) build VERSION=1.0.0
	$(BINDIR)/msgmcp version

clean: ## Remove build and local cache output
	rm -rf $(BINDIR) .cache
