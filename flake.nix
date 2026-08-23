{
  description = "rgb — run ripgrep across every git branch";

  inputs = {
    self.submodules = true;
    nixpkgs.url = "github:NixOS/nixpkgs/nixos-unstable";
    flake-utils.url = "github:numtide/flake-utils";
  };

  outputs = { self, nixpkgs, flake-utils }:
    flake-utils.lib.eachSystem [
      "aarch64-darwin"
      "aarch64-linux"
      "x86_64-linux"
    ] (system:
      let
        pkgs = nixpkgs.legacyPackages.${system};

        inherit (pkgs) lib;

        zolaSrc = pkgs.fetchFromGitHub {
          owner = "getzola";
          repo = "zola";
          rev = "v0.23.2";
          hash = "sha256-pdePZ8w+cUXA62wkCqtSBwtHNCBSmJQ0kqyOq+0k06o=";
        };

        zola = pkgs.zola.overrideAttrs {
          version = "0.23.2";
          src = zolaSrc;
          doCheck = false;
          cargoDeps = pkgs.rustPlatform.fetchCargoVendor {
            src = zolaSrc;
            hash = "sha256-KTDsj6mOh8x4JtUL52lLARszmvMyvC49+MlnwHYaSq4=";
          };
        };

        # rgb shells out to both at runtime, and the test suite builds throwaway repos.
        runtimeInputs = [ pkgs.git pkgs.ripgrep ];

        # Keep site-only changes from rebuilding the Go package.
        src = lib.cleanSourceWith {
          src = lib.cleanSource ./.;
          filter = path: type:
            let
              name = builtins.baseNameOf path;
              relative = lib.removePrefix (toString ./. + "/") (toString path);
              siteOnly = relative == ".gitmodules"
                || relative == "site"
                || lib.hasPrefix "site/" relative;
            in
            !siteOnly && !(type == "regular" && builtins.elem name [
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

        site = pkgs.stdenvNoCC.mkDerivation {
          pname = "rgb-site";
          version = "0.1.0";
          src = lib.cleanSource ./site;
          # Zola initializes reqwest even for local load_data calls, so its client
          # still needs CA roots in the build sandbox.
          nativeBuildInputs = [ zola pkgs.cacert ];

          buildPhase = ''
            runHook preBuild
            zola check --skip-external-links
            runHook postBuild
          '';

          installPhase = ''
            runHook preInstall
            zola build --output-dir $out
            runHook postInstall
          '';
        };
      in
      {
        packages = {
          default = rgb;
          inherit rgb site;
        };

        checks = {
          inherit lint race site;
          build = rgb;
        };

        devShells.default = pkgs.mkShell {
          packages = [
            pkgs.go
            pkgs.gopls
            pkgs.ripgrep
            pkgs.just
            pkgs.lefthook
            pkgs.nodejs
            zola
          ];
        };
      })
    // (let
      pkgs = nixpkgs.legacyPackages.x86_64-linux;

      deploySite = pkgs.stdenvNoCC.mkDerivation {
        name = "deploy-rgb-site";
        isEffect = true;
        secretsMap = builtins.toJSON {
          cloudflare = "cloudflare";
        };
        nativeBuildInputs = [
          pkgs.cacert
          pkgs.jq
          pkgs.wrangler
        ];
        phases = [
          "initPhase"
          "effectPhase"
        ];

        initPhase = ''
          exec </dev/null
          export HOME=/build/home
          mkdir -p "$HOME"
        '';

        effectPhase = ''
          export CLOUDFLARE_API_TOKEN="$(${pkgs.jq}/bin/jq -er \
            '.cloudflare.data.api_token' "$HERCULES_CI_SECRETS_JSON")"
          export SSL_CERT_FILE=${pkgs.cacert}/etc/ssl/certs/ca-bundle.crt
          export NODE_EXTRA_CA_CERTS="$SSL_CERT_FILE"

          work=$(mktemp -d)
          mkdir "$work/public"
          cp -R ${self.packages.x86_64-linux.site}/. "$work/public/"
          cp ${./site/wrangler.toml} "$work/wrangler.toml"

          cd "$work"
          ${pkgs.wrangler}/bin/wrangler deploy
        '';
      };
    in
    {
      herculesCI = { primaryRepo, ... }: {
        onPush.default.outputs.effects.deploy =
          if primaryRepo.branch or null == "main" then
            { run = deploySite; }
          else
            {
              dependencies = deploySite.inputDerivation // {
                isEffect = false;
                buildDependenciesOnly = true;
              };
            };
      };
    });
}
