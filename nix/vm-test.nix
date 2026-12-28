# NixOS VM test: the module with go2rtc and fake-pixyd on "camera", and a
# Frigate-like client on "client", which also serves a fake Frigate API whose
# camera switch the bridge follows, reached with an OAuth2 client-credentials
# token.
{ self, packages }:
let
  password = "vm-test-password-1";
  appPassword = "vm-app-password-1";
  # An authentik-like token endpoint (client-credentials grant with the
  # service account's app password, JWTs valid for 20 s) and Frigate's
  # GET /api/config behind it, with cameras.pixy.enabled from
  # /run/frigate-enabled. A request without a valid token gets the 302 to
  # the login page, like authentik's forward auth.
  fakeFrigate = builtins.toFile "fake-frigate.py" ''
    import http.server, json, secrets, time, urllib.parse

    tokens = {}  # token -> expiry
    issued = 0

    class H(http.server.BaseHTTPRequestHandler):
        def reply(self, code, body=None, location=None):
            self.send_response(code)
            if location:
                self.send_header("Location", location)
            if body is not None:
                self.send_header("Content-Type", "application/json")
            self.end_headers()
            if body is not None:
                self.wfile.write(json.dumps(body).encode())

        def do_POST(self):
            global issued
            if self.path != "/application/o/token/":
                return self.reply(404)
            n = int(self.headers.get("Content-Length", "0"))
            form = urllib.parse.parse_qs(self.rfile.read(n).decode())
            want = {"grant_type": "client_credentials", "client_id": "vm-client",
                    "username": "frigate-pixy-bridge", "password": "${appPassword}"}
            if any(form.get(k) != [v] for k, v in want.items()):
                return self.reply(400, {"error": "invalid_grant"})
            token = secrets.token_hex(16)
            tokens[token] = time.time() + 20
            issued += 1
            self.reply(200, {"access_token": token, "token_type": "Bearer", "expires_in": 20})

        def do_GET(self):
            if self.path == "/issued":
                return self.reply(200, {"issued": issued})
            if self.path != "/api/config":
                return self.reply(404)
            auth = self.headers.get("Authorization", "")
            if not (auth.startswith("Bearer ") and tokens.get(auth[7:], 0) > time.time()):
                return self.reply(302, location="http://client:5000/flows/login")
            on = open("/run/frigate-enabled").read().strip() == "true"
            self.reply(200, {"cameras": {"pixy": {"enabled": on}}})

    http.server.HTTPServer(("0.0.0.0", 5000), H).serve_forever()
  '';
in
{
  name = "emeet-onvif-bridge";

  nodes.camera =
    { pkgs, ... }:
    {
      imports = [ self.nixosModules.default ];

      # The password and token files, outside the store as the module
      # requires.
      systemd.tmpfiles.rules = [
        "f /run/onvif-password 0600 root root - ${password}"
        "f /run/frigate-app-password 0600 root root - ${appPassword}"
      ];

      systemd.services.fake-pixyd = {
        wantedBy = [ "multi-user.target" ];
        before = [ "emeet-onvif-bridge.service" ];
        serviceConfig = {
          DynamicUser = true;
          ExecStart = "${packages.fake-pixyd}/bin/fake-pixyd -listen 127.0.0.1:8090 -spec ${../contracts/provider/emeet-pixyd.openapi.json}";
        };
      };

      services.emeet-onvif-bridge = {
        enable = true;
        passwordFile = "/run/onvif-password";
        openFirewall = true;
        logLevel = "debug";
        frigate = {
          url = "http://client:5000";
          auth = "client-credentials";
          tokenUrl = "http://client:5000/application/o/token/";
          clientId = "vm-client";
          user = "frigate-pixy-bridge";
          passwordFile = "/run/frigate-app-password";
        };
      };

      environment.systemPackages = [
        pkgs.curl
        pkgs.jq
      ];
    };

  nodes.client =
    { pkgs, ... }:
    {
      environment.systemPackages = [
        pkgs.curl
        pkgs.ffmpeg-headless
        pkgs.netcat
      ];

      systemd.tmpfiles.rules = [ "f /run/frigate-enabled 0644 root root - true" ];
      systemd.services.fake-frigate = {
        wantedBy = [ "multi-user.target" ];
        serviceConfig.ExecStart = "${pkgs.python3}/bin/python3 ${fakeFrigate}";
      };
      networking.firewall.allowedTCPPorts = [ 5000 ];
    };

  testScript = ''
    import json
    import shlex

    pw = "${password}"
    snapshot = "http://camera:8000/onvif/snapshot.jpg"
    rtsp = "rtsp://onvif:{}@camera:8554/pixy"

    def snapshot_status(user, password):
        return client.succeed(
            "curl -s -o /tmp/snap.jpg -w '%{http_code}' --digest -u "
            + shlex.quote(f"{user}:{password}") + " " + snapshot
        ).strip()

    start_all()
    client.wait_for_unit("fake-frigate.service")
    client.wait_for_open_port(5000)
    camera.wait_for_unit("fake-pixyd.service")
    camera.wait_for_unit("emeet-onvif-bridge-go2rtc.service")
    camera.wait_for_unit("emeet-onvif-bridge.service")
    for port in (8000, 8554, 1984):
        camera.wait_for_open_port(port)
    # The camera is on in Frigate: the lens is (or, if the bridge started
    # before Frigate answered, soon is) open.
    camera.wait_until_succeeds("test \"$(curl -fsS http://127.0.0.1:8090/fake/state | jq -r .mode)\" = idle", timeout=30)

    with subtest("only ONVIF and RTSP are reachable from the network"):
        camera.succeed("ss -ltnH | grep -q '127.0.0.1:1984 '")
        camera.fail("ss -ltnH | grep -E ':(8555|8443|1935) '")
        client.wait_until_succeeds("nc -z -w 2 camera 8000")
        client.succeed("nc -z -w 2 camera 8554")
        client.fail("nc -z -w 2 camera 1984")
        client.fail("nc -z -w 2 camera 8090")

    with subtest("ONVIF answers"):
        out = client.succeed(
            "curl -fsS -H 'Content-Type: application/soap+xml' --data-binary "
            + shlex.quote(
                '<s:Envelope xmlns:s="http://www.w3.org/2003/05/soap-envelope">'
                '<s:Body><GetSystemDateAndTime xmlns="http://www.onvif.org/ver10/device/wsdl"/></s:Body></s:Envelope>'
            )
            + " http://camera:8000/onvif/device_service"
        )
        assert "GetSystemDateAndTimeResponse" in out, out

    with subtest("snapshots through go2rtc, with Digest"):
        assert client.succeed("curl -s -o /dev/null -w '%{http_code}' " + snapshot).strip() == "401"
        assert snapshot_status("onvif", "wrong") == "401"
        assert snapshot_status("onvif", pw) == "200"
        client.succeed("head -c 2 /tmp/snap.jpg | od -An -tx1 | grep -q 'ff d8'")

    with subtest("RTSP serves MJPEG with the bridge credentials"):
        codec = client.succeed(
            "ffprobe -v error -rtsp_transport tcp -show_entries stream=codec_name -of csv=p=0 "
            + shlex.quote(rtsp.format(pw))
        ).strip()
        assert codec == "mjpeg", codec
        client.fail("ffprobe -v error -rtsp_transport tcp " + shlex.quote(rtsp.format("wrong")))

    with subtest("go2rtc is the only stream reader"):
        # fake-pixyd serves one stream at a time: a second reader would
        # make the snapshot fail while RTSP streams.
        client.succeed(
            "ffmpeg -nostdin -v error -rtsp_transport tcp -i " + shlex.quote(rtsp.format(pw))
            + " -t 8 -f null - >/tmp/ffmpeg.log 2>&1 &"
        )
        camera.wait_until_succeeds("ss -tnH state established '( sport = :8554 )' | grep -q .")
        assert snapshot_status("onvif", pw) == "200"
        client.wait_until_succeeds("! pgrep ffmpeg", timeout=30)

    with subtest("no snapshot in privacy mode"):
        camera.succeed("curl -fsS -X POST http://127.0.0.1:8090/fake/mode/privacy")
        assert snapshot_status("onvif", pw) == "503"
        camera.succeed("curl -fsS -X POST http://127.0.0.1:8090/fake/mode/idle")

    with subtest("the password stays out of units and command lines"):
        camera.fail("grep -rl " + shlex.quote(pw) + " /etc/systemd/system/")
        camera.succeed("printf %s " + shlex.quote(pw) + " >/tmp/pw")
        camera.fail("cat /proc/[0-9]*/cmdline | tr '\\0' ' ' | grep -F -f /tmp/pw")
        print(camera.succeed("systemd-analyze security emeet-onvif-bridge.service emeet-onvif-bridge-go2rtc.service | tail -n 3"))

    with subtest("Frigate's camera switch is the privacy switch"):
        client.succeed("echo false >/run/frigate-enabled")
        camera.wait_until_succeeds("test \"$(curl -fsS http://127.0.0.1:8090/fake/state | jq -r .mode)\" = privacy", timeout=30)
        assert snapshot_status("onvif", pw) == "503"
        client.succeed("echo true >/run/frigate-enabled")
        camera.wait_until_succeeds("test \"$(curl -fsS http://127.0.0.1:8090/fake/state | jq -r .mode)\" = idle", timeout=30)
        client.wait_until_succeeds(
            "test \"$(curl -s -o /dev/null -w '%{http_code}' --digest -u "
            + shlex.quote(f"onvif:{pw}") + " " + snapshot + ")\" = 200", timeout=30)
        # JWTs live 20 s and are renewed after 16 s: renewals happened.
        issued = json.loads(client.succeed("curl -fsS http://127.0.0.1:5000/issued"))["issued"]
        assert issued >= 2, issued
        camera.fail("grep -rl ${appPassword} /etc/systemd/system/")
        camera.succeed("printf %s ${appPassword} >/tmp/token")
        camera.fail("cat /proc/[0-9]*/cmdline | tr '\\0' ' ' | grep -F -f /tmp/token")
  '';
}
