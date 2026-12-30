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

## Video

Measured on 2026-12-28 on the persistent setup: the wired PIXY on the Pi 4
(4 cores), emeet-pixyd 551b6b3 (multi-client streaming), the bridge at
b5ef7c5, go2rtc 1.9.14 and Frigate 0.18.4. The camera was out of privacy
for 6 minutes, in the evening with room lighting. The full report is in
[#5](https://github.com/NNTin/emeet-onvif-bridge/issues/5#issuecomment-8166312262).

CPU on the Pi while streaming, with Frigate the only RTSP client
(`/proc/PID/stat` over 15-30 s):

| Process | CPU |
| --- | --- |
| pixyd's ffmpeg (MJPEG in, re-encoded MJPEG scaled to 640 wide) | 98 % of one core (about 25 % of the Pi) |
| go2rtc (MJPEG over HTTP to JPEG over RTP) | 58 % of one core |
| emeet-pixyd | 2.6 % |
| bridge | 0 % |

The load average was about 2.2 and the SoC about 58 °C after a few minutes:
streaming all the time takes about 1.6 of the 4 cores.

| Path | Rate |
| --- | --- |
| pixyd to go2rtc (loopback, multipart MJPEG) | 180-230 KB/s (1.5-1.8 Mbit/s) |
| go2rtc to Frigate (RTSP, JPEG over RTP, TCP) | about 235 KB/s (1.9 Mbit/s) |

Frames average 11.2 KB at 640x360.

- **Frame rate:** a second reader on pixyd's stream counted 399 frames in
  20 s. That is 19.9 new pictures/s, all distinct, with frame gaps of 51 ms
  median, 65 ms p95 and 74 ms max. The bridge therefore reports 20 fps in its
  media profile (`-video-frame-rate`, the module's `video.frameRate`). The
  rate may depend on the light.
- **Frigate, software decoding** (`hwaccel_args: []` for `pixy`):
  - detect runs at 5 fps, with Frigate's ffmpeg at about 2 % CPU;
  - the first frames arrive about 25 s after privacy is turned off
    (ffmpeg's retry).
- **Frigate, VAAPI** (`preset-vaapi`): fails on this MJPEG stream with
  go2rtc 1.9.14, as with 1.11. It logs "Failed to sync surface", then
  "hwdownload: Failed to download frame", and ffmpeg restarts every minute
  or so. Keep `hwaccel_args: []` for this camera.
- **Several readers:** with go2rtc reading and a second reader attached, a
  single pixyd ffmpeg served both. Frigate stayed at 5 fps and go2rtc's input
  kept flowing, so a second reader no longer takes Frigate's stream.

## Gesture control and privacy

The optional gesture presets (`-gesture-presets`) switch the camera's
hand-gesture control through emeet-pixyd's `gesture-on` and `gesture-off`.
These only write the camera's gesture setting: pixyd does not check the
camera mode, and neither its source nor its docs say what the firmware's
gestures do while the lens is covered (whether a palm gesture can start
tracking or leave privacy).

So the bridge treats it as unsafe: `gesture-on` is refused unless pixyd
reports the camera online and out of privacy mode, while `gesture-off` is
always allowed. While the camera is off in Frigate, the privacy follower
also switches gesture control off (best effort, read back the same way), so
gesture control switched on before privacy (in pixyd's UI, or before
Frigate switched the camera off) does not stay on, as long as the camera
takes the write. While gesture control is on, every PTZ move is refused.

Measured on the wired PIXY with emeet-pixyd 551b6b3: `POST /api/gesture-off`
answers "gesture off" and the status shows `gesture: false`, but
`POST /api/sync` reads the camera back as on (pixyd logs "state sync:
gesture changed ... believed=false actual=true"). This happened three
times, in privacy and in idle, and also with pixyd's command line: the
firmware ignores the write, or pixyd sends the wrong HID command. The bridge
therefore reads the setting back after every gesture preset and reports
"camera did not accept gesture-off".

**Fixed** in emeet-pixyd by
[NNTin/emeet-pixyd#9](https://github.com/NNTin/emeet-pixyd/pull/9)
([#8](https://github.com/NNTin/emeet-pixyd/issues/8)): pixyd sent the wrong
gesture command. Builds from 9cec943 on send the right one, and the camera
applies gesture-off and gesture-on, which sync reads back. On 2026-12-30,
with a build carrying the fix (b072c04), `GotoPreset gesture-off` through
the bridge succeeded and gesture control read back off. The read-back and
its fault stay, for older pixyd builds and any other camera that ignores the
write.

Palm gestures (from
[NNTin/emeet-pixyd#12](https://github.com/NNTin/emeet-pixyd/issues/12); this
predates #9):

- A palm acts only while the camera is tracking with an active stream.
- A tracking stop caused by a palm is not observed by pixyd or the bridge:
  pixyd keeps believing `tracking`, so the bridge keeps refusing PTZ until
  the mode is set again.

Not yet measured: what a gesture does in privacy mode.
