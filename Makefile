# The gates of the einsy driver module. The core is the submodule in .core/, and
# every target builds against the commit it pins. Clone with
# `git clone --recurse-submodules`, or run `git submodule update --init`.

SHELL := /bin/sh
CORE := .core
GOLANGCI_VERSION = $(shell sed -n 's/^GOLANGCI_VERSION = //p' $(CORE)/Makefile)
GOLANGCI_LINT ?= $(shell go env GOPATH)/bin/golangci-lint

.PHONY: help core check lint test describe release

help: ## list the targets
	@grep -E '^[a-z0-9-]+:.*## ' $(MAKEFILE_LIST) | sed 's/:.*## /\t/' | expand -t 16

core: ## fail early when the core submodule is not checked out
	@test -f $(CORE)/go.mod || { echo ".core/ is empty. Run: git submodule update --init"; exit 1; }

check: lint test ## everything a change must pass

lint: core ## golangci-lint at the version and config the core pins
	@if ! $(GOLANGCI_LINT) version 2>/dev/null | grep -q " $(GOLANGCI_VERSION) "; then \
		go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v$(GOLANGCI_VERSION); \
	fi
	$(GOLANGCI_LINT) run --config $(CORE)/.golangci.yml ./...

test: core ## build, vet and test
	go build ./...
	go vet ./...
	go test -race -count=1 ./...

# module.yaml is the hand-written head with the driver block the code
# describes appended, so the two cannot drift. manifest_test.go fails when
# they differ.
describe: core ## write module.yaml from module.head.yaml and the code
	{ cat module.head.yaml; printf 'driver:\n'; go run . -describe | sed 's/^/  /'; } > module.yaml

release: core ## lay out this platform's release in bin/release
	sh scripts/release.sh
