#!/bin/sh
# Checks the consumer pact against an emeet-pixyd OpenAPI description.
#
#   scripts/verify-contract.sh            the pinned provider spec
#   scripts/verify-contract.sh FILE|URL   another spec, e.g. the latest one
#
# Needs node/npm and jq. Exits non-zero when an interaction the bridge relies
# on is not allowed by the spec.
set -eu

root=$(cd "$(dirname "$0")/.." && pwd)
spec=${1:-"$root/contracts/provider/emeet-pixyd.openapi.json"}
pact="$root/contracts/pacts/emeet-onvif-bridge-emeet-pixyd.json"
tools="$root/tools/contract"

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

case $spec in
http://* | https://*) curl -fsSL "$spec" -o "$tmp/raw.json" ;;
*) cp "$spec" "$tmp/raw.json" ;;
esac

# emeet-pixyd publishes info.license as {"name": "MIT"}, without the url or
# identifier OpenAPI 3.1 requires, and the validator rejects the whole document
# over it. The license is irrelevant to the contract, so drop it.
jq 'del(.info.license)' "$tmp/raw.json" >"$tmp/spec.json"

if [ ! -x "$tools/node_modules/.bin/swagger-mock-validator" ]; then
	# The validator's postinstall runs patch-package from its own directory,
	# where it cannot find the hoisted ajv it patches. Install without scripts
	# and apply the validator's patch from the directory that holds ajv.
	(
		cd "$tools"
		npm ci --loglevel=error --no-audit --no-fund --ignore-scripts
		./node_modules/.bin/patch-package --patch-dir node_modules/@pactflow/swagger-mock-validator/patches
	)
fi
echo "Checking $(basename "$pact") against $spec"
"$tools/node_modules/.bin/swagger-mock-validator" "$tmp/spec.json" "$pact"
