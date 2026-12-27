{
  lib,
  pkgsFor,
  supportedSystems,
  codexConfigAtlasFor,
  formattingCheckFor,
  vmTestFor,
}:

lib.genAttrs supportedSystems (
  system:
  let
    pkgs = pkgsFor system;
    codexConfigAtlas = codexConfigAtlasFor system;
    kit = lib.fileset.toSource {
      root = ../.;
      fileset = lib.fileset.unions [
        ../AGENTS.md
        ../.agents
        ../LICENSE
      ];
    };
    kitPython = pkgs.python3.withPackages (p: [
      p.tiktoken
      p.markdown-it-py
    ]);
    o200k = pkgs.fetchurl {
      url = "https://openaipublic.blob.core.windows.net/encodings/o200k_base.tiktoken";
      sha256 = "446a9538cb6c348e3516120d7c08b09f57c36495e2acfffe59a5bf8b0cfb1a2d";
    };
    cl100k = pkgs.fetchurl {
      url = "https://openaipublic.blob.core.windows.net/encodings/cl100k_base.tiktoken";
      sha256 = "223921b76ee99bde995b7ff738513eef100fb51d18c93597a113bcffe865b2a7";
    };
  in
  {
    formatting = formattingCheckFor system;
    agent-rules-kit = pkgs.runCommand "agent-rules-kit" { } ''
      export TIKTOKEN_CACHE_DIR="$TMPDIR/tiktoken"
      mkdir -p "$TIKTOKEN_CACHE_DIR"
      cp ${o200k} "$TIKTOKEN_CACHE_DIR/fb374d419588a4632f3f557e76b4b70aebbca790"
      cp ${cl100k} "$TIKTOKEN_CACHE_DIR/9b5ad71b2ce5302211f9c61530b329a4922fc6a4"

      cd ${kit}
      ${kitPython}/bin/python3 ${./check-agent-rules-kit.py}
      touch "$out"
    '';
    codex-config-atlas-registry = codexConfigAtlas.checkConfigAtlasRegistry;
    codex-config-atlas-data = codexConfigAtlas.checkConfigAtlasData;
    codex-config-atlas-site = codexConfigAtlas.checkConfigAtlasSite;
    codex-config-atlas-tests = codexConfigAtlas.checkConfigAtlasTests;
  }
  // lib.optionalAttrs (system == "x86_64-linux") {
    vm-test-mcp = (vmTestFor system).package;
    vm-test-native = (vmTestFor system).native;
    vm-test-router = (vmTestFor system).router;
  }
)
