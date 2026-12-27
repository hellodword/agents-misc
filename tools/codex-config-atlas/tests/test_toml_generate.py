from __future__ import annotations

import io
import tempfile
import tomllib
import unittest
from pathlib import Path
from unittest.mock import patch

import tomlkit
from codex_config_atlas.schema_normalize import normalize_schema
from codex_config_atlas.toml_example import generate_example_toml
from codex_config_atlas.toml_generate import generate_toml

MISSING = object()


def field(
    path: str,
    *,
    types: list[str] | None = None,
    enum: list[object] | None = None,
    description: str | None = None,
    default: object = MISSING,
) -> dict[str, object]:
    return {
        "path": path,
        "tomlPath": path,
        "renderTomlPath": path,
        "renderTomlParts": path.split("."),
        "kind": "scalar",
        "types": types or ["string"],
        "required": "never",
        "hasDefault": default is not MISSING,
        "default": None if default is MISSING else default,
        "enum": enum,
        "description": description,
        "deprecated": False,
        "schemaPointer": "#/properties/value",
        "additionalPropertiesMode": None,
        "mapKey": None,
    }


class TomlGenerationTests(unittest.TestCase):
    def assert_active_config(self, schema, expected):
        fields = normalize_schema(schema)
        outputs = {}
        for mode in ("default", "reference"):
            with self.subTest(mode=mode):
                args = "1", "tag", "https://example.invalid"
                output = generate_toml(*args, fields, mode, schema=schema)
                self.assertEqual(
                    output,
                    generate_toml(*args, fields[::-1], mode, schema=schema),
                )
                self.assertEqual(tomllib.loads(output), expected)
                outputs[mode] = output
        return outputs

    def test_comment_only_sections_never_create_tables_without_schema(self):
        fields = [field("empty.name"), field("empty.nested.value", default=None)]
        for mode in ("default", "reference"):
            output = generate_toml("1", "tag", "url", fields, mode)
            self.assertEqual(tomllib.loads(output), {})
            self.assertIn("# [empty.nested]", output.splitlines())
            self.assertIn("# default: null", output)
            if mode == "reference":
                self.assertIn("# [empty]", output.splitlines())
                self.assertIn('# name = "..."', output)

    def test_missing_required_siblings_prune_map_entries_and_empty_ancestors(self):
        schema = {
            "definitions": {
                "Auth": {
                    "required": ["command"],
                    "properties": {
                        "command": {"type": "string", "default": None},
                        "args": {"type": "array", "default": []},
                    },
                }
            },
            "properties": {
                "servers": {
                    "additionalProperties": {
                        "required": ["auth"],
                        "properties": {
                            "auth": {"allOf": [{"$ref": "#/definitions/Auth"}]},
                            "enabled": {"default": True},
                        },
                    },
                },
                "nested": {"properties": {"auth": {"$ref": "#/definitions/Auth"}}},
                "kept": {
                    "default": {},
                    "properties": {"auth": {"$ref": "#/definitions/Auth"}},
                },
                "valid": {
                    "properties": {
                        "auth": {"$ref": "#/definitions/Auth"},
                        "enabled": {"default": False},
                    }
                },
            },
        }
        outputs = self.assert_active_config(
            schema, {"kept": {}, "valid": {"enabled": False}}
        )
        for output in outputs.values():
            self.assertIn("# [servers.example.auth]", output.splitlines())
            self.assertIn("# default: null", output)
            self.assertIn("[valid]", output.splitlines())
        reference = outputs["reference"]
        self.assertIn("# [servers.example]", reference.splitlines())
        self.assertIn("# args = []", reference)
        self.assertIn('# command = "..."', reference)
        self.assertIn("# enabled = true", reference)

    def test_project_only_unambiguous_union_defaults(self):
        def branch(name, *required):
            return {
                "type": "object",
                "additionalProperties": False,
                "properties": {name: {"default": True}},
                "required": [name, *required],
            }

        for keyword in ("oneOf", "anyOf"):
            with self.subTest(keyword=keyword):
                schema = {
                    "definitions": {"Left": branch("left", "missing")},
                    "properties": {
                        "conflict": {keyword: [branch("a"), branch("b")]},
                        "unique": {
                            keyword: [{"$ref": "#/definitions/Left"}, branch("right")]
                        },
                        "impossible": {
                            keyword: [branch("a", "missing"), branch("b", "missing")]
                        },
                    },
                }
                outputs = self.assert_active_config(schema, {"unique": {"right": True}})
                reference = outputs["reference"].splitlines()
                self.assertIn("# [conflict]", reference)
                self.assertIn("# [impossible]", reference)
                self.assertIn("[unique]", reference)
                self.assertIn("# left = true", reference)
                self.assertIn("right = true", reference)

    def test_one_of_requires_exactly_one_match_and_any_of_allows_overlap(self):
        branches = [{"properties": {"a": {"default": 1}}}, {"type": "object"}]
        schema = {
            "properties": {"one": {"oneOf": branches}, "any": {"anyOf": branches}}
        }
        self.assert_active_config(schema, {"any": {"a": 1}})

    def test_projection_removes_competing_keys_even_in_open_branches(self):
        schema = {
            "properties": {
                "choice": {
                    "oneOf": [
                        {
                            "properties": {"a": {"default": 1}},
                            "required": ["a"],
                            "not": {"required": ["b"]},
                        },
                        {
                            "properties": {"b": {"default": 2}},
                            "required": ["b", "missing"],
                        },
                    ]
                }
            }
        }
        self.assert_active_config(schema, {"choice": {"a": 1}})

    def test_scalar_union_default_cannot_collide_with_child_table(self):
        branches = [
            {"const": "off"},
            {
                "type": "object",
                "required": ["port"],
                "properties": {"port": {"default": 80}},
            },
        ]
        schema = {
            "properties": {
                "scalar": {"default": "off", "oneOf": branches},
                "table": {"default": "invalid", "oneOf": branches},
            }
        }
        outputs = self.assert_active_config(
            schema, {"scalar": "off", "table": {"port": 80}}
        )
        reference = outputs["reference"].splitlines()
        self.assertIn('# table = "invalid"', reference)
        self.assertIn("# [scalar]", reference)
        self.assertIn("# port = 80", reference)
        self.assertIn("[table]", reference)

    def test_constraints_prune_invalid_defaults_and_preserve_valid_siblings(self):
        rows = [{"a.b": 1, "name": "first"}]
        schema = {
            "properties": {
                "typed": {"type": "integer", "default": True},
                "excluded": {"not": {"const": 1}, "default": 1},
                "enum": {"enum": ["allowed"], "default": "other"},
                "constant": {"const": 2, "default": 1},
                "number": {"allOf": [{"minimum": 3}, {"maximum": 5}], "default": 2},
                "text": {"minLength": 3, "default": "ab"},
                "pattern": {"pattern": "^a", "default": "b"},
                "uri": {"type": "string", "format": "uri", "default": "bad uri"},
                "short": {"minItems": 1, "default": []},
                "long": {"maxItems": 1, "default": [1, 2]},
                "items": {"items": {"type": "string"}, "default": [0]},
                "nulls": {"enum": [[None]], "default": [None]},
                "small": {"minProperties": 2, "properties": {"x": {"default": 1}}},
                "large": {"maxProperties": 0, "properties": {"x": {"default": 1}}},
                "empty": {
                    "default": {},
                    "maxProperties": 0,
                    "properties": {"x": {"default": 1}},
                },
                "rows": {
                    "type": "array",
                    "items": {"required": ["name"]},
                    "default": rows,
                },
                "value": {"type": "integer", "minimum": 2, "default": 2},
            }
        }
        outputs = self.assert_active_config(
            schema, {"rows": rows, "value": 2, "empty": {}}
        )
        self.assertIn("# default: [null]", outputs["reference"])

    def test_numeric_equivalents_have_stable_toml_types(self):
        fields = [field("value", default=1.0), field("value", default=1)]
        args = "1", "tag", "url"
        for mode in ("default", "reference"):
            first = generate_toml(*args, fields, mode)
            self.assertEqual(first, generate_toml(*args, fields[::-1], mode))
            self.assertEqual(tomllib.loads(first), {"value": 1})

    def test_rejects_unsatisfied_root_requirements(self):
        schema = {"required": ["name"], "properties": {"name": {"type": "string"}}}
        for mode in ("default", "reference"):
            with self.assertRaisesRegex(ValueError, "root.*name"):
                generate_toml(
                    "1", "tag", "url", normalize_schema(schema), mode, schema=schema
                )

    def test_preserves_literal_keys_and_table_segments(self) -> None:
        key = "hide_gpt-5.1-codex-max_migration_prompt"
        schema = {
            "properties": {
                "notice": {
                    "properties": {
                        key: {"type": "boolean", "default": False},
                        "optional.key": {"type": "integer"},
                    }
                },
                "a.b": {"type": "integer", "default": 1},
                "a": {"properties": {"b": {"type": "integer", "default": 2}}},
                "server.list": {
                    "additionalProperties": {
                        "properties": {'name "id"': {"type": "string", "default": "x"}}
                    }
                },
            }
        }
        fields = normalize_schema(schema)
        self.assertIn(f"notice.{key}", [item["path"] for item in fields])
        for mode in ("default", "reference"):
            with self.subTest(mode=mode):
                output = generate_toml(
                    "1", "tag", "https://example.invalid", fields, mode
                )
                self.assertEqual(
                    tomllib.loads(output),
                    {
                        "notice": {key: False},
                        "a.b": 1,
                        "a": {"b": 2},
                        "server.list": {"example": {'name "id"': "x"}},
                    },
                )
                if mode == "reference":
                    self.assertIn('# "optional.key" = 0', output)

    def test_merges_duplicate_branches_in_stable_order(self) -> None:
        branches = [
            field(
                "section.value",
                types=["string"],
                enum=["z"],
                description="Zulu branch",
                default="shared",
            ),
            field(
                "section.value",
                types=["integer", "string"],
                enum=["a"],
                description="Alpha branch",
                default="shared",
            ),
        ]

        forward = generate_toml(
            "1", "tag", "https://example.invalid", branches, "reference"
        )
        reverse = generate_toml(
            "1", "tag", "https://example.invalid", list(reversed(branches)), "reference"
        )

        self.assertEqual(forward, reverse)
        self.assertEqual(forward.count('value = "shared"'), 1)
        self.assertIn("# type: integer | string", forward)
        self.assertIn('# enum: "a", "z"', forward)
        self.assertLess(forward.index("Alpha branch"), forward.index("Zulu branch"))
        tomlkit.parse(forward)

    def test_conflicting_branch_defaults_are_not_presented_as_universal(self) -> None:
        branches = [
            field("value", default="left"),
            field("value", default="right"),
        ]

        default_output = generate_toml(
            "1", "tag", "https://example.invalid", branches, "default"
        )
        reference_output = generate_toml(
            "1", "tag", "https://example.invalid", branches, "reference"
        )

        self.assertNotIn("value =", default_output)
        self.assertEqual(reference_output.count('# value = "..."'), 1)
        tomlkit.parse(reference_output)

    def test_only_expected_serialization_errors_use_default_note(self) -> None:
        output = generate_toml(
            "1",
            "tag",
            "https://example.invalid",
            [field("value", default=None)],
            "default",
        )
        self.assertIn("# default: null", output)

        with (
            patch(
                "codex_config_atlas.toml_generate._toml_literal",
                side_effect=RuntimeError("unexpected renderer failure"),
            ),
            self.assertRaisesRegex(RuntimeError, "unexpected renderer failure"),
        ):
            generate_toml(
                "1",
                "tag",
                "https://example.invalid",
                [field("value", default="value")],
                "default",
            )

    def test_rejects_unknown_mode(self) -> None:
        with self.assertRaisesRegex(ValueError, "unsupported TOML generation mode"):
            generate_toml("1", "tag", "https://example.invalid", [], "unknown")


class ExampleGenerationTests(unittest.TestCase):
    def test_cli_example_mode_writes_file_without_stdout(self):
        from codex_config_atlas.cli import main

        with (
            tempfile.TemporaryDirectory() as temporary,
            patch("sys.stdout", new_callable=io.StringIO) as stdout,
        ):
            destination = Path(temporary) / "example.toml"
            result = main(
                [
                    "gen-toml",
                    "--schemas",
                    str(Path(__file__).parents[1] / "schemas"),
                    "--version",
                    "0.129.0",
                    "--mode",
                    "example",
                    "--out",
                    str(destination),
                ]
            )
            self.assertEqual(result, 0)
            self.assertEqual(stdout.getvalue(), "")
            output = destination.read_text()
            self.assertIn("# Version: 0.129.0", output)
            self.assertEqual(tomllib.loads(output), {})

    def render(self, schema):
        return generate_example_toml(
            "1.0.0", "rust-v1.0.0", "https://example.invalid/schema.json", schema
        )

    def test_optional_defaults_and_required_children_stay_inactive(self):
        schema = {
            "required": ["name", "required_table"],
            "properties": {
                "name": {"type": "string", "default": "test"},
                "enabled": {"type": "boolean", "default": True},
                "optional_table": {
                    "type": "object",
                    "required": ["secret"],
                    "properties": {"secret": {"type": "string"}},
                },
                "required_table": {
                    "type": "object",
                    "required": ["value"],
                    "properties": {
                        "value": {"type": "integer", "default": 3},
                        "unused": {"type": "boolean", "default": False},
                    },
                },
            },
        }
        output = self.render(schema)
        self.assertEqual(
            tomllib.loads(output), {"name": "test", "required_table": {"value": 3}}
        )
        self.assertIn("# enabled = true", output)
        self.assertIn('# optional_table.secret = "..."', output)
        self.assertIn("# required_table.unused = false", output)

    def test_keeps_ref_and_property_descriptions_and_choice_metadata(self):
        schema = {
            "definitions": {
                "Mode": {
                    "description": "Definition description.",
                    "oneOf": [
                        {
                            "type": "string",
                            "enum": ["ask"],
                            "description": "Ask for approval.",
                        },
                        {
                            "type": "string",
                            "enum": ["never"],
                            "description": "Never ask.",
                            "default": "never",
                        },
                        {
                            "type": "object",
                            "description": "Granular controls.",
                            "required": ["flag"],
                            "properties": {
                                "flag": {
                                    "type": "boolean",
                                    "description": "A branch-only flag.",
                                }
                            },
                        },
                    ],
                }
            },
            "properties": {
                "mode": {
                    "allOf": [{"$ref": "#/definitions/Mode"}],
                    "description": "Property description.",
                },
                "unset": {"type": "string", "default": None},
            },
        }
        output = self.render(schema)
        for text in (
            "Property description.",
            "Definition description.",
            "Ask for approval.",
            "Never ask.",
            "A branch-only flag.",
            'Branch default (JSON): "never"',
            "Default (JSON): null",
        ):
            self.assertIn(text, output)
        self.assertIn('# mode = "ask"', output)
        self.assertIn("# mode.flag = false", output)
        self.assertEqual(tomllib.loads(output), {})

    def test_quotes_paths_and_renders_inline_objects_and_arrays(self):
        value = [{"strange.key": "line 1\nline 2", "enabled": False}, {"value": [1, 2]}]
        schema = {
            "required": ["a.b"],
            "properties": {
                "a.b": {
                    "type": "array",
                    "default": value,
                    "items": {
                        "type": "object",
                        "properties": {"strange.key": {"type": "string"}},
                    },
                }
            },
        }
        output = self.render(schema)
        self.assertEqual(tomllib.loads(output), {"a.b": value})
        self.assertIn('# Item field: "a.b"[]."strange.key"', output)

    def test_preserves_object_defaults_array_item_docs_and_named_entries(self):
        schema = {
            "properties": {
                "servers": {
                    "type": "object",
                    "default": {},
                    "description": "Server definitions.",
                    "additionalProperties": {
                        "type": "object",
                        "properties": {
                            "args": {
                                "type": "array",
                                "default": [],
                                "items": {
                                    "type": "string",
                                    "enum": ["one", "two"],
                                    "description": "Argument choice.",
                                },
                            },
                        },
                    },
                }
            }
        }
        output = self.render(schema)
        for text in (
            "Server definitions.",
            "Default (JSON): {}",
            "Default (JSON): []",
            "Argument choice.",
            'Allowed values (JSON): "one", "two"',
            "# servers.example.args = []",
        ):
            self.assertIn(text, output)
        self.assertEqual(tomllib.loads(output), {})

    def test_recursion_is_bounded_and_property_order_does_not_change_output(self):
        node = {
            "type": "object",
            "properties": {
                "label": {"type": "string"},
                "child": {"$ref": "#/definitions/Node"},
            },
        }
        schema = {
            "definitions": {"Node": node},
            "properties": {
                "tree": {"$ref": "#/definitions/Node"},
                "flag": {"type": "boolean"},
            },
        }
        output = self.render(schema)
        schema["properties"] = dict(reversed(list(schema["properties"].items())))
        node["properties"] = dict(reversed(list(node["properties"].items())))
        self.assertEqual(output, self.render(schema))
        self.assertIn("Recursive reference", output)
        self.assertEqual(tomllib.loads(output), {})

    def test_json_numeric_bounds_produce_toml_integers(self):
        output = self.render(
            {
                "required": ["count"],
                "properties": {
                    "count": {"type": "integer", "minimum": 1.0},
                },
            }
        )
        self.assertIs(type(tomllib.loads(output)["count"]), int)
        self.assertEqual(tomllib.loads(output)["count"], 1)


if __name__ == "__main__":
    unittest.main()
