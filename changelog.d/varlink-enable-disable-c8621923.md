### Added
- Programs without root can ask the system to enable or disable a feature over Varlink (`org.frostyard.Updex`), if polkit allows it. The polkit action `org.frostyard.Updex.change-features` is separate from the one for updates.
- `features enable --json` and `features disable --json` have `reboot_required` when a reboot is needed, also after a failure. The Go SDK has it as `RebootRequired`.
- The Go SDK has the errors `ErrFeatureNotFound`, `ErrFeatureMasked`, `ErrExtensionsActive` and `ErrRefreshBlocked` for a refused enable or disable.
### Fixed
- `features enable --now --json` and `features disable --now --json` list the files that were downloaded or removed before a failure.
