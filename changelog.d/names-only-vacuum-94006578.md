### Fixed
- Keep staged revisions available for rollback when systemd records a merged extension without an image path (for example, on Debian trixie). Keep the named revision if the list contains its versioned image name, or keep all candidates if it contains only the bare extension name.
