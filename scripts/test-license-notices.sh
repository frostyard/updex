#!/bin/sh
# Exercise the release hook with a compiled dependency that has no licence.
set -eu
script=$(pwd)/scripts/license-notices.py
fixture=$(mktemp -d)
trap 'rm -rf "$fixture"' EXIT
cd "$fixture"
export CGO_ENABLED=0 GOPROXY=off GOSUMDB=off GOWORK=off
mkdir leaf
cat > go.mod <<'EOF'
module example.test/notices

go 1.20

require example.test/leaf v0.1.0

replace example.test/leaf => ./leaf
EOF
printf 'module example.test/leaf\n\ngo 1.20\n' > leaf/go.mod
printf 'package leaf\nconst Message = "test fixture"\n' > leaf/leaf.go
printf 'package main\nimport "example.test/leaf"\nfunc main() { println(leaf.Message) }\n' > main.go
go build -o fixture .
if python3 "$script" ./fixture > error.log 2>&1; then
  echo 'license notices accepted a dependency without a licence' >&2
  exit 1
fi
grep -Fx 'license notices: example.test/leaf v0.1.0: no license text at the module root' error.log
test ! -e THIRD_PARTY_NOTICES.txt
printf 'Fixture licence.\n' > leaf/COPYING
printf 'Fixture notice.\n' > leaf/NOTICE
python3 "$script" ./fixture
grep -Fx 'Fixture licence.' THIRD_PARTY_NOTICES.txt
grep -Fx 'Fixture notice.' THIRD_PARTY_NOTICES.txt
