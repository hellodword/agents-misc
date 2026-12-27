{ pkgs }:

let
  toolSource = ../tools/codex-config-atlas;
  schemasSource = toolSource + "/schemas";
  webSource = toolSource + "/web";
  schemaManifest = builtins.fromJSON (builtins.readFile (schemasSource + "/manifest.json"));
  codexVersion = (pkgs.lib.last schemaManifest.versions).version;
  inherit (schemaManifest) minVersion;

  # Extract the pinned test dependencies directly, without npm or install scripts.
  npmTarball =
    name: version: hash:
    pkgs.fetchurl {
      url = "https://registry.npmjs.org/${name}/-/${name}-${version}.tgz";
      inherit hash;
    };
  ajvTarballs = {
    ajv =
      npmTarball "ajv" "8.21.0"
        "sha512-Eyl0v5TPG03C86vR1zCZ0FWzVkgnLBKhjRcw9UgatB4nKgQtjdyJkfz2ZZtELcr8Mi/8hYgaHs8dDN5vRkwgTA==";
    fast-uri =
      npmTarball "fast-uri" "3.0.6"
        "sha512-Atfo14OibSv5wAp4VWNsFYE1AchQRTv9cBGWET4pZWHzYshFSS9NQI6I57rdKn9croWVMbYFbLhJ+yJvmZIIHw==";
    fast-deep-equal =
      npmTarball "fast-deep-equal" "3.1.5"
        "sha512-FtbypQDYF6ec2oKHa0VSv9i/6OLyorn5YhL0q72e4VVu8Inec6UaCbRBhvEVluXXr6JO3Y/612ajh9VnS1N2wQ==";
    require-from-string =
      npmTarball "require-from-string" "2.0.2"
        "sha512-Xf0nWe6RseziFMu+Ap9biiUbmplq6S9/p+7w7YXP/JBHhrUDDUhwa+vANyubuqfZWTveU//DYVGsDG7RKL/vEw==";
    json-schema-traverse =
      npmTarball "json-schema-traverse" "1.0.0"
        "sha512-NM8/P9n3XjXhIZn1lLhkFaACTOURQXjWhV4BA/RnOv8xvgqtqpAX9IO4mRQxSx1Rlo4tqzeqb0sOlruaOy3dug==";
    ajv-formats =
      npmTarball "ajv-formats" "3.0.1"
        "sha512-8iUql50EUR+uUcdRQ3HDqa6EVyo3docL8g5WJ3FNcWmu62IbkGUue/pEyLBW8VGKKucTPgqeks4fIU1DA4yowQ==";
  };
  ajvNodeModules = pkgs.runCommand "atlas-ajv-node-modules" { } (
    pkgs.lib.concatMapAttrsStringSep "" (name: tarball: ''
      mkdir -p "$out/node_modules/${name}"
      tar -xzf ${tarball} --strip-components=1 -C "$out/node_modules/${name}"
    '') ajvTarballs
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

    build-system = [ pkgs.python3Packages.hatchling ];
    dependencies = pythonDependencies pkgs.python3Packages;
    pythonImportsCheck = [ "codex_config_atlas" ];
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

  runAtlas =
    target:
    pkgs.runCommand "codex-config-atlas-${target}-${codexVersion}" {
      nativeBuildInputs = [ codexConfigAtlas ];
    };

  codexConfigAtlasRegistry = runAtlas "registry" ''
    test "$(codex-config-atlas current)" = "${codexVersion}"
    codex-config-atlas check-registry --schemas ${schemasSource}

    mkdir -p "$out"
    cp -R ${schemasSource}/. "$out/"
  '';

  codexConfigAtlasData = runAtlas "data" ''
    codex-config-atlas build-data --schemas ${codexConfigAtlasRegistry} --out "$TMPDIR/data"

    mv "$TMPDIR/data" "$out"
    test -f "$out/.atlas-generated"
  '';

  codexConfigAtlasSite = runAtlas "site" ''
    codex-config-atlas build-site --static ${webSource} --data ${codexConfigAtlasData} --out "$TMPDIR/site"

    # Nix may mount the build directory separately, and the generated site
    # inherits read-only directory modes from its store inputs.
    cp -R "$TMPDIR/site" "$out"
    test -f "$out/.atlas-generated"
    test -f "$out/.nojekyll"
  '';

  checkPython = pkgs.python3.withPackages pythonDependencies;
  checkAtlas =
    target: script:
    pkgs.runCommand "check-codex-config-atlas-${target}-${codexVersion}"
      {
        nativeBuildInputs = [
          checkPython
          pkgs.nodejs
          pkgs.git
        ];
        PYTHONPATH = "${toolSource}/src";
      }
      ''
        mkdir -p "$out"
        ${script}
        touch "$out/ok"
      '';

  checkPublishedData = data: ''
    python3 - ${codexConfigAtlasRegistry} ${data} "$out" > "$TMPDIR/configs.json" <<'PY'
    import json
    import sys
    import tomllib
    from pathlib import Path

    from codex_config_atlas.registry import json_dump, json_load
    from codex_config_atlas.schema_diff import build_schema_diff
    from codex_config_atlas.toml_generate import generate_toml
    from codex_config_atlas.upstream import validate_registry_example

    registry, data, out = map(Path, sys.argv[1:])
    manifest = json_load(registry / "manifest.json")
    index = json_load(data / "versions.json")
    latest = manifest["versions"][-1]["version"]
    assert index["current"] == latest and index["minVersion"] == manifest["minVersion"], data
    configs, diffs = {}, {}
    previous = None
    # The site's version selector uses registry order and defaults to the last entry.
    for entry, listed in zip(manifest["versions"], index["versions"], strict=True):
        version = entry["version"]
        directory = data / "versions" / version
        metadata = json_load(registry / entry["metadataPath"])
        schema = json_load(registry / entry["schemaPath"])
        payload = json_load(directory / "fields.json")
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
        previous = previous or payload
        diffs[version] = build_schema_diff(
            previous["version"], version, previous["fields"], payload["fields"]
        )
        previous = payload
    json_dump(out / "diffs.json", diffs)
    json.dump(configs, sys.stdout)
    PY
    NODE_PATH="${ajvNodeModules}/node_modules" node \
      ${toolSource}/tests/validate_toml.cjs ${codexConfigAtlasRegistry} < "$TMPDIR/configs.json"
  '';

  checkConfigAtlasData = checkAtlas "data" (checkPublishedData codexConfigAtlasData);

  checkConfigAtlasSite = checkAtlas "site" ''
    test -f ${checkConfigAtlasData}/ok
    diff -r ${codexConfigAtlasData} ${codexConfigAtlasSite}/data
    cd ${codexConfigAtlasSite}
    test -s index.html || { echo "$PWD/index.html is missing or empty" >&2; exit 1; }
    node --input-type=module --check < app.js
    node --input-type=module <<'JS'
    import assert from "node:assert/strict";
    import { readFileSync } from "node:fs";
    import { buildSchemaDiff } from "./diff_helpers.mjs";

    const expected = JSON.parse(readFileSync("${checkConfigAtlasData}/diffs.json"));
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
  '';

  checkConfigAtlasTests = checkAtlas "tests" ''
    test -f ${checkConfigAtlasData}/ok
    python3 -m unittest discover -s ${toolSource}/tests -p 'test_*.py'
    node --test ${toolSource}/tests/test_web_diff.mjs
  '';
in
{
  checkConfigAtlasRegistry = codexConfigAtlasRegistry;
  inherit
    codexConfigAtlas
    codexConfigAtlasRegistry
    codexConfigAtlasData
    codexConfigAtlasSite
    checkConfigAtlasData
    checkConfigAtlasSite
    checkConfigAtlasTests
    ;
}
