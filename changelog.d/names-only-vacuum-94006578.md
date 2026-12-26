### Fixed
- On systems with names-only merge records such as Debian trixie, keep staged images that back loop devices. If no backing paths are readable, keep the previous sysext link target instead of retaining every candidate.
