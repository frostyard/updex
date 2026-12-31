# 0030 — Flush the booted ESP after rollback

- **Status:** Proposed
- **Date:** 2026-12-31

## Context

On encrypted Snow, bootc can mount the EFI System Partition (ESP) privately
to change the boot menu. A flush of `/boot` after bootc exits does not reach
that filesystem when `/boot` is only a directory on the root filesystem.
System-wide `sync()` helps drain pending writes, including when another
mount keeps the FAT superblock alive, but the kernel can write block-device
metadata after a filesystem has issued its own cache flush.

## Decision

Keep the `/boot` flush. Under the stager lock, run it after bootc has
finished (also on error and on an already satisfied request), follow it with
`sync()`, then `fsync` the booted ESP's block device. Use the boot loader's
`LoaderDevicePartUUID`, the identity bootc uses on Snow, and the system's
PARTUUID device link. Device discovery does not mount a partition or accept
a path from the caller. Read back bootc status after the legacy flush and
before `sync()` so no further bootc invocation follows the final cache flush.

## Consequences

The ESP does not need to be mounted at a particular path. Failure of an
attempted flush is a service error, with the existing normal-restart advice.
If the ESP cannot be identified, preserve compatibility and log explicitly
that the device flush was skipped; the reply does not attest to cache
persistence. Boot layouts that store entries on a separate partition not
covered by `/boot` are outside the added ESP flush. This does not serialize
administrator or unrelated writes to the boot device.

VM acceptance requires a guest block trace: after the last write to the
boot partition, a device cache flush must complete before the reply. Check
both when no other mount holds the partition and when a second mount holds
it through the request. Follow with hard-cut boot checks on disposable VMs;
unit tests of syscall order do not establish device durability.

## Alternatives considered

- **Only `sync()`:** does not establish a cache flush after the final write.
- **Find any ESP by filesystem or partition type:** can flush the wrong
  device on hosts with more than one ESP. Use the boot identity or warn.

## References

- Shapes: [System image service](../design/overview.md#system-image-service),
  [CLI reference](../specs/cli-reference.md#updates-for-programs-without-root).
- Builds on: [ADR-0029](0029-select-a-system-image-instead-of-toggling-rollback.md).
