{
  description = "Compact preservation of Redumper .scram CD-ROM dumps";

  inputs = {
    ci.url = "git+https://forgejo.wg/hughobrien/ci.git?ref=main";
    nixpkgs.follows = "ci/nixpkgs";
  };

  outputs =
    {
      self,
      ci,
      nixpkgs,
    }:
    let
      systems = [
        "x86_64-linux"
        "aarch64-linux"
        "aarch64-darwin"
      ];
      forAllSystems = nixpkgs.lib.genAttrs systems;

      perSystem = forAllSystems (
        system:
        let
          pkgs = nixpkgs.legacyPackages.${system};
          ciLib = ci.lib.forSystem system;

          version = if (self ? rev) then "git-${builtins.substring 0 7 self.rev}" else "git-dirty";

          # Filter the source so a local `nix build` doesn't slurp test
          # fixtures (multi-GB) or build artefacts into the nix store.
          # When fetched via the flake URL (a tagged release tarball)
          # gitignored files are absent anyway.
          src = pkgs.lib.cleanSourceWith {
            name = "miniscram-source";
            src = ./.;
            filter =
              path: _type:
              let
                baseName = baseNameOf (toString path);
              in
              baseName != ".git"
              && baseName != ".github"
              && baseName != ".worktrees"
              && baseName != ".direnv"
              && baseName != "test-discs"
              && baseName != "miniscram"
              && baseName != "dist"
              && baseName != "bin"
              && !(pkgs.lib.hasSuffix ".pdf" baseName)
              && !(pkgs.lib.hasSuffix ".out" baseName)
              && !(pkgs.lib.hasSuffix ".test" baseName);
          };

          # Native deps Gio needs at build + run time on Linux.
          # X11 stack + Wayland + GL + Vulkan; pkg-config and a C toolchain
          # are provided via stdenv.
          guiNativeBuildInputs = [ pkgs.pkg-config ];
          guiBuildInputs = with pkgs; [
            libGL
            libxkbcommon
            wayland
            vulkan-headers
            vulkan-loader
            libxcb
            libx11
            libxcursor
            libxfixes
            libxi
            libxinerama
            libxrandr
            libxxf86vm
          ];

          miniscramPkg = pkgs.buildGoModule {
            pname = "miniscram";
            inherit version src;

            # The repo has nested submodules (scripts/sweep, tools/miniscram-gui)
            # with their own go.mod. Restrict to the root package so buildGoModule
            # doesn't try to build the submodules from the wrong module context.
            subPackages = [ "." ];

            # No third-party dependencies; the module graph is stdlib-only.
            vendorHash = null;

            ldflags = [
              "-s"
              "-w"
              "-X main.version=${version}"
            ];

            # The build-tagged e2e tests (-tags redump_data) need real
            # Redumper dumps that aren't shipped. The default test run is
            # a fast, hermetic suite that's safe to enforce in the build.
            doCheck = true;

            meta = {
              description = "Compact preservation of Redumper .scram CD-ROM dumps";
              homepage = "https://github.com/hughobrien/miniscram";
              license = pkgs.lib.licenses.gpl3Only;
              mainProgram = "miniscram";
              platforms = pkgs.lib.platforms.unix ++ [ "x86_64-windows" ];
            };
          };

          # The desktop wrapper. Has its own go.mod and a real third-party
          # graph (Gio + modernc.org/sqlite), so vendorHash is a real hash
          # rather than null. cgo is required for Gio's GL bindings.
          miniscramGuiPkg = pkgs.buildGoModule {
            pname = "miniscram-gui";
            inherit version;
            src = ./tools/miniscram-gui;
            vendorHash = "sha256-lz8qH36JHnCSngmDg8VuxvqFYORF0tKhfjhmI9D5Nxs=";

            nativeBuildInputs = guiNativeBuildInputs;
            buildInputs = guiBuildInputs;

            # cgo is required for Gio's GL/Vulkan bindings.
            env.CGO_ENABLED = "1";

            # Linking the cgo-heavy GUI test binary exhausts the nix sandbox /tmp.
            doCheck = false;

            ldflags = [
              "-s"
              "-w"
            ];

            meta = {
              description = "Desktop wrapper around the miniscram CLI (Gio)";
              homepage = "https://github.com/hughobrien/miniscram";
              license = pkgs.lib.licenses.gpl3Only;
              mainProgram = "miniscram-gui";
              platforms = pkgs.lib.platforms.linux;
            };
          };

          lint = ciLib.lint {
            inherit self;
            markdownExclude = [ "docs/superpowers" ];
          };

          goGate = miniscramPkg.overrideAttrs (old: {
            pname = "miniscram-ci-gate";
            nativeBuildInputs =
              (old.nativeBuildInputs or [ ])
              ++ pkgs.lib.optionals pkgs.stdenv.hostPlatform.isLinux [ pkgs.clang ];
            doCheck = true;
            checkPhase = ''
              runHook preCheck
              export HOME="$TMPDIR"
              go vet ./...
              drift=$(gofmt -l . | grep -v '^vendor/' || true)
              [ -z "$drift" ] || { echo "gofmt drift: $drift"; exit 1; }
              go test ./...
              ${pkgs.lib.optionalString pkgs.stdenv.hostPlatform.isLinux "CGO_ENABLED=1 CC=clang go test -race ./..."}
              runHook postCheck
            '';
          });

          guiGate = miniscramGuiPkg.overrideAttrs (_: {
            pname = "miniscram-gui-ci-gate";
            doCheck = true;
            checkPhase = ''
              runHook preCheck
              export HOME="$TMPDIR"
              go vet ./...
              runHook postCheck
            '';
          });
        in
        {
          packages = {
            default = miniscramPkg;
            miniscram = miniscramPkg;
          }
          // pkgs.lib.optionalAttrs pkgs.stdenv.hostPlatform.isLinux {
            miniscram-gui = miniscramGuiPkg;
          };

          apps.default = {
            type = "app";
            program = pkgs.lib.getExe miniscramPkg;
            inherit (miniscramPkg) meta;
          };

          devShells = {
            default = pkgs.mkShell {
              packages =
                (with pkgs; [
                  go
                  gopls
                  gotools
                ])
                ++ pkgs.lib.optionals pkgs.stdenv.hostPlatform.isLinux [ pkgs.clang ]
                ++ ciLib.devShellPackages;
              env = ciLib.devShellEnv // {
                GOTOOLCHAIN = "local";
              };
            };
          }
          // pkgs.lib.optionalAttrs pkgs.stdenv.hostPlatform.isLinux {
            # devShells.gui is the same Go toolchain plus everything Gio
            # needs to compile + link. Useful for `go build` / `go test` of
            # the GUI submodule outside `nix build`.
            gui = pkgs.mkShell {
              nativeBuildInputs = guiNativeBuildInputs;
              buildInputs = guiBuildInputs;
              packages =
                (with pkgs; [
                  go
                  gopls
                  gotools
                ])
                ++ ciLib.devShellPackages;
              env = ciLib.devShellEnv // {
                GOTOOLCHAIN = "local";
              };
            };
          };

          checks = {
            inherit lint goGate;
            gate = pkgs.symlinkJoin {
              name = "gate";
              paths = [
                lint
                goGate
              ]
              ++ pkgs.lib.optionals pkgs.stdenv.hostPlatform.isLinux [ guiGate ];
            };
          }
          // pkgs.lib.optionalAttrs pkgs.stdenv.hostPlatform.isLinux {
            inherit guiGate;
          };

          formatter = pkgs.nixfmt;
        }
      );
    in
    {
      packages = forAllSystems (system: perSystem.${system}.packages);
      apps = forAllSystems (system: perSystem.${system}.apps);
      devShells = forAllSystems (system: perSystem.${system}.devShells);
      checks = forAllSystems (system: perSystem.${system}.checks);
      formatter = forAllSystems (system: perSystem.${system}.formatter);
    };
}
