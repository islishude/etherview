import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import { createHash } from "node:crypto";
import { mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join, resolve } from "node:path";
import test from "node:test";

// Synthetic public values exercise scanner entropy checks without using credentials.
const publicHash = createHash("sha256").update("etherview public scanner regression").digest("hex");

test("top-up component exception retains path, field and value boundaries", () => {
  const root = mkdtempSync(join(tmpdir(), "etherview-gitleaks-component-"));
  const file = "internal/app/billing.go";
  const component = "21-topup-reconciliation";
  try {
    for (const name of [file, `nested/${file}`, `${file}.bak`]) {
      mkdirSync(dirname(join(root, name)), { recursive: true });
      writeFileSync(
        join(root, name),
        `components.RoleAPI, "${component}"\ncomponents.RoleAPI, "${publicHash}"\napi_key = "${component}"\n`,
      );
    }
    const result = spawnSync(
      process.env.GITLEAKS ?? "gitleaks",
      [
        "dir",
        "--no-banner",
        "--redact",
        "--config",
        resolve(".gitleaks.toml"),
        "--report-format",
        "json",
        "--report-path",
        join(root, "report.json"),
        ".",
      ],
      { cwd: root, encoding: "utf8" },
    );
    assert.ifError(result.error);
    assert.equal(result.status, 1);
    const findings = JSON.parse(readFileSync(join(root, "report.json"), "utf8"));
    assert.deepEqual(
      findings.map(({ File, StartLine }) => `${File}:${StartLine}`).sort(),
      [
        `${file}:2`,
        `${file}:3`,
        ...[1, 2, 3].map((line) => `nested/${file}:${line}`),
        ...[1, 2, 3].map((line) => `${file}.bak:${line}`),
      ].sort(),
    );
  } finally {
    rmSync(root, { recursive: true, force: true });
  }
});

test("WebSocket sample nonce exception retains path, header and value boundaries", () => {
  const root = mkdtempSync(join(tmpdir(), "etherview-gitleaks-websocket-test-"));
  const canonical = "e2e/previewgateway/gateway_test.go";
  const sampleNonce = Buffer.from("the sample nonce").toString("base64");
  const handshake = (nonce) => `"GET / HTTP/1.1\\r\\nSec-WebSocket-Key: ${nonce}\\r\\n\\r\\n"`;
  const fixtures = {
    [canonical]: `${handshake(sampleNonce)}\n${handshake(publicHash)}\napi_key = "${sampleNonce}"\n`,
    "elsewhere.go": handshake(sampleNonce),
    "nested/e2e/previewgateway/gateway_test.go": handshake(sampleNonce),
    "e2e/previewgateway/gateway_test.go.bak": handshake(sampleNonce),
  };
  try {
    for (const [path, source] of Object.entries(fixtures)) {
      mkdirSync(dirname(join(root, path)), { recursive: true });
      writeFileSync(join(root, path), source);
    }
    const result = spawnSync(
      process.env.GITLEAKS ?? "gitleaks",
      [
        "dir",
        "--no-banner",
        "--redact",
        "--config",
        resolve(".gitleaks.toml"),
        "--report-format",
        "json",
        "--report-path",
        join(root, "report.json"),
        ".",
      ],
      { cwd: root, encoding: "utf8" },
    );
    assert.ifError(result.error);
    assert.equal(result.status, 1, "scanner must still reject other credential findings");
    const findings = JSON.parse(readFileSync(join(root, "report.json"), "utf8"));
    assert.deepEqual(
      findings.map(({ File, StartLine, RuleID }) => `${File}:${StartLine}:${RuleID}`).sort(),
      [
        `${canonical}:2:generic-api-key`,
        `${canonical}:3:generic-api-key`,
        "elsewhere.go:1:generic-api-key",
        "nested/e2e/previewgateway/gateway_test.go:1:generic-api-key",
        "e2e/previewgateway/gateway_test.go.bak:1:generic-api-key",
      ].sort(),
    );
  } finally {
    rmSync(root, { recursive: true, force: true });
  }
});

test("root .local artifacts are ignored while source exceptions retain path and field boundaries", () => {
  const root = mkdtempSync(join(tmpdir(), "etherview-gitleaks-test-"));
  const config = resolve(".gitleaks.toml");
  const write = (path, value, pretty = false) => {
    mkdirSync(dirname(join(root, path)), { recursive: true });
    writeFileSync(join(root, path), JSON.stringify(value, null, pretty ? 2 : undefined));
  };
  try {
    for (const name of ["0x0", "0x1", "latest", "tx"]) {
      write(
        `.local/amsterdam-probe/block-${name}.json`,
        {
          blockAccessListHash: `0x${publicHash}`,
        },
        name === "tx",
      );
    }
    const canonical = "internal/chainbundle/testdata/amsterdam-block.json";
    write(canonical, { blockAccessListHash: `0x${publicHash}`, api_key: publicHash });
    const reth = "internal/ethrpc/testdata/reth-bal/header.json";
    write(reth, { blockAccessListHash: `0x${publicHash}`, api_key: publicHash });
    write(`nested/${reth}`, { blockAccessListHash: `0x${publicHash}` });
    write(`${reth}.bak`, { blockAccessListHash: `0x${publicHash}` });
    write(".local/amsterdam-probe/block-latest.json", {
      blockAccessListHash: `0x${publicHash}`,
      api_key: publicHash,
    });
    write("elsewhere.json", { blockAccessListHash: `0x${publicHash}` });
    write(".local/preview-network/manifest.json", {
      "validator/keys/voting-keystore.json": publicHash,
      api_key: publicHash,
    });
    write(".local/preview-network/unrelated.json", { api_key: publicHash });
    write(".local/another-network/manifest.json", {
      "validator/keys/voting-keystore.json": publicHash,
    });
    write(".local/new-artifacts/credentials.json", { api_key: publicHash });
    write(".locality/credentials.json", { api_key: publicHash });
    write("nested/.local/credentials.json", { api_key: publicHash });
    const ensReport = "docs/reviews/ens-current-chain-mainnet.json";
    const publicAddress = "0xd8da6bf26964af9d7eed9e03e53415d37aa96045";
    write(
      ensReport,
      [{ key: publicAddress }, { key: publicHash }, { api_key: publicAddress }],
      true,
    );
    write("elsewhere-ens.json", { key: publicAddress });
    write(`nested/${ensReport}`, { key: publicAddress });
    const result = spawnSync(
      process.env.GITLEAKS ?? "gitleaks",
      [
        "dir",
        "--no-banner",
        "--redact",
        "--config",
        config,
        "--report-format",
        "json",
        "--report-path",
        join(root, "report.json"),
        ".",
      ],
      { cwd: root, encoding: "utf8" },
    );
    assert.ifError(result.error);
    assert.equal(result.status, 1, "scanner must still reject synthetic credential findings");
    const findings = JSON.parse(readFileSync(join(root, "report.json"), "utf8"));
    assert.deepEqual(
      findings.map(({ File, RuleID }) => `${File}:${RuleID}`).sort(),
      [
        `${canonical}:generic-api-key`,
        `${reth}:generic-api-key`,
        `nested/${reth}:generic-api-key`,
        `${reth}.bak:generic-api-key`,
        "elsewhere.json:generic-api-key",
        ".locality/credentials.json:generic-api-key",
        "nested/.local/credentials.json:generic-api-key",
        `${ensReport}:generic-api-key`,
        `${ensReport}:generic-api-key`,
        "elsewhere-ens.json:generic-api-key",
        `nested/${ensReport}:generic-api-key`,
      ].sort(),
    );
    assert.equal(findings.filter(({ Match }) => Match.startsWith("blockAccessListHash")).length, 3);
  } finally {
    rmSync(root, { recursive: true, force: true });
  }
});

test("Preview x402 exceptions permit only exact public identities at exact paths", () => {
  const root = mkdtempSync(join(tmpdir(), "etherview-gitleaks-x402-"));
  const identities = [
    "59c6995e998f97a5a0044966f0945389dc9e86dae88c7a8412f4603b6b78690d",
    "0x8464135c8F25Da09e49BC8782676a84730C318bC",
  ];
  const paths = [
    "preview/compose/x402.yaml",
    "docs/operations.md",
    "preview/docs/operations.md",
    "compose.yaml",
    "deploy/preview/x402-init.sh",
  ];
  try {
    for (const file of [...paths, "nested/compose.yaml"]) {
      mkdirSync(dirname(join(root, file)), { recursive: true });
      writeFileSync(
        join(root, file),
        [...identities, publicHash].map((value) => `private_key = "${value}"`).join("\n"),
      );
    }
    const result = spawnSync(
      process.env.GITLEAKS ?? "gitleaks",
      [
        "dir",
        "--no-banner",
        "--redact",
        "--config",
        resolve(".gitleaks.toml"),
        "--report-format",
        "json",
        "--report-path",
        join(root, "report.json"),
        ".",
      ],
      { cwd: root, encoding: "utf8" },
    );
    assert.ifError(result.error);
    assert.equal(result.status, 1);
    const findings = JSON.parse(readFileSync(join(root, "report.json"), "utf8"));
    assert.deepEqual(
      findings.map(({ File, StartLine }) => `${File}:${StartLine}`).sort(),
      [
        ...paths.map((file) => `${file}:3`),
        ...[1, 2, 3].map((line) => `nested/compose.yaml:${line}`),
      ].sort(),
    );
  } finally {
    rmSync(root, { recursive: true, force: true });
  }
});

test("facilitator fixture exception is restricted to its public key and exact path", () => {
  const root = mkdtempSync(join(tmpdir(), "etherview-gitleaks-facilitator-"));
  const file = "internal/facilitator/runtime_integration_test.go";
  const key = readFileSync(file, "utf8").match(/const fixturePayerKey = "([a-f0-9]{64})"/)[1];
  try {
    for (const name of [file, `nested/${file}`]) {
      mkdirSync(dirname(join(root, name)), { recursive: true });
      writeFileSync(
        join(root, name),
        [key, publicHash].map((value) => `private_key = "${value}"`).join("\n"),
      );
    }
    const result = spawnSync(
      process.env.GITLEAKS ?? "gitleaks",
      [
        "dir",
        "--no-banner",
        "--redact",
        "--config",
        resolve(".gitleaks.toml"),
        "--report-format",
        "json",
        "--report-path",
        join(root, "report.json"),
        ".",
      ],
      { cwd: root, encoding: "utf8" },
    );
    assert.ifError(result.error);
    assert.equal(result.status, 1);
    const findings = JSON.parse(readFileSync(join(root, "report.json"), "utf8"));
    assert.deepEqual(
      findings.map(({ File, StartLine }) => `${File}:${StartLine}`).sort(),
      [`${file}:2`, `nested/${file}:1`, `nested/${file}:2`].sort(),
    );
  } finally {
    rmSync(root, { recursive: true, force: true });
  }
});

test("Rundler fixture exception retains exact key and current and historical path boundaries", () => {
  const root = mkdtempSync(join(tmpdir(), "etherview-gitleaks-rundler-"));
  const file = "preview/compose/compose.chain.yaml";
  const historical = ["preview/bundler-start.mjs", "preview/compose/chain.yaml"];
  const key = readFileSync(file, "utf8").match(/SIGNER_PRIVATE_KEYS: "([a-f0-9]{64})"/)[1];
  try {
    for (const name of [file, ...historical, `nested/${file}`, `${file}.bak`]) {
      mkdirSync(dirname(join(root, name)), { recursive: true });
      writeFileSync(
        join(root, name),
        [key, publicHash].map((value) => `private_key = "${value}"`).join("\n"),
      );
    }
    const result = spawnSync(
      process.env.GITLEAKS ?? "gitleaks",
      [
        "dir",
        "--no-banner",
        "--redact",
        "--config",
        resolve(".gitleaks.toml"),
        "--report-format",
        "json",
        "--report-path",
        join(root, "report.json"),
        ".",
      ],
      { cwd: root, encoding: "utf8" },
    );
    assert.ifError(result.error);
    assert.equal(result.status, 1);
    const findings = JSON.parse(readFileSync(join(root, "report.json"), "utf8"));
    assert.deepEqual(
      findings.map(({ File, StartLine }) => `${File}:${StartLine}`).sort(),
      [
        `${file}:2`,
        ...historical.map((name) => `${name}:2`),
        `nested/${file}:1`,
        `nested/${file}:2`,
        `${file}.bak:1`,
        `${file}.bak:2`,
      ].sort(),
    );
  } finally {
    rmSync(root, { recursive: true, force: true });
  }
});
