### Fixed
- `updex features disable` now also removes the link through which the extension was loaded again after every restart. The extension stays loaded until you restart, and the downloaded images stay on disk. A link that updex did not make stays, with a warning.
- **If you turned a feature off before this release and its extension is still loaded after a restart, run `updex features disable <name>` once more and restart.**
