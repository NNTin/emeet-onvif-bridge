---
name: frigate
description: >-
  Visit Frigate at frigate.nntin.xyz as nntin-bot with a GitHub token: call its API with curl, open it in Playwright or
  take a screenshot. Use when checking which cameras, detections or events Frigate has, whether it reaches a camera or
  its ONVIF (PTZ) control, or how it looks, or when a request to frigate.nntin.xyz ends at a login page.
---

# Frigate at frigate.nntin.xyz

Frigate (0.18) is behind authentik's login. Agents exchange the **nntin-bot** GitHub token (`GH_TOKEN`, `GITHUB_TOKEN` or
`gh auth token`) at `POST https://frigate.nntin.xyz/agent-auth/token` for a site token that is valid for 1 hour and is
sent as `Authorization: Bearer`. No other GitHub account is accepted. A missing or expired token gets a **302 to
`https://auth.nntin.xyz`**, not a 401.

The scripts do this. They need `bash`, `curl` and `jq`, and `gh` if no token is in the environment. With
`S=.claude/skills/frigate/scripts`:

| Command | Result |
| --- | --- |
| `$S/frigate-curl.sh /api/profile` | who you are; `"role":"admin"` means that access works |
| `$S/frigate-curl.sh /api/version` | the version |
| `$S/frigate-curl.sh /api/config \| jq '.cameras \| keys'` | the configured cameras |
| `$S/frigate-curl.sh /api/stats \| jq '.cameras, .detectors'` | pictures per second per camera, detection time |
| `$S/frigate-curl.sh '/api/events?limit=10'` | the latest detections |
| `$S/frigate-curl.sh /api/CAMERA/latest.jpg -o /tmp/camera.jpg` | a camera's current picture |
| `$S/frigate-curl.sh /api/CAMERA/ptz/info` | what Frigate knows of the camera's ONVIF control |
| `$S/frigate-curl.sh /api/logs/frigate` | the log |

All paths: [Frigate's HTTP API](https://docs.frigate.video/integrations/api/frigate-http-api).

## Scripts

- `frigate-curl.sh /PATH [-X METHOD] [--json DATA] [-o FILE]` takes only these options, so that the token cannot go
  anywhere else. It keeps the site token (mode 0600, `${XDG_RUNTIME_DIR:-$HOME/.cache}/frigate-agent-auth/`) and gets a new
  one when needed. Exit codes: 1 could not ask, 2 wrong arguments, 7 still a login page, 22 HTTP 400 or more.
- `with-frigate-token.sh -- COMMAND...` runs a command with `SITE_TOKEN`, `SITE_BASE`, `SITE_HOST` and
  `SITE_TOKEN_EXPIRES_AT`, valid for at least 10 more minutes.
- `screenshot.mjs [PATH] [FILE]` takes a picture of a page. Run it where Playwright is installed:

  ```sh
  npm install --no-save playwright && npx playwright install chromium
  $S/with-frigate-token.sh -- node $S/screenshot.mjs / /tmp/frigate.png
  ```

For a browser script of your own, copy how `screenshot.mjs` creates its context. The token must be in `extraHTTPHeaders`:
headers set in a `route` handler do not reach Frigate's WebSocket, and live data then stays away. Because these headers go
to every site, block all other origins as it does.

## Rules

- **This repository is public.** Never commit or post camera pictures, screenshots that show the home, logs with network
  addresses, or a token.
- Never print the GitHub token or the site token. Send them only to `api.github.com` and `frigate.nntin.xyz`.
- Do not use the login page of auth.nntin.xyz. Reuse the kept site token: exchanges are limited to 30 a minute.
- nntin-bot is an administrator in Frigate. Read freely, but move a camera, delete events or restart Frigate only when the
  task asks for it.
- Cameras and settings are changed in Frigate itself (Settings > Camera management, or `PUT /api/config/set`), only when the
  task asks for it. Frigate reaches a camera only by IP address in the home network, on port 554 or 8554 (RTSP) and 80, 8000
  or 8080 (ONVIF, snapshots). Other ports need a change in the private repository `NNTin/lair.nntin.xyz`, see
  `docs/frigate/deployment.md` there.
- `/api/config/raw`, `/api/logs/nginx` and Frigate's configuration editor can show camera passwords: never print or post them.
