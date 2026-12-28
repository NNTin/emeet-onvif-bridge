# Shared by the frigate skill's scripts. Sourced, not executed.
# shellcheck shell=bash
set -euo pipefail
umask 077

FRIGATE_HOST=frigate.nntin.xyz
FRIGATE_BASE="https://$FRIGATE_HOST"
BOT_ID=48604375 # nntin-bot, public GitHub account id
CACHE="${XDG_RUNTIME_DIR:-$HOME/.cache}/frigate-agent-auth"

die() { # CODE MESSAGE
  printf '%s: %s\n' "${0##*/}" "$2" >&2
  exit "$1"
}

for tool in curl jq; do command -v "$tool" >/dev/null || die 1 "$tool is not installed"; done

# curl with a bearer token that never shows up in the process list.
bearer_curl() { # TOKEN CURL_ARGS...
  local token=$1
  shift
  curl -q -sS --max-time 60 --proto '=https' -H @<(printf 'Authorization: Bearer %s\n' "$token") "$@"
}

github_token() {
  local token=${GH_TOKEN:-${GITHUB_TOKEN:-}}
  if [ -z "$token" ] && command -v gh >/dev/null; then token=$(gh auth token 2>/dev/null || true); fi
  [ -n "$token" ] || die 1 "no GitHub token: set GH_TOKEN or GITHUB_TOKEN, or log in with gh as nntin-bot"
  printf '%s' "$token"
}

exchange() {
  local github id answer token expires
  github=$(github_token)
  # Another account's token must not leave for Frigate's host.
  id=$(bearer_curl "$github" https://api.github.com/user | jq -r '.id // empty' 2>/dev/null) || true
  [ "$id" = "$BOT_ID" ] || die 1 "the GitHub token is refused or is not nntin-bot's; nothing was sent to $FRIGATE_HOST"
  answer=$(bearer_curl "$github" -X POST "$FRIGATE_BASE/agent-auth/token") || die 1 "$FRIGATE_HOST did not answer the token exchange"
  token=$(jq -r '.access_token // empty' <<<"$answer" 2>/dev/null) || true
  [ -n "$token" ] || die 1 "token exchange failed: $(jq -r '.error // "unexpected answer"' <<<"$answer" 2>/dev/null || echo 'no JSON')"
  expires=$(($(date +%s) + $(jq -r '.expires_in // 3600' <<<"$answer")))
  mkdir -p "$CACHE"
  printf '%s %s\n' "$expires" "$token" >"$CACHE/token.$$"
  mv "$CACHE/token.$$" "$CACHE/token"
}

# Sets SITE_TOKEN and SITE_TOKEN_EXPIRES_AT, valid for at least 10 more minutes.
load_token() {
  SITE_TOKEN='' SITE_TOKEN_EXPIRES_AT=0
  if [ -r "$CACHE/token" ]; then read -r SITE_TOKEN_EXPIRES_AT SITE_TOKEN <"$CACHE/token" || true; fi
  if [ -z "$SITE_TOKEN" ] || [ "$SITE_TOKEN_EXPIRES_AT" -lt $(($(date +%s) + 600)) ]; then
    exchange
    read -r SITE_TOKEN_EXPIRES_AT SITE_TOKEN <"$CACHE/token"
  fi
}
