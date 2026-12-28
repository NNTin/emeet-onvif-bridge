#!/usr/bin/env bash
# frigate-curl.sh PATH [-X METHOD] [--json DATA] [-o FILE]
#
# Request a path of Frigate as nntin-bot; the body goes to stdout or FILE.
# Exit codes: 1 could not ask, 2 wrong arguments, 7 the login page answered, 22 HTTP 400 or more.
# shellcheck source-path=SCRIPTDIR source=common.sh
. "$(dirname "${BASH_SOURCE[0]}")/common.sh"

usage="usage: ${0##*/} /PATH [-X METHOD] [--json DATA] [-o FILE]"
[ $# -ge 1 ] || die 2 "$usage"
path=$1
shift
[[ $path == /* ]] || die 2 "the path must start with /"
out=- args=()
while [ $# -gt 0 ]; do
  # Only these options: others could send the token elsewhere.
  [ $# -ge 2 ] || die 2 "$usage"
  case $1 in
  -X) args+=(-X "$2") ;;
  --json) args+=(-H 'Content-Type: application/json' --data-raw "$2") ;;
  -o) out=$2 ;;
  *) die 2 "$usage" ;;
  esac
  shift 2
done

body=$(mktemp)
trap 'rm -f "$body"' EXIT
request() {
  load_token
  result=$(bearer_curl "$SITE_TOKEN" -g -o "$body" -w '%{http_code} %{redirect_url}' "${args[@]}" "$FRIGATE_BASE$path") ||
    die 1 "$FRIGATE_HOST did not answer"
}
is_login() { [[ $result == 30?\ https://auth.nntin.xyz/* ]]; }

request
if is_login; then # the token was revoked or expired early: once more with a new one
  rm -f "$CACHE/token"
  request
fi
is_login && die 7 "Frigate asks for a login although the token is new"

if [ "$out" = - ]; then cat "$body"; else cat "$body" >"$out"; fi
status=${result%% *}
[ "$status" -lt 400 ] || die 22 "HTTP $status for $path"
