from __future__ import annotations

import hashlib
import io
import tempfile
import tomllib
import unittest
from collections import Counter
from contextlib import redirect_stderr, redirect_stdout
from itertools import combinations_with_replacement
from pathlib import Path
from unittest.mock import patch

import tomlkit
from codex_config_atlas.atomic_output import build_directory_atomically
from codex_config_atlas.build_data import build_data
from codex_config_atlas.build_site import build_site
from codex_config_atlas.cli import main
from codex_config_atlas.json_value import canonical_json_key
from codex_config_atlas.registry import (
    json_load,
    list_entries,
    load_manifest,
    validate_manifest,
)
from codex_config_atlas.schema_diff import build_schema_diff
from codex_config_atlas.schema_normalize import normalize_schema
from codex_config_atlas.toml_example import generate_example_toml
from codex_config_atlas.toml_generate import generate_toml
from codex_config_atlas.upstream import (
    SchemaCompatibilityError,
    validate_registry_example,
)

TOOL_ROOT = Path(__file__).parents[1]
SCHEMAS = TOOL_ROOT / "schemas"
STATIC = TOOL_ROOT / "web"


def tree_digest(root: Path) -> tuple[list[str], str]:
    paths: list[str] = []
    digest = hashlib.sha256()
    for path in sorted(root.rglob("*"), key=lambda item: item.as_posix()):
        relative = path.relative_to(root).as_posix()
        paths.append(relative)
        digest.update(relative.encode())
        if path.is_file():
            digest.update(path.read_bytes())
    return paths, digest.hexdigest()


class HistoricalGenerationTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls) -> None:
        raw_manifest = load_manifest(SCHEMAS)
        cls.min_version = raw_manifest["minVersion"]
        cls.current_version = raw_manifest["versions"][-1]["version"]
        cls.manifest = validate_manifest(
            SCHEMAS,
            raw_manifest,
            current_version=cls.current_version,
            min_version=cls.min_version,
        )
        cls.entries = list_entries(cls.manifest)
        cls.fields = {
            entry.version: normalize_schema(json_load(SCHEMAS / entry.schema_path))
            for entry in cls.entries
        }

    def test_every_historical_schema_generates_stable_parseable_toml(self) -> None:
        for entry in self.entries:
            with self.subTest(version=entry.version):
                schema = json_load(SCHEMAS / entry.schema_path)
                metadata = json_load(SCHEMAS / entry.metadata_path)
                args = entry.version, entry.tag, metadata["schemaUrl"]
                fields = self.fields[entry.version]
                configs = {}
                for mode in ("default", "reference"):
                    output = generate_toml(*args, fields, mode, schema=schema)
                    self.assertEqual(
                        output, generate_toml(*args, fields[::-1], mode, schema=schema)
                    )
                    tomlkit.parse(output)
                    configs[mode] = tomllib.loads(output)
                self.assertEqual(configs["default"], configs["reference"])

                example = generate_example_toml(*args, schema)
                validate_registry_example(example, schema, metadata)
                for field in fields:
                    if field["hasDefault"]:
                        self.assertIn(canonical_json_key(field["default"]), example)

    def test_every_historical_version_pair_can_be_compared(self) -> None:
        versions = [entry.version for entry in self.entries]
        for before, after in combinations_with_replacement(versions, 2):
            with self.subTest(from_version=before, to_version=after):
                payload = build_schema_diff(
                    before, after, self.fields[before], self.fields[after]
                )
                self.assertEqual((payload["from"], payload["to"]), (before, after))
                self.assertEqual(
                    Counter(payload["summary"]),
                    Counter(item["category"] for item in payload["changes"]),
                )
                if before == after:
                    self.assertEqual(payload["changes"], [])

    def test_quoted_example_must_match_its_registry_entry(self) -> None:
        schema = {"properties": {"a.b": {"type": "string"}}}
        entry = self.entries[-1]
        metadata = json_load(SCHEMAS / entry.metadata_path)
        example = generate_example_toml(
            entry.version, entry.tag, metadata["schemaUrl"], schema
        )
        validate_registry_example(example, schema, metadata)
        for key in ("version", "tag", "schemaUrl"):
            with self.subTest(key=key), self.assertRaises(SchemaCompatibilityError):
                validate_registry_example(example, schema, metadata | {key: "other"})

    def test_data_and_site_are_reproducible(self) -> None:
        root = Path(self.enterContext(tempfile.TemporaryDirectory()))
        data, site = root / "data", root / "site"
        for build, args, out in (
            (build_data, (SCHEMAS, self.current_version, self.min_version), data),
            (build_site, (STATIC, data), site),
        ):
            build(*args, out)
            original = tree_digest(out)
            build(*args, out)
            self.assertEqual(tree_digest(out), original)
        self.assertTrue((site / ".nojekyll").is_file())
        self.assertEqual(tree_digest(site / "data"), tree_digest(data))


class GeneratedOutputTests(unittest.TestCase):
    def setUp(self) -> None:
        self.root = Path(self.enterContext(tempfile.TemporaryDirectory()))
        self.schemas = self.root / "schemas"
        self.sync("0.129.0")
        self.builders = (
            (build_data, (self.schemas, "0.129.0", "0.129.0")),
            (build_site, (STATIC, self.schemas)),
        )

    def sync(self, version: str) -> None:
        with (
            patch("codex_config_atlas.cli._resolve_tag_commit", return_value="c" * 40),
            patch(
                "codex_config_atlas.cli._fetch_schema",
                return_value=b'{"type":"object"}',
            ),
            redirect_stdout(io.StringIO()),
        ):
            args = ["sync-schema", "--schemas", str(self.schemas), "--version", version]
            self.assertEqual(main(args), 0)

    def test_sync_replaces_unmarked_registry_without_marking_it(self) -> None:
        self.assertFalse((self.schemas / ".atlas-generated").exists())
        self.sync("0.130.0")
        self.assertEqual(
            [e.version for e in list_entries(load_manifest(self.schemas))],
            ["0.129.0", "0.130.0"],
        )
        self.assertEqual(list(self.schemas.rglob(".atlas-generated")), [])

    def test_builders_accept_empty_directories_and_replace_marked_outputs(self) -> None:
        for build, args in self.builders:
            with self.subTest(build=build.__name__):
                out = self.root / build.__name__
                out.mkdir()
                build(*args, out)
                marker = out / ".atlas-generated"
                self.assertEqual(marker.read_text(), "codex-config-atlas\n")
                (out / "stale").touch()
                build(*args, out)
                self.assertFalse((out / "stale").exists())
                self.assertTrue(marker.is_file())

    def test_builders_leave_unowned_targets_untouched(self) -> None:
        unmarked = self.root / "unmarked"
        unmarked.mkdir()
        sentinel = unmarked / "keep"
        sentinel.write_text("keep this file")
        linked_marker = self.root / "linked-marker"
        linked_marker.mkdir()
        (linked_marker / ".atlas-generated").symlink_to(sentinel)
        directory_marker = self.root / "directory-marker"
        (directory_marker / ".atlas-generated").mkdir(parents=True)
        empty = self.root / "empty"
        empty.mkdir()
        link = self.root / "link"
        link.symlink_to(empty)
        dangling = self.root / "dangling"
        dangling.symlink_to(self.root / "absent")
        before = tree_digest(self.root)
        for build, args in self.builders:
            for target in (
                unmarked,
                sentinel,
                linked_marker,
                directory_marker,
                link,
                dangling,
            ):
                with self.subTest(build=build.__name__, target=target.name):
                    with self.assertRaises(ValueError):
                        build(*args, target)
                    self.assertEqual(tree_digest(self.root), before)
                    self.assertTrue((linked_marker / ".atlas-generated").is_symlink())

    def test_unmarked_output_rejected_before_populating(self) -> None:
        with self.assertRaisesRegex(ValueError, ".atlas-generated"):
            build_directory_atomically(
                self.schemas, self.fail, marker=".atlas-generated"
            )

    def test_site_build_failure_preserves_previous_output(self) -> None:
        site = self.root / "site"
        build_site(STATIC, self.schemas, site)
        # A static data directory collides with the generated copy during assembly.
        static = self.root / "static"
        (static / "data").mkdir(parents=True)
        before = tree_digest(self.root)
        with self.assertRaises(FileExistsError):
            build_site(static, self.schemas, site)
        self.assertEqual(tree_digest(self.root), before)

    def test_cli_does_not_resolve_output_symlinks_before_checking(self) -> None:
        out = self.root / "link"
        real = self.root / "real"
        real.mkdir()
        out.symlink_to(real)
        for args in (
            ["build-data", "--schemas", str(self.schemas)],
            ["build-site", "--static", str(STATIC), "--data", str(self.schemas)],
        ):
            with self.subTest(command=args[0]), redirect_stderr(io.StringIO()) as err:
                self.assertEqual(main([*args, "--out", str(out)]), 1)
                self.assertIn("symlink", err.getvalue())
                self.assertEqual(list(real.iterdir()), [])


if __name__ == "__main__":
    unittest.main()
