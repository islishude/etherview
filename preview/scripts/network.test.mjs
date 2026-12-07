import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import crypto from "node:crypto";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import test from "node:test";

import {
  fingerprint,
  genesisConfig,
  installGenesisArtifacts,
  validateNetwork,
  prepareNetwork,
  rejectLegacyOverrides,
  composeEnvironment,
} from "./network.mjs";

function fixture(t) {
  const directory = fs.mkdtempSync(path.join(os.tmpdir(), "etherview-preview-network-"));
  t.after(() => fs.rmSync(directory, { recursive: true, force: true }));
  const material = {
    "metadata/genesis.json": "{}",
    "metadata/config.yaml": "PRESET_BASE: minimal",
    "metadata/boot_enr.yaml": "[]\n",
    "metadata/deposit_contract_block.txt": "0\n",
    "metadata/genesis.ssz": "state",
    "metadata/ens.json": "{}",
    "metadata/defi.json": "{}",
    "jwt.hex": "a".repeat(64),
  };
  for (let i = 0; i < 64; i++) {
    const pubkey = `0x${i.toString(16).padStart(96, "0")}`;
    material[`validator/keys/${pubkey}/voting-keystore.json`] = "{}";
    material[`validator/secrets/${pubkey}`] = "fixture-password";
  }
  const manifest = { version: 2, fingerprint: fingerprint(), files: {} };
  for (const [file, content] of Object.entries(material)) {
    fs.mkdirSync(path.dirname(path.join(directory, file)), { recursive: true });
    fs.writeFileSync(path.join(directory, file), content);
    manifest.files[file] = crypto.createHash("sha256").update(content).digest("hex");
  }
  fs.writeFileSync(path.join(directory, "manifest.json"), JSON.stringify(manifest));
  return { directory, manifest };
}
test("recreate verifies all material without changing bytes or timestamps", (t) => {
  const { directory } = fixture(t);
  const file = path.join(directory, "metadata/genesis.json");
  const before = fs.statSync(file).mtimeMs;
  assert.equal(prepareNetwork(directory, { checkOnly: true }).version, 2);
  assert.equal(fs.statSync(file).mtimeMs, before);
  assert.equal(fs.readFileSync(file, "utf8"), "{}");
});

test("ethgen receives the complete allocation and explicit Preview chain settings", () => {
  const template = JSON.parse(fs.readFileSync(new URL("../genesis.json", import.meta.url)));
  const config = genesisConfig(1_800_000_000);
  assert.deepEqual(config.network, {
    name: "etherview-preview",
    chain_id: 48815,
    genesis_time: 1_800_000_000,
  });
  assert.deepEqual(config.execution, {
    gas_limit: 60_000_000,
    extra_data: template.extraData,
    base_fee_per_gas: "1",
    contracts: [],
    alloc: template.alloc,
  });
  assert.equal(config.consensus.fork, "gloas");
  assert.equal(config.consensus.preset_base, "minimal");
  assert.deepEqual(config.consensus.params, { SLOT_DURATION_MS: 3000 });
  assert.equal(config.consensus.validator_count, 64);
  assert.equal(config.consensus.output_json, false);
});

test("ethgen keys and genesis artifacts are mapped to the Lighthouse bundle", (t) => {
  const directory = fs.mkdtempSync(path.join(os.tmpdir(), "etherview-preview-ethgen-"));
  t.after(() => fs.rmSync(directory, { recursive: true, force: true }));
  const artifacts = path.join(directory, "ethgen");
  const keystores = path.join(artifacts, "validators/keystores");
  fs.mkdirSync(keystores, { recursive: true });
  fs.writeFileSync(path.join(keystores, "password.txt"), "fixture-password\n");
  const writeKey = (index, pubkey) =>
    fs.writeFileSync(path.join(keystores, `keystore-${index}.json`), JSON.stringify({ pubkey }));
  const pubkey = (index) => index.toString(16).padStart(96, "0");
  for (let i = 0; i < 63; i++) writeKey(i, pubkey(i));
  assert.throws(() => installGenesisArtifacts(artifacts, directory), /64 generated/);
  writeKey(63, "0x" + pubkey(10).toUpperCase());
  assert.throws(() => installGenesisArtifacts(artifacts, directory), /Duplicate/);
  writeKey(63, "invalid");
  assert.throws(() => installGenesisArtifacts(artifacts, directory), /Invalid/);
  assert.ok(!fs.existsSync(path.join(directory, "metadata")));
  writeKey(63, pubkey(63));
  for (const file of ["execution/genesis.json", "consensus/config.yaml", "consensus/genesis.ssz"]) {
    const target = path.join(artifacts, file);
    fs.mkdirSync(path.dirname(target), { recursive: true });
    fs.writeFileSync(target, file);
  }

  installGenesisArtifacts(artifacts, directory);
  const read = (file) => fs.readFileSync(path.join(directory, file), "utf8");
  assert.equal(read("metadata/genesis.json"), "execution/genesis.json");
  assert.equal(read("metadata/config.yaml"), "consensus/config.yaml");
  assert.equal(read("metadata/genesis.ssz"), "consensus/genesis.ssz");
  assert.equal(read("metadata/boot_enr.yaml"), "[]\n");
  assert.equal(read("metadata/deposit_contract_block.txt"), "0\n");
  for (let i = 0; i < 64; i++) {
    const address = "0x" + pubkey(i);
    const key = read(`validator/keys/${address}/voting-keystore.json`);
    assert.equal(JSON.parse(key).pubkey, pubkey(i));
    assert.equal(read(`validator/secrets/${address}`), "fixture-password");
  }
});

test("missing, partial, altered and extra material fail closed", (t) => {
  const { directory } = fixture(t);
  assert.throws(
    () => prepareNetwork(path.join(directory, "missing"), { checkOnly: true }),
    /network missing/,
  );
  fs.writeFileSync(path.join(directory, "metadata/genesis.ssz"), "tampered");
  assert.throws(() => validateNetwork(directory), /integrity mismatch/);
  fs.unlinkSync(path.join(directory, "metadata/genesis.ssz"));
  assert.throws(() => validateNetwork(directory), /inventory changed/);
});
test("configuration drift and symlinks cannot be reused", (t) => {
  const { directory, manifest } = fixture(t);
  manifest.fingerprint = "wrong";
  fs.writeFileSync(path.join(directory, "manifest.json"), JSON.stringify(manifest));
  assert.throws(() => validateNetwork(directory), /configuration changed/);
  manifest.fingerprint = fingerprint();
  fs.writeFileSync(path.join(directory, "manifest.json"), JSON.stringify(manifest));
  fs.symlinkSync("jwt.hex", path.join(directory, "extra"));
  assert.throws(() => validateNetwork(directory), /symlinks/);
});
test("a self-consistent inventory still requires every validator key and password", (t) => {
  const { directory, manifest } = fixture(t);
  const key = Object.keys(manifest.files).find((file) => file.startsWith("validator/keys/"));
  delete manifest.files[key];
  fs.unlinkSync(path.join(directory, key));
  fs.writeFileSync(path.join(directory, "manifest.json"), JSON.stringify(manifest));
  assert.throws(() => validateNetwork(directory), /64 validator/);
});
test("individual genesis overrides are rejected even when both are supplied", () => {
  assert.throws(
    () =>
      rejectLegacyOverrides({ ETHERVIEW_GENESIS_FILE: "el.json", GETH_GENESIS_FILE: "el.json" }),
    /complete network bundle/,
  );
  assert.doesNotThrow(() => rejectLegacyOverrides({ PREVIEW_NETWORK_DIR: "network" }));
});

test("Compose-resolved environment controls custom bundles and rejects legacy overrides", (t) => {
  const { directory } = fixture(t);
  const compose = path.join(directory, "compose");
  fs.writeFileSync(
    compose,
    `#!/bin/sh\nprintf '%s\\n' 'PREVIEW_NETWORK_DIR=/custom/network' 'COMPOSE_PROJECT_NAME=custom-project' 'GETH_GENESIS_FILE=/old/genesis.json'\n`,
    { mode: 0o700 },
  );
  const env = composeEnvironment(compose);
  assert.equal(env.PREVIEW_NETWORK_DIR, "/custom/network");
  assert.equal(env.COMPOSE_PROJECT_NAME, "custom-project");
  assert.throws(() => prepareNetwork(directory, { env }), /complete network bundle/);
});

test("only explicit init can prepare a missing custom bundle, and stale bundles stay intact", (t) => {
  const { directory, manifest } = fixture(t);
  const manifestPath = path.join(directory, "manifest.json");
  const legacyManifest = JSON.stringify({ ...manifest, version: 1 });
  fs.writeFileSync(manifestPath, legacyManifest);
  const toolDir = fs.mkdtempSync(path.join(os.tmpdir(), "etherview-preview-init-"));
  t.after(() => fs.rmSync(toolDir, { recursive: true, force: true }));
  const compose = path.join(toolDir, "compose");
  const docker = path.join(toolDir, "docker");
  fs.writeFileSync(
    compose,
    '#!/bin/sh\nprintf "%s\\n" "PREVIEW_NETWORK_DIR=$BUNDLE_PATH" "COMPOSE_PROJECT_NAME=preview-minimal"\n',
    { mode: 0o700 },
  );
  fs.writeFileSync(
    docker,
    '#!/bin/sh\n[ "$*" = "volume ls -q --filter label=com.docker.compose.project=preview-minimal" ] || exit 1\necho old-volume\n',
    { mode: 0o700 },
  );
  const run = (mode, bundlePath) =>
    spawnSync(process.execPath, [path.join(import.meta.dirname, "network.mjs"), mode], {
      encoding: "utf8",
      env: { ...process.env, COMPOSE: compose, DOCKER: docker, BUNDLE_PATH: bundlePath },
    });
  for (const mode of ["prepare", "check", "init"]) {
    const result = run(mode, directory);
    assert.equal(result.status, 1, result.stderr);
    assert.match(result.stderr, /configuration changed/);
    assert.equal(fs.readFileSync(manifestPath, "utf8"), legacyManifest);
  }
  const fresh = path.join(toolDir, "fresh");
  assert.match(run("prepare", fresh).stderr, /network missing/);
  assert.match(run("init", fresh).stderr, /Existing Preview volumes/);
  assert.ok(!fs.existsSync(fresh));
});

test("old volumes reject initialization and generator failure leaves no published bundle", (t) => {
  const base = fs.mkdtempSync(path.join(os.tmpdir(), "etherview-preview-failure-"));
  t.after(() => fs.rmSync(base, { recursive: true, force: true }));
  const docker = path.join(base, "docker");
  const directory = path.join(base, "network");
  const env = { DOCKER: docker };
  fs.writeFileSync(docker, '#!/bin/sh\nif [ "$1" = volume ]; then echo old-chain; fi\n', {
    mode: 0o700,
  });
  assert.throws(() => prepareNetwork(directory, { env }), /Existing Preview volumes/);
  assert.equal(fs.existsSync(directory), false);
  fs.writeFileSync(
    docker,
    `#!/bin/sh
if [ "$1" = run ]; then
  [ "$3" = --network=none ] || exit 43
  shift 8
  [ "$*" = "generate --config /data/genesis.yaml --out /data/artifacts" ] || exit 43
  exit 42
fi
`,
  );
  assert.throws(() => prepareNetwork(directory, { env }), /failed \(42\)/);
  assert.equal(fs.existsSync(directory), false);
  assert.deepEqual(fs.readdirSync(base), ["docker"]);
});

test("DeFi manifest is mandatory network material even in a self-consistent file inventory", (t) => {
  const { directory, manifest } = fixture(t);
  const file = "metadata/defi.json";
  fs.writeFileSync(path.join(directory, file), "changed");
  assert.throws(() => validateNetwork(directory), /integrity mismatch/);
  fs.unlinkSync(path.join(directory, file));
  delete manifest.files[file];
  fs.writeFileSync(path.join(directory, "manifest.json"), JSON.stringify(manifest));
  assert.throws(() => validateNetwork(directory), /Missing Preview network material/);
});
