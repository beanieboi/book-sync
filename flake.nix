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
    in
    {
      # The runtime starts the one executable in $out/bin as a dynamic
      # application: PORT, STATE_DIR and the secrets from the environment.
      packages = forAll (pkgs: rec {
        default = book-sync;
        book-sync = pkgs.buildGo127Module {
          pname = "book-sync";
          version = "1.0.0";
          src = self;
          vendorHash = "sha256-zafxVNQsomtOwZ3RCyAeIgBg4Aj4Pf6yD3qZt6umd+Y=";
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
