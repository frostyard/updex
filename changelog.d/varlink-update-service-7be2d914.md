### Added
- Programs without root can ask the system to update the enabled extensions over Varlink (`org.frostyard.Updex`), after an administrator password. The package turns on `updex-varlink.socket` for this; it starts only with systemd 262 or later.
### Changed
- The packages now depend on polkit.
- A cancelled `features update` now also stops a running extension refresh and starts no new one. The new versions stay linked, and the next update or restart activates them.
