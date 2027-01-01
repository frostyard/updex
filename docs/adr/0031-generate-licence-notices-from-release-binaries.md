# 0031 — Generate licence notices from release binaries

- **Status:** Proposed
- **Date:** 2027-01-01

## Context

The v2.8.2 Debian packages have no licence documents. When distributing a
binary, we need to include updex's licence and the applicable notices for the
Go code built into that binary. The dependency graph can differ by target.

## Decision

Generate a notice file next to each binary during packaging. Use its Go build
information and the matching local package graph to select licence files.
Copy updex's own `LICENSE` separately. Run the collector on both Linux targets
in `make ci`; a missing module licence is a build error, not a release warning.

## Consequences

Dependency updates do not have to regenerate a tracked notice file. The build
must have the Go source and licence files for its selected modules and
toolchain locally. `make ci` and GoReleaser need Python 3.

## Alternatives considered

- **Commit a notice manifest:** it can go stale on a dependency-only update
  and needlessly ties packaging to a checked-in generated file.

## References

- Shapes: [Packaging & maintainer guide](../design/packaging-and-maintainers.md#licence-files)
