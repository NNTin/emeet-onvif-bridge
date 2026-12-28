#!/bin/sh
# Verifies the consumer pact against a real emeet-pixyd build that runs
# without a camera (internal/realpixyd; see contracts/README.md).
#
#   scripts/verify-real-pixyd.sh        NNTin/emeet-pixyd at the pinned commit
#                                       (contracts/provider/emeet-pixyd.rev)
#   scripts/verify-real-pixyd.sh SRC    an emeet-pixyd checkout, e.g. a master
#
# Builds the daemon like its release (CGO_ENABLED=0, -trimpath,
# -X main.buildVersion), then runs the pact-go provider verifier against it.
# Needs git, go, cgo and libpact_ffi (CGO_LDFLAGS, LD_LIBRARY_PATH). Never run
# it on a host with a PIXY connected; the test refuses to.
set -eu

root=$(cd "$(dirname "$0")/.." && pwd)
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

if [ $# -ge 1 ]; then
	src=$(cd "$1" && pwd)
else
	rev=$(tr -d '[:space:]' <"$root/contracts/provider/emeet-pixyd.rev")
	src=$tmp/src
	git init -q "$src"
	git -C "$src" fetch -q --depth 1 https://github.com/NNTin/emeet-pixyd.git "$rev"
	git -C "$src" checkout -q FETCH_HEAD
fi

version=$(git -C "$src" describe --tags --always 2>/dev/null || echo dev)
echo "emeet-pixyd $(git -C "$src" rev-parse HEAD 2>/dev/null || echo '(no git)') version $version"
(cd "$src" && CGO_ENABLED=0 go build -trimpath \
	-ldflags "-s -w -X main.buildVersion=$version" -o "$tmp/emeet-pixyd" .)

cd "$root"
EMEET_PIXYD_BIN=$tmp/emeet-pixyd CGO_ENABLED=1 \
	go test -tags pact -count=1 -v -run TestPactRealPixyd ./internal/realpixyd/
