#!/usr/bin/env python3
"""Write THIRD_PARTY_NOTICES.txt next to a just-built updex binary."""

import json
import os
from pathlib import Path
import re
import subprocess
import sys


LICENSE = re.compile(r"(?:licen[cs]e|copying)(?:[._-].+)?", re.IGNORECASE)
EXTRA = re.compile(r"(?:notice|copyright|patents)(?:[._-].+)?", re.IGNORECASE)


def go(*args, env):
    return subprocess.check_output(["go", *args], env=env)


def packages(output):
    decoder = json.JSONDecoder()
    output = output.decode().strip()
    while output:
        package, end = decoder.raw_decode(output)
        yield package
        output = output[end:].lstrip()


def texts(directory, pattern):
    return {
        path: path.read_bytes()
        for path in directory.iterdir()
        if pattern.fullmatch(path.name) and path.is_file()
    }


def collect(label, root, dirs):
    files = {}
    for directory in sorted(dirs):
        licenses = {path: text for path, text in texts(directory, LICENSE).items() if text.strip()}
        if directory == root and not licenses:
            raise ValueError(f"{label}: no license text at the module root")
        files.update(licenses)
        files.update(texts(directory, EXTRA))
    return b"".join(
        f"\n=== {label}: {path.relative_to(root)} ===\n".encode() + text + b"\n"
        for path, text in sorted(files.items())
    )


def ancestors(directory, root):
    relative = directory.relative_to(root)
    return {root / path for path in (relative, *relative.parents)}


def vendor_inventory(vendor):
    inventory = {}
    for line in (vendor / "modules.txt").read_text().splitlines():
        if line.startswith("# "):
            module, version = line.split()[1:3]
        elif line and not line.startswith("#"):
            inventory[line] = (module, version)
    return inventory


def notices(binary):
    env = dict(os.environ, GOPROXY="off", GONOPROXY="none", GOSUMDB="off", GOTOOLCHAIN="local")
    info = json.loads(go("version", "-m", "-json", str(binary), env=env))
    settings = {item["Key"]: item["Value"] for item in info["Settings"]}
    # The release builds do not use cgo. Do not silently omit C notices if that changes.
    if settings["CGO_ENABLED"] != "0":
        raise ValueError("expected a CGO_ENABLED=0 build")
    for key in ("CGO_ENABLED", "GOOS", "GOARCH", "GOAMD64", "GOARM64", "GOEXPERIMENT"):
        if key in settings:
            env[key] = settings[key]
    if go("env", "GOVERSION", env=env).decode().strip() != info["GoVersion"]:
        raise ValueError("use the Go toolchain that built the binary")
    goroot = Path(go("env", "GOROOT", env=env).decode().strip())
    vendor = goroot / "src/vendor"
    inventory = vendor_inventory(vendor)
    std = {goroot}
    vendored = {}
    modules = {}
    args = (f'-tags={settings["-tags"]}',) if "-tags" in settings else ()
    listed = go("list", "-mod=readonly", "-deps", "-json=Dir,Module,Standard", *args, info["Path"], env=env)
    for package in packages(listed):
        directory = Path(package["Dir"])
        if directory.is_relative_to(vendor):
            module, version = inventory[directory.relative_to(vendor).as_posix()]
            root = vendor / module
            vendored.setdefault((module, version), set()).update(ancestors(directory, root))
        elif package.get("Standard"):
            std.update(ancestors(directory, goroot))
        else:
            module = package["Module"]
            if module.get("Main"):
                continue
            key = (module["Path"], module["Version"])
            root = Path(module["Dir"])
            modules.setdefault(key, (root, set()))[1].update(ancestors(directory, root))

    linked = {(module["Path"], module["Version"]) for module in info["Deps"]}
    if linked != modules.keys():
        raise ValueError(f"module list differs from binary: {sorted(linked.symmetric_difference(modules))}")
    report = [b"Third-party license notices for updex\n"]
    report.append(collect(f'Go standard library {info["GoVersion"]}', goroot, std))
    for (module, version), directories in sorted(vendored.items()):
        report.append(collect(f"Go toolchain: {module} {version}", vendor / module, directories))
    for (module, version), (root, directories) in sorted(modules.items()):
        report.append(collect(f"{module} {version}", root, directories))
    return b"".join(report)


def main():
    if len(sys.argv) != 2:
        sys.exit(f"usage: {sys.argv[0]} UPDEX_BINARY")
    binary = Path(sys.argv[1])
    output = binary.with_name("THIRD_PARTY_NOTICES.txt")
    try:
        report = notices(binary)
        output.write_bytes(report)
        output.chmod(0o644)
    except (KeyError, OSError, ValueError, subprocess.CalledProcessError) as error:
        sys.exit(f"license notices: {error}")


if __name__ == "__main__":
    main()
