import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test from "node:test";

import {
  addedFieldCategory,
  buildSchemaDiff,
  changedFieldRows,
  formatDeveloperDiff,
  highestChangeCategory,
  renderFieldValue,
  requiredChangeCategory,
  requiredState,
  stableValueKey,
  suppressDuplicateProfileChanges,
} from "../web/diff_helpers.mjs";

const golden = JSON.parse(
  readFileSync(new URL("fixtures/schema-diff-golden.json", import.meta.url)),
);

function field(path, overrides = {}) {
  return {
    path,
    kind: "scalar",
    types: ["string"],
    required: "never",
    hasDefault: false,
    default: null,
    enum: null,
    description: "Shared description",
    deprecated: false,
    additionalPropertiesMode: null,
    ...overrides,
  };
}

function fieldFromGolden(item) {
  return field(item.path, {
    types: item.types ?? ["string"],
    required: item.required ?? "never",
    enum: item.enum ?? null,
  });
}

test("suppresses only semantically identical profile changes", () => {
  const rootPath = "feature.value";
  const profilePath = "profiles.<name>.feature.value";
  const changes = [
    {
      kind: "default_changed",
      category: "behavior",
      path: rootPath,
      from: 1,
      to: 2,
    },
    {
      kind: "default_changed",
      category: "behavior",
      path: profilePath,
      from: 1,
      to: 2,
    },
  ];
  const before = new Map([
    [rootPath, field(rootPath, { hasDefault: true, default: 1 })],
    [profilePath, field(profilePath, { hasDefault: true, default: 1 })],
  ]);
  const after = new Map([
    [rootPath, field(rootPath, { hasDefault: true, default: 2 })],
    [profilePath, field(profilePath, { hasDefault: true, default: 2 })],
  ]);

  assert.deepEqual(
    suppressDuplicateProfileChanges(changes, before, after).map(
      (change) => change.path,
    ),
    [rootPath],
  );

  const distinctChanges = structuredClone(changes);
  distinctChanges[1].to = 3;
  assert.deepEqual(
    suppressDuplicateProfileChanges(distinctChanges, before, after).map(
      (change) => change.path,
    ),
    [rootPath, profilePath],
  );
});

test("classifies and renders required states without boolean compatibility", () => {
  assert.equal(addedFieldCategory("always"), "breakingLike");
  assert.equal(addedFieldCategory("conditional"), "review");
  assert.equal(addedFieldCategory("never"), "compatible");
  assert.equal(requiredChangeCategory("never", "always"), "breakingLike");
  assert.equal(requiredChangeCategory("always", "conditional"), "review");
  assert.equal(requiredChangeCategory("always", "never"), "compatible");
  assert.equal(
    renderFieldValue(field("value", { required: "conditional" }), "required"),
    "conditional",
  );
  assert.throws(
    () => requiredState(field("value", { required: false })),
    /invalid required state/,
  );
});

test("groups by highest event severity and selects matrix rows by change kind", () => {
  assert.equal(
    highestChangeCategory([
      { category: "documentation" },
      { category: "compatible" },
      { category: "breakingLike" },
      { category: "behavior" },
    ]),
    "breakingLike",
  );
  assert.deepEqual(
    changedFieldRows([
      { kind: "enum_values_removed" },
      { kind: "deprecated_changed" },
      { kind: "additional_properties_restricted" },
    ]),
    [
      { label: "Enum", rowKey: "enum" },
      { label: "Deprecated", rowKey: "deprecated" },
      { label: "Additional properties", rowKey: "additionalProperties" },
    ],
  );
});

test("matches the shared canonical JSON and schema diff golden cases", () => {
  for (const item of golden.canonicalValues) {
    assert.equal(stableValueKey(item.value), item.key);
  }
  for (const item of golden.diffCases) {
    assert.deepEqual(
      buildSchemaDiff(
        item.from,
        item.to,
        item.fromFields.map(fieldFromGolden),
        item.toFields.map(fieldFromGolden),
      ),
      item.expected,
      item.name,
    );
  }
  assert.throws(
    () => stableValueKey(Number.NaN),
    /JSON numbers must be finite/,
  );
  assert.throws(() => stableValueKey(undefined), /not JSON-compatible/);

  const before = [field("choice")];
  const after = [field("choice", { enum: [undefined] })];
  const originalBefore = [...before];
  const originalAfterEnum = [...after[0].enum];
  assert.throws(
    () => buildSchemaDiff("1", "2", before, after),
    /not JSON-compatible/,
  );
  assert.deepEqual(before, originalBefore);
  assert.deepEqual(after[0].enum, originalAfterEnum);
});

test("renders both directions of an enum constraint change", () => {
  const path = "service_tier";
  const limited = field(path, { enum: ["fast", "flex"] });
  const open = field(path);
  delete open.enum;
  const values = '"fast", "flex"';
  for (const [beforeField, afterField, before, after] of [
    [limited, open, values, "-"],
    [open, limited, "-", values],
  ]) {
    const { changes } = buildSchemaDiff("1", "2", [beforeField], [afterField]);
    assert.deepEqual(changedFieldRows(changes), [
      { label: "Enum", rowKey: "enum" },
    ]);
    assert.equal(
      formatDeveloperDiff([{ path, beforeField, afterField, changes }]),
      `# 变更\n- ${path}\n-   Enum: ${before}\n+ ${path}\n+   Enum: ${after}`,
    );
  }
});

test("formats the developer-console diff contract", () => {
  const oldLogDescription =
    "Directory where Codex writes log files, for example `codex-tui.log`. Defaults to `$CODEX_HOME/log`.";
  const newLogDescription =
    "Directory where Codex writes log files. Setting this value explicitly also enables the TUI text log in this directory. Defaults to `$CODEX_HOME/log`.";
  const groups = [
    {
      path: "allow_login_shell",
      changes: [{ kind: "default_removed" }],
      beforeField: field("allow_login_shell", {
        hasDefault: true,
        default: true,
      }),
      afterField: field("allow_login_shell"),
    },
    {
      path: "features.deferred_tool_world_state",
      changes: [{ kind: "field_added" }],
      beforeField: null,
      afterField: field("features.deferred_tool_world_state"),
    },
    {
      path: "mcp_servers.<name>.experimental_environment",
      changes: [{ kind: "field_removed" }],
      beforeField: field("mcp_servers.<name>.experimental_environment"),
      afterField: null,
    },
    {
      path: "log_dir",
      changes: [{ kind: "description_changed" }],
      beforeField: field("log_dir", { description: oldLogDescription }),
      afterField: field("log_dir", { description: newLogDescription }),
    },
    {
      path: "features.code_mode_host.disable_in_process_fallback",
      changes: [{ kind: "field_added" }],
      beforeField: null,
      afterField: field("features.code_mode_host.disable_in_process_fallback"),
    },
  ];

  assert.equal(
    formatDeveloperDiff(groups),
    `# 新增
+ features.code_mode_host.disable_in_process_fallback
+ features.deferred_tool_world_state


# 移除
- mcp_servers.<name>.experimental_environment


# 变更
- allow_login_shell
-   Default: true
+ allow_login_shell
+   Default: -

- log_dir
-   Description: ${oldLogDescription}
+ log_dir
+   Description: ${newLogDescription}`,
  );
});
