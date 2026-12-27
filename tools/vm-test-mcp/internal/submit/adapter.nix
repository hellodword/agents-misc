t: runID: pythonSource:
let
  pkgs = t.config.hostPkgs;
  upgradePolicy = builtins.toJSON {
    strictUpgrade = (t ? rawCheck) && (t.drvPath != t.rawCheck.drvPath);
    expectsUpgradeResult = (t ? rawCheck) || (t ? upgradeWarnings);
    allowedUpgradeWarnings = t.upgradeWarnings or null;
  };
  hook = pkgs.runCommand "vm-test-driver-observer" { } ''
    mkdir -p $out
    cp ${builtins.toFile "sitecustomize.py" pythonSource} $out/sitecustomize.py
  '';
  fresh = t.overrideTestDerivation (old: {
    name = old.name + "-" + runID;
    vmTestRunID = runID;
    vmTestAdapterVersion = "1";
    allowSubstitutes = false;
    requiredSystemFeatures = pkgs.lib.unique (
      (old.requiredSystemFeatures or [ ])
      ++ [
        "kvm"
        "nixos-test"
      ]
    );
    buildCommand = ''
      vmTestOutput="$out"
      export out="$NIX_BUILD_TOP/vm-test-evidence"
      mkdir -p "$out"
      export VM_TEST_EVIDENCE="$out"
      export VM_TEST_RUN_ID=${pkgs.lib.escapeShellArg runID}
      export PYTHONPATH="${hook}''${PYTHONPATH:+:$PYTHONPATH}"
      ${old.buildCommand}
      ${pkgs.python3}/bin/python3 -I ${hook}/sitecustomize.py --check-upgrade "$out" ${pkgs.lib.escapeShellArg upgradePolicy} || exit 1
      mkdir -p "$vmTestOutput"
      cp -a "$out/." "$vmTestOutput/"
    '';
  });
in
{
  derivation = fresh.drvPath;
  system = t.system;
  force_accel = t.config.qemu.forceAccel or false;
  nodes = builtins.attrNames (t.config.nodes or { });
  containers = builtins.attrNames (t.config.containers or { });
}
