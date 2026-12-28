# NixOS module: services.emeet-onvif-bridge runs the bridge and, by default,
# go2rtc as the only reader of emeet-pixyd's MJPEG stream, served as RTSP.
packages:
{
  config,
  lib,
  pkgs,
  ...
}:
let
  cfg = config.services.emeet-onvif-bridge;
  inherit (lib)
    mkEnableOption
    mkIf
    mkOption
    mkPackageOption
    types
    optional
    optionals
    ;

  hostPort = addr: port: if lib.hasInfix ":" addr then "[${addr}]:${toString port}" else "${addr}:${toString port}";

  go2rtcAPI = "127.0.0.1:${toString cfg.go2rtc.apiPort}";

  snapshotSource =
    if cfg.snapshotSource != null then
      cfg.snapshotSource
    else if cfg.go2rtc.enable then
      "http://${go2rtcAPI}/api/frame.jpeg?src=${cfg.rtsp.path}"
    else
      "off";

  # go2rtc's configuration without the password, which the start script
  # adds from the credential. JSON is YAML.
  go2rtcSettings = lib.recursiveUpdate {
    api.listen = go2rtcAPI;
    rtsp = {
      listen = hostPort cfg.rtsp.listenAddress cfg.rtsp.port;
      username = cfg.username;
    };
    # Only RTSP leaves the machine.
    webrtc.listen = "";
    srtp.listen = "";
    rtmp.listen = "";
    log.format = "text";
    streams.${cfg.rtsp.path} = cfg.go2rtc.source;
  } cfg.go2rtc.settings;

  go2rtcStart = pkgs.writeShellScript "emeet-onvif-bridge-go2rtc-start" ''
    set -eu
    umask 077
    conf="$RUNTIME_DIRECTORY/go2rtc.yaml"
    ${lib.getExe pkgs.jq} --rawfile pw "$CREDENTIALS_DIRECTORY/password" \
      '.rtsp.password = ($pw | gsub("^\\s+|\\s+$"; ""))' \
      ${pkgs.writeText "go2rtc.json" (builtins.toJSON go2rtcSettings)} >"$conf"
    # Read-only: go2rtc's API cannot rewrite its configuration.
    chmod 0400 "$conf"
    exec ${cfg.go2rtc.package}/bin/go2rtc -config "$conf"
  '';

  hardening = {
    DynamicUser = true;
    NoNewPrivileges = true;
    ProtectSystem = "strict";
    ProtectHome = true;
    PrivateTmp = true;
    PrivateDevices = true;
    PrivateUsers = true;
    ProtectKernelTunables = true;
    ProtectKernelModules = true;
    ProtectKernelLogs = true;
    ProtectControlGroups = true;
    ProtectClock = true;
    ProtectHostname = true;
    ProtectProc = "invisible";
    ProcSubset = "pid";
    # GetNetworkInterfaces reads the interfaces over netlink.
    RestrictAddressFamilies = [
      "AF_INET"
      "AF_INET6"
      "AF_UNIX"
      "AF_NETLINK"
    ];
    RestrictNamespaces = true;
    RestrictRealtime = true;
    RestrictSUIDSGID = true;
    LockPersonality = true;
    MemoryDenyWriteExecute = true;
    SystemCallArchitectures = "native";
    SystemCallFilter = [
      "@system-service"
      "~@privileged"
      "~@resources"
    ];
    CapabilityBoundingSet = "";
    AmbientCapabilities = "";
    RemoveIPC = true;
    UMask = "0077";
    Restart = "on-failure";
    RestartSec = "5s";
    LoadCredential = [ "password:${cfg.passwordFile}" ];
  };

  # Ports below 1024 need the capability.
  bindCaps =
    port:
    lib.optionalAttrs (port < 1024) {
      CapabilityBoundingSet = [ "CAP_NET_BIND_SERVICE" ];
      AmbientCapabilities = [ "CAP_NET_BIND_SERVICE" ];
      PrivateUsers = false;
    };

  bridgeArgs = [
    "run"
    "-listen"
    (hostPort cfg.listenAddress cfg.port)
    "-pixyd-url"
    cfg.pixydUrl
    "-username"
    cfg.username
    "-rtsp-port"
    (toString cfg.rtsp.port)
    "-rtsp-path"
    cfg.rtsp.path
    "-snapshot-source"
    snapshotSource
    "-log-level"
    cfg.logLevel
    "-video-width"
    (toString cfg.video.width)
    "-video-height"
    (toString cfg.video.height)
    "-video-frame-rate"
    (toString cfg.video.frameRate)
  ]
  ++ optionals cfg.gesturePresets.enable [
    "-gesture-presets"
    "-gesture-on-preset"
    cfg.gesturePresets.on
    "-gesture-off-preset"
    cfg.gesturePresets.off
  ]
  ++ optionals (cfg.advertiseHost != null) [
    "-advertise-host"
    cfg.advertiseHost
  ]
  ++ optionals (cfg.advertisePort != null) [
    "-advertise-port"
    (toString cfg.advertisePort)
  ]
  ++ optionals (cfg.rtsp.host != null) [
    "-rtsp-host"
    cfg.rtsp.host
  ]
  ++ optionals (cfg.frigate.url != null) (
    [
      "-frigate-url"
      cfg.frigate.url
      "-frigate-camera"
      cfg.frigate.camera
      "-frigate-auth"
      cfg.frigate.auth
    ]
    # %d is systemd's credentials directory (LoadCredential below).
    ++ optionals (cfg.frigate.tokenFile != null) [
      "-frigate-token-file"
      "%d/frigate-token"
    ]
    ++ optionals (cfg.frigate.user != null) [
      "-frigate-user"
      cfg.frigate.user
    ]
    ++ optionals (cfg.frigate.passwordFile != null) [
      "-frigate-password-file"
      "%d/frigate-password"
    ]
    ++ optionals (cfg.frigate.tokenUrl != null) [
      "-frigate-token-url"
      cfg.frigate.tokenUrl
    ]
    ++ optionals (cfg.frigate.clientId != null) [
      "-frigate-client-id"
      cfg.frigate.clientId
    ]
    ++ optionals (cfg.frigate.keyFile != null) [
      "-frigate-key-file"
      "%d/frigate-key"
    ]
    ++ optionals (cfg.frigate.keyId != null) [
      "-frigate-key-id"
      cfg.frigate.keyId
    ]
    ++ optionals (cfg.frigate.jwtIssuer != null) [
      "-frigate-jwt-issuer"
      cfg.frigate.jwtIssuer
    ]
    ++ optionals (cfg.frigate.jwtSubject != null) [
      "-frigate-jwt-subject"
      cfg.frigate.jwtSubject
    ]
    ++ optionals
      (lib.elem cfg.frigate.auth [
        "client-assertion"
        "client-credentials"
      ])
      [
        "-frigate-scope"
        cfg.frigate.scope
      ]
    ++ optionals (cfg.frigate.jwtAudience != null) [
      "-frigate-jwt-audience"
      cfg.frigate.jwtAudience
    ]
  )
  ++ lib.concatLists (
    lib.mapAttrsToList (
      name: v:
      optionals (v != null) [
        "-${name}-speed"
        (toString v)
      ]
    ) cfg.ptz.speeds
  )
  ++ cfg.extraArgs;
in
{
  options.services.emeet-onvif-bridge = {
    enable = mkEnableOption "emeet-onvif-bridge, an ONVIF front end for an EMEET PIXY driven by emeet-pixyd";

    package = mkOption {
      type = types.package;
      default = packages.${pkgs.stdenv.hostPlatform.system}.emeet-onvif-bridge;
      defaultText = lib.literalExpression "emeet-onvif-bridge.packages.\${system}.emeet-onvif-bridge";
      description = "The bridge package.";
    };

    pixydUrl = mkOption {
      type = types.str;
      default = "http://127.0.0.1:8090";
      description = ''
        emeet-pixyd's base URL. Only the default, on the emeet-pixyd host, is
        supported; another machine (an SSH local forward) is out of scope
        for now and untested (emeet-onvif-bridge#1).
      '';
    };

    listenAddress = mkOption {
      type = types.str;
      default = "0.0.0.0";
      description = "Address the ONVIF HTTP server (and the snapshots) binds.";
    };

    port = mkOption {
      type = types.port;
      default = 8000;
      description = "ONVIF and snapshot port.";
    };

    username = mkOption {
      type = types.strMatching "[^:[:space:]]+";
      default = "onvif";
      description = ''
        ONVIF and RTSP user. Use a dedicated one: Frigate's Add camera dialog
        puts the credentials into URLs that end up in its log.
      '';
    };

    passwordFile = mkOption {
      type = types.str;
      example = "/run/secrets/emeet-onvif-bridge";
      description = ''
        File holding the ONVIF and RTSP password, outside the Nix store. It
        is passed to both services with systemd's LoadCredential, so it may
        be readable by root only. Surrounding whitespace is ignored.
      '';
    };

    advertiseHost = mkOption {
      type = types.nullOr types.str;
      default = null;
      example = "192.0.2.10";
      description = ''
        IP address put into ONVIF addresses and stream URIs (Frigate's pod
        has no DNS). Null: the address each client connected to.
      '';
    };

    advertisePort = mkOption {
      type = types.nullOr types.port;
      default = null;
      description = "ONVIF port put into addresses, behind a port mapping. Null: the port each client connected to.";
    };

    rtsp = {
      host = mkOption {
        type = types.nullOr types.str;
        default = null;
        description = ''
          IP address of go2rtc in stream URIs, when it runs on another
          machine than the bridge. Null: the advertised host. go2rtc on
          another machine is out of scope for now and untested
          (emeet-onvif-bridge#1); leave this null.
        '';
      };
      listenAddress = mkOption {
        type = types.str;
        default = "";
        description = "Address go2rtc's RTSP server binds. Empty: all.";
      };
      port = mkOption {
        type = types.port;
        default = 8554;
        description = "RTSP port.";
      };
      path = mkOption {
        type = types.strMatching "[A-Za-z0-9_.-]+";
        default = "pixy";
        description = "RTSP stream name.";
      };
    };

    go2rtc = {
      enable = mkOption {
        type = types.bool;
        default = true;
        description = ''
          Run go2rtc on this machine as the only reader of emeet-pixyd's
          stream, serving it as MJPEG over RTSP with the bridge's
          credentials. Its API listens on loopback only.
        '';
      };
      package = mkPackageOption pkgs "go2rtc" { };
      apiPort = mkOption {
        type = types.port;
        default = 1984;
        description = "go2rtc API port on 127.0.0.1 (the snapshot source).";
      };
      source = mkOption {
        type = types.str;
        default = "${cfg.pixydUrl}/api/stream";
        defaultText = lib.literalExpression ''"''${pixydUrl}/api/stream"'';
        description = "The stream go2rtc reads (emeet-pixyd's MJPEG stream).";
      };
      settings = mkOption {
        type = types.attrsOf types.anything;
        default = { };
        description = "Extra go2rtc settings, merged over the generated ones (the password cannot be set here).";
      };
    };

    snapshotSource = mkOption {
      type = types.nullOr types.str;
      default = null;
      description = ''
        URL of one JPEG frame for snapshots, or "off". Null: go2rtc's frame
        endpoint when go2rtc runs here, otherwise off.
      '';
    };

    video = {
      width = mkOption {
        type = types.ints.positive;
        default = 640;
        description = "Stream width reported in the media profile.";
      };
      height = mkOption {
        type = types.ints.positive;
        default = 360;
        description = "Stream height reported in the media profile.";
      };
      frameRate = mkOption {
        type = types.ints.positive;
        default = 20;
        description = "Frame rate reported in the media profile (emeet-pixyd delivers about 20 new pictures/s).";
      };
    };

    gesturePresets = {
      enable = mkOption {
        type = types.bool;
        default = false;
        description = ''
          List two pseudo-presets in ONVIF that switch the camera's
          hand-gesture control on and off, so that Frigate's preset menu can
          switch it. Going to them calls emeet-pixyd's gesture-on or
          gesture-off instead of moving; they cannot be saved or removed.
          gesture-on is refused in privacy mode. Frigate reads the presets
          when it starts: restart Frigate after enabling this.
        '';
      };
      on = mkOption {
        type = types.str;
        default = "gesture-on";
        description = "Name (and token) of the preset that switches gesture control on.";
      };
      off = mkOption {
        type = types.str;
        default = "gesture-off";
        description = "Name (and token) of the preset that switches gesture control off.";
      };
    };

    ptz.speeds = {
      pan = mkOption {
        type = types.nullOr types.number;
        default = null;
        description = "Pan motor speed in degrees per second (null: the bridge's measured default).";
      };
      tilt = mkOption {
        type = types.nullOr types.number;
        default = null;
        description = "Tilt motor speed in degrees per second (null: the bridge's measured default).";
      };
      zoom = mkOption {
        type = types.nullOr types.number;
        default = null;
        description = "Zoom speed in percent per second (null: the bridge's measured default).";
      };
    };

    logLevel = mkOption {
      type = types.enum [
        "debug"
        "info"
        "warn"
        "error"
      ];
      default = "info";
      description = "Bridge log level.";
    };

    extraArgs = mkOption {
      type = types.listOf types.str;
      default = [ ];
      description = "Extra arguments for `emeet-onvif-bridge run`.";
    };

    frigate = {
      url = mkOption {
        type = types.nullOr types.str;
        default = null;
        example = "https://frigate.example:8971";
        description = ''
          Frigate's base URL. When set, the camera's on/off switch in Frigate
          is the privacy switch: off puts emeet-pixyd into privacy mode, on
          leaves it (see the README). Null: pixyd's privacy is left alone.
        '';
      };
      camera = mkOption {
        type = types.str;
        default = "pixy";
        description = "Name of the camera in Frigate.";
      };
      auth = mkOption {
        type = types.enum [
          "none"
          "client-assertion"
          "token-file"
          "frigate-login"
          "client-credentials"
          "basic"
        ];
        default = "none";
        description = ''
          How the bridge authenticates to Frigate's API. Recommended:
          `client-assertion` gets a JWT from the OAuth2 token endpoint
          `tokenUrl` (client-credentials grant, `clientId`), authenticating
          with a short-lived JWT signed by the ES256 key in `keyFile`
          (private_key_jwt, RFC 7523; no shared secret leaves the host), and
          renews it before it expires; the identity provider trusts the
          public key that `emeet-onvif-bridge jwk KEY-FILE` prints.
          Alternatives: `token-file` sends the bearer token in `tokenFile` (rotated by
          another process); `frigate-login` logs in to Frigate itself with
          `user` and `passwordFile`; `client-credentials` gets a JWT from the
          OAuth2 token endpoint `tokenUrl` (authentik: `clientId`, the service
          account `user` and its app password in `passwordFile`) and renews
          it before it expires; `basic` sends `user` and the app password as
          HTTP Basic authentication, for a proxy that accepts it.
        '';
      };
      tokenFile = mkOption {
        type = types.nullOr types.str;
        default = null;
        description = "auth = token-file: file with a bearer token, outside the Nix store (passed with LoadCredential, re-read before every request).";
      };
      user = mkOption {
        type = types.nullOr types.str;
        default = null;
        example = "frigate-pixy-bridge";
        description = "auth = frigate-login, client-credentials or basic: the user (any Frigate role; use a dedicated viewer).";
      };
      passwordFile = mkOption {
        type = types.nullOr types.str;
        default = null;
        example = "/var/lib/secrets/frigate-app-password";
        description = "The user's password (frigate-login) or app password (client-credentials, basic), outside the Nix store (passed with LoadCredential).";
      };
      tokenUrl = mkOption {
        type = types.nullOr types.str;
        default = null;
        example = "https://auth.example/application/o/token/";
        description = "auth = client-assertion or client-credentials: the OAuth2 token endpoint.";
      };
      clientId = mkOption {
        type = types.nullOr types.str;
        default = null;
        description = "auth = client-assertion or client-credentials: the OAuth2 client id (not secret).";
      };
      keyFile = mkOption {
        type = types.nullOr types.str;
        default = null;
        example = "/var/lib/secrets/frigate-jwt.key";
        description = ''
          auth = client-assertion: PEM file with the ECDSA P-256 private key
          (PKCS #8 or SEC 1, e.g. from
          `openssl genpkey -algorithm EC -pkeyopt ec_paramgen_curve:P-256`),
          outside the Nix store (passed with LoadCredential, read for every
          assertion so it may be rotated).
        '';
      };
      keyId = mkOption {
        type = types.nullOr types.str;
        default = null;
        description = "auth = client-assertion: the key's kid. Null: its RFC 7638 thumbprint, as `emeet-onvif-bridge jwk` prints it.";
      };
      jwtIssuer = mkOption {
        type = types.nullOr types.str;
        default = null;
        description = "auth = client-assertion: the assertion's iss claim. Null: the client id.";
      };
      jwtSubject = mkOption {
        type = types.nullOr types.str;
        default = null;
        description = "auth = client-assertion: the assertion's sub claim. Null: the client id.";
      };
      scope = mkOption {
        type = types.str;
        default = "openid profile";
        description = ''
          auth = client-assertion or client-credentials: the OAuth2 scope of
          the token request. The default lets Frigate see the account's name
          and groups instead of only its default role. Empty: none.
        '';
      };
      jwtAudience = mkOption {
        type = types.nullOr types.str;
        default = null;
        description = "auth = client-assertion: the assertion's aud claim. Null: the token URL.";
      };
    };

    openFirewall = mkOption {
      type = types.bool;
      default = false;
      description = "Open the ONVIF port and, with go2rtc, the RTSP port in the firewall.";
    };
  };

  config = mkIf cfg.enable {
    assertions = [
      {
        assertion = lib.hasPrefix "/" cfg.passwordFile && !lib.hasPrefix builtins.storeDir cfg.passwordFile;
        message = "services.emeet-onvif-bridge.passwordFile must be an absolute path outside the Nix store.";
      }
      {
        # Before frigate.auth existed, tokenFile or user chose the mode.
        assertion =
          cfg.frigate.auth != "none"
          || lib.all (v: v == null) [
            cfg.frigate.tokenFile
            cfg.frigate.user
            cfg.frigate.passwordFile
            cfg.frigate.tokenUrl
            cfg.frigate.clientId
            cfg.frigate.keyFile
            cfg.frigate.keyId
            cfg.frigate.jwtIssuer
            cfg.frigate.jwtSubject
            cfg.frigate.jwtAudience
          ];
        message = "services.emeet-onvif-bridge.frigate: credentials are set but frigate.auth is \"none\"; set frigate.auth (e.g. client-assertion, token-file, frigate-login).";
      }
      {
        assertion = !cfg.gesturePresets.enable || cfg.gesturePresets.on != cfg.gesturePresets.off;
        message = "services.emeet-onvif-bridge.gesturePresets.on and .off must differ.";
      }
      {
        assertion = cfg.frigate.auth != "token-file" || cfg.frigate.tokenFile != null;
        message = "services.emeet-onvif-bridge.frigate.auth = token-file needs frigate.tokenFile.";
      }
      {
        assertion =
          !(lib.elem cfg.frigate.auth [
            "frigate-login"
            "client-credentials"
            "basic"
          ])
          || (cfg.frigate.user != null && cfg.frigate.passwordFile != null);
        message = "services.emeet-onvif-bridge.frigate.auth = ${cfg.frigate.auth} needs frigate.user and frigate.passwordFile.";
      }
      {
        assertion =
          !(lib.elem cfg.frigate.auth [
            "client-assertion"
            "client-credentials"
          ])
          || (cfg.frigate.tokenUrl != null && cfg.frigate.clientId != null);
        message = "services.emeet-onvif-bridge.frigate.auth = ${cfg.frigate.auth} needs frigate.tokenUrl and frigate.clientId.";
      }
      {
        assertion = cfg.frigate.auth != "client-assertion" || cfg.frigate.keyFile != null;
        message = "services.emeet-onvif-bridge.frigate.auth = client-assertion needs frigate.keyFile.";
      }
      {
        assertion = lib.all (p: p == null || (lib.hasPrefix "/" p && !lib.hasPrefix builtins.storeDir p)) [
          cfg.frigate.tokenFile
          cfg.frigate.passwordFile
          cfg.frigate.keyFile
        ];
        message = "services.emeet-onvif-bridge.frigate secrets must be absolute paths outside the Nix store.";
      }
      {
        assertion = !(cfg.go2rtc.settings ? rtsp && cfg.go2rtc.settings.rtsp ? password);
        message = "services.emeet-onvif-bridge.go2rtc.settings must not set the RTSP password; it comes from passwordFile.";
      }
    ];

    systemd.services.emeet-onvif-bridge = {
      description = "ONVIF front end for the EMEET PIXY (emeet-onvif-bridge)";
      wantedBy = [ "multi-user.target" ];
      after = [ "network.target" ] ++ optional cfg.go2rtc.enable "emeet-onvif-bridge-go2rtc.service";
      wants = optional cfg.go2rtc.enable "emeet-onvif-bridge-go2rtc.service";
      serviceConfig = hardening // bindCaps cfg.port // {
        ExecStart = lib.escapeShellArgs ([ (lib.getExe cfg.package) ] ++ bridgeArgs);
        LoadCredential =
          hardening.LoadCredential
          ++ optional (cfg.frigate.tokenFile != null) "frigate-token:${cfg.frigate.tokenFile}"
          ++ optional (cfg.frigate.passwordFile != null) "frigate-password:${cfg.frigate.passwordFile}"
          ++ optional (cfg.frigate.keyFile != null) "frigate-key:${cfg.frigate.keyFile}";
      };
    };

    systemd.services.emeet-onvif-bridge-go2rtc = mkIf cfg.go2rtc.enable {
      description = "go2rtc RTSP server for the EMEET PIXY (emeet-onvif-bridge)";
      wantedBy = [ "multi-user.target" ];
      after = [ "network.target" ];
      serviceConfig = hardening // bindCaps cfg.rtsp.port // {
        ExecStart = go2rtcStart;
        SyslogIdentifier = "go2rtc";
        RuntimeDirectory = "emeet-onvif-bridge-go2rtc";
      };
    };

    networking.firewall.allowedTCPPorts = mkIf cfg.openFirewall (
      [ cfg.port ] ++ optional cfg.go2rtc.enable cfg.rtsp.port
    );
  };
}
