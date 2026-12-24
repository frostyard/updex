# End-to-end tests

updex's e2e suite is [`e2e_test.go`](e2e_test.go) in this directory: a
black-box suite that builds the real `updex` binary and runs it as a
subprocess against fake files and HTTP sources. Successful operations are
read-only (no root required); mutating command variants are covered at the
argument-validation boundary. CLI integration tests in `cmd/updex/`
additionally override package search roots to exercise default component
discovery and fake catalogs safely.

The E2E suite covers help, version, shell completion, argument and exit-code
handling across command variants, configuration errors, and text/JSON feature
listing and update checks. CLI integration tests also exercise `GITHUB_TOKEN`
request authentication using a fake catalog server.

Run it with:

```bash
go test -v ./tests/e2e/...             # the e2e suite alone
go test -v ./cmd/updex ./tests/e2e/... # plus the CLI integration tests
```

CI runs it in the `E2E Tests` job of
[`.github/workflows/ci.yml`](../../.github/workflows/ci.yml), and
`make ci` runs the same suite as a separate step after the non-E2E coverage
gate. This README is the discoverable e2e entry point named by
[ADR-0012](../../docs/adr/0012-acmm-conformance-via-canonical-aliases.md).
