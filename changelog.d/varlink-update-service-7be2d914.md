### Added
- Programs without root can ask the system to update the enabled extensions over Varlink (`org.frostyard.Updex`), after an administrator password. The package turns on `updex-varlink.socket` for this; it needs systemd 262 or later.
### Changed
- The packages now depend on polkit.
