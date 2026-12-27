{ pkgs }:

let
  toolSource = ../tools/codex-config-atlas;
  schemasSource = toolSource + "/schemas";
  webSource = toolSource + "/web";
  schemaManifest = builtins.fromJSON (builtins.readFile (schemasSource + "/manifest.json"));
  currentSchema = pkgs.lib.last schemaManifest.versions;
  codexVersion = currentSchema.version;
  inherit (schemaManifest) minVersion;

  # Extract the pinned test dependencies directly, without npm or install scripts.
  ajvTarballs = {
    ajv = pkgs.fetchurl {
      url = "https://registry.npmjs.org/ajv/-/ajv-8.21.0.tgz";
      hash = "sha512-Eyl0v5TPG03C86vR1zCZ0FWzVkgnLBKhjRcw9UgatB4nKgQtjdyJkfz2ZZtELcr8Mi/8hYgaHs8dDN5vRkwgTA==";
    };
    fast-uri = pkgs.fetchurl {
      url = "https://registry.npmjs.org/fast-uri/-/fast-uri-3.0.6.tgz";
      hash = "sha512-Atfo14OibSv5wAp4VWNsFYE1AchQRTv9cBGWET4pZWHzYshFSS9NQI6I57rdKn9croWVMbYFbLhJ+yJvmZIIHw==";
    };
    fast-deep-equal = pkgs.fetchurl {
      url = "https://registry.npmjs.org/fast-deep-equal/-/fast-deep-equal-3.1.5.tgz";
      hash = "sha512-FtbypQDYF6ec2oKHa0VSv9i/6OLyorn5YhL0q72e4VVu8Inec6UaCbRBhvEVluXXr6JO3Y/612ajh9VnS1N2wQ==";
    };
    require-from-string = pkgs.fetchurl {
      url = "https://registry.npmjs.org/require-from-string/-/require-from-string-2.0.2.tgz";
      hash = "sha512-Xf0nWe6RseziFMu+Ap9biiUbmplq6S9/p+7w7YXP/JBHhrUDDUhwa+vANyubuqfZWTveU//DYVGsDG7RKL/vEw==";
    };
    json-schema-traverse = pkgs.fetchurl {
      url = "https://registry.npmjs.org/json-schema-traverse/-/json-schema-traverse-1.0.0.tgz";
      hash = "sha512-NM8/P9n3XjXhIZn1lLhkFaACTOURQXjWhV4BA/RnOv8xvgqtqpAX9IO4mRQxSx1Rlo4tqzeqb0sOlruaOy3dug==";
    };
    ajv-formats = pkgs.fetchurl {
      url = "https://registry.npmjs.org/ajv-formats/-/ajv-formats-3.0.1.tgz";
      hash = "sha512-8iUql50EUR+uUcdRQ3HDqa6EVyo3docL8g5WJ3FNcWmu62IbkGUue/pEyLBW8VGKKucTPgqeks4fIU1DA4yowQ==";
    };
  };
  ajvNodeModules = pkgs.runCommand "atlas-ajv-node-modules" { } (
    pkgs.lib.concatStrings (
      pkgs.lib.mapAttrsToList (name: tarball: ''
        mkdir -p "$out/node_modules/${name}"
        tar -xzf ${tarball} --strip-components=1 -C "$out/node_modules/${name}"
      '') ajvTarballs
    )
  );

  pythonDependencies = p: [
    p.jsonschema
    p.packaging
    p.referencing
    p.rfc3986-validator
    p.tomlkit
  ];
  codexConfigAtlasPackage = pkgs.python3Packages.buildPythonApplication {
    pname = "codex-config-atlas";
    version = "0.1.0";
    pyproject = true;

    src = toolSource;

    build-system = [
      pkgs.python3Packages.hatchling
    ];

    dependencies = pythonDependencies pkgs.python3Packages;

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
        test -f "$out/.atlas-generated"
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
        test -f "$out/.atlas-generated"
        test -f "$out/.nojekyll"
      '';

  checkConfigAtlasRegistry = codexConfigAtlasRegistry;

  checkPython = pkgs.python3.withPackages pythonDependencies;

  checkPublishedData = data: ''
    PYTHONPATH=${toolSource}/src ${checkPython}/bin/python3 - ${codexConfigAtlasRegistry} ${data} > "$TMPDIR/configs.json" <<'PY'
    import json
    import sys
    import tomllib
    from pathlib import Path

    from codex_config_atlas.toml_generate import generate_toml
    from codex_config_atlas.upstream import validate_registry_example

    registry, data = map(Path, sys.argv[1:])
    manifest = json.loads((registry / "manifest.json").read_text())
    index = json.loads((data / "versions.json").read_text())
    latest = manifest["versions"][-1]["version"]
    assert index["current"] == latest and index["minVersion"] == manifest["minVersion"], data
    configs = {}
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
        configs[version] = {"example": tomllib.loads(example)}
        for mode in ("default", "reference"):
            output = generate_toml(
                version, entry["tag"], metadata["schemaUrl"], payload["fields"], mode,
                schema=schema,
            )
            configs[version][mode] = tomllib.loads(output)
        assert configs[version]["default"] == configs[version]["reference"], version
    json.dump(configs, sys.stdout)
    PY
    NODE_PATH="${ajvNodeModules}/node_modules" ${pkgs.nodejs}/bin/node \
      ${toolSource}/tests/validate_toml.cjs ${codexConfigAtlasRegistry} < "$TMPDIR/configs.json"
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
        export NODE_PATH="${ajvNodeModules}/node_modules"
        export ATLAS_REQUIRE_AJV=1
        python3 -m unittest discover -s ${toolSource}/tests -p 'test_*.py'
        ${pkgs.nodejs}/bin/node --test ${toolSource}/tests/test_web_diff.mjs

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
