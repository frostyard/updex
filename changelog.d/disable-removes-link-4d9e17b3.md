### Fixed
- `updex features disable` now also removes the link through which the extension was loaded again after every restart. The downloaded images stay on disk.
- **If you turned a feature off before this release and its extension is still loaded after a restart, run `updex features disable <name>` once more and restart.**
