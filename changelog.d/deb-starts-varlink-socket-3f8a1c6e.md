### Fixed
- Installing or upgrading the Debian package on a running system now tries to start `updex-varlink.socket`, so that it need not wait for the next boot. It does not start a masked or disabled socket. The socket starts only with systemd 262 or later, as before.
