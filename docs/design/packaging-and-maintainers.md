# Packaging & maintainer guide

Guidance for OS-image builders, distribution packagers, and maintainers who
ship `updex` inside a system image or package. It documents the runtime
prerequisites `updex` expects so that end users get a working experience out
of the box, and the post-install steps a package should perform on their
behalf.

`updex` is a CLI over `systemd-sysext`/`systemd-sysupdate`; it does not create
the directories or enable the services those subsystems require. When those
prerequisites are missing, commands such as `updex catalog` or
`updex features` appear broken to the user even though `updex` itself is
installed correctly. Package the prerequisites below alongside the binary.

## Runtime prerequisites

### 1. sysext state directories must exist

`systemd-sysext` merges extension images from `/var/lib/extensions`, and
`updex` stages downloaded versions under `/var/lib/extensions.d`. Both must
exist and be owned by root:

```bash
install -d -m 0755 -o 0 -g 0 /var/lib/extensions /var/lib/extensions.d
```

On SELinux-enforcing systems (Fedora and derivatives), relabel them so
`systemd-sysext` can read them:

```bash
if command -v selinuxenabled >/dev/null 2>&1 \
    && command -v restorecon >/dev/null 2>&1 \
    && selinuxenabled; then
    restorecon -RFv /var/lib/extensions /var/lib/extensions.d
fi
```

### 2. `systemd-sysext.service` must be enabled

Extensions are only merged at boot when the service is enabled:

```bash
systemctl enable systemd-sysext.service
```

Enable it in the image build (or in the package's post-install scriptlet) so
that sysexts installed by `updex` are activated on the next boot without
manual intervention.

### 3. Catalogs must be configured for `updex catalog` to work

`updex catalog list/search/add/remove` only functions when at least one
catalog is configured. `updex` ships **no** built-in catalogs — they are
system-specific — so `updex catalog list` returns nothing until you drop in a
`<name>.catalog` INI file. Catalogs are searched (earlier directories win per
filename) in:

- `/etc/updex/catalogs.d/`
- `/run/updex/catalogs.d/`
- `/usr/local/lib/updex/catalogs.d/`
- `/usr/lib/updex/catalogs.d/`

Package-shipped catalogs belong under `/usr/lib/updex/catalogs.d/` so that
administrators can override or mask them from `/etc/updex/catalogs.d/`. For
example, to ship the [fedora-sysexts](https://fedora-sysexts.github.io/)
catalogs:

```ini
# /usr/lib/updex/catalogs.d/fedora.catalog
[Catalog]
SiteURL=https://extensions.fcos.fr/fedora
ListURL=https://api.github.com/repos/fedora-sysexts/fedora/contents/
```

```ini
# /usr/lib/updex/catalogs.d/community.catalog
[Catalog]
SiteURL=https://extensions.fcos.fr/community
ListURL=https://api.github.com/repos/fedora-sysexts/community/contents/
```

- `SiteURL` (required) — base URL the catalog serves artifacts from.
- `ListURL` (optional) — GitHub contents API endpoint used by
  `catalog list`/`search` to enumerate available sysexts (`add`/`remove` never
  use it). Users can set `GITHUB_TOKEN` to raise the `https://api.github.com`
  rate limit; custom origins and cross-origin redirects never receive it.
- `Component` (optional) — the systemd-sysupdate component the generated files
  are written under; defaults to `catalog-<name>`.

See the [Catalogs](../specs/cli-reference.md#catalogs) section of the updex
CLI reference and the [configuration reference](../specs/config-reference.md)
for the full `.catalog` file format.

### 4. `erofs-utils` >= 1.8.5 for compressed sysext images

`updex` reads a sysext's `extension-release` file without mounting the image.
An uncompressed EROFS image is read in pure Go and needs nothing else. A
compressed EROFS image (lz4, lz4hc, zstd, ...) is read with `dump.erofs` from
[erofs-utils](https://git.kernel.org/pub/scm/linux/kernel/git/xiang/erofs-utils.git),
which prints the file out of the image. The command line it uses needs
erofs-utils **1.8.5** (`--cat` arrived in 1.8.5; `--offset` and `--ls` in
1.8):

- the packaged `updex` for deb, rpm and apk declares the dependency
  (`erofs-utils (>= 1.8.5)`, `erofs-utils >= 1.8.5`, `erofs-utils>=1.8.5`
  respectively; `nfpms.dependencies` and the per-format `overrides` in
  `.goreleaser.yaml`, pinned by `updex/packaging_erofs_contract_test.go`
  against `imagecompat.ErofsUtilsMinVersion`);
- a standalone binary from the release tarball needs erofs-utils >= 1.8.5 on
  the host;
- without it, an update of a compressed sysext fails closed: nothing is
  linked, and the error says `erofs-utils >= 1.8.5 is required to read
  compressed EROFS images; install erofs-utils`. Uncompressed sysexts are
  unaffected.

All frostyard sysexts are uncompressed today, so the dependency is a
correctness guarantee for third-party or future compressed images, not a
requirement for the common case.

## Recommended package post-install steps

A package (RPM `%post`, deb `postinst`, or an image build step) should perform
the prerequisites above so the tool works immediately:

```bash
# Ensure sysext state directories exist.
install -d -m 0755 -o 0 -g 0 /var/lib/extensions /var/lib/extensions.d

# Relabel for SELinux where applicable.
if command -v selinuxenabled >/dev/null 2>&1 \
    && command -v restorecon >/dev/null 2>&1 \
    && selinuxenabled; then
    restorecon -RFv /var/lib/extensions /var/lib/extensions.d
fi

# Merge sysexts at boot.
systemctl enable systemd-sysext.service
```

Ship any system-appropriate catalog files under
`/usr/lib/updex/catalogs.d/` as part of the package payload.

## Shell completions and man page

The `frostyard-updex` package ships these files, all mode 0644 in the
`.deb`, `.rpm` and `.apk`:

| Generated by | Source | Installed path |
| --- | --- | --- |
| `scripts/completions.sh` | `completions/updex.bash` | `/etc/bash_completion.d/updex` |
| `scripts/completions.sh` | `completions/updex.fish` | `/usr/share/fish/completions/updex.fish` |
| `scripts/completions.sh` | `completions/updex.zsh` | `/usr/share/zsh/site-functions/_updex` |
| `scripts/manpages.sh` | `manpages/updex.1.gz` | `/usr/share/man/man1/updex.1.gz` |

The hooks write the files with the mode that the build umask gives (0600
under umask 0077). For an entry without `file_info.mode`, nfpm takes the
source file's mode and clears only the bits of its `umask` option (`0o002`
when unset, as in updex); this rule was read from nfpm v2.49.0
(`files/files.go`, `nfpm.go`), and the release action takes GoReleaser Pro
`~> v2`, so a later nfpm can change it. A 0600 file therefore stays 0600,
so a user other than root could not read the files built under umask 0077
(updex#553). Each of
the 4 `nfpms.contents` entries in `.goreleaser.yaml` therefore sets
`file_info.mode: 0644`, as the unit entries do.
`updex/packaging_modes_contract_test.go` fails when an entry under
`./completions/` or `./manpages/` has another mode, when the set of these
entries is not exactly the 4 above, or when an entry with another source
installs to 1 of the 4 destinations. A non-empty
`nfpms[0].overrides.<format>.contents` list replaces the whole
`nfpms[0].contents` list for that format (GoReleaser's `mergeOverrides`
merges with mergo `WithOverride`, which replaces a slice), so the test applies
the same rule to each such override list: it must also hold exactly the 4
entries at 0644. The overrides do not set `contents`.

## Licence files

The deb, rpm and apk install updex's `LICENSE` as
`/usr/share/doc/frostyard-updex/copyright` and the Go licence texts as
`/usr/share/doc/frostyard-updex/THIRD_PARTY_NOTICES.txt`, both at mode 0644.
The tarballs include `LICENSE` and `THIRD_PARTY_NOTICES.txt` at the archive
root.

GoReleaser runs [the notice collector](../../scripts/license-notices.py) after
building each executable ([ADR-0031](../adr/0031-generate-licence-notices-from-release-binaries.md)).
It checks the binary's linked module list against the matching `go list -deps`
graph and reads local licence and notice files for those packages, including
the Go toolchain's standard library and its vendored modules. The collector
cannot download modules and fails by name if a module has no root licence
text. `make ci` runs it for both release architectures and exercises the
missing-licence case with a fixture. To check a built Debian package, run
`scripts/check-deb-licenses.sh PACKAGE.deb`.

## Auto-update units

The `frostyard-updex` package ships the auto-update timer and service
([ADR-0016](../adr/0016-automatic-sysext-updates-apply-at-next-boot.md)):

- `/usr/lib/systemd/system/updex-update.timer`
- `/usr/lib/systemd/system/updex-update.service`

Both are mode 0644 and **not enabled**: no maintainer script of the package
enables or starts them. The service runs
`/usr/bin/updex features update --no-refresh` as a sandboxed `oneshot`, after
`network-online.target`, only on AC power (`ConditionACPower=true`), with
`TimeoutStartSec=2h` as a backstop for a stuck run; the timer
fires every 6 hours (`OnCalendar=*-*-* 00/6:00:00`, `RandomizedDelaySec=3600s`,
`Persistent=true`).

How they are built: GoReleaser's `before.hooks` run `scripts/units.sh`, which
runs the hidden `updex-cli units --output-dir units` command. It renders
`updex.DaemonUnits()` with `systemd.GenerateTimer`/`GenerateService`, the code
that `updex daemon enable` uses, and `nfpms.contents` installs the two files.
Do not edit the unit text anywhere else. `updex/units_hook_contract_test.go`
fails when the packaged files and the generator differ. Both `make ci` and the
CI `units` job run `make test-units-check` and `make units-check`. The latter
builds updex and runs `scripts/units-check.sh`: it generates the 3 units, adds
the 2 [Varlink units](#varlink-service) and
runs `systemd-analyze verify` in a temporary root containing the units and
`/usr/bin/updex`, without privileges. Non-zero status or output containing
`updex-` fails, including unknown-key warnings that exit 0. The gate requires
`systemd-analyze` (install systemd); it never skips a missing tool. In the
nightly snapshot, `dpkg-deb -c` checks the `.deb`
(`scripts/check-deb-units.sh`).

An image builder enables the timer itself, with a systemd preset line
(`enable updex-update.timer`) that `systemctl preset-all` applies. Without one,
the timer is off until an administrator runs `updex daemon enable`, which runs
`systemctl enable` and `start` on the packaged timer and writes no file. Only an
updex binary installed *without* the package gets marked unit files written to
`/etc/systemd/system`.

Administrators:

- `sudo systemctl mask updex-update.timer` stops automatic updates on the whole
  host, and survives image updates; use it for the durable opt-out.
- `updex daemon disable` stops and disables the timer and removes only the
  `/etc/systemd/system` units that updex wrote (they carry the first-line marker
  `# Generated by updex daemon enable; ...`, or equal the text that an earlier
  release wrote). It never deletes another file in `/etc` and never touches the
  packaged units. A host that has the old unit files in `/etc` keeps them until
  `daemon disable` runs; they override the packaged units.
- `updex daemon status` shows which units are in use, the next run and the last
  result; the run log is `journalctl -u updex-update.service`.

## Varlink service

The package ships the [Varlink interface](../specs/varlink-interface.md)
`org.frostyard.Updex`
([ADR-0025](../adr/0025-serve-extension-updates-over-varlink.md)), from the
files in `packaging/`:

- `/usr/lib/systemd/system/updex-varlink.socket`
- `/usr/lib/systemd/system/updex-varlink@.service`
- `/usr/lib/systemd/system/sockets.target.wants/updex-varlink.socket`, a link
  that starts the socket at boot
- `/usr/share/polkit-1/actions/org.frostyard.Updex.policy`, with two actions:
  `org.frostyard.Updex.update-features` for updates and
  `org.frostyard.Updex.change-features` to enable and disable features

To let a group update without a password, but not enable or disable features, an
administrator adds a polkit rule for the first action only. The package ships no
rule.

An image needs no preset for it: the socket has no `[Install]` section, so
`systemctl preset-all` does not change it. An administrator stops new connections
with `systemctl mask --now updex-varlink.socket`; instances that already serve a
connection go on.

Installing or upgrading the deb on a running system also tries to start the
socket, so that it need not wait for the next boot. Its `postinst` (`packaging/deb/postinst`)
leaves a masked, disabled or already active socket alone, and a failed start
does not fail the installation.
The rpm and apk packages have no script: there the socket starts at the next
boot or with `systemctl start updex-varlink.socket`.

The socket starts only with systemd 262 or later; before that it stays off
without a failure. Two conditions do this: `ConditionVersion=|systemd >= 262`,
and `ConditionPathExists=|!/`, which is never true and decides alone where
systemd (before 258) does not know the first one. Do not add a systemd version
to the package dependencies: the rest of updex works with older ones. The
packages depend on polkit (`polkitd` for deb, `polkit` for rpm and apk); without
it, only root can use the service. The spec lists the
[other requirements](../specs/varlink-interface.md#requirements).

An older `systemd-analyze` does not know every setting of the socket, so
`scripts/units-check.sh` leaves those lines out there and says so. It also
checks that the version conditions give the right answer for the systemd it runs
on.

Do not add a hardening option to `updex-varlink@.service` that gives it its own
mount namespace. `updex/varlink_packaging_contract_test.go` pins the allowed
options.

## Notes for maintainers

- The packaged CLI does **not** require Go or `make` at runtime. It requires a
  systemd-based Linux system with `systemd-sysext`; operations that modify
  system state need root.
- The package dependency on erofs-utils (>= 1.8.5) is what lets the minimum
  image version check read a compressed EROFS sysext. Do not drop it: without
  the tool such an image fails closed and cannot be updated.
- `updex` owns only the `00-updex.conf` feature drop-in and the
  `/var/lib/extensions` symlink for the sysexts it manages. Administrator
  drop-ins always override and always survive, so it is safe for a package to
  ship its own `.transfer`/`.feature` definitions or `*.feature.d` drop-ins.
- Catalog-generated files carry a
  `# Generated by updex catalog (repo: <name>)` ownership header; `updex`
  refuses to overwrite or remove definitions it did not generate. Hand-written
  or package-shipped definitions sharing a name are therefore never clobbered
  by `updex catalog`.
- To offer unattended updates, enable the packaged timer: with a preset in the
  image (see "Auto-update units") or with `updex daemon enable`. It downloads,
  verifies and links a new revision every 6 hours and never activates it; the
  revision takes effect at the next boot (see
  [ADR-0016](../adr/0016-automatic-sysext-updates-apply-at-next-boot.md), which
  supersedes [ADR-0007](../adr/0007-daemon-stages-never-activates.md)).
