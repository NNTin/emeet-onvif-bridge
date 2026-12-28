# emeet-onvif-bridge

An ONVIF-compatible front end for an EMEET PIXY camera driven by
[emeet-pixyd](https://github.com/NNTin/emeet-pixyd), so that
[Frigate](https://frigate.video) can add the camera and control it with ONVIF
PTZ. Design: [#5](https://github.com/NNTin/emeet-onvif-bridge/issues/5).

> Status: work in progress. Step 1 of 5 (pixyd client and consumer contract)
> is in place; the ONVIF services follow in the next steps.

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
./emeet-onvif-bridge -pixyd-url http://127.0.0.1:8090 -listen :8000
```

| Flag | Environment | Default |
| --- | --- | --- |
| `-pixyd-url` | `EMEET_ONVIF_BRIDGE_PIXYD_URL` | `http://127.0.0.1:8090` |
| `-listen` | `EMEET_ONVIF_BRIDGE_LISTEN` | `:8000` |
| `-log-level` | `EMEET_ONVIF_BRIDGE_LOG_LEVEL` | `info` |

## Development

```sh
go test ./...                              # unit tests
go generate ./...                          # regenerate the pixyd client
go test -tags pact ./internal/pixyd/       # consumer contract tests (cgo + libpact_ffi)
scripts/verify-contract.sh                 # pact against the pinned provider spec
```

See [contracts/README.md](contracts/README.md) for the contract tests and
[AGENTS.md](AGENTS.md) for the project's decisions and rules.

## License

MIT
