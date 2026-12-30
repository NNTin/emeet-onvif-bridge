# emeet-onvif-bridge

An ONVIF-compatible front end for an EMEET PIXY camera driven by
[emeet-pixyd](https://github.com/NNTin/emeet-pixyd), so that
[Frigate](https://frigate.video) can add the camera and control it with ONVIF
PTZ. Design: [#5](https://github.com/NNTin/emeet-onvif-bridge/issues/5).

> Status: v1. Manual PTZ (continuous, relative, absolute zoom) and presets
> work from Frigate 0.18.4 on a real PIXY; see [docs/hardware.md](docs/hardware.md)
> for the measurements. Frigate's ONVIF autotracking is not a goal: the camera
> tracks by itself, and Frigate's job is object detection on its feed.

## How it fits together

```
Frigate ──ONVIF :8000──▶ emeet-onvif-bridge ──HTTP JSON──▶ emeet-pixyd (127.0.0.1:8090) ──▶ PIXY
        ──RTSP  :8554──▶ go2rtc ──────────────MJPEG────────┘
```

emeet-pixyd listens on 127.0.0.1 only and has no authentication. The bridge
is supported on the emeet-pixyd host only (the Pi the camera is plugged
into), together with go2rtc. Running it on another machine (an SSH forward
to pixyd, `-rtsp-host`, go2rtc without the bridge) is out of scope for now
and untested; see [#1](https://github.com/NNTin/emeet-onvif-bridge/issues/1).

The bridge does not stream video. go2rtc on the camera host is the only
reader of emeet-pixyd's MJPEG stream (builds before
[NNTin/emeet-pixyd#4](https://github.com/NNTin/emeet-pixyd/issues/4) allow
one viewer; newer ones share one capture among several) and serves it
as MJPEG over RTSP, without re-encoding; Frigate converts it to H.264. go2rtc
reads the stream only while a client watches, and pixyd refuses it in
privacy mode. Snapshots come from go2rtc's frame endpoint on loopback, so
they share that one reader.

## Safety

- Tilt is never sent below -84° (`pixyd.TiltSafeMin`): at -85° and below the
  firmware's tilt-down privacy trap covers the lens. Enforced in
  `internal/pixyd`.
- PTZ is refused while emeet-pixyd reports privacy or tracking mode,
  gesture control on, or the camera offline. The PTZ service (`internal/onvif/ptz.go`) reads the daemon
  status before every move and before every step of a continuous move,
  which then stops. Reading the status and `Stop` always work. Discrete
  moves send only the axes they name.
- Gesture control, the camera's own tracking, presets stored in the camera
  and reconnects can move the head without the bridge, so every move starts
  from the position pixyd reports, a `ContinuousMove` too (also one that
  changes a running move).
- The optional gesture presets (`-gesture-presets`, below) switch
  gesture control off at any time, but on only while pixyd reports the
  camera online and out of privacy mode: what the firmware's gestures do in
  privacy mode is not documented, and one might open the lens. While
  gesture control is on, PTZ stays refused.
- The PTZ tilt range ends at -84° too: the absolute Y range starts at
  -0.9333, and relative and continuous moves stop there. `GotoPreset`
  refuses a preset (saved outside the bridge) with a lower tilt.

## Usage

```sh
go build ./cmd/emeet-onvif-bridge
./emeet-onvif-bridge check                 # is the daemon's API compatible?
printf '%s\n' 'a-dedicated-password' > onvif-password && chmod 600 onvif-password
./emeet-onvif-bridge -username onvif -password-file onvif-password
./emeet-onvif-bridge jwk frigate-jwt.key   # public JWK of the -frigate-key-file key
```

ONVIF endpoints (SOAP 1.2, WS-UsernameToken with PasswordDigest; PasswordText
is refused with a `NotAuthorized` fault that says so): `/onvif/device_service`, `/onvif/media_service` and
`/onvif/ptz_service` on the listen port. `GetSystemDateAndTime` is the only operation answered without
credentials; anything not implemented gets an `ActionNotSupported` fault.

### PTZ

One PTZ node and configuration, in the generic spaces: absolute position
(pan -1..1 = -150..150°, tilt -0.9333..1 = -84..90°, zoom 0..1 = 100..150%),
relative translation and continuous velocity (-1..1). Frigate finds the
features `pt`, `zoom`, `pt-r`, `zoom-r` and `zoom-a`; FOV relative moves
(`pt-r-fov`, which only Frigate's autotracking uses) are not offered.

- emeet-pixyd only moves to absolute positions, so `ContinuousMove` is
  emulated: the bridge steps the axes every 150 ms at velocity × the motor
  speed until `Stop`, the end of the range or the timeout (`Timeout`, by
  default 10 s).
- emeet-pixyd does not report whether the motors move. `GetStatus` reports
  `MOVING` while a continuous move runs and for the estimated travel time of
  a discrete move, from `-pan-speed`, `-tilt-speed` and `-zoom-speed`. This
  estimate is a stopgap: MoveStatus should come from pixyd's `settled` flag
  and target age once [NNTin/emeet-pixyd#5](https://github.com/NNTin/emeet-pixyd/issues/5)
  provides them.
- Presets are emeet-pixyd's presets (at most 16); the preset token is its
  name (1-32 characters, no whitespace). `SetPreset` without a name picks
  `preset1`, `preset2`, ...; with an existing preset's token it overwrites it.
- The home position is the center (`GotoHomePosition`); it is fixed.
- With `-gesture-presets`, `GetPresets` also lists two pseudo-presets,
  `gesture-on` and `gesture-off` (names set with `-gesture-on-preset` and
  `-gesture-off-preset`), after pixyd's presets, without a position.
  `GotoPreset` on them switches the camera's hand-gesture control
  (pixyd's `gesture-on` / `gesture-off`) instead of moving, then has pixyd
  read the setting back from the camera (`POST /api/sync`, then the status)
  and fails with "camera did not accept gesture-off" (or -on) when the camera
  did not take it; `SetPreset` and
  `RemovePreset` refuse them, and a generated preset name skips them. A
  pixyd preset with the same name is hidden from ONVIF clients, with a
  warning in the log; rename one of them.

Use credentials dedicated to the bridge: Frigate's Add camera dialog puts
them into the stream URL, which ends up in Frigate's log. The same user and
password protect the RTSP stream and the snapshots.

Service addresses and stream URIs carry the IP address the client connected
to (Frigate's pod has no DNS), unless `-advertise-host` sets one.

| Flag | Environment | Default |
| --- | --- | --- |
| `-pixyd-url` | `EMEET_ONVIF_BRIDGE_PIXYD_URL` | `http://127.0.0.1:8090` (another host is out of scope for now, #1) |
| `-listen` | `EMEET_ONVIF_BRIDGE_LISTEN` | `:8000` |
| `-username` | `EMEET_ONVIF_BRIDGE_USERNAME` | `onvif` |
| `-password-file` | `EMEET_ONVIF_BRIDGE_PASSWORD_FILE` | `$CREDENTIALS_DIRECTORY/password` (systemd `LoadCredential=password:...`) |
| `-advertise-host` | `EMEET_ONVIF_BRIDGE_ADVERTISE_HOST` | the address the client connected to (must be an IP) |
| `-advertise-port` | `EMEET_ONVIF_BRIDGE_ADVERTISE_PORT` | the port the client connected to |
| `-rtsp-host` | `EMEET_ONVIF_BRIDGE_RTSP_HOST` | the advertised host. For go2rtc on another machine than the bridge; unsupported and untested for now (#1) |
| `-rtsp-port` | `EMEET_ONVIF_BRIDGE_RTSP_PORT` | `8554` |
| `-rtsp-path` | `EMEET_ONVIF_BRIDGE_RTSP_PATH` | `pixy` |
| `-video-width`, `-video-height`, `-video-frame-rate` | `EMEET_ONVIF_BRIDGE_VIDEO_*` | `640`, `360`, `20` (reported in the media profile; emeet-pixyd delivers about 20 new pictures/s) |
| `-gesture-presets` | `EMEET_ONVIF_BRIDGE_GESTURE_PRESETS` | `false`; `true` lists the gesture pseudo-presets (PTZ, above) |
| `-gesture-on-preset`, `-gesture-off-preset` | `EMEET_ONVIF_BRIDGE_GESTURE_ON_PRESET`, `..._GESTURE_OFF_PRESET` | `gesture-on`, `gesture-off` |
| `-pan-speed`, `-tilt-speed` | `EMEET_ONVIF_BRIDGE_PAN_SPEED`, `..._TILT_SPEED` | `50`, `50` degrees per second (measured, see [docs/hardware.md](docs/hardware.md)) |
| `-zoom-speed` | `EMEET_ONVIF_BRIDGE_ZOOM_SPEED` | `100` zoom percent per second (measured) |
| `-snapshot-source` | `EMEET_ONVIF_BRIDGE_SNAPSHOT_SOURCE` | `http://127.0.0.1:1984/api/frame.jpeg?src=RTSP_PATH` (go2rtc); `off` disables snapshots |
| `-frigate-url` | `EMEET_ONVIF_BRIDGE_FRIGATE_URL` | empty: off; Frigate's base URL makes its camera switch the privacy switch (below) |
| `-frigate-camera` | `EMEET_ONVIF_BRIDGE_FRIGATE_CAMERA` | `pixy` |
| `-frigate-auth` | `EMEET_ONVIF_BRIDGE_FRIGATE_AUTH` | `none`; or `client-assertion` (recommended), `client-credentials`, `basic`, `frigate-login`, `token-file` (below) |
| `-frigate-token-url`, `-frigate-client-id` | `EMEET_ONVIF_BRIDGE_FRIGATE_TOKEN_URL`, `..._FRIGATE_CLIENT_ID` | `client-assertion`, `client-credentials`: the OAuth2 token endpoint and client id |
| `-frigate-key-file`, `-frigate-key-id` | `EMEET_ONVIF_BRIDGE_FRIGATE_KEY_FILE`, `..._FRIGATE_KEY_ID` | `client-assertion`: the P-256 private key (PEM) and its kid (default: the RFC 7638 thumbprint) |
| `-frigate-scope` | `EMEET_ONVIF_BRIDGE_FRIGATE_SCOPE` | `client-assertion`, `client-credentials`: the token request's scope, default `openid profile` (empty: none) |
| `-frigate-jwt-issuer`, `-frigate-jwt-subject`, `-frigate-jwt-audience` | `EMEET_ONVIF_BRIDGE_FRIGATE_JWT_ISSUER`, `..._SUBJECT`, `..._AUDIENCE` | `client-assertion`: the assertion's `iss`, `sub` (default: the client id) and `aud` (default: the token URL) |
| `-frigate-user`, `-frigate-password-file` | `EMEET_ONVIF_BRIDGE_FRIGATE_USER`, `..._FRIGATE_PASSWORD_FILE` | the account and its password or app password |
| `-frigate-token-file` | `EMEET_ONVIF_BRIDGE_FRIGATE_TOKEN_FILE` | `token-file`: a bearer token rotated by another process, re-read before every request |
| `-frigate-poll`, `-frigate-grace`, `-frigate-on-delay` | `EMEET_ONVIF_BRIDGE_FRIGATE_POLL`, `..._GRACE`, `..._ON_DELAY` | `3s`, `30s`, `5s` |
| `-log-level` | `EMEET_ONVIF_BRIDGE_LOG_LEVEL` | `info` |

The password is only read from a file, never from a flag or an environment
variable. Surrounding whitespace (such as the final line break) is ignored,
both in the file and in the credentials clients send.

### Snapshots

`GetSnapshotUri` points at `/onvif/snapshot.jpg` on the ONVIF port. It needs
HTTP Digest (MD5 or SHA-256, what onvif-zeep-async uses) or Basic
authentication with the ONVIF credentials, answers 503 in privacy mode or
while the camera is offline, and fetches one frame from the snapshot source
for each request.

## NixOS

The flake provides the packages and the module `services.emeet-onvif-bridge`,
which runs the bridge and go2rtc as two hardened systemd services (dynamic
users, read-only system, no capabilities). Both get the password through
systemd's `LoadCredential`; it is never in the Nix store, a unit file or a
command line.

```nix
{
  inputs.emeet-onvif-bridge.url = "github:NNTin/emeet-onvif-bridge";

  # in the camera host's configuration:
  imports = [ inputs.emeet-onvif-bridge.nixosModules.default ];
  services.emeet-onvif-bridge = {
    enable = true;
    passwordFile = "/run/secrets/emeet-onvif-bridge"; # outside the store
    openFirewall = true; # TCP 8000 (ONVIF, snapshots) and 8554 (RTSP)
  };
}
```

go2rtc's API listens on 127.0.0.1:1984; WebRTC, SRTP and RTMP are off, so
only ONVIF and RTSP are reachable from the network. Restrict them to the LAN
with the host's firewall rules instead of `openFirewall` where needed.

Only the module's defaults on the emeet-pixyd host are supported. The
options for a bridge on another machine than the camera (`pixydUrl` pointing
at an SSH local forward, `go2rtc.enable = false`, `rtsp.host`) are out of
scope for now and untested
([#1](https://github.com/NNTin/emeet-onvif-bridge/issues/1)).

Without NixOS, a go2rtc configuration equivalent to the module's:

```yaml
api: { listen: "127.0.0.1:1984" }
rtsp: { listen: ":8554", username: onvif, password: "the bridge password" }
webrtc: { listen: "" }
srtp: { listen: "" }
streams:
  pixy: http://127.0.0.1:8090/api/stream
```

## Frigate

Tested with Frigate 0.18.4.

1. Settings > Camera management > Add camera: enter the camera host's IP,
   port 8000 and the bridge's user and password, and let the wizard probe
   ONVIF. It finds the EMEET PIXY with PTZ and offers the RTSP stream
   `rtsp://USER:PASSWORD@IP:8554/pixy`.
2. The wizard does not keep the ONVIF settings. Add them to the camera
   afterwards (settings page or configuration editor), otherwise Frigate
   shows no PTZ controls:

   ```yaml
   cameras:
     pixy:
       onvif:
         host: IP
         port: 8000
         user: USER
         password: PASSWORD
   ```

3. The stream is MJPEG. With Frigate's global `preset-vaapi`, the VAAPI
   decoder fails on it every 30 s or so ("Failed to sync surface", seen with
   go2rtc 1.9.14 and 1.11; see [docs/hardware.md](docs/hardware.md)); decode
   it in software, which costs about 2 % of a CPU at 640x360 and 5 fps:

   ```yaml
   cameras:
     pixy:
       ffmpeg:
         hwaccel_args: []
   ```

   Leave `onvif.tls_insecure` unset: with it, Frigate sends the password as
   PasswordText, which the bridge refuses.

4. Restart Frigate. `/api/pixy/ptz/info` then lists the features `pt`,
   `zoom`, `pt-r`, `zoom-r`, `zoom-a` and the presets.

In privacy mode pixyd refuses the stream, so Frigate shows the camera as
offline until privacy is turned off; PTZ is refused as well.

### Gesture control from Frigate's preset menu

With `-gesture-presets` (NixOS: `services.emeet-onvif-bridge.gesturePresets.enable`),
Frigate's PTZ preset menu for the camera shows `gesture-on` and
`gesture-off` next to the presets saved in the camera. Choosing
`gesture-on` lets the camera be moved by hand gestures, and Frigate's PTZ
arrows and zoom are then refused ("gesture control is on") until
`gesture-off` is chosen. Neither moves the head. `gesture-on` is refused
while the camera is in privacy mode (switched off in Frigate); `gesture-off`
always works while the camera is online. Frigate reads the presets when it
starts: restart Frigate after enabling the option or renaming the presets.

Use emeet-pixyd 9cec943 or newer. Older builds sent a wrong gesture command
that the camera ignored: pixyd answered "gesture off", but reading the camera
back (`POST /api/sync`) found gesture control still on, in privacy and in
idle ([NNTin/emeet-pixyd#8](https://github.com/NNTin/emeet-pixyd/issues/8),
fixed by [NNTin/emeet-pixyd#9](https://github.com/NNTin/emeet-pixyd/pull/9)).
The bridge still checks every switch: when the camera does not take it,
choosing `gesture-off` fails with "camera did not accept gesture-off", the
warning is logged, and since pixyd then knows gesture control is on, PTZ
stays refused.

### The camera switch in Frigate is the privacy switch

With `-frigate-url` set (NixOS: `frigate.url`), turning the camera off in
Frigate's UI puts emeet-pixyd into privacy mode (`POST /api/privacy`: lens
covered, no stream), and turning it on leaves privacy (`POST /api/idle`:
lens open, head still). The bridge stays out of the video path; it reads
Frigate's switch (`cameras.<camera>.enabled` in `GET /api/config`, which
holds the live value of the UI toggle) every 3 s and writes pixyd's mode.

Privacy is the safe state:

- Off is enforced on every poll, at once: switched off, Frigate without a
  camera of that name, Frigate unreadable for longer than `-frigate-grace`
  (30 s), or not read yet since the bridge started. A lens opened by
  something else while the camera is off is covered again.
- On opens the lens only after the switch has read on for
  `-frigate-on-delay` (5 s), so flapping never opens it, and only when there
  is a reason: the switch turned on, the bridge started, or pixyd came back
  after being unreachable (a restart can reset its mode). Privacy set in
  pixyd itself (its web UI or automatic mode) while the camera is on in
  Frigate is respected until the camera is switched off and on in Frigate.
  Tracking is left alone.
- While the camera is off, hand-gesture control is switched off too, best
  effort (what a gesture does in privacy mode is undocumented): with
  `POST /api/gesture-off`, then read back with `POST /api/sync` and the
  status. A camera that does not take it (pixyd before 9cec943, above) is
  logged once and not retried until gesture control reads off or the camera
  is switched on and off again in Frigate; privacy does not depend on it.
- A bridge restart while the camera is on and open sends nothing, so there
  is no privacy blip. A failed write (pixyd unreachable, the camera
  unplugged) is retried on the next poll.
- Other RTSP clients play no part: only Frigate's switch counts.

Frigate's `/api/config` needs an authenticated user (any role); give the
bridge a viewer account of its own. `-frigate-auth` selects how:

- `client-assertion` (recommended): Frigate behind authentik (or another
  OAuth2 provider), and no shared secret. The camera host has an ECDSA
  P-256 key of its own (`-frigate-key-file`, PEM, made for example with
  `openssl genpkey -algorithm EC -pkeyopt ec_paramgen_curve:P-256`), and
  the provider trusts its public key, which
  `emeet-onvif-bridge jwk [-kid KID] KEY-FILE` prints as a JWK (with the
  kid; no private part). For each access token the bridge signs a client
  assertion (RFC 7523, ES256: `iss`, `sub`, `aud`, `iat` one minute in the
  past, `exp` three minutes ahead, a random `jti`, no `nbf`; header `kid`)
  and posts the client-credentials grant to `-frigate-token-url` with
  `client_id` = `-frigate-client-id`,
  `client_assertion_type=urn:ietf:params:oauth:client-assertion-type:jwt-bearer`,
  `client_assertion` and `scope` = `-frigate-scope` (default
  `openid profile`, so Frigate sees the account's name and groups rather
  than only its default role; empty sends none). authentik refuses an `iat`
  in the future, and the Pi has no real-time clock: the backdated `iat`
  tolerates a clock up to a minute fast. A refused request (HTTP 400) is
  logged with a hint (clock skew, or a key the provider does not trust). `iss` and `sub` default to the client id, `aud`
  to the token URL; `-frigate-jwt-*` change them to what the provider
  checks. The key file is read for every assertion, so it can be rotated.
  The access token is kept in memory, renewed before it expires (one minute
  early, or after four fifths of a short lifetime), and sent as
  `Authorization: Bearer`. A failed renewal keeps the current token until it
  expires and retries with backoff (1 s doubling to 1 min). When Frigate's
  proxy refuses the token (401, or its 302 to the login page), the bridge
  fetches a new one once; if Frigate refuses new tokens too, further
  fetches back off the same way until it accepts one.
- `client-credentials`: the same, but authenticating as an authentik
  service account (`username` = `-frigate-user`, `password` = its app
  password from `-frigate-password-file`) instead of with a key.
- `basic`: that account and app password as HTTP Basic authentication,
  for a proxy that accepts it.
- `frigate-login`: Frigate's own login (`POST /api/login`) with a Frigate
  user and its password.
- `token-file`: a bearer token that another process keeps fresh.

Secrets are read from files (systemd `LoadCredential` in the NixOS module),
kept in memory and never logged. While Frigate cannot be read, whatever the
reason (no token, refused credentials, network), the camera goes into
privacy after `-frigate-grace`.

Why Frigate's API and not go2rtc: watching go2rtc's RTSP consumers was the
alternative, since Frigate stops pulling the stream when the camera is off.
But go2rtc cannot tell Frigate from any other RTSP client (or the bridge's
own snapshots), so another viewer would open the lens while the camera is
off in Frigate. And in privacy pixyd refuses the stream, so Frigate's
retries (every 10 s) show up in go2rtc only for a moment. Frigate's switch is
the one fact that means "Frigate wants the camera". This Frigate has MQTT
off, so its retained `enabled/state` topic is not available.

## Development

```sh
go test ./...                              # unit tests
go generate ./...                          # regenerate the pixyd client
go test -tags pact ./internal/pixyd/       # consumer contract tests (cgo + libpact_ffi)
scripts/verify-contract.sh                 # pact against the pinned provider spec
tests/frigate-onvif/run.sh                 # Frigate's ONVIF library against the bridge (uv or onvif-zeep-async)
go run ./cmd/fake-pixyd                    # an in-memory emeet-pixyd for local runs (test control under /fake/)
nix flake check -L                         # Nix packages and the NixOS VM test (module, go2rtc, fake-pixyd)
```

See [contracts/README.md](contracts/README.md) for the contract tests and
[AGENTS.md](AGENTS.md) for the project's decisions and rules.

## License

MIT
