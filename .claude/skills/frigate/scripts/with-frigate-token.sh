#!/usr/bin/env bash
# with-frigate-token.sh -- COMMAND...
#
# Run a command with SITE_TOKEN, SITE_BASE, SITE_HOST and SITE_TOKEN_EXPIRES_AT set, for example a browser script.
# shellcheck source-path=SCRIPTDIR source=common.sh
. "$(dirname "${BASH_SOURCE[0]}")/common.sh"

[ $# -ge 2 ] && [ "$1" = -- ] || die 2 "usage: ${0##*/} -- COMMAND..."
shift
load_token
unset GH_TOKEN GITHUB_TOKEN # the command needs only the site token
export SITE_TOKEN SITE_TOKEN_EXPIRES_AT SITE_BASE=$FRIGATE_BASE SITE_HOST=$FRIGATE_HOST
exec "$@"
