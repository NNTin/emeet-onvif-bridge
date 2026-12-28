"""Drive the bridge with Frigate's ONVIF client library.

Replays the ONVIF calls Frigate 0.18.4 makes, with the library it pins
(onvif-zeep-async 4.0.*):

- OnvifController._init_onvif (frigate/ptz/onvif.py): update_xaddrs,
  create_media_service, get_definition("ptz"), GetProfiles, GetVideoSources.
- The Add camera dialog's probe (frigate/api/camera.py, onvif_probe and
  _connect_onvif_camera): PasswordDigest first, PasswordText on a fault,
  GetDeviceInformation, GetProfiles, GetStreamUri (RTP-Unicast over RTSP).

Every scenario runs twice: with the library's default lenient zeep settings
(as in Frigate) and with strict=True, which fails on responses that do not
match the ONVIF schemas.

Usage: probe.py HOST PORT USER PASSWORD [--expect-ptz]
"""

import argparse
import asyncio
import sys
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


def check(cond, what):
    print(("ok   " if cond else "FAIL ") + what)
    if not cond:
        failures.append(what)


async def frigate_init(args, label, **kw):
    """The calls of OnvifController._init_onvif up to the PTZ setup."""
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
        check(has_ptz == args.expect_ptz, f"{label}: PTZ service {'present' if has_ptz else 'absent'}")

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
    finally:
        await cam.close()


async def password_text(args, label):
    cam = camera(args, encrypt=False)
    try:
        await cam.update_xaddrs()
        device = await cam.create_devicemgmt_service()
        await device.GetDeviceInformation()
        check(True, f"{label}: PasswordText accepted")
    finally:
        await cam.close()


async def wrong_password(args, label):
    for encrypt in (True, False):
        cam = camera(args, password=args.password + "-wrong", encrypt=encrypt)
        try:
            await cam.update_xaddrs()
            check(False, f"{label}: wrong password rejected (encrypt={encrypt})")
        except Fault as e:
            check("NotAuthorized" in str(e.subcodes) or "authoriz" in str(e).lower(),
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
    parser.add_argument("--expect-ptz", action="store_true")
    args = parser.parse_args()

    for strict in (False, True):
        onvif.settings.DEFAULT_SETTINGS.strict = strict
        mode = "strict" if strict else "lenient"
        await frigate_init(args, f"{mode} init")
        # Frigate's ignore_time_mismatch: reads the clock without auth first.
        await frigate_init(args, f"{mode} init adjust_time", adjust_time=True)
        await wizard_probe(args, f"{mode} wizard")
        await password_text(args, f"{mode} text")
        await wrong_password(args, f"{mode} auth")
        await unsupported(args, f"{mode} unsupported")

    if failures:
        print(f"\n{len(failures)} check(s) failed")
        sys.exit(1)
    print("\nall checks passed")


asyncio.run(main())
