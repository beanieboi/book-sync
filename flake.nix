{
  description = "book-sync, a small ebook server: OPDS, kosync and a minimal web interface";

  inputs.nixpkgs.url = "github:NixOS/nixpkgs/nixos-26.05";

  outputs =
    { self, nixpkgs }:
    let
      systems = [
        "x86_64-linux"
        "aarch64-linux"
        "aarch64-darwin"
      ];
      forAll = f: nixpkgs.lib.genAttrs systems (system: f nixpkgs.legacyPackages.${system});
      # Go's major.minor in .mise.toml (Renovate bumps it) picks the nixpkgs
      # toolchain: 1.27.3 builds with go_1_27.
      goFor =
        pkgs:
        pkgs."go_${nixpkgs.lib.replaceStrings [ "." ] [ "_" ] (nixpkgs.lib.versions.majorMinor (nixpkgs.lib.importTOML ./.mise.toml).tools.go)}";
      buildGoModuleFor = pkgs: pkgs.buildGoModule.override { go = goFor pkgs; };
    in
    {
      # The runtime starts the one executable in $out/bin as a dynamic
      # application: PORT, STATE_DIR and the secrets from the environment.
      packages = forAll (pkgs: rec {
        default = book-sync;
        book-sync = buildGoModuleFor pkgs {
          pname = "book-sync";
          version = "1.0.0";
          src = self;
          vendorHash = "sha256-h49chNxOMzKUKN26Hf51eZjtfu7zIY0PRhI5w8XhDrQ=";
          env.CGO_ENABLED = 0;
          subPackages = [ "cmd/book-sync" ];
          ldflags = [ "-s" "-w" ];
        };
      });

      devShells = forAll (pkgs: {
        default = pkgs.mkShell {
          inputsFrom = [ self.packages.${pkgs.stdenv.hostPlatform.system}.default ];
          packages = [ pkgs.sqlite ];
        };
      });
    };
}
