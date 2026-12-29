# 0029 — Select a system image instead of toggling rollback

- **Status:** Proposed
- **Date:** 2026-12-29

## Context

`bootc rollback` toggles the boot order and can discard a staged deployment.
A desktop client can click twice, lose the reply or restart after a reboot.
A timer can stage an update between the desktop's warning and authorization.

## Decision

Add `RollBack` to the system image service. Ask polkit about snosi's separate,
non-caching `org.frostyard.SystemImage.roll-back` action, not about upgrading.
Take the wanted image's digest rather than a direction relative to what is
booted. Require the digest of any staged update the user agreed to discard.
After authorization, check live status under the stager's lock, call the
fixed toggle only if necessary, then verify status before releasing the lock.

## Consequences

A repeat still names the same image even after reboot. The client must read
live status and obtain confirmation before permitting a password prompt. If
state changed meanwhile, the service can refuse the call instead of discarding
an unexpected update. Manual root operations need not take the stager lock;
checks do not make this interface transactional with those operations. A lost
reply or unconfirmed result calls for a fresh status read, not an automatic
retry.

## Alternatives considered

- **A `Toggle` method:** a repeat can queue the image the user just left.
- **An unqualified queue/cancel boolean:** its target can change at reboot.
- **A blanket "discard stage" option:** it can discard a different update
  from the one the client warned about.

## References

- Shapes: [System image service](../design/overview.md#system-image-service).
- Builds on: [ADR-0027](0027-run-the-system-image-stager-over-varlink.md).
