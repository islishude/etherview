// Image transport is shared by all native production-image consumers.
import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import { appendFileSync, mkdirSync, readFileSync, unlinkSync, writeFileSync } from "node:fs";
import { join, resolve } from "node:path";

const [mode, directory, architecture, ...extra] = process.argv.slice(2);
assert(
  ["save", "load", "verify"].includes(mode) && directory && extra.length === 0,
  "usage: production-image-bundle.mjs save|load|verify DIRECTORY amd64|arm64",
);
assert(["amd64", "arm64"].includes(architecture), "unsupported architecture");
const bundle = resolve(directory);
const image = process.env.IMAGE ?? "etherview:local";
const docker = process.env.DOCKER ?? "docker";
const revision =
  process.env.GITHUB_SHA ?? execFileSync("git", ["rev-parse", "HEAD"], { encoding: "utf8" }).trim();
assert.match(revision, /^[a-f0-9]{40}$/, "invalid source revision");
let expected;
if (mode !== "save") {
  expected = JSON.parse(readFileSync(join(bundle, "identity.json"), "utf8"));
  assert.equal(expected.schema, "etherview-production-image-v1");
  assert.equal(expected.revision, revision, "image source revision mismatch");
  assert.equal(expected.architecture, architecture, "image architecture mismatch");
  assert.match(expected.image_id, /^sha256:[a-f0-9]{64}$/);
  if (mode === "load")
    execFileSync(docker, ["image", "load", "--input", join(bundle, "production-image.tar")]);
}
const [actual] = JSON.parse(
  execFileSync(docker, ["image", "inspect", image], { encoding: "utf8" }),
);
assert.equal(actual.Architecture, architecture, "production image architecture mismatch");
assert.equal(actual.Os, "linux", "production image must target Linux");
assert.match(actual.Id, /^sha256:[a-f0-9]{64}$/);
if (mode === "save") {
  mkdirSync(bundle, { recursive: true });
  execFileSync(docker, ["image", "save", "--output", join(bundle, "production-image.tar"), image]);
  const identity = {
    schema: "etherview-production-image-v1",
    revision,
    architecture,
    image_id: actual.Id,
  };
  writeFileSync(join(bundle, "identity.json"), JSON.stringify(identity) + "\n", { flag: "wx" });
  if (process.env.GITHUB_OUTPUT)
    appendFileSync(process.env.GITHUB_OUTPUT, `identity=${JSON.stringify(identity)}\n`);
} else {
  assert.equal(actual.Id, expected.image_id, "loaded image identity mismatch");
  // Keep identity.json for later verification; discard transport only after
  // the loaded image has passed every identity check.
  if (mode === "load") unlinkSync(join(bundle, "production-image.tar"));
}
console.log(`${mode}: ${architecture} ${actual.Id}`);
