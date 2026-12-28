# The bridge, and fake-pixyd (an in-memory emeet-pixyd for tests).
{
  lib,
  buildGoModule,
  version ? "dev",
  # The vendored modules are shared by both packages.
  vendorHash ? import ./vendor-hash.nix,
}:
let
  src = lib.fileset.toSource {
    root = ../.;
    fileset = lib.fileset.unions [
      ../go.mod
      ../go.sum
      ../cmd
      ../internal
      ../contracts/provider
    ];
  };

  build =
    { pname, subPackage, description }:
    buildGoModule {
      inherit pname version src vendorHash;
      subPackages = [ subPackage ];
      env.CGO_ENABLED = "0";
      ldflags = [
        "-s"
        "-w"
        "-X main.version=${version}"
      ];
      # CI runs the tests (with -race) outside Nix.
      doCheck = false;
      meta = {
        inherit description;
        homepage = "https://github.com/NNTin/emeet-onvif-bridge";
        license = lib.licenses.mit;
        mainProgram = pname;
        platforms = lib.platforms.linux;
      };
    };
in
{
  emeet-onvif-bridge = build {
    pname = "emeet-onvif-bridge";
    subPackage = "cmd/emeet-onvif-bridge";
    description = "ONVIF front end for an EMEET PIXY camera driven by emeet-pixyd";
  };
  fake-pixyd = build {
    pname = "fake-pixyd";
    subPackage = "cmd/fake-pixyd";
    description = "In-memory stand-in for emeet-pixyd's HTTP API, for tests";
  };
}
