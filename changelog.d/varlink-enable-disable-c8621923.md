### Added
- Programs without root can ask the system to enable or disable a feature over Varlink (`org.frostyard.Updex`), if polkit allows it. The polkit action `org.frostyard.Updex.change-features` is separate from the one for updates.
- `features enable --json` and `features disable --json` have `reboot_required` when a reboot is needed, also after a failure. The Go SDK has it as `RebootRequired`.
- The Go SDK has the errors `ErrFeatureNotFound`, `ErrFeatureMasked`, `ErrExtensionsActive` and `ErrRefreshBlocked` for a refused enable or disable.
- `features enable --now` lists the images that were already on disk and are linked now, also in `--json` as `linked_files` and in the Go SDK as `LinkedFiles`.
- `features enable` and `features disable` say what the system has afterwards, also after a failure: the setting in effect, and what is merged, linked and on disk for each extension. In `--json` this is `state`, in the Go SDK `State`. What cannot be read is called not confirmed.
### Fixed
- `features enable --now --json` and `features disable --now --json` list the files that were downloaded or removed before a failure.
- `features enable` and `features disable` fail when another drop-in overrides the saved setting, and then install or remove nothing. Until now they reported success. The Go SDK error is `ErrSettingNotInEffect`.
- `features disable --now` and `catalog remove` fail when they cannot remove the link of an extension. Until now that was only a warning. The Go SDK error is `ErrExtensionNotUnlinked`.
- `features disable --now --force` and `catalog remove --force` ask for a reboot only when one is needed, not when no extension was active.
- `features disable` without `--now` no longer says that extensions stay installed when there are none.
- `features enable --now` lists every image that waits to be linked (`not_linked`), not only the one that needs a newer base image, and does not call an image merged that is not linked.
- `features disable --now` names an extension link that stays also when its images cannot be removed. The Go SDK error for the images is `ErrImagesNotRemoved`.
