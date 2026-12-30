# AGENTS.md

Guidance for coding agents (and humans) working on emeet-onvif-bridge.
Design and plan: issue #5; one step issue per pull request (#6 to #10).

## Decisions

- **API, not CLI** (#3). The bridge talks to emeet-pixyd only through its HTTP
  JSON API (`/api/*`, described by `/openapi.json`). The command line over SSH
  is for debugging only. Missing capabilities are requested upstream rather
  than worked around with the CLI.
- **Consumer-driven contract** (#4). Every pixyd operation the bridge uses
  (and `GET /api/stream`, which go2rtc reads) is listed in
  `pixyd.RequiredOperations`, covered by a Pact consumer test and
  checked against the provider's OpenAPI description. See
  `contracts/README.md`. A new pixyd call needs all three.
- **Language**: Go. The pixyd client is generated with oapi-codegen from the
  pinned spec; do not edit `*.gen.go`, run `go generate ./...`.
- **Where it runs**: supported on the emeet-pixyd host (the Pi; pixyd
  listens on 127.0.0.1 only) only, with go2rtc on the same host. Running
  elsewhere (an SSH local forward to pixyd, `-rtsp-host` for go2rtc on
  another machine, go2rtc without the bridge) is out of scope until a later
  iteration (#1 stays open for it). The code for it stays (`-pixyd-url` is a
  setting, `-rtsp-host` puts go2rtc's IP into stream URIs), but it is
  unsupported and untested; do not build on it.
- **Video**: the bridge does not stream itself. go2rtc on the camera host is
  the only reader of pixyd's MJPEG stream and serves it as RTSP; Frigate
  converts it to H.264. pixyd serves several viewers since
  [NNTin/emeet-pixyd#4](https://github.com/NNTin/emeet-pixyd/issues/4), so
  another reader no longer takes go2rtc's stream, but the deployment keeps
  one reader.
- **v1 scope**: manual PTZ (continuous, relative, absolute) and presets.
  Frigate's ONVIF autotracking is not a goal (the camera tracks by itself;
  Frigate does object detection). `GetStatus` MoveStatus is a travel-time
  estimate for now; it should come from pixyd's `settled` and target age
  once NNTin/emeet-pixyd#5 provides them.
- **Privacy follows Frigate's camera switch** (package `privacy`, opt-in
  with `-frigate-url`): off puts pixyd into privacy, on leaves it for idle.
  It reads Frigate's `/api/config`, not go2rtc's consumers (which cannot
  tell Frigate from other viewers). Privacy is the safe state: off is
  enforced every poll, on opens only after a stable delay and on a reason;
  see the README. While off, the follower also switches gesture control
  off (best effort, read back with sync; an ignored write is logged once).
  pixyd's privacy, gesture-off and sync calls are in the contract.
- **Gesture presets** (opt-in, `-gesture-presets`): two pseudo-presets,
  `gesture-on` and `gesture-off` by default, let Frigate's preset menu
  switch hand-gesture control through pixyd's `gesture-on`/`gesture-off`
  (in the contract). They are listed after pixyd's presets, cannot be saved
  or removed, and hide a pixyd preset of the same name (logged). After each
  switch the bridge reads the setting back (`POST /api/sync`, then the
  status) and faults when the camera did not take it. pixyd builds before
  9cec943 sent a wrong gesture command that the camera ignored
  ([NNTin/emeet-pixyd#8](https://github.com/NNTin/emeet-pixyd/issues/8),
  fixed by [NNTin/emeet-pixyd#9](https://github.com/NNTin/emeet-pixyd/pull/9));
  keep the fault, fake-pixyd's ignore-gesture-writes mode and its tests for
  that path. Frigate reads presets at startup: restart it after enabling
  them.
- **Authentication**: WS-Security PasswordDigest only; PasswordText is
  refused (`wsse.ErrPasswordText`). Frigate 0.18.4 sends Digest unless a
  camera sets `onvif.tls_insecure`.

## Safety rules for the camera

- Refuse PTZ while pixyd reports `camera: privacy` or `tracking`, gesture
  control on, or the camera offline. This check
  belongs to the ONVIF PTZ service (`guard` in `internal/onvif/ptz.go`),
  which reads the daemon status before every move and during continuous
  moves; `internal/pixyd` only enforces request limits (device ranges,
  `TiltSafeMin`, preset names). Moves start from the position pixyd reports,
  never from the bridge's own idea of it: other things move the head too.
- Never move tilt to -85° or below (the firmware's tilt-down privacy trap);
  `pixyd.Client.SetTilt` refuses anything below `pixyd.TiltSafeMin` (-84).
- Gesture presets: `gesture-off` is always allowed (only an offline camera
  fails it); `gesture-on` is refused unless pixyd reports the camera online
  and out of privacy mode. pixyd does not check the mode itself, and what the
  firmware's gestures do in privacy mode is undocumented (see
  `docs/hardware.md`). Do not relax this without a hardware test.
- Never use `preset push` / `preset pull` (hardware slots).
- On real hardware, follow `.claude/skills/emeet-pixy-camera` (note the
  starting state, restore privacy mode after any test that streams).

## Public repository

Never commit camera images, screenshots of the home, logs with network
addresses, credentials or tokens. Keep host addresses out of code, tests,
docs and commit messages.

## Commands

```sh
go test ./...
go vet ./...
go generate ./...                                   # pixyd client
go test -tags pact ./internal/pixyd/                # needs cgo + libpact_ffi
go test -tags pact ./internal/fakepixyd/            # pact against fake-pixyd, same needs
scripts/verify-real-pixyd.sh [SRC]                  # pact against a real pixyd build, no camera; same needs + git
scripts/verify-contract.sh                          # needs node + jq
tests/frigate-onvif/run.sh                          # needs uv, or python3 with onvif-zeep-async 4.0
nix flake check -L                                  # packages + NixOS VM test (needs KVM)
```

After a change to `go.mod` or `go.sum`, update `nix/vendor-hash.nix` (the
CI nix job prints the right hash when it is stale).

`tests/frigate-onvif/probe.py` replays the ONVIF calls of Frigate 0.18.4
(`frigate/ptz/onvif.py`, the Add camera probe in `frigate/api/camera.py`)
with the library Frigate pins, in lenient and strict zeep mode. zeep stops
reading a sequence at the first unexpected element, even when lenient, so
keep response elements in ONVIF schema order. A new ONVIF operation Frigate
uses belongs in the probe. `run.sh` passes `--pixyd` so the probe checks the
moves on fake-pixyd (its `/fake/` test control) and the privacy refusal, and
`--gesture-presets` (the bridge runs with `-gesture-presets`) so it checks
that Frigate's preset map holds the gesture presets and that they switch
gesture control.

Install the Pact FFI library with
`go install github.com/pact-foundation/pact-go/v2@v2.9.2 && pact-go install --libDir DIR`,
then set `CGO_LDFLAGS=-LDIR` and `LD_LIBRARY_PATH=DIR`.
