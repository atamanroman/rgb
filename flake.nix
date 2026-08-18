{
  description = "rgb — run ripgrep across every git branch";

  inputs = {
    nixpkgs.url = "github:NixOS/nixpkgs/nixos-unstable";
    flake-utils.url = "github:numtide/flake-utils";
  };

  outputs = { self, nixpkgs, flake-utils }:
    flake-utils.lib.eachDefaultSystem (system:
      let
        pkgs = nixpkgs.legacyPackages.${system};

        inherit (pkgs) lib;

        # rgb shells out to both at runtime, and the test suite builds throwaway repos.
        runtimeInputs = [ pkgs.git pkgs.ripgrep ];

        # cleanSource drops .git and editor litter; the rest are files that do not
        # affect the build and would only cause rebuilds.
        src = lib.cleanSourceWith {
          src = lib.cleanSource ./.;
          filter = path: type:
            let name = builtins.baseNameOf path; in
            !(type == "regular" && builtins.elem name [
              "rgb"
              "flake.nix"
              "flake.lock"
              "justfile"
              "lefthook.yml"
              "README.md"
            ]);
        };

        rgb = pkgs.buildGoModule {
          pname = "rgb";
          version = "0.1.0";
          inherit src;

          # No module dependencies, so there is nothing to vendor.
          vendorHash = null;

          nativeBuildInputs = [ pkgs.makeWrapper ];
          nativeCheckInputs = runtimeInputs;

          postInstall = ''
            wrapProgram $out/bin/rgb \
              --prefix PATH : ${lib.makeBinPath runtimeInputs}
          '';

          meta = {
            description = "Run ripgrep across every git branch";
            mainProgram = "rgb";
            platforms = lib.platforms.unix;
          };
        };

        # Trees are materialized and searched across worker goroutines, so the race
        # detector earns its place in CI rather than only in a local just target.
        race = rgb.overrideAttrs (old: {
          pname = "rgb-race";
          checkPhase = ''
            runHook preCheck
            go test -race -count=1 ./...
            runHook postCheck
          '';
        });

        lint = pkgs.runCommand "rgb-lint"
          {
            nativeBuildInputs = [ pkgs.go ];
          } ''
          cp -r ${src} source
          chmod -R u+w source
          cd source

          export HOME=$TMPDIR
          export GOCACHE=$TMPDIR/go-cache
          export GOFLAGS=-mod=mod

          unformatted=$(gofmt -l .)
          if [ -n "$unformatted" ]; then
            echo "gofmt would change:" >&2
            echo "$unformatted" >&2
            exit 1
          fi

          go vet ./...

          touch $out
        '';
      in
      {
        packages = {
          default = rgb;
          rgb = rgb;
        };

        checks = {
          inherit lint race;
          build = rgb;
        };

        devShells.default = pkgs.mkShell {
          packages = [
            pkgs.go
            pkgs.gopls
            pkgs.ripgrep
            pkgs.just
            pkgs.lefthook
          ];
        };
      });
}
