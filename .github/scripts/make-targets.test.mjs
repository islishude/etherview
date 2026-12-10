import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import {
  cpSync,
  existsSync,
  mkdtempSync,
  mkdirSync,
  writeFileSync,
  readFileSync,
  rmSync,
} from "node:fs";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import test from "node:test";

import { generatorImage } from "../../preview/scripts/genesis-image.mjs";

const previewGatewayImage = "fixture-gateway:local";
const previewHelperImage = "node:current-slim";
const previewVerifierImage = "etherview-preview-genesis-verify:local";

function fixture(t) {
  const dir = mkdtempSync(join(tmpdir(), "prebuilt targets "));
  t.after(() => rmSync(dir, { recursive: true, force: true }));
  writeFileSync(join(dir, "Makefile"), readFileSync(new URL("../../Makefile", import.meta.url)));
  mkdirSync(join(dir, "preview/scripts"), { recursive: true });
  writeFileSync(
    join(dir, "preview/scripts/env.mjs"),
    readFileSync(new URL("../../preview/scripts/env.mjs", import.meta.url)),
  );
  cpSync(
    new URL("../../preview/scripts/genesis-image.mjs", import.meta.url),
    join(dir, "preview/scripts/genesis-image.mjs"),
  );
  mkdirSync(join(dir, "bin"));
  mkdirSync(join(dir, ".local/preview-tls"), { recursive: true });
  for (const file of ["gateway.crt", "gateway.key", "rootCA.pem"])
    writeFileSync(join(dir, ".local/preview-tls", file), "fixture");
  const log = join(dir, "commands.jsonl");
  for (const name of ["docker", "go", "buildx", "compose", "pnpm"])
    writeFileSync(
      join(dir, "bin", `stub-${name}`),
      `#!${process.execPath}
import { appendFileSync } from "node:fs";
const args = process.argv.slice(2);
const gatewayImage = args.includes("-tags=previewgatewaye2e") ? process.env.PREVIEW_GATEWAY_IMAGE : undefined;
appendFileSync(process.env.COMMAND_LOG, JSON.stringify({ command: ${JSON.stringify(name)}, args, consensusFull: process.env.PREVIEW_CONSENSUS_FULL, toolsFull: process.env.PREVIEW_TOOLS_FULL, gatewayImage }) + "\\n");
if (${JSON.stringify(name)} === process.env.FAIL_COMMAND) process.exit(9);
if (${JSON.stringify(name)} === "compose" && args.includes("--images")) console.log(process.env.COMPOSE_GATEWAY_IMAGE);
if (${JSON.stringify(name)} === "docker" && args[0] === "image" && args[1] === "inspect" && args[2] === process.env.MISSING_IMAGE) process.exit(1);
if (${JSON.stringify(name)} === "docker" && args[0] === "run" && process.env.FAIL_OFFLINE) process.exit(7);
`,
      { mode: 0o755 },
    );
  return {
    dir,
    run(target, extra = {}, overrides = []) {
      writeFileSync(log, "");
      const result = spawnSync(
        "make",
        [
          "--no-print-directory",
          target,
          "GO=stub-go",
          "PNPM=stub-pnpm",
          "DOCKER=stub-docker",
          "BUILDX=stub-buildx",
          "COMPOSE=stub-compose",
          "IMAGE=etherview:local",
          `PREVIEW_GATEWAY_IMAGE=${previewGatewayImage}`,
          "HARDHAT3_IMAGE=etherview-hardhat3:local",
          "FOUNDRY_IMAGE=etherview-foundry:local",
          ...overrides,
        ],
        {
          cwd: dir,
          env: {
            ...process.env,
            PATH: `${join(dir, "bin")}:${process.env.PATH}`,
            COMMAND_LOG: log,
            ...extra,
          },
          encoding: "utf8",
          timeout: 20_000,
        },
      );
      const commands = readFileSync(log, "utf8").trim().split("\n").filter(Boolean).map(JSON.parse);
      return { ...result, commands };
    },
  };
}

test("Preview tools install locked dependencies before running and stop if installation fails", (t) => {
  const f = fixture(t);
  const overrides = ["NODE=stub-go", "ARGS=run all"];
  const result = f.run("preview-tool", {}, overrides);
  assert.equal(result.status, 0, result.stdout + result.stderr);
  assert.deepEqual(
    result.commands.map(({ command, args }) => ({ command, args })),
    [
      { command: "pnpm", args: ["install", "--frozen-lockfile"] },
      { command: "go", args: ["preview/contracts/tools/cli.mjs", "run", "all"] },
    ],
  );
  const failed = f.run("preview-tool", { FAIL_COMMAND: "pnpm" }, overrides);
  assert.notEqual(failed.status, 0);
  assert.deepEqual(
    failed.commands.map(({ command }) => command),
    ["pnpm"],
  );
});

test("Preview startup reuses TLS files and generates missing files before starting services", (t) => {
  const f = fixture(t);
  const mkcert = join(f.dir, "bin", "mkcert");
  const caRoot = join(f.dir, "ca-root");
  mkdirSync(caRoot);
  writeFileSync(join(caRoot, "rootCA.pem"), "public CA");
  writeFileSync(
    mkcert,
    `#!${process.execPath}
const fs = require("node:fs");
const args = process.argv.slice(2);
fs.appendFileSync(process.env.COMMAND_LOG, JSON.stringify({ command: "mkcert", args }) + "\\n");
if (args[0] === "-CAROOT") console.log(${JSON.stringify(caRoot)});
if (args[0] === "-ecdsa") {
  fs.writeFileSync(args[args.indexOf("-cert-file") + 1], "certificate");
  fs.writeFileSync(args[args.indexOf("-key-file") + 1], "private key");
}
`,
    { mode: 0o755 },
  );
  const overrides = [
    "NODE=stub-go",
    `MKCERT=${mkcert}`,
    "-o",
    "docker-build",
    "-o",
    "preview-images",
  ];
  const existing = f.run("start-preview", {}, overrides);
  assert.equal(existing.status, 0, existing.stdout + existing.stderr);
  const calls = existing.commands;
  const index = (script) =>
    calls.findIndex(({ args }) => args[0] === `preview/scripts/${script}.mjs`);
  const up = calls.findIndex(({ command, args }) => command === "compose" && args.includes("up"));
  assert.ok(index("env") >= 0 && index("env") < index("network"));
  assert.equal(calls[index("network")].args[1], "prepare");
  assert.ok(index("network") < up && up < index("ready") && index("ready") < index("verify"));
  assert.equal(
    existing.commands.some(({ command }) => command === "mkcert"),
    false,
  );
  for (const file of ["gateway.crt", "gateway.key", "rootCA.pem"]) {
    rmSync(join(f.dir, ".local/preview-tls", file));
    const generated = f.run("start-preview", {}, overrides);
    assert.equal(generated.status, 0, generated.stdout + generated.stderr);
    assert.ok(existsSync(join(f.dir, ".local/preview-tls", file)));
    const installed = generated.commands.findIndex(
      ({ command, args }) => command === "mkcert" && args[0] === "-install",
    );
    const started = generated.commands.findIndex(({ command }) => command === "compose");
    assert.ok(installed >= 0 && started > installed);
  }
  rmSync(join(f.dir, ".local/preview-tls/gateway.crt"));
  rmSync(mkcert);
  const failed = f.run("start-preview", {}, overrides);
  assert.notEqual(failed.status, 0);
  assert.equal(
    failed.commands.some(({ command }) => command === "compose"),
    false,
  );
});

test("Preview image preparation preserves a prebuilt application and fails before side effects when missing", (t) => {
  const f = fixture(t);
  const prepared = f.run("preview-images-prebuilt");
  assert.equal(prepared.status, 0, prepared.stdout + prepared.stderr);
  assert.deepEqual(prepared.commands[0].args, ["image", "inspect", "etherview:local"]);
  const builds = prepared.commands.filter((command) => command.command === "buildx");
  assert.equal(builds.length, 1);
  assert.ok(builds[0].args.includes("tools/genesis-verify/Dockerfile"));
  assert.ok(!builds[0].args.includes("production"));
  const pull = prepared.commands.find((command) => command.command === "compose");
  assert.ok(pull.args.includes("pull"));
  assert.ok(pull.args.includes("bundler"));
  assert.ok(!pull.args.includes("genesis-verify"));
  const ordinary = f.run("preview-images");
  assert.equal(ordinary.status, 0, ordinary.stdout + ordinary.stderr);
  assert.ok(ordinary.commands[0].args.includes("production"));
  assert.deepEqual(ordinary.commands.slice(1), prepared.commands);

  const generator = prepared.commands.at(-1).args[2];
  assert.match(generator, /^etherview-preview-ethgen:[0-9a-f]{40}$/);
  const uncached = f.run("preview-images-prebuilt", { MISSING_IMAGE: generator });
  assert.equal(uncached.status, 0, uncached.stdout + uncached.stderr);
  assert.deepEqual(uncached.commands.at(-1), {
    command: "buildx",
    args: [
      "build",
      "--load",
      "-t",
      generator,
      `https://github.com/islishude/eth-genesis-generator.git#${generator.split(":")[1]}`,
    ],
  });

  const missingFixture = fixture(t);
  const missing = missingFixture.run("preview-images-prebuilt", {
    MISSING_IMAGE: "etherview:local",
  });
  assert.notEqual(missing.status, 0);
  assert.deepEqual(missing.commands, [prepared.commands[0]]);
  assert.ok(!existsSync(join(missingFixture.dir, ".local/preview.env")));
  for (const command of ["buildx", "compose"]) {
    const failed = f.run("preview-images-prebuilt", { FAIL_COMMAND: command });
    assert.notEqual(failed.status, 0);
    assert.equal(failed.commands.at(-1).command, command);
  }
});

test("ordinary runtime and Preview targets prepare images before acceptance", (t) => {
  const f = fixture(t);
  for (const target of ["test-runtime-e2e", "test-preview-consensus"]) {
    const result = f.run(target);
    assert.equal(result.status, 0, result.stdout + result.stderr);
    const build = result.commands.find(
      ({ command, args }) => command === "buildx" && args.includes("production"),
    );
    assert.ok(build, target);
    assert.equal(result.commands.at(-1).command, "go", target);
  }
});

test("prebuilt acceptance targets run the selected suite without rebuilding and propagate failure", (t) => {
  const f = fixture(t);
  for (const [suite, selector] of [
    ["schema-e2e", "./e2e/cmd/testschemae2e"],
    ["runtime-e2e", "./e2e/runtime"],
    ["preview-contracts", "^TestPreviewContracts$"],
    ["preview-metadata", "TestPreviewLocalNFTMetadata"],
    ["preview-x402", "^TestPreviewX402$"],
    ["preview-consensus", "^TestPreviewConsensus$"],
    ["preview-consensus-full", "^TestPreviewConsensusFull$"],
    ["preview-tools-e2e", "^TestPreviewTools$"],
    ["preview-tools-e2e-full", "^TestPreviewToolsFull$"],
  ]) {
    const result = f.run(`test-${suite}-prebuilt`, { FAIL_COMMAND: "go" });
    assert.notEqual(result.status, 0, suite);
    const call = result.commands.at(-1);
    assert.equal(call.command, "go", suite);
    if (suite.startsWith("preview-")) {
      assert.equal(call.args[call.args.indexOf("-run") + 1], selector, suite);
    } else {
      assert.ok(call.args.includes(selector), suite);
    }
    if (suite === "runtime-e2e") assert.ok(call.args.includes("./e2e/x402local"), suite);
    assert.equal(call.toolsFull, suite === "preview-tools-e2e-full" ? "1" : undefined, suite);
    assert.equal(call.consensusFull, suite === "preview-consensus-full" ? "1" : undefined, suite);
    assert.ok(
      result.commands
        .slice(0, -1)
        .every(
          ({ command, args }) =>
            command === "docker" && args[0] === "image" && args[1] === "inspect",
        ),
      suite,
    );
    assert.ok(
      result.commands.some(({ args }) => args.includes("etherview:local")),
      suite,
    );
    assert.equal(existsSync(join(f.dir, ".local/preview.env")), false, suite);
  }
});

test("Preview prerequisites stop before acceptance when an image or certificate is missing", (t) => {
  const f = fixture(t);
  const target = "test-preview-consensus-prebuilt";
  for (const missing of [
    "etherview:local",
    previewGatewayImage,
    previewHelperImage,
    previewVerifierImage,
    generatorImage,
  ]) {
    const result = f.run(target, { MISSING_IMAGE: missing });
    assert.notEqual(result.status, 0);
    assert.ok(result.commands.every(({ command }) => command === "docker"));
    assert.deepEqual(result.commands.at(-1).args, ["image", "inspect", missing]);
  }
  rmSync(join(f.dir, ".local/preview-tls/gateway.key"));
  const result = f.run(target);
  assert.notEqual(result.status, 0);
  assert.deepEqual(result.commands, []);
});

test("gateway acceptance pulls and tests the Compose image or an explicit override", (t) => {
  const f = fixture(t);
  const target = "test-preview-gateway";
  const composeImage = "compose-gateway:test";
  const withoutOverride = ["PREVIEW_GATEWAY_IMAGE="];
  const resolved = f.run(target, { COMPOSE_GATEWAY_IMAGE: composeImage }, withoutOverride);
  assert.equal(resolved.status, 0, resolved.stdout + resolved.stderr);
  assert.deepEqual(resolved.commands[0].args, [
    "-f",
    "preview/compose/compose.gateway.yaml",
    "config",
    "--images",
    "preview-gateway",
  ]);
  assert.deepEqual(resolved.commands[1].args, ["pull", composeImage]);
  assert.equal(resolved.commands[2].gatewayImage, composeImage);

  const explicit = f.run(target);
  assert.equal(explicit.status, 0, explicit.stdout + explicit.stderr);
  assert.deepEqual(
    explicit.commands.map(({ command }) => command),
    ["docker", "go"],
  );
  assert.deepEqual(explicit.commands[0].args, ["pull", previewGatewayImage]);
  assert.equal(explicit.commands[1].gatewayImage, previewGatewayImage);

  const failed = f.run(target, { FAIL_COMMAND: "compose" }, withoutOverride);
  assert.notEqual(failed.status, 0);
  assert.deepEqual(
    failed.commands.map(({ command }) => command),
    ["compose"],
  );
});

for (const suite of ["hardhat3", "foundry", "vyper"]) {
  const target = `test-${suite}-e2e`;
  const client = suite !== "vyper";
  const clientImage = `etherview-${suite}:local`;
  test(`${target}: build and offline compilation precede tests; prebuilt never builds`, (t) => {
    const f = fixture(t);
    const prebuilt = f.run(`${target}-prebuilt`);
    assert.equal(prebuilt.status, 0, prebuilt.stdout + prebuilt.stderr);
    assert.deepEqual(
      prebuilt.commands.map((c) => c.command),
      client ? ["docker", "docker", "docker", "docker", "go"] : ["docker", "go"],
    );
    if (client) {
      assert.deepEqual(prebuilt.commands[0].args, ["image", "inspect", clientImage]);
      assert.deepEqual(prebuilt.commands[1].args.slice(0, 5), [
        "run",
        "--rm",
        "--network",
        "none",
        clientImage,
      ]);
      assert.deepEqual(prebuilt.commands[2].args, ["image", "inspect", "etherview:local"]);
      assert.deepEqual(prebuilt.commands[3].args, ["image", "inspect", clientImage]);
    }
    const ordinary = f.run(target);
    assert.equal(ordinary.status, 0, ordinary.stdout + ordinary.stderr);
    assert.deepEqual(ordinary.commands.slice(-prebuilt.commands.length), prebuilt.commands);
    const builds = ordinary.commands.slice(0, -prebuilt.commands.length);
    assert.deepEqual(
      builds.map((c) => c.command),
      client ? ["buildx", "buildx"] : ["buildx"],
    );
    assert(builds[0].args.includes("production"));
    if (client) assert(builds[1].args.includes(clientImage));
  });

  test(`${target}: missing images, failed builds, offline compilation and tests fail closed`, (t) => {
    const f = fixture(t);
    for (const missing of client ? ["etherview:local", clientImage] : ["etherview:local"]) {
      const result = f.run(`${target}-prebuilt`, { MISSING_IMAGE: missing });
      assert.notEqual(result.status, 0);
      assert(!result.commands.some((c) => ["go", "buildx", "compose"].includes(c.command)));
    }
    const buildFailure = f.run(target, { FAIL_COMMAND: "buildx" });
    assert.notEqual(buildFailure.status, 0);
    assert.deepEqual(
      buildFailure.commands.map((c) => c.command),
      ["buildx"],
    );
    for (const entry of [target, `${target}-prebuilt`]) {
      const failedTest = f.run(entry, { FAIL_COMMAND: "go" });
      assert.notEqual(failedTest.status, 0);
      assert.equal(failedTest.commands.at(-1).command, "go");
    }
    if (client) {
      const offlineFailure = f.run(`${target}-prebuilt`, { FAIL_OFFLINE: "1" });
      assert.notEqual(offlineFailure.status, 0);
      assert.deepEqual(
        offlineFailure.commands.map((c) => c.args[0]),
        ["image", "run"],
      );
    }
  });

  if (suite !== "foundry")
    test(`${target}: invalid verification parallelism stops before Go tests`, (t) => {
      const result = fixture(t).run(`${target}-prebuilt`, {}, ["VERIFICATION_PARALLEL=3"]);
      assert.notEqual(result.status, 0);
      assert(!result.commands.some((c) => c.command === "go"));
    });
}

const makefile = resolve(import.meta.dirname, "../../Makefile");

for (const change of ["none", "added", "removed", "modified"]) {
  test(`generate-check recursively detects ${change} generated files`, (t) => {
    const root = mkdtempSync(join(tmpdir(), "etherview-generation-"));
    t.after(() => rmSync(root, { recursive: true, force: true }));
    const generated = join(root, "generated");
    mkdirSync(join(generated, "client"), { recursive: true });
    writeFileSync(join(generated, "client/index.ts"), "export {};\n");
    cpSync(generated, join(root, "expected"), { recursive: true });
    if (change === "added") writeFileSync(join(generated, "stale.ts"), "export {};\n");
    if (change === "removed") rmSync(join(generated, "client/index.ts"));
    if (change === "modified")
      writeFileSync(join(generated, "client/index.ts"), "export const drift = true;\n");
    const generator = join(root, "generate.mjs");
    writeFileSync(
      generator,
      `import { cpSync, rmSync } from "node:fs";
rmSync("generated", { recursive: true, force: true });
cpSync("expected", "generated", { recursive: true });
`,
    );
    // Use the real snapshot/recursive-diff recipe, replacing only its generator.
    const result = spawnSync(
      "make",
      [
        "-f",
        makefile,
        "generate-check",
        "GENERATED_PATHS=generated",
        `MAKE=${process.execPath} ${generator}`,
      ],
      { cwd: root, encoding: "utf8" },
    );
    const output = result.stdout + result.stderr;
    if (change === "none") assert.equal(result.status, 0, output);
    else assert.notEqual(result.status, 0, output);
  });
}

test("recreate-preview checks the existing network before touching services", (t) => {
  const services = ["execution", "api"];
  const result = fixture(t).run("recreate-preview", {}, [
    "NODE=stub-go",
    "-o",
    "docker-build",
    `PREVIEW_RUNTIME_SERVICES=${services.join(" ")}`,
  ]);
  assert.equal(result.status, 0, result.stdout + result.stderr);
  const network = result.commands.filter(({ args }) => args[0] === "preview/scripts/network.mjs");
  assert.deepEqual(
    network.map(({ args }) => args[1]),
    ["check"],
  );
  const compose = result.commands.findIndex(({ command }) => command === "compose");
  const env = result.commands.findIndex(({ args }) => args[0] === "preview/scripts/env.mjs");
  assert.ok(env >= 0 && env < result.commands.indexOf(network[0]));
  assert.ok(compose > result.commands.indexOf(network[0]));
  const up = result.commands.findIndex(
    ({ command, args }) => command === "compose" && args.includes("up"),
  );
  const ready = result.commands.findIndex(({ args }) => args[0] === "preview/scripts/ready.mjs");
  const remove = result.commands.findIndex(
    ({ command, args }) => command === "compose" && args.includes("rm"),
  );
  assert.ok(remove >= compose && up > remove && ready > up);
  for (const service of services) {
    assert.ok(result.commands[remove].args.includes(service), service);
    assert.ok(result.commands[up].args.includes(service), service);
  }
  assert.ok(
    !result.commands.some(
      ({ args }) => args.includes("preview/scripts/verify.mjs") || args.includes("genesis-verify"),
    ),
  );
});
