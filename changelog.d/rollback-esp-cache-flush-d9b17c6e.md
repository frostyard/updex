### Fixed
- When going back to an earlier system image, the service now flushes the boot device even when the EFI partition is not mounted at `/boot`. If the service cannot identify the device, it logs that the device flush was skipped.
