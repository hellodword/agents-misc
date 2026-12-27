"""Select representable defaults that form a valid Draft 7 configuration."""

from __future__ import annotations

from collections.abc import Iterator
from dataclasses import dataclass, field
from typing import Any

from jsonschema import Draft7Validator
from referencing import Registry

from .json_value import canonical_json_key
from .schema_normalize import SchemaResolver

_MISSING = object()
_Path = tuple[str, ...]
_Schema = dict[str, Any]


@dataclass
class _Candidate:
    # A scalar alternative and a table can share a path in the field catalog.
    value: Any = _MISSING
    children: dict[str, _Candidate] = field(default_factory=dict)


def _named_keys(clauses: list[_Schema]) -> set[str]:
    return {
        key
        for clause in clauses
        for keyword in ("properties", "required")
        for key in clause.get(keyword, ())
    }


class _Projector:
    def __init__(self, schema: _Schema) -> None:
        self.resolver = SchemaResolver(schema)
        self.validator = Draft7Validator(
            schema, registry=Registry(), format_checker=Draft7Validator.FORMAT_CHECKER
        )

    def _clauses(
        self, schema: _Schema | bool, refs: tuple[str, ...] = ()
    ) -> Iterator[_Schema]:
        # Keep conjuncts separate: additionalProperties applies only to the
        # properties declared in the same schema, even across allOf branches.
        if isinstance(schema, bool):
            if not schema:
                yield {"not": {}}
            return
        if "$ref" in schema:
            ref = schema["$ref"]
            if ref not in refs:
                yield from self._clauses(
                    self.resolver.resolve_pointer(ref), refs + (ref,)
                )
        for part in schema.get("allOf", []):
            yield from self._clauses(part, refs)
        yield {k: v for k, v in schema.items() if k not in {"$ref", "allOf"}}

    def _alternatives(
        self, candidate: _Candidate, clauses: list[_Schema]
    ) -> Iterator[tuple[_Candidate, list[_Schema]]]:
        # Expand one union at a time. Even open branches should not inherit
        # keys contributed solely by their siblings when retrying a conflict.
        for i, clause in enumerate(clauses):
            for keyword in ("oneOf", "anyOf"):
                if keyword not in clause:
                    continue
                base = clauses.copy()
                base[i] = {k: v for k, v in clause.items() if k != keyword}
                branches = [list(self._clauses(b)) for b in clause[keyword]]
                names = set().union(*map(_named_keys, branches))
                for branch in branches:
                    excluded = names - _named_keys(branch) - _named_keys(base)
                    children = {
                        k: v for k, v in candidate.children.items() if k not in excluded
                    }
                    yield _Candidate(candidate.value, children), [*base, *branch]
                return

    def project(
        self, candidate: _Candidate, clauses: list[_Schema], *, root: bool = False
    ) -> Any:
        # Evolving the root validator preserves the registry for nested local refs.
        valid = self.validator.evolve(
            schema={"allOf": clauses} if clauses else {}
        ).is_valid
        literal = candidate.value
        if literal is not _MISSING and literal != {} and valid(literal):
            return literal

        # Each child is final before checking its parent. Removing a required
        # child thus propagates all the way up, including through named maps.
        result = {}
        for name, child in candidate.children.items():
            constraints = []
            for clause in clauses:
                node = clause.get("properties", {}).get(
                    name, clause.get("additionalProperties", True)
                )
                constraints.extend(self._clauses(node))
            value = self.project(child, constraints)
            if value is not _MISSING:
                result[name] = value

        if (result or root or literal == {}) and valid(result):
            return result

        # Normalization combines properties from alternatives. Retry a failed
        # union with each branch's child constraints, then check the entire
        # union again (in particular, exactly one match for oneOf).
        if candidate.children:
            choices = {}
            for alternative, constraints in self._alternatives(candidate, clauses):
                projected = self.project(alternative, constraints)
                if projected is not _MISSING and valid(projected):
                    choices[canonical_json_key(projected)] = projected
            if len(choices) == 1:
                return next(iter(choices.values()))
        if literal == {} and valid({}):
            return {}
        return _MISSING


def active_default_paths(
    defaults: dict[_Path, Any], schema: _Schema | None
) -> set[_Path]:
    candidate = _Candidate()
    for path, value in defaults.items():
        node = candidate
        for part in path:
            node = node.children.setdefault(part, _Candidate())
        node.value = value

    schema = schema if schema is not None else {}
    projector = _Projector(schema)
    tree = projector.project(candidate, list(projector._clauses(schema)), root=True)
    if tree is _MISSING:
        tree = {}
    error = next(projector.validator.iter_errors(tree), None)
    if error:
        raise ValueError(f"cannot generate a valid root configuration: {error.message}")

    def leaves(value: Any, path: _Path) -> Iterator[_Path]:
        if path in defaults and value == defaults[path]:
            yield path
        else:
            for name, child in value.items():
                yield from leaves(child, path + (name,))

    return set(leaves(tree, ()))
