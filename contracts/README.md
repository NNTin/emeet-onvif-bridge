# Contracts

The bridge is the **consumer** of emeet-pixyd's HTTP JSON API; emeet-pixyd is
the **provider**. The contract is consumer-driven: it holds only what the
bridge sends and reads, plus `GET /api/stream`, which go2rtc reads the live
view from in the deployment (see [The live view](#the-live-view)).

| Path | What it is |
| --- | --- |
| `provider/emeet-pixyd.openapi.json` | The provider's OpenAPI description, pinned at the emeet-pixyd build the bridge is tested with: commit `9cec9439896b8f7586734de2e2c56b4f92d8e4bd` of [NNTin/emeet-pixyd](https://github.com/NNTin/emeet-pixyd) (`website/public/openapi.json`, `info.version` is `dev` in the repository and the commit SHA on a nix build). The pixyd client in `internal/pixyd/pixydapi` is generated from it. |
| `provider/emeet-pixyd.rev` | The same commit, read by CI and `scripts/verify-real-pixyd.sh` to build the real daemon. |
| `pacts/emeet-onvif-bridge-emeet-pixyd.json` | The consumer pact (Pact specification v3), written by the consumer tests in `internal/pixyd/pact_test.go`. Do not edit it by hand. |

## How it is checked

1. `go test -tags pact ./internal/pixyd/` drives the bridge's real pixyd client
   against a Pact mock server for every operation the bridge uses
   (`pixyd.RequiredOperations`) and rewrites the pact. CI fails when the
   committed pact differs from the regenerated one.
2. `go test -tags pact ./internal/fakepixyd/` replays the committed pact
   against the fake daemon (`internal/fakepixyd`, served by `cmd/fake-pixyd`)
   with the pact-go provider verifier, so the fake used by the Frigate probe
   and other integration tests keeps the same contract as the real
   emeet-pixyd. The verifier sets up each interaction's provider state through
   the fake's state handler (`providerStates` in `internal/fakepixyd`), which
   resets the daemon first; the test fails when the pact names a state the
   fake does not know. CI runs it in its own job. Do not run it in the same
   `go test` invocation as step 1, which rewrites the pact file. When the
   fake fails the pact, fix the fake, not the pact.
3. `scripts/verify-contract.sh [SPEC]` checks every interaction of the pact
   (paths, methods, request bodies, status codes, response bodies) against a
   provider spec with
   [swagger-mock-validator](https://github.com/pactflow/swagger-mock-validator).
   CI runs it against the pinned spec on every change, and a scheduled
   workflow runs it daily against the latest spec of NNTin/emeet-pixyd and
   LarsArtmann/emeet-pixyd.
4. `scripts/verify-real-pixyd.sh [SRC]` builds a real emeet-pixyd (by
   default NNTin/emeet-pixyd at the pinned commit, otherwise the checkout
   SRC) like its release (`CGO_ENABLED=0`, `-trimpath`,
   `-X main.buildVersion`) and runs `internal/realpixyd`: the daemon is
   started on loopback with a temporary state directory and the update check
   off, on a machine without a camera, and the pact-go provider verifier
   replays the interactions whose provider state that daemon really is in
   (see below). Nothing is faked in the daemon; the state handler only checks
   that `/api/status` reports the camera offline, and the test refuses to run
   when a camera is connected. CI runs it in its own job against the pinned
   commit, and the scheduled workflow against NNTin and LarsArtmann master.
   emeet-pixyd has no simulator mode and is used as it is, so the interactions
   that need a connected camera are verified against fake-pixyd only.
5. At startup, and with `emeet-onvif-bridge check`, the bridge fetches the
   running daemon's `/openapi.json` and reports required operations it lacks.

There is no Pact broker.

### Provider states

| State (`Given`) | How fake-pixyd sets it up |
| --- | --- |
| the camera is online and idle | reset: online, idle, centered, no presets |
| the camera is offline | reset, then the camera is disconnected |
| the camera is online and a preset named door exists | reset, then preset `door` at pan -40, tilt 5, zoom 120 |
| the camera is online and no preset named xyz exists | reset |
| the camera is online and in privacy mode | reset, then the mode is `privacy` |
| the camera is online and another client is streaming | reset, then the only stream slot is marked as taken |

For the verification, fake-pixyd ends every live view after one frame
(`SetStreamFrameLimit`), because the verifier reads the whole response.

A consumer test with a new state needs a matching entry in `providerStates`,
and an entry in `verifiedStates` or `skippedStates` in
`internal/realpixyd` (the test fails on a state in neither).

### Real emeet-pixyd build versus fake-pixyd

Without a camera, emeet-pixyd reports the camera offline (`online: false`,
`camera: privacy`, health 503), answers position reads, moves, center,
preset saves, the privacy and idle commands, gesture-on, gesture-off and sync with `device.not_found` (503;
the mode intent does not change) and the live view with
`stream.no_device` (503; the stream checks the device before privacy). Only
the state "the camera is offline" is therefore reachable on a real build in
CI.

| Interactions | Real build | fake-pixyd |
| --- | --- | --- |
| the camera is offline: health probe (503), daemon status (`online: false`), pan move, privacy and idle, gesture on and off, sync (503 `device.not_found`), live view (503 `stream.no_device`) | verified | verified |
| the camera is online and idle: health, status, position, center, absolute pan, tilt and zoom, privacy on, gesture on and off, sync, live view (200 `multipart/x-mixed-replace`) | skipped: need a connected camera | verified |
| the camera is online and in privacy mode: idle (leave privacy), live view (503 `stream.privacy`) | skipped: without a camera the mode write fails and the stream answers `stream.no_device` first | verified |
| the camera is online and a preset named door exists: list, save, load, delete | skipped: a preset cannot be saved without a camera, and the state says online | verified |
| the camera is online and no preset named xyz exists: load xyz (404) | skipped: the state says online; pixyd without a camera is offline | verified |

The skipped interactions are listed by name as skipped subtests in the test
output (`go test -v`).

### Privacy on and off

Frigate's camera switch decides privacy: off covers the lens with
`POST /api/privacy` (`enablePrivacy`), on leaves privacy with
`POST /api/idle` (`stopTracking`: lens open, head still). Both answer an
`Action` with the new status, or 503 `device.not_found` without a camera, in
which case the bridge tries again later. `togglePrivacy` and `startTracking`
are not used: a toggle cannot be retried safely, and tracking would move the
head.

### Gesture control on and off

With `-gesture-presets`, two pseudo-presets switch hand-gesture control:
`POST /api/gesture-on` (`enableGesture`) and `POST /api/gesture-off`
(`disableGesture`). Both answer an `Action` whose status carries `gesture`,
or 503 `device.not_found` without a camera. pixyd does not check the camera
mode for them; the bridge refuses gesture-on in privacy mode (see the
README). `toggleGesture` is not used: a toggle cannot be retried safely.

The camera can ignore the write while pixyd still answers with the new
setting: builds before the pinned commit sent a wrong gesture command
([NNTin/emeet-pixyd#8](https://github.com/NNTin/emeet-pixyd/issues/8),
fixed by [NNTin/emeet-pixyd#9](https://github.com/NNTin/emeet-pixyd/pull/9)).
So after each one the bridge calls `POST /api/sync` (`syncState`), which
re-asserts the believed camera mode and adopts the gesture setting from the
camera, and reads `GET /api/status`. Without a camera sync answers 503
`device.not_found`.

### The live view

`GET /api/stream` (operation `getStream`) is read by go2rtc, not by the
bridge, but the deployment depends on it, so it is in
`pixyd.RequiredOperations` and the pact. The bridge's `Client.OpenStream`
sends the same request for the consumer tests. The contract holds the
status and the content type, not the frames:

- 200 with `Content-Type: multipart/x-mixed-replace; boundary=frame`. The
  value is matched exactly: Pact compares `Content-Type` as a media type with
  its parameters and fails a regex matcher on it even for an equal value.
- 503 with a problem body and the code `stream.no_device` (camera offline)
  or `stream.privacy` (privacy mode).

At the pinned commit pixyd serves any number of viewers from one capture
([NNTin/emeet-pixyd#4](https://github.com/NNTin/emeet-pixyd/issues/4)), so
there is no "another client is streaming" refusal any more; older builds
answered `stream.in_use` and, briefly, `stream.retry_cooldown`. pixyd can
also refuse with `stream.ffmpeg_missing`, `stream.start_error`,
`stream.pipe_error`, `stream.no_first_frame`, `stream.not_supported` and
`stream.shutdown` (see the quirks below). The
consumer treats every 503 the same way, whatever the code: the stream is
unavailable for now. go2rtc logs the failed source and opens it again on the
next consumer request, and Frigate's ffmpeg reconnects to go2rtc; nothing in
the bridge depends on the stream. `pixyd.StreamRefusalCodes` lists the known
codes, and `TestOpenStreamRefusals` checks the client returns each of them,
and an unknown one, as a 503 error with its code.

### Outside the pact

Snapshots come from go2rtc's frame endpoint by default. When
`-snapshot-source` points at pixyd's `GET /api/snapshot` instead, the bridge
only passes the image through; that call is not in the pact.

## Updating the pinned spec

When the bridge is moved to a newer emeet-pixyd build:

```sh
gh api "repos/NNTin/emeet-pixyd/contents/website/public/openapi.json?ref=<sha>" \
  --jq .content | base64 -d > contracts/provider/emeet-pixyd.openapi.json
go generate ./...
scripts/verify-contract.sh
```

and update the commit above and in `provider/emeet-pixyd.rev`, then run
`scripts/verify-real-pixyd.sh`.

## Known provider spec quirks

- `info.license` is `{"name": "MIT"}` without the `url` or `identifier` that
  OpenAPI 3.1 requires; `scripts/verify-contract.sh` drops it before
  validating.
- The 503 response of `GET /api/health` is declared with the `Health` schema
  (which is what the daemon sends), but its example is a problem-details body.
- `GET /api/stream` describes its 503 codes only in the operation's
  description (`stream.no_device`, `stream.privacy`, `stream.ffmpeg_missing`,
  `stream.start_error`, `stream.pipe_error`, `stream.no_first_frame`,
  `stream.not_supported`, `stream.shutdown` at the pinned commit). The
  spec's `Problem` schema leaves `code` open, so the pact stays valid; the
  consumer must not assume the list is complete.
