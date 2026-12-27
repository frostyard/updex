#!/bin/sh
# Verify the packaged systemd units without root, including warning failures
# (updex#536; core baseline row B19).
set -eu

if ! command -v systemd-analyze >/dev/null 2>&1; then
    echo 'units-check: systemd-analyze is not installed; install systemd (Debian/Ubuntu: apt-get install systemd)' >&2
    exit 1
fi
if [ "$#" -lt 1 ] || [ "$#" -gt 2 ] || [ ! -f "$1" ] || [ ! -x "$1" ]; then
    echo 'usage: scripts/units-check.sh BINARY [UNITS_DIR]' >&2
    exit 2
fi
binary=$1
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
if [ "$#" -eq 2 ]; then
    units=$2
else
    units=$tmp/units
    ./scripts/units.sh "$units"
fi
# Include hidden entries when enforcing the exact fixture/package file set.
count=0
for path in "$units"/* "$units"/.[!.]* "$units"/..?*; do
    if [ ! -e "$path" ] && [ ! -L "$path" ]; then continue; fi
    case ${path##*/} in
        updex-update.service|updex-update.timer|updex-suite-switch.service)
            if [ -f "$path" ]; then
                count=$((count + 1))
                continue
            fi
            ;;
    esac
    echo "units-check: unexpected unit entry: $path" >&2
    exit 1
done
if [ "$count" -ne 3 ]; then
    echo 'units-check: expected exactly updex-update.service, updex-update.timer, updex-suite-switch.service' >&2
    exit 1
fi
dest=$tmp/root/usr/lib/systemd/system
mkdir -p "$dest" "$tmp/root/usr/bin"
# The units keep systemd's default dependencies (sysinit.target, basic.target,
# shutdown.target, system.slice, ...). systemd-analyze verify --root resolves
# them inside the root, and some systemd releases fail with "Unit sysinit.target
# not found" when the root has none, so the host's targets and slices go in too
# (not its services: their absolute links point outside the root).
host_units=/usr/lib/systemd/system
if [ ! -f "$host_units/sysinit.target" ]; then
    echo "units-check: $host_units/sysinit.target is missing; install systemd (Debian/Ubuntu: apt-get install systemd)" >&2
    exit 1
fi
for path in "$host_units"/*.target "$host_units"/*.slice; do
    if [ -e "$path" ] || [ -L "$path" ]; then cp -P "$path" "$dest/"; fi
done
for name in updex-update.service updex-update.timer updex-suite-switch.service; do
    cp "$units/$name" "$dest/$name"
done
# The Varlink units are for systemd 262. An older systemd-analyze does not know
# the XAttr*= settings (262), ConditionVersion= and AcceptFileDescriptors=
# (258), so there they are left out of the checked copy; every other line is
# still checked.
version=$(systemd-analyze --version | sed -n '1s/^systemd \([0-9][0-9]*\).*/\1/p')
cp packaging/updex-varlink.socket packaging/updex-varlink@.service "$dest/"
if [ "${version:-0}" -lt 262 ]; then
    unknown='XAttr(EntryPoint|Listen|Accept)'
    if [ "${version:-0}" -lt 258 ]; then unknown="$unknown|ConditionVersion|AcceptFileDescriptors"; fi
    echo "units-check: systemd ${version:-unknown} is older than 262: these settings of updex-varlink.socket are not checked: $unknown"
    sed -i -E "/^($unknown)=/d" "$dest/updex-varlink.socket"
fi
# The socket must stay off before systemd 262, and only there. These are the
# version conditions as this systemd reads them.
sed -n '/^Condition[A-Za-z]*=|/p' "$dest/updex-varlink.socket" > "$tmp/conditions"
on=no
if [ -s "$tmp/conditions" ] && tr '\n' '\0' < "$tmp/conditions" | xargs -0 systemd-analyze condition >/dev/null 2>&1; then on=yes; fi
want=no
if [ "${version:-0}" -ge 262 ]; then want=yes; fi
if [ ! -s "$tmp/conditions" ] || [ "$on" != "$want" ]; then
    echo "units-check: with systemd ${version:-unknown}, updex-varlink.socket starts: $on, want $want" >&2
    exit 1
fi
install -m 0755 "$binary" "$tmp/root/usr/bin/updex"
status=0
output=$(systemd-analyze verify --root="$tmp/root" \
    "$dest/updex-update.service" "$dest/updex-update.timer" \
    "$dest/updex-suite-switch.service" \
    "$dest/updex-varlink.socket" "$dest/updex-varlink@.service" 2>&1) || status=$?
printf '%s\n' "$output"
if [ "$status" -ne 0 ]; then
    echo "units-check: systemd-analyze verify failed with exit code $status" >&2
    exit 1
fi
if printf '%s\n' "$output" | grep -q 'updex-'; then
    echo 'units-check: systemd-analyze verify reported a problem with an updex unit' >&2
    exit 1
fi
echo 'units-check: ok (5 units)'
