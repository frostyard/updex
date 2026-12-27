#!/bin/sh
# Fails unless the given .deb lists the 5 updex units (the auto-update timer
# and service, updex-suite-switch.service, and the Varlink socket and service)
# under /usr/lib/systemd/system and the polkit policy as regular files with
# mode 0644, and the link that starts the Varlink socket. The snapshot
# workflow runs it on the amd64 package that GoReleaser builds.
#   usage: scripts/check-deb-units.sh PACKAGE.deb
set -eu

if [ "$#" -ne 1 ] || [ ! -f "$1" ]; then
  echo "usage: $0 PACKAGE.deb (a single, existing file)" >&2
  exit 2
fi

listing="$(dpkg-deb -c "$1")"
status=0
for file in \
  /usr/lib/systemd/system/updex-update.timer \
  /usr/lib/systemd/system/updex-update.service \
  /usr/lib/systemd/system/updex-suite-switch.service \
  /usr/lib/systemd/system/updex-varlink.socket \
  /usr/lib/systemd/system/updex-varlink@.service \
  /usr/share/polkit-1/actions/org.frostyard.Updex.policy; do
  if printf '%s\n' "$listing" | grep -Eq "^-rw-r--r--[[:space:]].*[[:space:]]\.$file\$"; then
    echo "ok: $file is in $1"
  else
    echo "error: $1 does not list $file as a 0644 file" >&2
    status=1
  fi
done
link='/usr/lib/systemd/system/sockets.target.wants/updex-varlink.socket -> ../updex-varlink.socket'
if printf '%s\n' "$listing" | grep -Eq "^l.*[[:space:]]\.$link\$"; then
  echo "ok: $link is in $1"
else
  echo "error: $1 does not list the link $link" >&2
  status=1
fi
exit "$status"
