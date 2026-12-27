{
  lib,
  pkgsFor,
  supportedSystems,
}:

lib.genAttrs supportedSystems (
  system:
  let
    pkgs = pkgsFor system;
    devShell = pkgs.mkShell {
      packages = with pkgs; [
        actionlint
        coreutils
        git
        jq
        (lib.getBin nix)
        nixfmt
        openssh
        ruff
        shellcheck
        sshpass
      ];
    };
    atlasShell = pkgs.mkShell (
      {
        packages = [
          pkgs.nodejs_24
          pkgs.ruff
          (pkgs.python3.withPackages (pythonPackages: [
            pythonPackages.jsonschema
            pythonPackages.packaging
            pythonPackages.referencing
            pythonPackages.rfc3986-validator
            pythonPackages.tomlkit
            pythonPackages.playwright
          ]))
        ]
        ++ lib.optionals pkgs.stdenv.hostPlatform.isLinux [ pkgs.chromium ];
      }
      // lib.optionalAttrs pkgs.stdenv.hostPlatform.isLinux {
        PLAYWRIGHT_NIX_BROWSER_PATH = lib.getExe pkgs.chromium;
        PLAYWRIGHT_SKIP_BROWSER_DOWNLOAD = "1";
      }
    );
  in
  {
    dev = devShell;
    default = devShell;
    codex-config-atlas = atlasShell;
    vm-test-mcp = pkgs.mkShell {
      packages = with pkgs; [
        go
        gcc
        pkg-config
        sqlite
        python3
        ruff
        unzip
      ];
    };
  }
)
