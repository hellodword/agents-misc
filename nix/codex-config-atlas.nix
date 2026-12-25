{ pkgs }:

let
  toolSource = ../tools/codex-config-atlas;
  schemasSource = toolSource + "/schemas";
  webSource = toolSource + "/web";
  schemaManifest = builtins.fromJSON (builtins.readFile (schemasSource + "/manifest.json"));
  currentSchema = pkgs.lib.last schemaManifest.versions;
  codexVersion = currentSchema.version;
  inherit (schemaManifest) minVersion;

  codexConfigAtlasPackage = pkgs.python3Packages.buildPythonApplication {
    pname = "codex-config-atlas";
    version = "0.1.0";
    pyproject = true;

    src = toolSource;

    build-system = [
      pkgs.python3Packages.hatchling
    ];

    dependencies = [
      pkgs.python3Packages.packaging
      pkgs.python3Packages.tomlkit
    ];

    pythonImportsCheck = [
      "codex_config_atlas"
    ];
  };

  codexConfigAtlas = pkgs.writeShellApplication {
    name = "codex-config-atlas";
    runtimeInputs = [
      codexConfigAtlasPackage
      pkgs.coreutils
      pkgs.git
    ];

    text = ''
      exec ${codexConfigAtlasPackage}/bin/codex-config-atlas \
        --packaged-version "${codexVersion}" \
        --min-version "${minVersion}" \
        "$@"
    '';
  };

  codexConfigAtlasRegistry =
    pkgs.runCommand "codex-config-atlas-registry-${codexVersion}"
      {
        nativeBuildInputs = [ codexConfigAtlas ];
      }
      ''
        test "$(codex-config-atlas current)" = "${codexVersion}"
        codex-config-atlas check-registry \
          --schemas ${schemasSource} \
          --current-version ${codexVersion} \
          --min-version ${minVersion}

        mkdir -p "$out"
        cp -R ${schemasSource}/. "$out/"
      '';

  codexConfigAtlasData =
    pkgs.runCommand "codex-config-atlas-data-${codexVersion}"
      {
        nativeBuildInputs = [ codexConfigAtlas ];
      }
      ''
        codex-config-atlas build-data \
          --schemas ${codexConfigAtlasRegistry} \
          --current-version ${codexVersion} \
          --min-version ${minVersion} \
          --out "$TMPDIR/data"

        mv "$TMPDIR/data" "$out"
      '';

  codexConfigAtlasSite =
    pkgs.runCommand "codex-config-atlas-site-${codexVersion}"
      {
        nativeBuildInputs = [ codexConfigAtlas ];
      }
      ''
        codex-config-atlas build-site \
          --static ${webSource} \
          --data ${codexConfigAtlasData} \
          --out "$TMPDIR/site"

        # Nix may mount the build directory separately, and the generated site
        # inherits read-only directory modes from its store inputs.
        cp -R "$TMPDIR/site" "$out"
      '';

  checkConfigAtlasRegistry = codexConfigAtlasRegistry;

  checkPython = pkgs.python3.withPackages (p: [
    p.packaging
    p.tomlkit
  ]);

  checkPublishedData = data: ''
    PYTHONPATH=${toolSource}/src ${checkPython}/bin/python3 - ${codexConfigAtlasRegistry} ${data} <<'PY'
    import json
    import sys
    from pathlib import Path

    from codex_config_atlas.upstream import validate_registry_example

    registry, data = map(Path, sys.argv[1:])
    manifest = json.loads((registry / "manifest.json").read_text())
    index = json.loads((data / "versions.json").read_text())
    latest = manifest["versions"][-1]["version"]
    assert index["current"] == latest and index["minVersion"] == manifest["minVersion"], data
    # The site's version selector uses registry order and defaults to the last entry.
    for entry, listed in zip(manifest["versions"], index["versions"], strict=True):
        version = entry["version"]
        directory = data / "versions" / version
        metadata = json.loads((registry / entry["metadataPath"]).read_text())
        schema = json.loads((registry / entry["schemaPath"]).read_text())
        payload = json.loads((directory / "fields.json").read_text())
        for item in (listed, payload):
            for key in ("version", "tag", "schemaUrl"):
                assert item[key] == metadata[key], (directory, key, item[key])
        assert listed["current"] is (version == latest), directory
        paths = {field["path"] for field in payload["fields"]}
        missing = schema.get("properties", {}).keys() - paths
        assert not missing, (directory, missing)
        example = (directory / "example.toml").read_text()
        validate_registry_example(example, schema, metadata)
    PY
  '';

  checkConfigAtlasData = pkgs.runCommand "check-codex-config-atlas-data-${codexVersion}" { } ''
    ${checkPublishedData codexConfigAtlasData}

    mkdir -p "$out"
    touch "$out/ok"
  '';

  checkConfigAtlasSite = pkgs.runCommand "check-codex-config-atlas-site-${codexVersion}" { } ''
    ${checkPublishedData "${codexConfigAtlasSite}/data"}
    cd ${codexConfigAtlasSite}
    test -s index.html || {
      if test -e index.html; then
        echo "$PWD/index.html is empty" >&2
      else
        echo "$PWD/index.html is missing" >&2
      fi
      exit 1
    }
    ${pkgs.nodejs}/bin/node --input-type=module --check < app.js
    PYTHONPATH=${toolSource}/src ${checkPython}/bin/python3 - > "$TMPDIR/diffs.json" <<'PY'
    import json
    from pathlib import Path

    from codex_config_atlas.registry import json_load
    from codex_config_atlas.schema_diff import build_schema_diff

    diffs = {}
    previous = None
    for entry in json_load(Path("data/versions.json"))["versions"]:
        version = entry["version"]
        current = json_load(Path("data/versions") / version / "fields.json")
        previous = previous or current
        diffs[version] = build_schema_diff(
            previous["version"], version, previous["fields"], current["fields"]
        )
        previous = current
    print(json.dumps(diffs))
    PY
    ${pkgs.nodejs}/bin/node --input-type=module <<'JS'
    import assert from "node:assert/strict";
    import { readFileSync } from "node:fs";
    import { buildSchemaDiff } from "./diff_helpers.mjs";

    const expected = JSON.parse(readFileSync(`''${process.env.TMPDIR}/diffs.json`));
    const { versions } = JSON.parse(readFileSync("data/versions.json"));
    let previous;
    for (const { version } of versions) {
      const current = JSON.parse(readFileSync(`data/versions/''${version}/fields.json`));
      previous ??= current;
      const actual = buildSchemaDiff(previous.version, version, previous.fields, current.fields);
      assert.deepEqual(actual, expected[version], `Schema diff for ''${previous.version} -> ''${version}`);
      previous = current;
    }
    JS

    mkdir -p "$out"
    touch "$out/ok"
  '';

  checkConfigAtlasTests =
    pkgs.runCommand "check-codex-config-atlas-tests-${codexVersion}"
      {
        nativeBuildInputs = [
          pkgs.coreutils
          pkgs.git
          pkgs.nodejs
          checkPython
        ];
      }
      ''
        export PYTHONPATH=${toolSource}/src
        python3 -m unittest discover -s ${toolSource}/tests -p 'test_*.py'
        node --test ${toolSource}/tests/test_web_diff.mjs

        mkdir -p "$out"
        touch "$out/ok"
      '';
in
{
  inherit
    codexConfigAtlas
    codexConfigAtlasRegistry
    codexConfigAtlasData
    codexConfigAtlasSite
    checkConfigAtlasRegistry
    checkConfigAtlasData
    checkConfigAtlasSite
    checkConfigAtlasTests
    ;
}
