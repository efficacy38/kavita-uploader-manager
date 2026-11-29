{
  description = "Kavita Upload Manager - lightweight web dashboard for uploading and managing books in a Kavita repository";

  inputs.nixpkgs.url = "https://flakehub.com/f/NixOS/nixpkgs/0.1"; # unstable Nixpkgs

  outputs =
    { self, ... }@inputs:

    let
      goVersion = 27; # Change this to update the whole stack

      supportedSystems = [
        "x86_64-linux"
        "aarch64-linux"
        "aarch64-darwin"
      ];

      # Private overlay used for devShells so downstream NixOS configs applying
      # overlays.default do not override pkgs.go globally.
      devGoOverlay = final: _prev: {
        go = final."go_1_${toString goVersion}";
      };

      forEachSupportedSystem =
        f:
        inputs.nixpkgs.lib.genAttrs supportedSystems (
          system:
          f {
            inherit system;
            pkgs = import inputs.nixpkgs {
              inherit system;
              overlays = [
                devGoOverlay
                self.overlays.default
              ];
            };
          }
        );
    in
    {
      overlays = {
        kavita-upload-manager = final: _prev: {
          kavita-upload-manager = final.callPackage ./nix/package.nix {
            go = final."go_1_${toString goVersion}";
          };
        };
        default = self.overlays.kavita-upload-manager;
      };

      packages = forEachSupportedSystem (
        { pkgs, ... }:
        {
          kavita-upload-manager = pkgs.kavita-upload-manager;
          default = pkgs.kavita-upload-manager;
        }
      );

      apps = forEachSupportedSystem (
        { pkgs, system }:
        let
          pkg = self.packages.${system}.kavita-upload-manager;
        in
        {
          kavita-upload-manager = {
            type = "app";
            program = pkgs.lib.getExe pkg;
            inherit (pkg) meta;
          };
          default = self.apps.${system}.kavita-upload-manager;
        }
      );

      nixosModules = {
        kavita-upload-manager = import ./nix/module.nix { inherit self; };
        default = self.nixosModules.kavita-upload-manager;
      };

      checks = forEachSupportedSystem (
        { pkgs, system }:
        {
          kavita-upload-manager = self.packages.${system}.kavita-upload-manager;
        }
        // pkgs.lib.optionalAttrs pkgs.stdenv.hostPlatform.isLinux {
          nixos-integration = import ./nix/nixos-test.nix { inherit pkgs self; };
        }
      );

      devShells = forEachSupportedSystem (
        { pkgs, system }:
        {
          default = pkgs.mkShellNoCC {
            packages = with pkgs; [
              # go (version is specified by devGoOverlay)
              go

              # goimports, godoc, etc.
              gotools

              # https://github.com/golangci/golangci-lint
              golangci-lint

              # task runner and file watcher for local development
              just
              entr

              self.formatter.${system}
            ];
          };
        }
      );

      formatter = forEachSupportedSystem ({ pkgs, ... }: pkgs.nixfmt-tree);
    };
}
