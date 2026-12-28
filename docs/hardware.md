# Hardware measurements

Measured on 2026-12-28 on a wired EMEET PIXY (`328f:00c0`) on a Raspberry
Pi 4 (NixOS 26.05, aarch64), with a current emeet-pixyd build (JSON API) and
the motor speeds pixyd starts with (none set). The bridge, go2rtc and Frigate
0.18.4 ran against it as described in the README.

emeet-pixyd does not report whether the motors move, so motion was read from
the picture: a script kept the MJPEG stream open, sent moves and timed when
consecutive frames started and stopped shifting (about 1.1 px per degree at
640x360). The numbers are rounded; repeated runs varied by about 0.1 s.

## Motors

| Move | Result |
| --- | --- |
| Command to first motion | 0.2-0.26 s |
| Pan 90° (absolute) | about 1.8 s, about 50°/s |
| Pan 120° | about 2.5 s |
| Tilt 30° | 0.6-1.0 s |
| Tilt 60° | about 1.2 s, 50-60°/s |
| Zoom 100 → 150 % | one step about 0.25 s after the command, then a short settle |
| New target during a move | the motor turns or continues at once, without stopping first |

The bridge's defaults follow from this: `-pan-speed 50`, `-tilt-speed 50`,
`-zoom-speed 100` and 500 ms settle time on every estimated discrete move
(`GetStatus` reports `MOVING` for the estimated time).

## Continuous moves through the bridge

`ContinuousMove` is emulated with an absolute step every 150 ms.

| Velocity | Held | Travel | Motion ends after `Stop` | `GetStatus` IDLE after `Stop` |
| --- | --- | --- | --- | --- |
| 0.5 | 2 s | about 50° (25°/s) | 0.4 s | 0.36 s |
| 1.0 | 2 s | about 94° (47°/s) | 0.8 s | 0.47 s |

At full speed the motor is still running for a few tenths of a second when
`GetStatus` already reports IDLE: the steps run slightly ahead of the motor.

## Latency

From the bridge's host to pixyd on loopback, while streaming:

| Call | Time |
| --- | --- |
| `ContinuousMove` (SOAP, after the first) | about 20 ms |
| `Stop` | about 10 ms |
| pixyd reads (`/api/status`, `/api/ptz`) | about 10 ms |
| pixyd moves (`POST /api/ptz/*`) | usually tens of ms, sometimes up to 0.6 s (the device) |

## Frigate

Checked from Frigate 0.18.4, on the camera added with the wizard (see the
README):

- the live view (jsmpeg player) and `latest.jpg` at 640x360, with the detect
  stream at 5 fps, after `hwaccel_args: []` for the MJPEG input;
- PTZ through Frigate's WebSocket commands, the ones its PTZ controls send:
  pan and tilt both ways, zoom in and out, and a preset saved through ONVIF;
- Frigate's ONVIF library (onvif-zeep-async 4.0) against the real camera:
  relative moves, absolute zoom, `SetPreset`, `GotoPreset`, `RemovePreset`,
  `GotoHomePosition`, and the refusal in privacy mode (the position did not
  change).
