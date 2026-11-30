{
  description = "Compact preservation of Redumper .scram CD-ROM dumps";

  inputs = {
    ci.url = "git+https://forgejo.wg/hughobrien/ci.git?ref=main";
    nixpkgs.url = "github:NixOS/nixpkgs/nixos-unstable";
  };

  outputs =
    {
      self,
      ci,
      nixpkgs,
    }:
    let
      mkPkgs =
        pkgs:
        let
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

          # A Python script from scripts/ as a flake app, with the programs
          # it calls on its PATH.
          mkScript =
            name: runtimeInputs:
            pkgs.runCommand name
              {
                nativeBuildInputs = [ pkgs.makeWrapper ];
                meta.mainProgram = name;
              }
              ''
                mkdir -p $out/bin
                makeWrapper ${pkgs.python3}/bin/python3 $out/bin/${name} \
                  --add-flags ${./scripts + "/${name}.py"} \
                  --prefix PATH : ${pkgs.lib.makeBinPath runtimeInputs}
              '';

        in
        {
          inherit
            mkScript
            miniscramPkg
            miniscramGuiPkg
            guiNativeBuildInputs
            guiBuildInputs
            ;
        };
    in
    ci.lib.repo {
      inherit self nixpkgs;
      lintArgs.exclude = [ "docs/superpowers" ];
      packages =
        p:
        [
          p.go
          p.gopls
          p.gotools
        ]
        # clang on Darwin shadows Xcode clang; only the Linux -race check needs it.
        ++ p.lib.optionals p.stdenv.hostPlatform.isLinux [ p.clang ];
      env.GOTOOLCHAIN = "local";
      checks =
        p:
        let
          inherit (mkPkgs p) miniscramPkg miniscramGuiPkg;
        in
        {
          vet = {
            command = "go vet ./...";
            quick = true;
            inBuildOf = miniscramPkg;
          };
          test = {
            command = "go test ./...";
            quick = true;
            inBuildOf = miniscramPkg;
          };
          race = {
            command = "CGO_ENABLED=1 CC=clang go test -race ./...";
            # The race detector needs clang, which is only in the devShell on Linux.
            linuxOnly = true;
            inBuildOf = miniscramPkg;
          };
          vet-gui = {
            command = "go vet ./...";
            # The Gio GUI builds only on Linux (miniscram-gui is a Linux-only package).
            linuxOnly = true;
            inBuildOf = miniscramGuiPkg;
          };
        };
      outputs =
        let
          forEachSystem = nixpkgs.lib.genAttrs ci.lib.systems;
        in
        {
          packages = forEachSystem (
            system:
            let
              pkgs = nixpkgs.legacyPackages.${system};
              inherit (mkPkgs pkgs) miniscramPkg miniscramGuiPkg;
            in
            {
              default = miniscramPkg;
              miniscram = miniscramPkg;
            }
            // pkgs.lib.optionalAttrs pkgs.stdenv.hostPlatform.isLinux {
              miniscram-gui = miniscramGuiPkg;
            }
          );

          apps = forEachSystem (
            system:
            let
              pkgs = nixpkgs.legacyPackages.${system};
              inherit (mkPkgs pkgs) miniscramPkg mkScript;
            in
            {
              default = {
                type = "app";
                program = pkgs.lib.getExe miniscramPkg;
                inherit (miniscramPkg) meta;
              };
              shrink = {
                type = "app";
                meta = {
                  description = "Pack a redumper dump into a CHD plus zstd-compressed state and subcode";
                  mainProgram = "shrink";
                };
                program = pkgs.lib.getExe (
                  mkScript "shrink" [
                    miniscramPkg
                    pkgs.mame-tools
                    pkgs.zstd
                  ]
                );
              };
              unshrink = {
                type = "app";
                meta = {
                  description = "Restore a redumper dump from the files shrink leaves behind";
                  mainProgram = "unshrink";
                };
                program = pkgs.lib.getExe (
                  mkScript "unshrink" [
                    miniscramPkg
                    pkgs.mame-tools
                    pkgs.redumper
                    pkgs.zstd
                  ]
                );
              };
            }
          );

          # devShells.gui is the same Go toolchain plus everything Gio needs to compile + link. Useful for
          # `go build` / `go test` of the GUI submodule outside `nix build`.
          devShells = forEachSystem (
            system:
            let
              pkgs = nixpkgs.legacyPackages.${system};
              inherit (mkPkgs pkgs) guiNativeBuildInputs guiBuildInputs;
              ciLib = ci.lib.forSystem system;
            in
            pkgs.lib.optionalAttrs pkgs.stdenv.hostPlatform.isLinux {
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
            }
          );
        };
    };
}
