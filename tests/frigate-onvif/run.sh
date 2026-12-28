#!/bin/sh
# Runs probe.py (Frigate's ONVIF client library) against the bridge and a
# fake emeet-pixyd, both started here on loopback ports.
#
#   tests/frigate-onvif/run.sh [probe.py options]
#
# Needs Go and either uv (preferred) or a python3 with onvif-zeep-async 4.0
# installed.
set -eu

root=$(cd "$(dirname "$0")/../.." && pwd)
tmp=$(mktemp -d)
pids=""
cleanup() {
	for p in $pids; do kill "$p" 2>/dev/null || true; done
	rm -rf "$tmp"
}
trap cleanup EXIT

pixyd_port=${PIXYD_PORT:-18090}
onvif_port=${ONVIF_PORT:-18000}
user=frigate-test
password=$(head -c 18 /dev/urandom | base64 | tr -d '/+=')

(cd "$root" && go build -o "$tmp/bridge" ./cmd/emeet-onvif-bridge && go build -o "$tmp/fake-pixyd" ./cmd/fake-pixyd)
printf '%s\n' "$password" >"$tmp/password"
chmod 600 "$tmp/password"

"$tmp/fake-pixyd" -listen "127.0.0.1:$pixyd_port" -spec "$root/contracts/provider/emeet-pixyd.openapi.json" >"$tmp/fake-pixyd.log" 2>&1 &
pids="$pids $!"
"$tmp/bridge" run -listen "127.0.0.1:$onvif_port" -pixyd-url "http://127.0.0.1:$pixyd_port" \
	-username "$user" -password-file "$tmp/password" -log-level debug -gesture-presets \
	-snapshot-source "http://127.0.0.1:$pixyd_port/api/snapshot" >"$tmp/bridge.log" 2>&1 &
pids="$pids $!"

i=0
until curl -fsS "http://127.0.0.1:$onvif_port/healthz" >/dev/null 2>&1; do
	i=$((i + 1))
	if [ $i -gt 50 ]; then
		echo "bridge did not start:" >&2
		cat "$tmp/bridge.log" >&2
		exit 1
	fi
	sleep 0.1
done

status=0
if command -v uv >/dev/null 2>&1; then
	uv run --quiet --no-project --with 'onvif-zeep-async==4.0.*' \
		python "$root/tests/frigate-onvif/probe.py" 127.0.0.1 "$onvif_port" "$user" "$password" \
		--pixyd "http://127.0.0.1:$pixyd_port" --gesture-presets "$@" || status=$?
else
	python3 "$root/tests/frigate-onvif/probe.py" 127.0.0.1 "$onvif_port" "$user" "$password" \
		--pixyd "http://127.0.0.1:$pixyd_port" --gesture-presets "$@" || status=$?
fi
if [ $status -ne 0 ]; then
	echo "--- bridge log ---" >&2
	cat "$tmp/bridge.log" >&2
fi
exit $status
