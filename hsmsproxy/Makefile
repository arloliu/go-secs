# Build and test the hsmsproxy module from its own directory.
# The root Makefile's *-hsmsproxy targets call the ones here.
#
# With the go.work of the root's `make work`, every target except check-consumer uses the go-secs of this checkout.
# Without it, or with GOWORK=off, they use the go-secs that go.mod names.

# Use bash so we can rely on pipefail in recipes.
SHELL := /bin/bash

# Arguments
V ?= 0
ifeq ($(V), 1)
override VERBOSE_TAG := -v
endif

# Variables
DIST_DIR      := dist
COVER_DIR     := .coverage
COVER_PROFILE := $(COVER_DIR)/coverprofile.out
TEST_TIMEOUT  ?= 5m

# golangci-lint is pinned in ../mise.toml; `mise install` puts that version on PATH.
GOLANGCI ?= golangci-lint

.DEFAULT_GOAL := help

##@ Help

help: ## Print this help
	@awk 'BEGIN {FS = ":.*##"; printf "\nUsage:\n  make \033[36m<target>\033[0m [VAR=value ...]\n"} \
		/^[a-zA-Z0-9_.-]+:.*?##/ { printf "  \033[36m%-20s\033[0m %s\n", $$1, $$2 } \
		/^##@/ { printf "\n\033[1m%s\033[0m\n", substr($$0, 5) }' $(MAKEFILE_LIST)

##@ Build

build: ## Build the service into dist/ as a static binary; GOOS and GOARCH choose another platform
	@printf "Build hsmsproxy...\n"
	@CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o $(DIST_DIR)/ ./cmd/hsmsproxy

clean: ## Remove dist/ and the coverage files
	@rm -rf $(DIST_DIR) $(COVER_DIR)

##@ Test

test: ## Run the tests with -race
	@printf "Run hsmsproxy tests...\n"
	@CGO_ENABLED=1 go test ./... -timeout=$(TEST_TIMEOUT) $(VERBOSE_TAG) -race

test-fast: ## Run the tests without -race
	@printf "Run hsmsproxy tests without -race...\n"
	@go test ./... -timeout=$(TEST_TIMEOUT) $(VERBOSE_TAG)

bench: ## Run the benchmarks
	@printf "Run hsmsproxy benchmarks...\n"
	@go test ./... -run='^$$' -bench=. -benchmem

coverage: ## Run the tests with coverage and print the total
	@printf "Run hsmsproxy tests with coverage...\n"
	@mkdir -p $(COVER_DIR)
	@go test ./... -timeout=$(TEST_TIMEOUT) $(VERBOSE_TAG) -coverpkg=.,./cmd/... -coverprofile=$(COVER_PROFILE)
	@go tool cover -func=$(COVER_PROFILE) | tail -1

coverage-report: coverage ## Write the coverage as HTML, .coverage/coverprofile.out.html
	@go tool cover -html=$(COVER_PROFILE) -o $(COVER_PROFILE).html

check-consumer: ## Consumer view: GOWORK=off, tidy go.mod, build, -race tests (must pass before any hsmsproxy/ tag)
	@printf "Check hsmsproxy as a consumer (GOWORK=off)...\n"
	@GOWORK=off go mod tidy -diff
	@GOWORK=off go build ./...
	@GOWORK=off CGO_ENABLED=1 go test ./... -timeout=$(TEST_TIMEOUT) $(VERBOSE_TAG) -race

##@ Lint

lint: ## Run the pinned linter (../.golangci.yaml)
	@printf "Run hsmsproxy linter...\n"
	@$(GOLANGCI) run --config ../.golangci.yaml ./...

fmt: ## Format the code (../.golangci.yaml)
	@printf "Run hsmsproxy formatter...\n"
	@$(GOLANGCI) fmt --config ../.golangci.yaml ./...

.PHONY: help build clean test test-fast bench coverage coverage-report check-consumer lint fmt
