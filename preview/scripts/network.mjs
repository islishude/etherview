import { spawnSync } from "node:child_process";
import crypto from "node:crypto";
import fs from "node:fs";
import path from "node:path";
import { pathToFileURL } from "node:url";

import { runCompose } from "../../.github/scripts/compose.mjs";
import { ensureGenesisImage, genesisRevision, generatorImage } from "./genesis-image.mjs";
const root = path.resolve(import.meta.dirname, "../..");
const inputs = [
  "pnpm-lock.yaml",
  "pnpm-workspace.yaml",
  "preview/compose/compose.chain.yaml",
  "preview/rundler.toml",
  "preview/cmd/previewensmanifest/main.go",
  "preview/cmd/previewdefimanifest/main.go",
  "preview/contracts/PreviewDeFi.sol",
  "preview/contracts/PreviewDeposit.sol",
  "preview/contracts/defi.mjs",
  "preview/contracts/manifest.json",
  "preview/contracts/allocation.json",
  "preview/contracts/generate.mjs",
  "preview/contracts/x402-standard.mjs",
  "e2e/x402local/contracts/LocalBillingToken.sol",
  "preview/contracts/upstream.mjs",
  "preview/contracts/ens-upstream.mjs",
  "preview/contracts/package.json",
  ...fs
    .readdirSync(path.join(root, "preview/contracts/upstream"))
    .sort()
    .map((name) => `preview/contracts/upstream/${name}`),
];
const bundleVersion = 2;
const validatorCount = 64;
const validatorPubkey = /^(?:0x)?([0-9a-f]{96})$/i;
const required = [
  "metadata/genesis.json",
  "metadata/config.yaml",
  "metadata/boot_enr.yaml",
  "metadata/deposit_contract_block.txt",
  "metadata/genesis.ssz",
  "metadata/ens.json",
  "metadata/defi.json",
  "jwt.hex",
];
function digest(value) {
  return crypto.createHash("sha256").update(value).digest("hex");
}
export function fingerprint() {
  return digest(
    JSON.stringify({ bundleVersion, genesisRevision, genesis: genesisConfig(0) }) +
      inputs.map((file) => fs.readFileSync(path.join(root, file), "utf8")).join("\n"),
  );
}
function files(directory, relative = "") {
  return fs
    .readdirSync(path.join(directory, relative), { withFileTypes: true })
    .sort((a, b) => a.name.localeCompare(b.name))
    .flatMap((entry) => {
      const name = path.join(relative, entry.name);
      if (entry.isSymbolicLink()) throw new Error("Network material must not contain symlinks");
      return entry.isDirectory() ? files(directory, name) : [name];
    });
}
export function validateNetwork(directory) {
  const manifest = JSON.parse(fs.readFileSync(path.join(directory, "manifest.json"), "utf8"));
  if (manifest.version !== bundleVersion || manifest.fingerprint !== fingerprint())
    throw new Error("Preview network configuration changed; explicitly rebuild Preview");
  for (const file of required)
    if (!manifest.files[file]) throw new Error(`Missing Preview network material: ${file}`);
  const keys = Object.keys(manifest.files).filter((file) =>
    /^validator\/keys\/0x[0-9a-f]{96}\/voting-keystore\.json$/.test(file),
  );
  if (
    keys.length !== validatorCount ||
    keys.some((file) => !manifest.files[`validator/secrets/${file.split("/")[2]}`])
  )
    throw new Error(`Preview requires all ${validatorCount} validator keystores and passwords`);
  const actual = files(directory).filter((file) => file !== "manifest.json");
  if (
    JSON.stringify(actual) !==
    JSON.stringify(Object.keys(manifest.files).sort((a, b) => a.localeCompare(b)))
  )
    throw new Error("Preview network file inventory changed");
  for (const file of actual)
    if (digest(fs.readFileSync(path.join(directory, file))) !== manifest.files[file])
      throw new Error(`Preview network integrity mismatch: ${file}`);
  return manifest;
}
function run(command, args, options = {}) {
  const result = spawnSync(command, args, {
    cwd: root,
    encoding: "utf8",
    stdio: "inherit",
    ...options,
  });
  if (result.error || result.status !== 0)
    throw new Error(
      `${command} failed (${result.status}): ${result.error?.message ?? "see diagnostics"}`,
    );
  return result.stdout;
}
export function rejectLegacyOverrides(env = process.env) {
  if (env.ETHERVIEW_GENESIS_FILE || env.GETH_GENESIS_FILE)
    throw new Error(
      "Use PREVIEW_NETWORK_DIR with a complete network bundle; individual Genesis overrides are unsupported",
    );
}
export function genesisConfig(genesisTime) {
  const template = JSON.parse(fs.readFileSync(path.join(root, "preview/genesis.json"), "utf8"));
  return {
    network: {
      name: "etherview-preview",
      chain_id: template.config.chainId,
      genesis_time: genesisTime,
    },
    execution: {
      gas_limit: Number(template.gasLimit),
      extra_data: template.extraData,
      base_fee_per_gas: BigInt(template.baseFeePerGas).toString(),
      contracts: [],
      alloc: template.alloc,
    },
    consensus: {
      fork: "gloas",
      preset_base: "minimal",
      params: { SLOT_DURATION_MS: 3000 },
      validator_count: validatorCount,
      mnemonic: "test test test test test test test test test test test junk",
      deposit_contract_address: "0x00000000219ab540356cbb839cbe05303d7705fa",
      output_json: false,
    },
  };
}

export function installGenesisArtifacts(artifacts, directory) {
  const keystores = path.join(artifacts, "validators/keystores");
  const password = fs.readFileSync(path.join(keystores, "password.txt"), "utf8").trim();
  if (!password) throw new Error("Missing Preview validator keystore password");
  const keys = new Map();
  for (const name of fs.readdirSync(keystores).filter((name) => name.endsWith(".json"))) {
    const bytes = fs.readFileSync(path.join(keystores, name), "utf8");
    const keystore = JSON.parse(bytes);
    const pubkey = typeof keystore.pubkey === "string" && validatorPubkey.exec(keystore.pubkey);
    if (!pubkey) throw new Error("Invalid Preview validator public key");
    const normalized = `0x${pubkey[1].toLowerCase()}`;
    if (keys.has(normalized)) throw new Error("Duplicate Preview validator public key");
    keys.set(normalized, bytes);
  }
  if (keys.size !== validatorCount)
    throw new Error(`Preview requires ${validatorCount} generated validator keystores`);

  const metadata = path.join(directory, "metadata");
  fs.mkdirSync(metadata);
  for (const file of ["execution/genesis.json", "consensus/config.yaml", "consensus/genesis.ssz"]) {
    fs.renameSync(path.join(artifacts, file), path.join(metadata, path.basename(file)));
  }
  fs.writeFileSync(path.join(metadata, "boot_enr.yaml"), "[]\n");
  // The reviewed allocation predeploys the deposit contract in block zero.
  fs.writeFileSync(path.join(metadata, "deposit_contract_block.txt"), "0\n");
  const secrets = path.join(directory, "validator/secrets");
  fs.mkdirSync(secrets, { recursive: true });
  for (const [pubkey, bytes] of keys) {
    const key = path.join(directory, "validator/keys", pubkey);
    fs.mkdirSync(key, { recursive: true });
    fs.writeFileSync(path.join(key, "voting-keystore.json"), bytes, { mode: 0o600 });
    fs.writeFileSync(path.join(secrets, pubkey), password, { mode: 0o600 });
  }
}

export function prepareNetwork(directory, { checkOnly = false, env = process.env } = {}) {
  rejectLegacyOverrides(env);
  if (fs.existsSync(directory)) return validateNetwork(directory);
  if (checkOnly) throw new Error("Preview network missing; run make start-preview first");
  const docker = env.DOCKER || "docker";
  const project = env.COMPOSE_PROJECT_NAME || "etherview-preview";
  const volumes = run(
    docker,
    ["volume", "ls", "-q", "--filter", `label=com.docker.compose.project=${project}`],
    { stdio: "pipe" },
  ).trim();
  if (volumes)
    throw new Error(
      "Existing Preview volumes without network material; run make stop-preview before initialization",
    );
  ensureGenesisImage(env);
  fs.mkdirSync(path.dirname(directory), { recursive: true });
  const temporary = fs.mkdtempSync(`${directory}.tmp-`);
  try {
    const genesisTime = Math.floor(Date.now() / 1000) + 90;
    const config = path.join(temporary, "genesis.yaml");
    const artifacts = path.join(temporary, "artifacts");
    // JSON is valid YAML and preserves the allocation's quoted quantities and words.
    fs.writeFileSync(config, JSON.stringify(genesisConfig(genesisTime)), { mode: 0o600 });
    run(docker, [
      "run",
      "--rm",
      "--network=none",
      "--user",
      `${process.getuid?.() ?? 0}:${process.getgid?.() ?? 0}`,
      "-v",
      `${temporary}:/data`,
      generatorImage,
      "generate",
      "--config",
      "/data/genesis.yaml",
      "--out",
      "/data/artifacts",
    ]);
    installGenesisArtifacts(artifacts, temporary);
    fs.rmSync(artifacts, { recursive: true });
    fs.unlinkSync(config);
    fs.writeFileSync(path.join(temporary, "jwt.hex"), crypto.randomBytes(32).toString("hex"), {
      mode: 0o600,
    });
    run(
      env.GO || "go",
      [
        "run",
        "./preview/cmd/previewensmanifest",
        "-genesis",
        path.join(temporary, "metadata/genesis.json"),
        "-output",
        path.join(temporary, "metadata/ens.json"),
      ],
      { cwd: root },
    );
    run(
      env.GO || "go",
      [
        "run",
        "./preview/cmd/previewdefimanifest",
        "-genesis",
        path.join(temporary, "metadata/genesis.json"),
        "-output",
        path.join(temporary, "metadata/defi.json"),
      ],
      { cwd: root },
    );
    const manifest = { version: bundleVersion, fingerprint: fingerprint(), files: {} };
    for (const file of files(temporary))
      manifest.files[file] = digest(fs.readFileSync(path.join(temporary, file)));
    fs.writeFileSync(
      path.join(temporary, "manifest.json"),
      JSON.stringify(manifest, null, 2) + "\n",
    );
    validateNetwork(temporary);
    fs.renameSync(temporary, directory);
    return manifest;
  } finally {
    fs.rmSync(temporary, { recursive: true, force: true });
  }
}
export function composeEnvironment(
  compose = process.env.COMPOSE || path.join(root, ".github/scripts/compose.sh"),
) {
  // Let Compose resolve .env and interpolation, exactly as it does for mounts
  // and volume ownership. Capture its output without logging credentials.
  const output = runCompose(["-f", "compose.yaml", "config", "--environment"], {}, compose);
  const env = { ...process.env };
  for (const line of output.split("\n")) {
    const equals = line.indexOf("=");
    if (equals > 0) env[line.slice(0, equals)] = line.slice(equals + 1);
  }
  return env;
}
function main() {
  const mode = process.argv[2] || "prepare";
  const env = composeEnvironment();
  const directory = path.resolve(
    env.PREVIEW_NETWORK_DIR || path.join(root, ".local/preview-network"),
  );
  if (!["prepare", "init", "check", "clean"].includes(mode))
    throw new Error("Expected prepare, init, check or clean");
  if (mode === "clean") {
    // Custom bundles belong to their caller and are never recursively removed.
    if (!env.PREVIEW_NETWORK_DIR) fs.rmSync(directory, { recursive: true, force: true });
    return;
  }
  prepareNetwork(directory, {
    checkOnly: mode === "check" || (mode === "prepare" && Boolean(env.PREVIEW_NETWORK_DIR)),
    env,
  });
  console.log(`preview-network: verified ${directory}`);
}
if (process.argv[1] && import.meta.url === pathToFileURL(path.resolve(process.argv[1])).href) {
  try {
    main();
  } catch (error) {
    console.error(error.message);
    process.exitCode = 1;
  }
}
