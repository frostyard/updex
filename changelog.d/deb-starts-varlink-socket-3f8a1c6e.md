### Fixed
- Installing or upgrading the Debian package on a running system now starts `updex-varlink.socket`, instead of leaving it off until the next boot. It does not start a masked or disabled socket, removing the package now stops the socket, and it starts only with systemd 262 or later, as before.
