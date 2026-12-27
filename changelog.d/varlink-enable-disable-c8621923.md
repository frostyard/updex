### Added
- Programs without root can ask the system to enable or disable a feature over Varlink (`org.frostyard.Updex`), if polkit allows it. The polkit action `org.frostyard.Updex.change-features` is separate from the one for updates. The reply says which steps were done and which failed.
- The Go SDK has the errors `ErrFeatureNotFound`, `ErrFeatureMasked`, `ErrExtensionsActive` and `ErrRefreshBlocked` for a refused enable or disable, and `FeatureActionResult.Steps` with the steps that were done or failed.
### Fixed
- The Varlink error `ActivationIncomplete` no longer says that the extensions were merged. A refresh can leave one out.
