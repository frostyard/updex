### Added
- Programs without root can ask the system to update the enabled extensions over Varlink (`org.frostyard.Updex`), if polkit allows it. The package turns on `updex-varlink.socket` for this; it starts only with systemd 262 or later.
### Changed
- The packages now depend on polkit.
### Fixed
- A cancelled `features update` starts no further component, also when the image is already on disk.
- `features update --json` gives `version` and `downloaded` for a component whose image is on disk but could not be checked or linked.
