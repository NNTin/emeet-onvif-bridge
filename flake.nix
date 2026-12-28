{
  description = "ONVIF front end for an EMEET PIXY camera driven by emeet-pixyd, for Frigate";

  inputs.nixpkgs.url = "github:NixOS/nixpkgs/nixos-unstable";

  outputs =
    { self, nixpkgs }:
    let
      systems = [
        "x86_64-linux"
        "aarch64-linux"
      ];
      forAll = f: nixpkgs.lib.genAttrs systems (system: f nixpkgs.legacyPackages.${system});
      version = self.shortRev or self.dirtyShortRev or "dev";
    in
    {
      packages = forAll (
        pkgs:
        let
          p = import ./nix/package.nix {
            inherit (pkgs) lib buildGoModule;
            inherit version;
          };
        in
        p // { default = p.emeet-onvif-bridge; }
      );

      nixosModules.default = import ./nix/module.nix self.packages;

      checks = forAll (
        pkgs:
        {
          inherit (self.packages.${pkgs.stdenv.hostPlatform.system}) emeet-onvif-bridge fake-pixyd;
        }
        // nixpkgs.lib.optionalAttrs (pkgs.stdenv.hostPlatform.system == "x86_64-linux") {
          vm = pkgs.testers.runNixOSTest (
            import ./nix/vm-test.nix {
              inherit self;
              packages = self.packages.${pkgs.stdenv.hostPlatform.system};
            }
          );
        }
      );
    };
}
