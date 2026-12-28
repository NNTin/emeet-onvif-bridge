# emeet-onvif-bridge

An ONVIF-compatible front end for an EMEET PIXY camera driven by
[emeet-pixyd](https://github.com/NNTin/emeet-pixyd), so that
[Frigate](https://frigate.video) can add the camera and control it with ONVIF
PTZ. Design: [#5](https://github.com/NNTin/emeet-onvif-bridge/issues/5).

> Status: work in progress. Steps 1 and 2 of 5 are in place: the pixyd
> client with its consumer contract, and the ONVIF Device and Media services
> with WS-UsernameToken authentication. PTZ follows in step 3.

## How it fits together

```
Frigate ──ONVIF :8000──▶ emeet-onvif-bridge ──HTTP JSON──▶ emeet-pixyd (127.0.0.1:8090) ──▶ PIXY
        ──RTSP  :8554──▶ go2rtc ──────────────MJPEG────────┘
```

emeet-pixyd listens on 127.0.0.1 only and has no authentication. The bridge
normally runs on the same machine; on another machine, point `-pixyd-url` at
an SSH local forward to the daemon.

## Safety

- Tilt is never sent below -84° (`pixyd.TiltSafeMin`): at -85° and below the
  firmware's tilt-down privacy trap covers the lens. Enforced in
  `internal/pixyd`.
- PTZ is refused while emeet-pixyd reports privacy or tracking mode. Enforced
  by the ONVIF PTZ service (step 3, #8).

## Usage

```sh
go build ./cmd/emeet-onvif-bridge
./emeet-onvif-bridge check                 # is the daemon's API compatible?
printf '%s\n' 'a-dedicated-password' > onvif-password && chmod 600 onvif-password
./emeet-onvif-bridge -username onvif -password-file onvif-password
```

ONVIF endpoints (SOAP 1.2, WS-UsernameToken with PasswordDigest or
PasswordText): `/onvif/device_service` and `/onvif/media_service` on the
listen port. `GetSystemDateAndTime` is the only operation answered without
credentials; anything not implemented gets an `ActionNotSupported` fault.

Use credentials dedicated to the bridge: Frigate's Add camera dialog puts
them into the stream URL, which ends up in Frigate's log. The same user and
password protect the RTSP stream (step 4).

Service addresses and stream URIs carry the IP address the client connected
to (Frigate's pod has no DNS), unless `-advertise-host` sets one.

| Flag | Environment | Default |
| --- | --- | --- |
| `-pixyd-url` | `EMEET_ONVIF_BRIDGE_PIXYD_URL` | `http://127.0.0.1:8090` |
| `-listen` | `EMEET_ONVIF_BRIDGE_LISTEN` | `:8000` |
| `-username` | `EMEET_ONVIF_BRIDGE_USERNAME` | `onvif` |
| `-password-file` | `EMEET_ONVIF_BRIDGE_PASSWORD_FILE` | `$CREDENTIALS_DIRECTORY/password` (systemd `LoadCredential=password:...`) |
| `-advertise-host` | `EMEET_ONVIF_BRIDGE_ADVERTISE_HOST` | the address the client connected to (must be an IP) |
| `-advertise-port` | `EMEET_ONVIF_BRIDGE_ADVERTISE_PORT` | the port the client connected to |
| `-rtsp-host` | `EMEET_ONVIF_BRIDGE_RTSP_HOST` | the advertised host; set it to go2rtc's IP when go2rtc runs on another machine than the bridge |
| `-rtsp-port` | `EMEET_ONVIF_BRIDGE_RTSP_PORT` | `8554` |
| `-rtsp-path` | `EMEET_ONVIF_BRIDGE_RTSP_PATH` | `pixy` |
| `-video-width`, `-video-height`, `-video-frame-rate` | `EMEET_ONVIF_BRIDGE_VIDEO_*` | `640`, `360`, `30` (reported in the media profile) |
| `-log-level` | `EMEET_ONVIF_BRIDGE_LOG_LEVEL` | `info` |

The password is only read from a file, never from a flag or an environment
variable. Surrounding whitespace (such as the final line break) is ignored,
both in the file and in the credentials clients send.

## Development

```sh
go test ./...                              # unit tests
go generate ./...                          # regenerate the pixyd client
go test -tags pact ./internal/pixyd/       # consumer contract tests (cgo + libpact_ffi)
scripts/verify-contract.sh                 # pact against the pinned provider spec
tests/frigate-onvif/run.sh                 # Frigate's ONVIF library against the bridge (uv or onvif-zeep-async)
go run ./cmd/fake-pixyd                    # an in-memory emeet-pixyd for local runs
```

See [contracts/README.md](contracts/README.md) for the contract tests and
[AGENTS.md](AGENTS.md) for the project's decisions and rules.

## License

MIT
