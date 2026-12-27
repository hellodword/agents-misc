// Validate the parsed TOML against the original registry, independently of Python.
const assert = require("node:assert/strict");
const { readFileSync } = require("node:fs");
const { join } = require("node:path");
const Ajv = require("ajv");
const addFormats = require("ajv-formats");

const registry = process.argv[2];
const read = (file) => JSON.parse(readFileSync(join(registry, file), "utf8"));
const { versions } = read("manifest.json");
const configs = JSON.parse(readFileSync(0, "utf8"));
const modes = ["default", "reference", "example"];
const ajv = new Ajv({ allErrors: true, strict: false, validateFormats: true });
addFormats(ajv);

// Rust schemars annotates numbers with their source types.
for (const bits of [8, 16, 32, 64]) {
  for (const signed of [true, false]) {
    const limit = 2 ** (signed ? bits - 1 : bits);
    ajv.addFormat(`${signed ? "int" : "uint"}${bits}`, {
      type: "number",
      validate: (n) =>
        Number.isInteger(n) && n >= (signed ? -limit : 0) && n < limit,
    });
  }
}
ajv.addFormat("uint", {
  type: "number",
  validate: (n) => Number.isInteger(n) && n >= 0,
});
ajv.addFormat("double", { type: "number", validate: Number.isFinite });

const failures = [];
for (const { version, schemaPath } of versions) {
  const validate = ajv.compile(read(schemaPath));
  for (const mode of modes) {
    assert.ok(
      Object.hasOwn(configs[version], mode),
      `Missing ${version} ${mode}`,
    );
    if (!validate(configs[version][mode])) {
      failures.push(`${version} ${mode}: ${ajv.errorsText(validate.errors)}`);
    }
  }
}
assert.equal(failures.length, 0, failures.join("\n"));
console.log(
  `Ajv validated ${versions.length * modes.length} configurations across ${versions.length} versions`,
);
