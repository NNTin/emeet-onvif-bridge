"""Drive the bridge with Frigate's ONVIF client library.

Replays the ONVIF calls Frigate 0.18.4 makes, with the library it pins
(onvif-zeep-async 4.0.*):

- OnvifController._init_onvif (frigate/ptz/onvif.py): update_xaddrs,
  create_media_service, get_definition("ptz"), GetProfiles, the valid PTZ
  profile filter, create_ptz_service, create_imaging_service (absent),
  GetVideoSources, GetConfigurationOptions, GetPresets and the feature list.
- OnvifController's commands: ContinuousMove at +-0.5 then Stop (the UI's
  arrows and zoom buttons), AbsoluteMove of the zoom, GotoPreset by the
  lowercased preset name, GetStatus (MoveStatus) and GetServiceCapabilities.
- The Add camera dialog's probe (frigate/api/camera.py, onvif_probe and
  _connect_onvif_camera): PasswordDigest first (PasswordText only after a
  fault, which must not happen), GetDeviceInformation, GetProfiles, GetStreamUri (RTP-Unicast over RTSP),
  and PTZ GetServiceCapabilities, GetPresets, GetConfigurationOptions.

Authentication: Frigate's OnvifController passes encrypt=not
onvif.tls_insecure (false by default), so it sends PasswordDigest, as the
library does for encrypt=True. The bridge refuses PasswordText, which the
probe checks too.

With --pixyd URL (a fake-pixyd), the moves are checked on the fake camera,
and PTZ is checked to be refused in privacy mode. With --gesture-presets
(the bridge runs with -gesture-presets), Frigate's preset map is checked to
hold gesture-on and gesture-off, and GotoPreset on them to switch the fake
camera's gesture control (gesture-on refused in privacy mode, a write the
camera ignores reported as a fault).

Every scenario runs twice: with the library's default lenient zeep settings
(as in Frigate) and with strict=True, which fails on responses that do not
match the ONVIF schemas.

Usage: probe.py HOST PORT USER PASSWORD [--pixyd URL] [--gesture-presets] [--no-ptz]
"""

import argparse
import asyncio
import json
import sys
import urllib.request
from importlib.util import find_spec
from pathlib import Path

import onvif.settings
from onvif import ONVIFCamera, ONVIFError
from zeep.exceptions import Fault

failures = []

# Frigate passes the WSDL directory explicitly (the library's default points
# next to site-packages); both _init_onvif and the probe compute it this way.
WSDL_DIR = str(Path(find_spec("onvif").origin).parent / "wsdl")


def camera(args, password=None, **kw):
    return ONVIFCamera(args.host, args.port, args.user, args.password if password is None else password,
                       wsdl_dir=WSDL_DIR, **kw)


def fake(args, path, method="GET"):
    """Calls the fake-pixyd test control."""
    req = urllib.request.Request(args.pixyd + path, method=method)
    with urllib.request.urlopen(req, timeout=5) as r:
        body = r.read()
    return json.loads(body) if body else None


def find_by_key(dictionary, target_key):
    """frigate/util/builtin.py find_by_key."""
    if target_key in dictionary:
        return dictionary[target_key]
    for value in dictionary.values():
        if isinstance(value, dict):
            result = find_by_key(value, target_key)
            if result is not None:
                return result
    return None


def not_authorized(fault):
    """Whether a zeep Fault has the ter:NotAuthorized subcode (lxml QNames)."""
    return any(getattr(q, "localname", str(q)).endswith("NotAuthorized") for q in fault.subcodes or [])


def check(cond, what):
    print(("ok   " if cond else "FAIL ") + what)
    if not cond:
        failures.append(what)


async def frigate_init(args, label, **kw):
    """The calls of OnvifController._init_onvif up to the PTZ setup."""
    kw.setdefault("encrypt", True)  # Frigate: encrypt=not tls_insecure
    cam = camera(args, **kw)
    try:
        await cam.update_xaddrs()
        media = await cam.create_media_service()
        check(media.xaddr.startswith(f"http://{args.host}:{args.port}/"), f"{label}: media XAddr {media.xaddr}")

        try:
            cam.get_definition("ptz")
            has_ptz = True
        except ONVIFError:
            has_ptz = False
        check(has_ptz == (not args.no_ptz), f"{label}: PTZ service {'present' if has_ptz else 'absent'}")

        profiles = await media.GetProfiles()
        check(len(profiles) == 1, f"{label}: one media profile")
        p = profiles[0]
        check(p.token == "profile_1", f"{label}: profile token {p.token}")
        check(p.VideoEncoderConfiguration is not None, f"{label}: profile has a VideoEncoderConfiguration")
        check(p.VideoEncoderConfiguration.Encoding == "JPEG", f"{label}: encoding {p.VideoEncoderConfiguration.Encoding}")
        res = p.VideoEncoderConfiguration.Resolution
        check((res.Width, res.Height) == (640, 360), f"{label}: resolution {res.Width}x{res.Height}")

        sources = await media.GetVideoSources()
        check(len(sources) == 1 and sources[0].token == "video_source_1", f"{label}: video source")
    finally:
        await cam.close()


class Frigate:
    """The PTZ state OnvifController._init_onvif builds, and its commands."""

    @classmethod
    async def init(cls, args, label):
        self = cls()
        self.label = label
        self.cam = camera(args)
        await self.cam.update_xaddrs()
        media = await self.cam.create_media_service()
        self.cam.get_definition("ptz")
        profiles = await media.GetProfiles()
        valid = [
            p for p in profiles
            if p.VideoEncoderConfiguration and p.PTZConfiguration and (
                p.PTZConfiguration.DefaultContinuousPanTiltVelocitySpace is not None
                or p.PTZConfiguration.DefaultContinuousZoomVelocitySpace is not None)
        ]
        check(len(valid) == 1, f"{label}: one valid PTZ profile")
        profile = valid[0]
        configs = profile.PTZConfiguration
        self.ptz = await self.cam.create_ptz_service()
        check(self.ptz.xaddr.startswith(f"http://{args.host}:{args.port}/"), f"{label}: PTZ XAddr {self.ptz.xaddr}")
        try:
            imaging = await self.cam.create_imaging_service()
        except Exception:
            imaging = None
        check(imaging is None, f"{label}: no imaging service")
        await media.GetVideoSources()

        self.move_request = self.ptz.create_type("ContinuousMove")
        self.move_request.ProfileToken = profile.token
        request = self.ptz.create_type("GetConfigurationOptions")
        request.ConfigurationToken = profile.PTZConfiguration.token
        ptz_config = await self.ptz.GetConfigurationOptions(request)
        fov_space_id = next((i for i, space in enumerate(ptz_config.Spaces.RelativePanTiltTranslationSpace)
                             if "TranslationSpaceFov" in space["URI"]), None)
        self.status_request = self.ptz.create_type("GetStatus")
        self.status_request.ProfileToken = profile.token
        self.service_capabilities_request = self.ptz.create_type("GetServiceCapabilities")
        self.abs_move_request = self.ptz.create_type("AbsoluteMove")
        self.abs_move_request.ProfileToken = profile.token

        self.presets = {}
        for preset in await self.ptz.GetPresets({"ProfileToken": profile.token}):
            name = getattr(preset, "Name") or f"preset {preset['token']}"
            self.presets[name.lower()] = preset["token"]

        features = []
        if configs.DefaultContinuousPanTiltVelocitySpace:
            features.append("pt")
        if configs.DefaultContinuousZoomVelocitySpace:
            features.append("zoom")
        if configs.DefaultRelativePanTiltTranslationSpace:
            features.append("pt-r")
        if configs.DefaultRelativeZoomTranslationSpace:
            features.append("zoom-r")
            self.relative_zoom_range = ptz_config.Spaces.RelativeZoomTranslationSpace[0]
        if configs.DefaultAbsoluteZoomPositionSpace:
            features.append("zoom-a")
            self.absolute_zoom_range = ptz_config.Spaces.AbsoluteZoomPositionSpace[0]
            self.zoom_limits = configs.ZoomLimits
        if fov_space_id is not None and configs.DefaultRelativePanTiltTranslationSpace is not None:
            features.append("pt-r-fov")
        self.features = features
        check(features == ["pt", "zoom", "pt-r", "zoom-r", "zoom-a"], f"{label}: features {features}")
        r = self.absolute_zoom_range["XRange"]
        check((r["Min"], r["Max"]) == (0, 1), f"{label}: absolute zoom range {r['Min']}..{r['Max']}")
        check(self.zoom_limits.Range.XRange.Max == 1, f"{label}: zoom limits")
        return self

    async def close(self):
        await self.cam.close()

    async def stop(self):
        await self.ptz.Stop({"ProfileToken": self.move_request.ProfileToken, "PanTilt": True, "Zoom": True})

    async def move(self, velocity):
        self.move_request.Velocity = velocity
        await self.ptz.ContinuousMove(self.move_request)

    async def zoom_absolute(self, zoom, speed):
        r = self.absolute_zoom_range["XRange"]
        self.abs_move_request.Speed = {"Zoom": speed}
        self.abs_move_request.Position = {"Zoom": r["Min"] + zoom * (r["Max"] - r["Min"])}
        await self.ptz.AbsoluteMove(self.abs_move_request)

    async def goto_preset(self, name):
        await self.ptz.GotoPreset({"ProfileToken": self.move_request.ProfileToken,
                                   "PresetToken": self.presets[name.lower()]})

    async def status(self):
        """get_camera_status: returns (pan/tilt, zoom) move status and zoom."""
        status = await self.ptz.GetStatus(self.status_request)
        return (getattr(status.MoveStatus, "PanTilt", None), getattr(status.MoveStatus, "Zoom", None),
                status.Position.Zoom.x)


async def wait_idle(frigate):
    for _ in range(100):
        pt, z, _ = await frigate.status()
        if pt == "IDLE" and z == "IDLE":
            return True
        await asyncio.sleep(0.1)
    return False


async def frigate_ptz(args, label):
    """Frigate's PTZ setup and the commands of its camera UI."""
    frigate = await Frigate.init(args, label)
    try:
        pt, z, zoom = await frigate.status()
        check(pt in ("IDLE", "MOVING") and z in ("IDLE", "MOVING"), f"{label}: MoveStatus {pt}/{z}")
        caps = await frigate.ptz.GetServiceCapabilities(frigate.service_capabilities_request)
        # The ptz.wsdl of onvif-zeep-async 4.0 lacks the MoveStatus
        # attribute: report what Frigate's autotracking check sees.
        print(f"info {label}: find_by_key(MoveStatus) = {find_by_key(vars(caps), 'MoveStatus')!r}")
        if not args.pixyd:
            return

        before = fake(args, "/fake/state")
        # The UI's right arrow, then release.
        await frigate.move({"PanTilt": {"x": 0.5, "y": 0}})
        await asyncio.sleep(0.6)
        moving, _, _ = await frigate.status()
        check(moving == "MOVING", f"{label}: MoveStatus while panning {moving}")
        await frigate.stop()
        check(await wait_idle(frigate), f"{label}: idle after Stop")
        after = fake(args, "/fake/state")
        check(after["ptz"]["pan"] > before["ptz"]["pan"], f"{label}: panned right {before['ptz']['pan']} -> {after['ptz']['pan']}")
        await asyncio.sleep(0.3)
        check(fake(args, "/fake/state")["moves"] == after["moves"], f"{label}: no moves after Stop")

        # Zoom in, then release.
        await frigate.move({"Zoom": {"x": 0.5}})
        await asyncio.sleep(0.6)
        await frigate.stop()
        zoomed = fake(args, "/fake/state")["ptz"]["zoom"]
        check(zoomed > after["ptz"]["zoom"], f"{label}: zoomed in {after['ptz']['zoom']} -> {zoomed}")

        # Absolute zoom (autotracking's zoom), with Frigate's bare speed.
        await frigate.zoom_absolute(0.5, 1)
        check(fake(args, "/fake/state")["ptz"]["zoom"] == 125, f"{label}: absolute zoom to 125")
        check(await wait_idle(frigate), f"{label}: idle after AbsoluteMove")
        _, _, zoom = await frigate.status()
        check(round(zoom, 2) == 0.5, f"{label}: status zoom {zoom}")

        # Presets: saved through ONVIF, recalled by Frigate's lowercased name.
        name = f"Door-{label.split()[0]}"
        token = await frigate.ptz.SetPreset({"ProfileToken": frigate.move_request.ProfileToken, "PresetName": name})
        check(token == name, f"{label}: SetPreset token {token}")
        await frigate.zoom_absolute(0, 1)
    finally:
        await frigate.close()

    frigate = await Frigate.init(args, f"{label} reinit")
    try:
        check(frigate.presets.get(name.lower()) == name, f"{label}: preset {name.lower()} -> {frigate.presets.get(name.lower())}")
        await frigate.goto_preset(name)
        check(fake(args, "/fake/state")["ptz"]["zoom"] == 125, f"{label}: GotoPreset restored zoom 125")
        await frigate.ptz.RemovePreset({"ProfileToken": frigate.move_request.ProfileToken, "PresetToken": name})

        if args.gesture_presets:
            await gesture_presets(args, label, frigate)

        # Privacy mode: moves are refused, reading still works.
        fake(args, "/fake/mode/privacy", "POST")
        try:
            moves = fake(args, "/fake/state")["moves"]
            for what, command in [
                ("ContinuousMove", frigate.move({"PanTilt": {"x": -0.5, "y": 0}})),
                ("AbsoluteMove", frigate.zoom_absolute(1, 1)),
            ]:
                try:
                    await command
                    check(False, f"{label}: {what} refused in privacy mode")
                except Fault as e:
                    check("privacy" in str(e), f"{label}: {what} refused in privacy mode ({e})")
            await frigate.stop()
            await frigate.status()
            await asyncio.sleep(0.3)
            check(fake(args, "/fake/state")["moves"] == moves, f"{label}: no moves in privacy mode")
        finally:
            fake(args, "/fake/mode/idle", "POST")
    finally:
        await frigate.close()


async def gesture_presets(args, label, frigate):
    """The gesture pseudo-presets, as Frigate's preset menu uses them."""
    check("gesture-on" in frigate.presets and "gesture-off" in frigate.presets,
          f"{label}: gesture presets in Frigate's preset map {sorted(frigate.presets)}")
    moves = fake(args, "/fake/state")["moves"]
    await frigate.goto_preset("gesture-on")
    check(fake(args, "/fake/state")["gesture"] is True, f"{label}: gesture-on switched gesture control on")
    try:
        await frigate.move({"PanTilt": {"x": 0.5, "y": 0}})
        check(False, f"{label}: ContinuousMove refused while gesture control is on")
    except Fault as e:
        check("gesture" in str(e), f"{label}: ContinuousMove refused while gesture control is on ({e})")
    await frigate.stop()
    # A camera that ignores the write (seen with gesture-off on a real
    # PIXY): the bridge reads it back and reports a fault.
    fake(args, "/fake/gesture-writes/ignored", "POST")
    try:
        try:
            await frigate.goto_preset("gesture-off")
            check(False, f"{label}: an ignored gesture-off is reported")
        except Fault as e:
            check("did not accept gesture-off" in str(e), f"{label}: an ignored gesture-off is reported ({e})")
        check(fake(args, "/fake/state")["gesture"] is True, f"{label}: pixyd reads gesture control back as on")
    finally:
        fake(args, "/fake/gesture-writes/accepted", "POST")
    await frigate.goto_preset("gesture-off")
    state = fake(args, "/fake/state")
    check(state["gesture"] is False, f"{label}: gesture-off switched gesture control off")
    check(state["moves"] == moves, f"{label}: the gesture presets moved nothing")

    fake(args, "/fake/mode/privacy", "POST")
    try:
        try:
            await frigate.goto_preset("gesture-on")
            check(False, f"{label}: gesture-on refused in privacy mode")
        except Fault as e:
            check("privacy" in str(e), f"{label}: gesture-on refused in privacy mode ({e})")
        check(fake(args, "/fake/state")["gesture"] is False, f"{label}: gesture control stayed off in privacy mode")
        await frigate.goto_preset("gesture-off")
    finally:
        fake(args, "/fake/mode/idle", "POST")


async def wizard_probe(args, label):
    """The Add camera dialog: connect, then device information and streams."""
    cam = None
    for encrypt in (True, False):
        candidate = camera(args, encrypt=encrypt)
        try:
            await candidate.update_xaddrs()
        except Fault:
            await candidate.close()
            continue
        cam = candidate
        check(encrypt, f"{label}: PasswordDigest accepted on the first try")
        break
    check(cam is not None, f"{label}: connected")
    if cam is None:
        return
    try:
        device = await cam.create_devicemgmt_service()
        info = await device.GetDeviceInformation()
        check(info.Manufacturer == "EMEET" and info.Model == "PIXY", f"{label}: device {info.Manufacturer} {info.Model}")

        media = await cam.create_media_service()
        profiles = await media.GetProfiles()
        uri = (await media.GetStreamUri({
            "ProfileToken": profiles[0].token,
            "StreamSetup": {"Stream": "RTP-Unicast", "Transport": {"Protocol": "RTSP"}},
        })).Uri
        check(uri == f"rtsp://{args.host}:8554/pixy", f"{label}: stream URI {uri}")
        snap = (await media.GetSnapshotUri({"ProfileToken": profiles[0].token})).Uri
        check(snap.startswith(f"http://{args.host}:{args.port}/"), f"{label}: snapshot URI {snap}")
        # The library's snapshot fetch: HTTP Digest, or Basic on request.
        for basic in (False, True):
            img = await cam.get_snapshot(profiles[0].token, basic_auth=basic)
            check(img is not None and img[:2] == b"\xff\xd8",
                  f"{label}: snapshot JPEG with {'Basic' if basic else 'Digest'} ({len(img or b'')} bytes)")

        caps = await device.GetCapabilities({"Category": "All"})
        check(caps.Media is not None and caps.Device is not None, f"{label}: capabilities")
        services = await device.GetServices({"IncludeCapability": True})
        check(len(services) >= 2, f"{label}: {len(services)} services")
        await device.GetScopes()
        await device.GetHostname()
        await device.GetNetworkInterfaces()
        await device.GetServiceCapabilities()
        await media.GetServiceCapabilities()
        await media.GetVideoSourceConfigurations()
        await media.GetVideoEncoderConfigurations()

        if args.no_ptz:
            return
        # The dialog's PTZ checks.
        ptz = await cam.create_ptz_service()
        await ptz.GetServiceCapabilities()
        presets = await ptz.GetPresets({"ProfileToken": profiles[0].token})
        check(presets is not None, f"{label}: PTZ presets")
        request = ptz.create_type("GetConfigurationOptions")
        request.ConfigurationToken = profiles[0].PTZConfiguration.token
        options = await ptz.GetConfigurationOptions(request)
        spaces = options.Spaces.RelativePanTiltTranslationSpace
        check(not any("TranslationSpaceFov" in s["URI"] for s in spaces), f"{label}: no FOV space (autotracking is not a goal)")
    finally:
        await cam.close()


async def password_text(args, label):
    """The bridge refuses PasswordText, with the right password too."""
    cam = camera(args, encrypt=False)
    try:
        await cam.update_xaddrs()
        check(False, f"{label}: PasswordText refused")
    except Fault as e:
        check(not_authorized(e) and "PasswordDigest" in str(e),
              f"{label}: PasswordText refused with a NotAuthorized fault naming PasswordDigest")
    finally:
        await cam.close()


async def wrong_password(args, label):
    for encrypt in (True, False):
        cam = camera(args, password=args.password + "-wrong", encrypt=encrypt)
        try:
            await cam.update_xaddrs()
            check(False, f"{label}: wrong password rejected (encrypt={encrypt})")
        except Fault as e:
            check(not_authorized(e),
                  f"{label}: wrong password rejected with a fault (encrypt={encrypt})")
        finally:
            await cam.close()


async def unsupported(args, label):
    cam = camera(args)
    try:
        await cam.update_xaddrs()
        device = await cam.create_devicemgmt_service()
        try:
            await device.SystemReboot()
            check(False, f"{label}: SystemReboot refused")
        except Fault:
            check(True, f"{label}: SystemReboot refused with a fault")
    finally:
        await cam.close()


async def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("host")
    parser.add_argument("port", type=int)
    parser.add_argument("user")
    parser.add_argument("password")
    parser.add_argument("--pixyd", help="fake-pixyd base URL, to check moves on the fake camera")
    parser.add_argument("--no-ptz", action="store_true", help="expect no PTZ service")
    parser.add_argument("--gesture-presets", action="store_true",
                        help="the bridge runs with -gesture-presets; check them (needs --pixyd)")
    args = parser.parse_args()

    for strict in (False, True):
        onvif.settings.DEFAULT_SETTINGS.strict = strict
        mode = "strict" if strict else "lenient"
        await frigate_init(args, f"{mode} init")
        # Frigate's ignore_time_mismatch: reads the clock without auth first.
        await frigate_init(args, f"{mode} init adjust_time", adjust_time=True)
        await wizard_probe(args, f"{mode} wizard")
        if not args.no_ptz:
            await frigate_ptz(args, f"{mode} ptz")
        await password_text(args, f"{mode} text")
        await wrong_password(args, f"{mode} auth")
        await unsupported(args, f"{mode} unsupported")

    if failures:
        print(f"\n{len(failures)} check(s) failed")
        sys.exit(1)
    print("\nall checks passed")


asyncio.run(main())
