.PHONY: all build clean fmt lint lint-version-check svu-version-check bump-main-check test test-cover coverage-check test-coverage-check test-docs-check product-guide-check units-check test-units-check tidy check verify-static verify corrections-check corrections-base changelog-advisory changelog-check test-changelog ci install help

# Build variables
VERSION := $(shell git describe --tags --always --dirty 2>/dev/null || echo "dev")
COMMIT := $(shell git rev-parse --short HEAD 2>/dev/null || echo "none")
BUILD_TIME := $(shell date -u '+%Y-%m-%dT%H:%M:%SZ')
LDFLAGS := -ldflags "-X main.version=$(VERSION) -X main.commit=$(COMMIT) -X main.date=$(BUILD_TIME) -X main.builtBy=make"

# Go commands
GO := go
GOFMT := gofmt

# Pinned golangci-lint release, read from mise.toml (core ADR-0043).
# `mise install` provisions it locally; CI uses jdx/mise-action. Both verify
# it against mise.lock.
# Bump it there in a dedicated commit; never edit this line. Compared against
# `golangci-lint version --short`, which prints the bare "MAJOR.MINOR.PATCH".
GOLANGCI_LINT_VERSION := $(strip $(shell sed -n 's/^golangci-lint = "\(.*\)"/\1/p' mise.toml))
# Pinned svu release, read from the same mise.toml pin (core ADR-0043); it tags
# releases in `make bump`. Bump it there in a dedicated commit. Compared
# against `svu --version`, which prints a "GitVersion:    MAJOR.MINOR.PATCH"
# line; override SVU to point the check at another binary.
SVU_VERSION := $(strip $(shell sed -n 's/^svu = "\(.*\)"/\1/p' mise.toml))
SVU ?= svu
# The Go release this module is built with, from go.mod's `go` line — the
# only Go pin (core ADR-0043; actions/setup-go and mise read the same line,
# and go.mod has no toolchain line). golangci-lint must be
# built with a Go of at least this language version (MAJOR.MINOR), or its
# embedded gofmt and typechecker disagree with the toolchain; a patch release
# changes neither, so the patch is not compared. An empty GO_LANGUAGE (no
# readable `go` line) fails lint-version-check.
GO_VERSION := $(strip $(shell sed -n 's/^go \([0-9][0-9.]*\)[[:space:]]*$$/\1/p' go.mod))
GO_LANGUAGE := $(strip $(shell printf '%s\n' "$(GO_VERSION)" | grep -Ex '[0-9]+\.[0-9]+(\.[0-9]+)?' | cut -d. -f1,2))
GOFILES := $(shell find . -type f -name '*.go' -not -path "./vendor/*")

all: fmt build

## build: Build the updex binary
build:
	$(GO) build $(LDFLAGS) -o build/updex ./cmd/updex-cli

## install: Install updex binary to GOPATH/bin
install:
	$(GO) install $(LDFLAGS) ./cmd/updex-cli

## clean: Remove build artifacts
clean:
	rm -rf build/
	$(GO) clean

## fmt: Format Go source files
fmt:
	$(GOFMT) -w $(GOFILES)

## lint: Run linter (requires golangci-lint; fails if the mise.toml pin is missing or the installed release differs)
lint:
	@if command -v golangci-lint >/dev/null 2>&1; then \
		$(MAKE) --no-print-directory lint-version-check && \
		golangci-lint run; \
	else \
		echo "golangci-lint $(GOLANGCI_LINT_VERSION) is required for make lint (not installed)"; \
		echo "install with: mise install"; \
		exit 1; \
	fi

## lint-version-check: Fail unless the installed golangci-lint is the mise.toml pin and was built with a Go minor no older than go.mod's go line
lint-version-check:
	@test -n "$(GOLANGCI_LINT_VERSION)" || { echo "mise.toml pins no golangci-lint"; exit 1; }
	@test -n "$(GO_LANGUAGE)" || { echo "go.mod has no readable go line (go 1.MINOR.PATCH, the only Go pin; core ADR-0043)"; exit 1; }
	@installed="$$(golangci-lint version --short 2>/dev/null)" || { \
		echo "golangci-lint $(GOLANGCI_LINT_VERSION) is required (not installed; run: mise install)"; exit 1; }; \
	if [ "$$installed" != "$(GOLANGCI_LINT_VERSION)" ]; then \
		echo "expected golangci-lint $(GOLANGCI_LINT_VERSION), found $$installed (run: mise install)"; \
		exit 1; \
	fi; \
	built="$$(golangci-lint version 2>/dev/null | sed -n 's/.*built with go\([0-9.]*\).*/\1/p')"; \
	builtlang="$$(printf '%s\n' "$$built" | cut -d. -f1,2)"; \
	if [ -n "$$built" ] && [ "$$(printf '%s\n%s\n' "$(GO_LANGUAGE)" "$$builtlang" | sort -V | head -1)" != "$(GO_LANGUAGE)" ]; then \
		echo "golangci-lint $(GOLANGCI_LINT_VERSION) was built with go$$built, older than go.mod's go$(GO_LANGUAGE): bump golangci-lint first (core ADR-0043)"; \
		exit 1; \
	fi

## svu-version-check: Fail unless the installed svu is the mise.toml pin (make bump needs it to tag releases)
svu-version-check:
	@test -n "$(SVU_VERSION)" || { echo "mise.toml pins no svu"; exit 1; }
	@if ! command -v "$(SVU)" >/dev/null 2>&1; then \
		echo "svu $(SVU_VERSION) is required for make bump (not installed; run: mise install)"; \
		exit 1; \
	fi; \
	installed="$$($(SVU) --version 2>&1 | sed -n 's/^GitVersion:[[:space:]]*//p' | head -1)"; \
	if [ -z "$$installed" ]; then installed=unknown; fi; \
	if [ "$$installed" != "$(SVU_VERSION)" ]; then \
		echo "expected svu $(SVU_VERSION), found $$installed (run: mise install)"; \
		exit 1; \
	fi

## bump-main-check: Fail unless HEAD is the main branch and equals origin/main (make bump tags only main)
bump-main-check:
	@branch="$$(git symbolic-ref --quiet --short HEAD)" || branch="detached HEAD"; \
	if [ "$$branch" != "main" ]; then \
		echo "make bump must run on main (core ADR-0012); found $$branch, not main: check out main and update it first"; \
		exit 1; \
	fi; \
	if ! git fetch --quiet origin +refs/heads/main:refs/remotes/origin/main; then \
		echo "make bump cannot fetch origin main; check the remote and your network access, then retry"; \
		exit 1; \
	fi; \
	head="$$(git rev-parse HEAD)" && remote="$$(git rev-parse refs/remotes/origin/main)" || exit 1; \
	if [ "$$head" != "$$remote" ]; then \
		echo "HEAD ($$(git rev-parse --short HEAD)) is not origin/main ($$(git rev-parse --short refs/remotes/origin/main)); pull or push first so the tag lands on the released commit"; \
		exit 1; \
	fi

## test: Run tests
test:
	$(GO) test -v ./...

## test-cover: Run tests with coverage
test-cover:
	$(GO) test -coverprofile=coverage.out ./...
	$(GO) tool cover -html=coverage.out -o coverage.html

## coverage-check: Enforce the absolute floor and committed coverage ratchet on coverage.out
coverage-check:
	./scripts/check-coverage.sh coverage.out

## test-coverage-check: Exercise scripts/check-coverage.sh against fixture profiles
test-coverage-check:
	./scripts/test-coverage-check.sh

## test-docs-check: Exercise scripts/check-docs.mjs against fixture repositories
test-docs-check:
	node scripts/test-check-docs.mjs

## product-guide-check: Self-test and validate the public guide and CI docs impact
product-guide-check:
	node --test scripts/test-product-guide.mjs
	node scripts/check-product-guide.mjs

## units-check: Verify generated systemd units without root (requires systemd-analyze)
units-check: build
	./scripts/units-check.sh build/updex

## test-units-check: Exercise scripts/units-check.sh against unit fixtures
test-units-check:
	./scripts/test-units-check.sh

## corrections-check: Check the form of every record in .memory/corrections/ (no comparison)
corrections-check:
	node scripts/check-corrections.mjs

# The corrections check compares the record files in .memory/corrections/ with
# BASE: no record is removed, renamed or changed, except that an empty
# promoted_to may be filled in once. The old single file must not come back.
# The contract starts with the gate: a BASE that does not hold
# scripts/check-corrections.mjs had no such rule, so the comparison is skipped
# with a notice. Every BASE after the adoption holds the script.
#
# A BASE that does not resolve to a commit is an error, never an old base: a
# typo or an unfetched ref must not turn the comparison into a silent pass.
corrections-base:
	@if [ -z "$(BASE)" ]; then exit 0; fi; \
	if ! git rev-parse --verify --quiet "$(BASE)^{commit}" >/dev/null; then \
		echo "FAIL: BASE $(BASE) does not resolve to a commit (fetch it first)"; \
		exit 1; \
	fi; \
	if git cat-file -e "$(BASE):scripts/check-corrections.mjs" 2>/dev/null; then \
		node scripts/check-corrections.mjs --base "$(BASE)"; \
	else \
		echo "==> corrections: BASE $(BASE) predates the corrections gate; append-only comparison skipped"; \
	fi

## changelog-advisory: Print advisory fragment findings without failing the gate
changelog-advisory:
	@if [ -n "$(BASE)" ] && [ -f .github/changelog.json ]; then \
		node scripts/changelog.mjs check --manifest .github/changelog.json --base "$(BASE)" --head HEAD --event local --advisory || echo "changelog: advisory check failed (non-gating)"; \
	else echo "changelog: no BASE or no manifest; advisory check skipped"; fi

## changelog-check: Strict local fragment check against BASE
changelog-check:
	@if [ -z "$(BASE)" ]; then echo "changelog-check requires BASE=<ref>"; exit 2; fi
	node scripts/changelog.mjs check --manifest .github/changelog.json --base "$(BASE)" --head HEAD --event local --strict

## test-changelog: Run the strict changelog fixture suite
test-changelog:
	node --test scripts/test-changelog.mjs

## tidy: Tidy go modules
tidy:
	$(GO) mod tidy

## check: Run fmt, lint, and test
check: fmt lint test

## verify-static: The non-mutating static checks shared by verify and ci (tidy diff, vet, gofmt -l, exact-pin lint)
verify-static:
	@echo "==> verify: go.mod is tidy"
	$(GO) mod tidy -diff
	@echo "==> verify: go vet"
	$(GO) vet ./...
	@echo "==> verify: gofmt"
	test -z "$$($(GOFMT) -l $$(git ls-files '*.go'))"
	@echo "==> lint (golangci-lint $(GOLANGCI_LINT_VERSION))"
	$(MAKE) lint-version-check
	golangci-lint run

## verify: Credential-free, non-mutating gate (what a read-only reviewer runs): verify-static plus the non-E2E tests
# verify runs the unit tests under umask 0077 and the `ci` coverage run below
# uses the caller's umask (0022 in GitHub CI), so CI exercises both umasks
# (updex#524: a mode that only works under one umask is a bug). -count=1
# because the test cache does not key on the umask: a result cached under
# another umask must not pass this run.
verify: verify-static
	@echo "==> unit tests (umask 0077)"
	umask 0077 && $(GO) test -count=1 $$($(GO) list ./... | grep -v '/tests/e2e$$')

## ci: Run the credential-free CI gate (verify first, then docs integrity, corrections, coverage, systemd units, race, cross-build and licence notices; the non-E2E tests run again with coverage)
ci: verify
	@echo "==> docs-integrity checker self-test"
	$(MAKE) test-docs-check
	@echo "==> docs integrity"
	node scripts/check-docs.mjs
	@echo "==> public guide integrity"
	$(MAKE) product-guide-check
	@echo "==> corrections: record form"
	$(MAKE) --no-print-directory corrections-check
	@echo "==> corrections: append-only against BASE"
	$(MAKE) --no-print-directory corrections-base
	@echo "==> changelog fragments (advisory)"
	$(MAKE) --no-print-directory changelog-advisory
	@echo "==> changelog fixtures (strict, non-blocking)"
	@if $(MAKE) --no-print-directory test-changelog; then \
		echo "changelog fixtures passed"; \
	else echo "changelog fixtures FAILED (non-blocking; see output)"; fi
	@echo "==> unit tests with coverage"
	$(GO) test -v $$($(GO) list ./... | grep -v '/tests/e2e$$') -coverprofile=coverage.out -covermode=atomic
	@echo "==> coverage floor"
	$(MAKE) test-coverage-check
	$(MAKE) coverage-check
	@echo "==> end-to-end tests"
	$(GO) test -v ./tests/e2e/...
	@echo "==> systemd units"
	$(MAKE) test-units-check
	$(MAKE) units-check
	@echo "==> race detector"
	$(GO) test -race -short -v $$($(GO) list ./... | grep -v '/tests/e2e$$')
	@echo "==> licence notice fixtures"
	./scripts/test-license-notices.sh
	@echo "==> cross-architecture build and licence notices"
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 $(MAKE) build
	python3 scripts/license-notices.py build/updex
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 $(MAKE) build
	python3 scripts/license-notices.py build/updex
	@echo "==> CI gate passed"

## help: Show this help message
help:
	@echo "Usage: make [target]"
	@echo ""
	@echo "Targets:"
	@sed -n 's/^## //p' $(MAKEFILE_LIST) | column -t -s ':'

bump: ## generate a new version with svu
	@$(MAKE) --no-print-directory svu-version-check
	@$(MAKE) --no-print-directory bump-main-check
	@$(MAKE) build
	@$(MAKE) test
	@$(MAKE) fmt
	$(MAKE) lint
	@if [ -n "$$(git status --porcelain)" ]; then \
		echo "Working directory is not clean. Please commit or stash changes before bumping version."; \
		exit 1; \
	fi
	@$(MAKE) --no-print-directory bump-main-check
	@echo "Creating new tag..."
	@version=$$($(SVU) next); \
		git tag -a $$version -m "Version $$version"; \
		echo "Tagged version $$version"; \
		echo "Pushing tag $$version to origin..."; \
		git push origin $$version
