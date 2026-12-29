### Fixed
- A whole-host `updex features disable` now removes the feature's own extension links without deleting images. With `--component` or `-C` and no `--now`, links still stay.
- To clean up a link left by an older release, run `updex features disable <name>` again without `--component` or `-C`.
