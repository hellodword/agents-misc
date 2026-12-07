# Declarative outputs.lib.ci contract for agents-misc verification, Pages export, and input updates.
{
  self,
  inputs,
  system ? "x86_64-linux",
}:
let
  inherit (inputs.core.lib) cache ci;
  cacheConfig = cache.mkCacheConfig {
    extraRepositories = [ cache.coreIdentity ];
  };
in
ci.mkProject {
  flake = self;
  inherit inputs cacheConfig;

  scopes.default = {
    description = "Verify Agent Rules Kit formatting, Codex Config Atlas, VM Test MCP suite, and Pages bundle";
    inherit system;
    build = self.checks.${system} // {
      atlas-site = self.packages.${system}.codex-config-atlas-site;
      dev-shell = self.devShells.${system}.default;
    };
    exportJobs = [ "atlas-site" ];
    vmGroups = [ ];
    cachePolicy = null;
  };

  update = {
    manualInputs = [ ];
    lanes = [
      {
        name = "base";
        description = "Advance shared core infra and nixpkgs";
        inputs = [ "core" ];
        commitTitle = "chore: update core flake input";
        branchPrefix = "automation/flake-update-base";
      }
    ];
  };
}
