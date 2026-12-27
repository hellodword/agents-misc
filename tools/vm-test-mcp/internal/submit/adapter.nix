t: runID: pythonSource:
let
  pkgs = t.config.hostPkgs;
  strictUpgrade = (t ? rawCheck) && (t.drvPath != t.rawCheck.drvPath);
  expectsUpgradeResult = strictUpgrade || (t ? rawCheck) || (t ? upgradeWarnings);
  allowedUpgradeWarnings = if t ? upgradeWarnings then t.upgradeWarnings else null;
  upgradePolicy = builtins.toJSON {
    inherit strictUpgrade expectsUpgradeResult allowedUpgradeWarnings;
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
    requiredSystemFeatures = builtins.attrNames (
      builtins.listToAttrs (
        map
          (name: {
            inherit name;
            value = true;
          })
          (
            (old.requiredSystemFeatures or [ ])
            ++ [
              "kvm"
              "nixos-test"
            ]
          )
      )
    );
    buildCommand = ''
      vmTestOutput="$out"
      export out="$NIX_BUILD_TOP/vm-test-evidence"
      mkdir -p "$out"
      export VM_TEST_EVIDENCE="$out"
      export VM_TEST_RUN_ID=${pkgs.lib.escapeShellArg runID}
      export PYTHONPATH="${hook}''${PYTHONPATH:+:$PYTHONPATH}"
      ${old.buildCommand}
      ${pkgs.python3}/bin/python3 -I - "$out" ${pkgs.lib.escapeShellArg upgradePolicy} <<'PY' || exit 1
      import json
      import os
      import stat
      import sys
      import tempfile

      out_dir = sys.argv[1]
      policy = json.loads(sys.argv[2])
      result = os.path.join(out_dir, "upgrade-result.json")
      if not policy["expectsUpgradeResult"] and not os.path.lexists(result):
          sys.exit(0)

      def open_evidence(path, flags):
          return os.open(path, flags | os.O_NOFOLLOW | os.O_NONBLOCK, 0o600)

      def read_json(path):
          if not stat.S_ISREG(os.lstat(path).st_mode):
              raise ValueError("expected a regular file")
          with open(path, encoding="utf-8", opener=open_evidence) as stream:
              return json.load(stream)

      def validate(data):
          if not isinstance(data, dict) or data.keys() != {"version", "mode", "job", "required", "warnings"}:
              raise ValueError("expected exactly version, mode, job, required and warnings")
          if type(data["version"]) is not int or data["version"] != 1:
              raise ValueError("version must be the integer 1")
          if data["mode"] != "upgrade":
              raise ValueError("mode must be upgrade")
          if not isinstance(data["job"], str) or not data["job"].strip():
              raise ValueError("job must be a nonblank string")
          if data["required"] != "passed":
              raise ValueError("required checks did not pass")
          warnings = data["warnings"]
          if not isinstance(warnings, list) or not all(isinstance(w, str) and w.strip() for w in warnings):
              raise ValueError("warnings must be a list of nonblank strings")
          if policy["strictUpgrade"] and warnings:
              raise ValueError("strict checks require an empty warnings list")
          allowed = policy["allowedUpgradeWarnings"]
          if allowed is not None and not set(warnings) <= set(allowed):
              raise ValueError("warnings include an undeclared diagnostic")

      # The worker also recovers this receipt from failed builds.
      def fail_driver_result():
          path = os.path.join(out_dir, "driver-result.json")
          if not os.path.lexists(path):
              return
          receipt = read_json(path)
          if isinstance(receipt, dict) and receipt.get("outcome") in ("passed", "unconfirmed"):
              receipt["outcome"] = "failed"
              with tempfile.NamedTemporaryFile(mode="w", dir=out_dir, delete=False) as tmp:
                  json.dump(receipt, tmp)
              os.replace(tmp.name, path)

      try:
          validate(read_json(result))
      except (OSError, ValueError, TypeError, RecursionError) as error:
          message = f"upgrade-result.json validation failed: {error}"
          try:
              with open(os.path.join(out_dir, "driver-error.log"), "a", encoding="utf-8", opener=open_evidence) as log:
                  print(message, file=log)
          except OSError as exc:
              print(f"Cannot append driver-error.log: {exc}", file=sys.stderr)
          try:
              fail_driver_result()
          except (OSError, ValueError, RecursionError) as exc:
              print(f"Cannot update driver-result.json: {exc}", file=sys.stderr)
          print(message, file=sys.stderr)
          sys.exit(1)
      PY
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
