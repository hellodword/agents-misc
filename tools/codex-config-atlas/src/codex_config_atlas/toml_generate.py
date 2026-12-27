from __future__ import annotations

import json
from collections import defaultdict
from typing import Any

from .active_defaults import active_default_paths
from .json_value import canonical_json_key
from .toml_example import toml_key, toml_literal, try_toml_literal


def _header(version: str, tag: str, schema_url: str, mode: str) -> list[str]:
    return [
        f"#:schema {schema_url}",
        "",
        "# Generated from Codex config schema.",
        f"# Version: {version}",
        f"# Tag: {tag}",
        f"# Mode: {mode}",
    ]


def _comment_lines(text: str | None) -> list[str]:
    if not text:
        return []
    return [f"# {line}".rstrip() for line in text.splitlines()]


def _placeholder(field: dict[str, Any]) -> str:
    for value in field["enum"] or []:
        literal = try_toml_literal(value)
        if literal is not None:
            return literal
    for kind, sample in (
        ("string", "..."),
        ("integer", 0),
        ("number", 0.0),
        ("boolean", False),
        ("array", ["..."]),
    ):
        if kind in field["types"]:
            return toml_literal(sample)
    return toml_literal("...")


def _render_default_note(field: dict[str, Any]) -> list[str]:
    default = field["default"]
    if default is None:
        return [
            "# default: null",
            "# Omit this key to preserve the schema default behavior.",
        ]
    return [
        f"# default: {canonical_json_key(default)}",
        "# Default value is not directly representable in TOML.",
    ]


def _merge_field_group(group: list[dict[str, Any]]) -> dict[str, Any]:
    # JSON equality groups 1 and 1.0 together, but TOML distinguishes them.
    ordered = sorted(group, key=lambda field: json.dumps(field, sort_keys=True))
    merged = ordered[0].copy()
    merged["types"] = sorted(
        {value for field in ordered for value in field.get("types") or []}
    )

    enum_by_key: dict[str, Any] = {}
    for field in ordered:
        for value in field.get("enum") or []:
            enum_by_key.setdefault(canonical_json_key(value), value)
    merged["enum"] = [enum_by_key[key] for key in sorted(enum_by_key)] or None

    descriptions = sorted(
        {field["description"] for field in ordered if field.get("description")}
    )
    merged["description"] = "\n\n".join(descriptions) or None

    default_keys = {
        canonical_json_key(field["default"])
        for field in ordered
        if field.get("hasDefault")
    }
    has_common_default = (
        all(field.get("hasDefault") for field in ordered) and len(default_keys) == 1
    )
    merged["hasDefault"] = has_common_default
    merged["default"] = ordered[0]["default"] if has_common_default else None
    return merged


def _leaf_fields(fields: list[dict[str, Any]]) -> dict[tuple[str, ...], dict[str, Any]]:
    groups: dict[tuple[str, ...], list[dict[str, Any]]] = defaultdict(list)
    for field in fields:
        if field["kind"] in {"table", "map"}:
            # An explicit empty object or the scalar form of a union can be
            # an assignment itself. Nonempty tables are built from their leaves.
            value = field.get("default")
            if value is None or (isinstance(value, dict) and value):
                continue
        groups[tuple(field["renderTomlParts"])].append(field)
    return {path: _merge_field_group(groups[path]) for path in sorted(groups)}


def generate_toml(
    version: str,
    tag: str,
    schema_url: str,
    fields: list[dict[str, Any]],
    mode: str,
    *,
    schema: dict[str, Any] | None = None,
) -> str:
    if mode not in {"default", "reference"}:
        raise ValueError(f"unsupported TOML generation mode: {mode}")

    leaves = _leaf_fields(fields)
    literals = {}
    for path, field in leaves.items():
        if field["hasDefault"]:
            literal = try_toml_literal(field["default"])
            if literal is not None:
                literals[path] = literal
    active = active_default_paths(
        {path: leaves[path]["default"] for path in literals}, schema
    )

    sections: dict[str, list[list[str]]] = defaultdict(list)
    active_sections = set()
    for path, field in leaves.items():
        if mode == "default" and (
            not field["hasDefault"] or (path in literals and path not in active)
        ):
            continue

        *parents, name = path
        section = toml_key(parents)
        key = toml_key(name)
        lines: list[str] = []

        if mode == "reference":
            lines.extend(_comment_lines(field.get("description")))
            label = " | ".join(field["types"]) or "unknown"
            lines.append(f"# type: {label}")
            if field.get("enum"):
                values = ", ".join(canonical_json_key(value) for value in field["enum"])
                lines.append(f"# enum: {values}")

        if path in literals:
            if path in active:
                active_sections.add(section)
            prefix = "" if path in active else "# "
            lines.append(f"{prefix}{key} = {literals[path]}")
        else:
            if field["hasDefault"]:
                lines.extend(_render_default_note(field))
            if mode == "reference":
                lines.append(f"# {key} = {_placeholder(field)}")

        sections[section].append(lines)

    output = _header(version, tag, schema_url, mode)
    if not sections:
        output.extend(["", "# This schema does not declare TOML defaults."])
        return "\n".join(output) + "\n"

    for section in sorted(sections):
        output.append("")
        if section:
            prefix = "" if section in active_sections else "# "
            output.append(f"{prefix}[{section}]")
            output.append("")
        for block in sections[section]:
            output.extend(block)
            output.append("")

    return "\n".join(output).rstrip("\n") + "\n"
