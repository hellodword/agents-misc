from __future__ import annotations

import hashlib
import io
import json
import os
import shutil
import subprocess
import tempfile
import tomllib
import unittest
from collections import Counter
from contextlib import redirect_stderr, redirect_stdout
from functools import cache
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
    RegistryEntry,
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

    @classmethod
    @cache
    def render(cls, entry: RegistryEntry, mode: str) -> str:
        # Feed the same generated documents to the parser, opt-in and Ajv checks.
        schema = json_load(SCHEMAS / entry.schema_path)
        metadata = json_load(SCHEMAS / entry.metadata_path)
        args = entry.version, entry.tag, metadata["schemaUrl"]
        if mode == "example":
            return generate_example_toml(*args, schema)
        return generate_toml(*args, cls.fields[entry.version], mode, schema=schema)

    def test_every_historical_schema_generates_stable_parseable_toml(self) -> None:
        for entry in self.entries:
            schema = json_load(SCHEMAS / entry.schema_path)
            metadata = json_load(SCHEMAS / entry.metadata_path)
            configs = {}
            for mode in ("default", "reference"):
                with self.subTest(version=entry.version, mode=mode):
                    first = self.render(entry, mode)
                    second = generate_toml(
                        entry.version,
                        entry.tag,
                        metadata["schemaUrl"],
                        list(reversed(self.fields[entry.version])),
                        mode,
                        schema=schema,
                    )
                    self.assertEqual(first, second)
                    tomlkit.parse(first)
                    configs[mode] = tomllib.loads(first)
            with self.subTest(version=entry.version):
                self.assertEqual(configs["default"], configs["reference"])

    def test_ajv_validates_every_historical_mode(self) -> None:
        node = shutil.which("node")
        if (
            not node
            or subprocess.run(
                [node, "-e", "require('ajv'); require('ajv-formats')"],
                cwd=TOOL_ROOT / "tests",
                check=False,
                capture_output=True,
            ).returncode
        ):
            message = (
                "Node.js with ajv and ajv-formats is required for schema validation"
            )
            if os.environ.get("ATLAS_REQUIRE_AJV") == "1":
                self.fail(message)
            self.skipTest(message)

        configs = {
            entry.version: {
                mode: tomllib.loads(self.render(entry, mode))
                for mode in ("default", "reference", "example")
            }
            for entry in self.entries
        }
        subprocess.run(
            [node, TOOL_ROOT / "tests/validate_toml.cjs", SCHEMAS],
            input=json.dumps(configs),
            text=True,
            check=True,
        )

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

    def test_every_historical_example_is_opt_in_and_preserves_top_level_fields(self):
        for entry in self.entries:
            with self.subTest(version=entry.version):
                schema = json_load(SCHEMAS / entry.schema_path)
                metadata = json_load(SCHEMAS / entry.metadata_path)
                output = self.render(entry, "example")
                validate_registry_example(output, schema, metadata)
                for field in self.fields[entry.version]:
                    if field["hasDefault"]:
                        self.assertIn(canonical_json_key(field["default"]), output)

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

    def test_data_and_site_are_reproducible_and_failure_atomic(self) -> None:
        with tempfile.TemporaryDirectory() as temporary_directory:
            root = Path(temporary_directory)
            data = root / "data"
            site = root / "site"

            build_data(SCHEMAS, self.current_version, self.min_version, data)
            self.assertEqual(
                (data / ".atlas-generated").read_text(), "codex-config-atlas\n"
            )
            first_data = tree_digest(data)
            build_data(SCHEMAS, self.current_version, self.min_version, data)
            self.assertEqual(tree_digest(data), first_data)

            build_site(STATIC, data, site)
            self.assertEqual(
                (site / ".atlas-generated").read_text(), "codex-config-atlas\n"
            )
            self.assertTrue((site / ".nojekyll").is_file())
            first_site = tree_digest(site)
            build_site(STATIC, data, site)
            self.assertEqual(tree_digest(site), first_site)

            from codex_config_atlas import build_data as build_data_module

            real_write = build_data_module._write_version_payload
            write_count = 0

            def interrupt_data_write(*args: object, **kwargs: object) -> None:
                nonlocal write_count
                write_count += 1
                if write_count == 2:
                    raise OSError("injected data write failure")
                real_write(*args, **kwargs)

            with (
                patch.object(
                    build_data_module,
                    "_write_version_payload",
                    side_effect=interrupt_data_write,
                ),
                self.assertRaisesRegex(OSError, "injected data write failure"),
            ):
                build_data(SCHEMAS, self.current_version, self.min_version, data)
            self.assertEqual(tree_digest(data), first_data)

            with (
                patch(
                    "codex_config_atlas.build_site.shutil.copy2",
                    side_effect=OSError("injected site write failure"),
                ),
                self.assertRaisesRegex(OSError, "injected site write failure"),
            ):
                build_site(STATIC, data, site)
            self.assertEqual(tree_digest(site), first_site)

            leftovers = [
                path.name
                for path in root.iterdir()
                if "-generate-" in path.name or "-backup-" in path.name
            ]
            self.assertEqual(leftovers, [])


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
            self.assertEqual(
                main(
                    [
                        "sync-schema",
                        "--schemas",
                        str(self.schemas),
                        "--version",
                        version,
                    ]
                ),
                0,
            )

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


class DirectoryReplacementTests(unittest.TestCase):
    def setUp(self) -> None:
        self.root = Path(self.enterContext(tempfile.TemporaryDirectory())).resolve()
        self.output = self.root / "output"
        self.output.mkdir()
        (self.output / "value").write_text("before")

    def populate(self, candidate: Path) -> None:
        (candidate / "value").write_text("after")

    def disable_exchange(self) -> None:
        self.enterContext(
            patch(
                "codex_config_atlas.atomic_output.subprocess.run",
                return_value=subprocess.CompletedProcess(
                    ["mv"], 1, stderr="unsupported"
                ),
            )
        )

    def test_installs_candidate_without_exchange(self) -> None:
        self.disable_exchange()
        self.assertIsNone(build_directory_atomically(self.output, self.populate))
        self.assertEqual((self.output / "value").read_text(), "after")
        self.assertEqual(list(self.root.iterdir()), [self.output])

    def test_unmarked_output_rejected_before_populating(self) -> None:
        with self.assertRaisesRegex(ValueError, ".atlas-generated"):
            build_directory_atomically(
                self.output, self.fail, marker=".atlas-generated"
            )
        self.assertEqual((self.output / "value").read_text(), "before")
        self.assertEqual(list(self.root.iterdir()), [self.output])

    def test_failed_install_restores_original_and_removes_candidate(self) -> None:
        self.disable_exchange()
        original = tree_digest(self.output)
        replace = os.replace

        def fail_install(source: Path, target: Path) -> None:
            if "-generate-" in source.name:
                raise OSError("cannot install candidate")
            replace(source, target)

        with (
            patch(
                "codex_config_atlas.atomic_output.os.replace", side_effect=fail_install
            ),
            self.assertRaisesRegex(OSError, "cannot install candidate"),
        ):
            build_directory_atomically(self.output, self.populate)

        self.assertEqual(tree_digest(self.output), original)
        self.assertEqual(list(self.root.iterdir()), [self.output])

    def test_failed_rollback_reports_backup(self) -> None:
        self.disable_exchange()
        replace = os.replace

        def fail_restore(source: Path, target: Path) -> None:
            if target == self.output:
                raise OSError("target unavailable")
            replace(source, target)

        with (
            patch(
                "codex_config_atlas.atomic_output.os.replace", side_effect=fail_restore
            ),
            self.assertRaises(RuntimeError) as error,
        ):
            build_directory_atomically(self.output, self.populate)

        (backup,) = self.root.iterdir()
        self.assertIn(str(backup), str(error.exception))
        self.assertEqual((backup / "value").read_text(), "before")

    def test_old_output_cleanup_failure_keeps_committed_new_tree(self) -> None:
        self.check_cleanup_failure()

    def test_backup_cleanup_failure_keeps_committed_new_tree(self) -> None:
        self.disable_exchange()
        self.check_cleanup_failure()

    def check_cleanup_failure(self) -> None:
        with (
            patch(
                "codex_config_atlas.atomic_output.shutil.rmtree",
                side_effect=OSError("injected cleanup failure"),
            ),
            self.assertWarnsRegex(RuntimeWarning, "old output remains at") as warning,
        ):
            retained = build_directory_atomically(self.output, self.populate)

        self.assertIsNotNone(retained)
        assert retained is not None
        self.assertIn(str(retained), str(warning.warning))
        self.assertEqual((self.output / "value").read_text(), "after")
        self.assertEqual((retained / "value").read_text(), "before")


if __name__ == "__main__":
    unittest.main()
