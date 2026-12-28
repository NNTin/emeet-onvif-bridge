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
reader of emeet-pixyd's MJPEG stream (which allows one viewer) and serves it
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
- The PTZ tilt range ends at -84° too: the absolute Y range starts at
  -0.9333, and relative and continuous moves stop there. `GotoPreset`
  refuses a preset (saved outside the bridge) with a lower tilt.

## Usage

```sh
go build ./cmd/emeet-onvif-bridge
./emeet-onvif-bridge check                 # is the daemon's API compatible?
printf '%s\n' 'a-dedicated-password' > onvif-password && chmod 600 onvif-password
./emeet-onvif-bridge -username onvif -password-file onvif-password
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
| `-video-width`, `-video-height`, `-video-frame-rate` | `EMEET_ONVIF_BRIDGE_VIDEO_*` | `640`, `360`, `30` (reported in the media profile) |
| `-pan-speed`, `-tilt-speed` | `EMEET_ONVIF_BRIDGE_PAN_SPEED`, `..._TILT_SPEED` | `50`, `50` degrees per second (measured, see [docs/hardware.md](docs/hardware.md)) |
| `-zoom-speed` | `EMEET_ONVIF_BRIDGE_ZOOM_SPEED` | `100` zoom percent per second (measured) |
| `-snapshot-source` | `EMEET_ONVIF_BRIDGE_SNAPSHOT_SOURCE` | `http://127.0.0.1:1984/api/frame.jpeg?src=RTSP_PATH` (go2rtc); `off` disables snapshots |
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
   decoder fails on it every 30 s or so ("Failed to sync surface"); decode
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
