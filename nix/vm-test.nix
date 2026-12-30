# NixOS VM test: the module with go2rtc and fake-pixyd on "camera", and a
# Frigate-like client on "client", which also serves a fake Frigate API whose
# camera switch the bridge follows, reached with an OAuth2 token that the
# bridge gets with a private_key_jwt client assertion.
{ self, packages }:
let
  password = "vm-test-password-1";
  tokenUrl = "http://client:5000/application/o/token/";
  # An authentik-like token endpoint (client-credentials grant with an ES256
  # client assertion, verified against the camera's public JWK in
  # /run/frigate-jwt.pub.jwk; access tokens valid for 20 s) and Frigate's
  # GET /api/config behind it, with cameras.pixy.enabled from
  # /run/frigate-enabled. A request without a valid token gets the 302 to
  # the login page, like authentik's forward auth.
  fakeFrigate = builtins.toFile "fake-frigate.py" ''
    import base64, http.server, json, secrets, time, urllib.parse
    from cryptography.hazmat.primitives import hashes
    from cryptography.hazmat.primitives.asymmetric import ec, utils

    tokens = {}  # token -> expiry
    jtis = set()
    issued = 0

    def b64d(s):
        return base64.urlsafe_b64decode(s + "=" * (-len(s) % 4))

    def verify(assertion):
        jwk = json.load(open("/run/frigate-jwt.pub.jwk"))
        num = lambda k: int.from_bytes(b64d(jwk[k]), "big")
        pub = ec.EllipticCurvePublicNumbers(num("x"), num("y"), ec.SECP256R1()).public_key()
        h, p, sig = assertion.split(".")
        raw = b64d(sig)
        der = utils.encode_dss_signature(int.from_bytes(raw[:32], "big"), int.from_bytes(raw[32:], "big"))
        pub.verify(der, (h + "." + p).encode(), ec.ECDSA(hashes.SHA256()))
        header, claims = json.loads(b64d(h)), json.loads(b64d(p))
        now = time.time()
        assert header["alg"] == "ES256" and header["kid"] == jwk["kid"], header
        assert claims["iss"] == "vm-client" and claims["sub"] == "vm-client", claims
        assert claims["aud"] == "${tokenUrl}", claims
        # Like authentik: no iat in the future, exp at most 10 min ahead.
        assert claims["iat"] <= now < claims["exp"] <= now + 600 and "nbf" not in claims, claims
        assert claims["jti"] not in jtis, "jti replayed"
        jtis.add(claims["jti"])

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
                    "client_assertion_type": "urn:ietf:params:oauth:client-assertion-type:jwt-bearer",
                    "scope": "openid profile"}
            if any(form.get(k) != [v] for k, v in want.items()) or "password" in form:
                return self.reply(400, {"error": "invalid_request"})
            try:
                verify(form["client_assertion"][0])
            except Exception as e:
                print("assertion refused:", repr(e), flush=True)
                return self.reply(401, {"error": "invalid_client"})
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
    {
      pkgs,
      config,
      lib,
      ...
    }:
    {
      imports = [ self.nixosModules.default ];

      # The password file, outside the store as the module requires.
      systemd.tmpfiles.rules = [ "f /run/onvif-password 0600 root root - ${password}" ];

      # The key for the client assertions, made on first boot as pi-forge
      # does, and its public JWK for the identity provider.
      systemd.services.frigate-jwt-key = {
        wantedBy = [ "multi-user.target" ];
        before = [ "emeet-onvif-bridge.service" ];
        serviceConfig = {
          Type = "oneshot";
          RemainAfterExit = true;
          UMask = "0077";
        };
        script = ''
          ${pkgs.openssl}/bin/openssl genpkey -algorithm EC -pkeyopt ec_paramgen_curve:P-256 -out /run/frigate-jwt.key
          ${lib.getExe config.services.emeet-onvif-bridge.package} jwk /run/frigate-jwt.key >/run/frigate-jwt.pub.jwk
          chmod 0644 /run/frigate-jwt.pub.jwk
        '';
      };
      systemd.services.emeet-onvif-bridge = {
        after = [ "frigate-jwt-key.service" ];
        wants = [ "frigate-jwt-key.service" ];
      };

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
          auth = "client-assertion";
          inherit tokenUrl;
          clientId = "vm-client";
          keyFile = "/run/frigate-jwt.key";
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
        serviceConfig.ExecStart = "${pkgs.python3.withPackages (ps: [ ps.cryptography ])}/bin/python3 ${fakeFrigate}";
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
    # The identity provider learns the camera's public key (lair: authentik
    # trusts it); until then the bridge's assertions are refused.
    jwk = camera.succeed("cat /run/frigate-jwt.pub.jwk").strip()
    assert '"d"' not in jwk, "private key in the JWK"
    client.succeed("printf %s " + shlex.quote(jwk) + " >/run/frigate-jwt.pub.jwk")
    # The camera is on in Frigate: the lens is (or, once the bridge's
    # backoff lets it try again, soon is) open.
    camera.wait_until_succeeds("test \"$(curl -fsS http://127.0.0.1:8090/fake/state | jq -r .mode)\" = idle", timeout=120)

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

    with subtest("snapshots work while RTSP streams"):
        # Snapshots come from go2rtc's frame endpoint, so they share go2rtc's
        # one reader of pixyd's stream instead of opening a second one.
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
        # Access tokens live 20 s and are renewed after 16 s, each with a new
        # assertion: renewals happened.
        issued = json.loads(client.succeed("curl -fsS http://127.0.0.1:5000/issued"))["issued"]
        assert issued >= 2, issued

    with subtest("the private key stays out of units, command lines and the log"):
        camera.succeed("sed -n 2p /run/frigate-jwt.key >/tmp/keyline")
        camera.fail("grep -rlF -f /tmp/keyline /etc/systemd/system/")
        camera.fail("cat /proc/[0-9]*/cmdline | tr '\\0' ' ' | grep -F -f /tmp/keyline")
        camera.fail("journalctl -u emeet-onvif-bridge | grep -F -f /tmp/keyline")
  '';
}
