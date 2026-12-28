# 0027 — Run the system image stager over Varlink

- **Status:** Accepted
- **Date:** 2026-12-28

## Context

snosi stages system-image updates through `bootc-update-stage`. A desktop
caller needs permission to start the same stager and a result for its own run.

## Decision

Add a hidden `updex system-image-server` command in a package separate from
extension updates. Share the Varlink peer and polkit code. Run the existing
stager after authorization; leave locking and image verification to it.

## Consequences

snosi owns the socket, units, polkit policy and interface contract. The command
can be retired independently of extension updates when bootc provides a
suitable authorized service. Losing the client does not stop a started run;
a hung stager needs operator intervention.

## Alternatives considered

- **Start the timer's service through systemd:** this would not carry progress
  and the result of this particular call back to the client.

## References

- Shapes: [design overview](../design/overview.md#system-image-service).
- Builds on: [ADR-0025](0025-serve-extension-updates-over-varlink.md).
