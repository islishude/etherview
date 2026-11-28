import assert from "node:assert/strict";
import { execFileSync, spawnSync } from "node:child_process";
import { mkdtempSync, mkdirSync, writeFileSync, readFileSync, rmSync, existsSync } from "node:fs";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import test from "node:test";

import { load } from "js-yaml";

const root = resolve(import.meta.dirname, "../..");

test("toolchain versions accept compatible upgrades and reject invalid or unavailable tools", () =>
  sandbox(({ dir, env }) => {
    const checker = join(root, ".github/scripts/toolchain-check.sh");
    const source = readFileSync(checker, "utf8");
    const minimums = ["GO", "NODE", "PNPM"].map(
      (tool) => source.match(new RegExp(`^MINIMUM_${tool}="([^"]+)"`, "m"))[1],
    );
    const run = (versions, failure = "") => {
      const overrides = {};
      for (const [index, tool] of ["GO", "NODE", "PNPM"].entries()) {
        const executable = join(dir, tool);
        overrides[tool] = failure === `missing-${tool}` ? `${executable}-missing` : executable;
        writeFileSync(
          executable,
          `#!${process.execPath}\n${failure === tool ? "process.exit(9)" : `console.log(${JSON.stringify(versions[index])})`};\n`,
          { mode: 0o700 },
        );
      }
      return spawnSync("bash", [checker], {
        env: { ...env, ...overrides },
        encoding: "utf8",
      });
    };
    assert.equal(run(minimums).status, 0);
    for (const [index, label] of ["Go", "Node", "pnpm"].entries()) {
      const [, prefix, numeric] = minimums[index].match(/^(go|v)?([0-9.]+)$/);
      const parts = numeric.split(".").map(Number);
      for (const component of [0, 1, 2]) {
        const newer = parts.map((value, i) =>
          i < component ? value : i === component ? value + 1 : 0,
        );
        const versions = [...minimums];
        versions[index] = (prefix ?? "") + newer.join(".");
        const result = run(versions);
        if (label === "pnpm" && component === 0) {
          assert.notEqual(result.status, 0);
          assert.match(result.stdout, /must use major/);
        } else {
          assert.equal(result.status, 0, result.stdout + result.stderr);
        }
      }
      for (const [version, message] of [
        [(prefix ?? "") + "0.0.0", /below minimum/],
        ...parts.flatMap((value, component) =>
          value === 0
            ? []
            : [
                [
                  (prefix ?? "") +
                    parts
                      .map((part, i) => (i < component ? part : i === component ? part - 1 : 999))
                      .join("."),
                  /below minimum/,
                ],
              ],
        ),
        [minimums[index] + "-rc.1", /unsupported .* version format/],
        ["latest", /unsupported .* version format/],
        [(prefix ?? "") + "0" + numeric, /unsupported .* version format/],
      ]) {
        const versions = [...minimums];
        versions[index] = version;
        const result = run(versions);
        assert.notEqual(result.status, 0, `${label}: ${version}`);
        assert.match(result.stdout, message);
      }
      const tool = ["GO", "NODE", "PNPM"][index];
      for (const [failure, message] of [
        [tool, `failed to read current ${label} version`],
        [`missing-${tool}`, `${label} executable not found`],
      ]) {
        const result = run(minimums, failure);
        assert.notEqual(result.status, 0);
        assert.ok(result.stdout.includes(message), result.stdout);
      }
    }
  }));

test("Docker dependency caches do not hide the installed pnpm runtime", () => {
  for (const path of ["Dockerfile", "e2e/hardhat3/Dockerfile"]) {
    const source = readFileSync(join(root, path), "utf8").replace(/\\\n/g, " ");
    const home = source.match(/^ENV PNPM_HOME=(\S+)$/m)[1];
    const installs = source
      .split("\n")
      .filter((line) => line.startsWith("RUN --mount=") && line.includes("pnpm "));
    assert.ok(installs.length > 0, path);
    for (const line of installs) {
      const target = line.match(/target=([^\s,]+)/)[1];
      assert.ok(
        target !== home && !target.startsWith(`${home}/`),
        `${path}: cache hides pnpm runtime`,
      );
      assert.ok(
        line.includes(`--store-dir=${target}`),
        `${path}: store must use the mounted cache`,
      );
    }
  }
});

function sandbox(fn) {
  const dir = mkdtempSync(join(tmpdir(), "workflow scripts "));
  const bin = join(dir, "bin"),
    log = join(dir, "commands.jsonl");
  mkdirSync(bin);
  const env = {
    ...process.env,
    PATH: `${bin}:${process.env.PATH}`,
    RUNNER_TEMP: dir,
    COMMAND_LOG: log,
  };
  const fake = (name) =>
    writeFileSync(
      join(bin, name),
      `#!${process.execPath}
import {appendFileSync} from 'node:fs';
appendFileSync(process.env.COMMAND_LOG, JSON.stringify({command:${JSON.stringify(name)},args:process.argv.slice(2)})+'\\n');
if (${JSON.stringify(name)} === process.env.FAIL_COMMAND) process.exit(9);
if (${JSON.stringify(name)} === 'node' && process.argv.includes('--inspect')) console.log('create');
`,
      { mode: 0o755 },
    );
  const run = (script, args = [], extra = {}) =>
    spawnSync("bash", [join(root, ".github/scripts", script), ...args], {
      cwd: root,
      env: { ...env, ...extra },
      encoding: "utf8",
    });
  const commands = () =>
    existsSync(log) ? readFileSync(log, "utf8").trim().split("\n").map(JSON.parse) : [];
  try {
    fn({ dir, env, fake, run, commands });
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
}

test("image metadata uses exact release tag or commit and appends Actions outputs", () =>
  sandbox(({ dir, env }) => {
    const git = (...args) => execFileSync("git", args, { cwd: dir, encoding: "utf8" }).trim();
    git("init", "-q");
    git(
      "-c",
      "user.name=Test",
      "-c",
      "user.email=test@localhost",
      "-c",
      "commit.gpgsign=false",
      "-c",
      "core.hooksPath=/dev/null",
      "commit",
      "--allow-empty",
      "-qm",
      "test",
    );
    const sha = git("rev-parse", "HEAD"),
      output = join(dir, "output");
    for (const tagged of [false, true]) {
      if (tagged) git("tag", "v1.2.3");
      writeFileSync(output, "existing=value\n");
      execFileSync("bash", [join(root, ".github/scripts/docker-image-metadata.sh")], {
        cwd: dir,
        env: { ...env, GITHUB_SHA: sha, GITHUB_OUTPUT: output },
      });
      assert.equal(
        readFileSync(output, "utf8"),
        `existing=value\nversion=${tagged ? "v1.2.3" : git("rev-parse", "--short", sha)}\nrevision=${sha}\ncreated=${git("show", "-s", "--format=%cI", sha)}\n`,
      );
    }
  }));

test("digest export accepts exact hashes and rejects malformed artifacts", () =>
  sandbox(({ dir, run }) => {
    assert.notEqual(
      run("docker-export-digest.sh", [], { IMAGE_DIGEST: "sha256:../../bad" }).status,
      0,
    );
    assert(!existsSync(join(dir, "digests")));
    for (const digest of ["a".repeat(64), "b".repeat(64)]) {
      assert.equal(
        run("docker-export-digest.sh", [], { IMAGE_DIGEST: `sha256:${digest}` }).status,
        0,
      );
      assert(existsSync(join(dir, "digests", digest)));
    }
  }));

test("Vyper PR wrapper retains manual flag and paths with spaces", () =>
  sandbox(({ dir, fake, run, commands }) => {
    fake("node");
    const output = join(dir, "output"),
      env = { VERSION: "1.2.3", GITHUB_OUTPUT: output, MANUAL: "true" };
    assert.equal(run("vyper-update-pr.sh", ["inspect"], env).status, 0);
    assert.equal(readFileSync(output, "utf8"), "action=create\n");
    assert.equal(run("vyper-update-pr.sh", ["publish"], env).status, 0);
    assert.deepEqual(commands().at(-1).args, [
      "compiler/vyper/update-pr.mjs",
      "--artifact",
      join(dir, "vyper-update"),
      "--version",
      "1.2.3",
      "--manual",
    ]);
    assert.equal(run("vyper-update-pr.sh", ["inspect"], { ...env, MANUAL: "false" }).status, 0);
    assert(!commands().at(-1).args.includes("--manual"));
    const before = readFileSync(output, "utf8");
    assert.notEqual(
      run("vyper-update-pr.sh", ["inspect"], { ...env, FAIL_COMMAND: "node" }).status,
      0,
    );
    assert.equal(readFileSync(output, "utf8"), before);
  }));

test("production image handoff checks revision, architecture, identity and failures", () => {
  for (const architecture of ["amd64", "arm64"])
    for (const mode of ["save", "load", "verify"]) {
      for (const failure of [
        "",
        "missing",
        "revision",
        "image-id",
        "architecture",
        "os",
        "inspect",
        ...(mode === "load" ? ["archive"] : []),
        ...(mode === "verify" ? [] : [mode]),
      ]) {
        if (mode === "save" && ["missing", "revision", "image-id"].includes(failure)) continue;
        sandbox(({ dir, env, commands }) => {
          const bundle = join(dir, "bundle");
          mkdirSync(bundle);
          const imageID = `sha256:${"a".repeat(64)}`,
            revision = "c".repeat(40);
          const metadata = {
            schema: "etherview-production-image-v1",
            revision: failure === "revision" ? "d".repeat(40) : revision,
            architecture,
            image_id: imageID,
          };
          if (mode !== "save" && failure !== "missing")
            writeFileSync(join(bundle, "identity.json"), JSON.stringify(metadata));
          const archive = join(bundle, "production-image.tar");
          if (mode === "load" && failure !== "archive") writeFileSync(archive, "archive");
          writeFileSync(join(bundle, "retained-evidence.json"), "retained");
          const identity = [
            {
              Id: failure === "image-id" ? `sha256:${"b".repeat(64)}` : imageID,
              Architecture: failure === "architecture" ? "wrong" : architecture,
              Os: failure === "os" ? "windows" : "linux",
            },
          ];
          writeFileSync(
            join(dir, "bin/docker"),
            `#!${process.execPath}
import {appendFileSync,writeFileSync,readFileSync} from 'node:fs';
const args=process.argv.slice(2);
appendFileSync(process.env.COMMAND_LOG,JSON.stringify({command:'docker',args})+'\\n');
if(args[1]===${JSON.stringify(failure)}) process.exit(9);
if(args[1]==='inspect') console.log(${JSON.stringify(JSON.stringify(identity))});
if(args[1]==='save') writeFileSync(args[3],'archive');
if(args[1]==='load') readFileSync(args[3]);
`,
            { mode: 0o755 },
          );
          const result = spawnSync(
            process.execPath,
            [join(root, ".github/scripts/production-image-bundle.mjs"), mode, bundle, architecture],
            {
              cwd: dir,
              env: { ...env, GITHUB_SHA: revision, GITHUB_OUTPUT: join(dir, "output") },
              encoding: "utf8",
            },
          );
          const label = `${architecture}/${mode}/${failure || "success"}`;
          assert.equal(readFileSync(join(bundle, "retained-evidence.json"), "utf8"), "retained");
          if (mode === "load")
            assert.equal(existsSync(archive), !!failure && failure !== "archive", label);
          if (!failure) {
            assert.equal(result.status, 0, `${label}: ${result.stderr}`);
            assert.deepEqual(JSON.parse(readFileSync(join(bundle, "identity.json"))), metadata);
            if (mode === "save")
              assert.equal(
                readFileSync(join(dir, "output"), "utf8"),
                `identity=${JSON.stringify(metadata)}\n`,
              );
            else assert(!existsSync(join(dir, "output")));
            assert.deepEqual(
              commands().map((c) => c.args[1]),
              mode === "save"
                ? ["inspect", "save"]
                : mode === "load"
                  ? ["load", "inspect"]
                  : ["inspect"],
            );
          } else {
            assert.notEqual(result.status, 0, label);
            if (mode === "save") assert(!existsSync(join(bundle, "identity.json")), label);
            if (["missing", "revision"].includes(failure))
              assert.equal(commands().length, 0, label);
            if (mode === "load" && failure === "load") assert.equal(commands().length, 1, label);
          }
        });
      }
    }
});

// Run acceptance step bodies with the runner's fail-fast shell and disposable
// stand-ins. A mentioned command only counts if it runs and its failure escapes.
function checkStepCommand(step, command, dir, inheritedEnv = {}) {
  const script = `
    record() { printf '%s\\n' "$*" >> "$LOG"; [[ "$*" != "$FAIL" ]]; }
    make() { [[ "$IMAGE" == "etherview:local" && "$GO" == go && -z "$MAKEFLAGS" ]] && record "make $*"; }
    node() { record "node $*"; }
    mkdir() { :; }
    ${step.run}
  `;
  const log = join(dir, "calls");
  function run(fail) {
    writeFileSync(log, "");
    return spawnSync("/bin/bash", ["-e", "-c", script], {
      cwd: dir,
      env: {
        GO: "go",
        IMAGE: "etherview:local",
        ...inheritedEnv,
        ...step.env,
        PATH: dir,
        TMPDIR: dir,
        LOG: log,
        FAIL: fail,
      },
      encoding: "utf8",
    });
  }
  const success = run("");
  assert.equal(success.status, 0, success.stderr);
  const calls = readFileSync(log, "utf8").trim().split("\n");
  assert.ok(calls.includes(command), `Skipped Preview command: ${command}`);
  assert.equal(run(command).status, 1, `Ignored failure: ${command}`);
  return calls;
}

test("required Preview suites use the production artifact and propagate failures", (t) => {
  const dir = mkdtempSync(join(tmpdir(), "preview-acceptance-"));
  t.after(() => rmSync(dir, { recursive: true, force: true }));
  const yaml = (path) => load(readFileSync(join(root, path), "utf8"));
  const required = (step) => step && step.if === undefined && !step["continue-on-error"];
  const caller = Object.values(yaml(".github/workflows/ci.yml").jobs).find(
    (job) => job.uses === "./.github/workflows/ci-runtime.yml",
  );
  assert.ok(required(caller));
  assert.equal(
    caller.with["image-artifact-id"],
    "${{ needs.production-image-amd64.outputs.artifact-id }}",
  );
  const artifact = "${{ inputs.image-artifact-id }}";
  const steps = yaml(".github/actions/setup-preview/action.yml").runs.steps;
  const loader = steps.findIndex(
    (step) => step.uses === "./.github/actions/load-production-image" && required(step),
  );
  assert.ok(loader >= 0);
  assert.equal(steps[loader].with["image-artifact-id"], artifact);
  assert.equal(steps[loader].with.arch, "amd64");
  const verification = steps
    .slice(loader + 1)
    .find((step) => required(step) && step.run?.includes("production-image-bundle.mjs"));
  assert.ok(verification, "Missing image verification after loading");
  const verify =
    "node .github/scripts/production-image-bundle.mjs verify .local/production-image amd64";
  const calls = checkStepCommand(verification, verify, dir);
  const prepare = steps.findIndex(
    (step) => required(step) && step.run?.includes("make preview-images-prebuilt"),
  );
  assert.ok(prepare > loader && prepare <= steps.indexOf(verification));
  const preparation = checkStepCommand(steps[prepare], "make preview-images-prebuilt", dir);
  if (steps[prepare] === verification)
    assert.ok(preparation.indexOf("make preview-images-prebuilt") < calls.indexOf(verify));

  const workflow = yaml(".github/workflows/ci-runtime.yml");
  const jobs = Object.values(workflow.jobs);
  for (const command of [
    "make preview-contracts-check",
    "node preview/contracts/upstream.mjs --check",
    "make test-preview-gateway",
    "make test-preview-x402-prebuilt",
    "make test-preview-tools-e2e-prebuilt",
    "make test-preview-consensus-prebuilt",
    "make test-preview-metadata-prebuilt",
    "make test-preview-contracts-prebuilt",
  ]) {
    const job = jobs.find(
      (job) => required(job) && job.steps.some((step) => step.run?.includes(command)),
    );
    assert.ok(job, `Missing required Preview acceptance: ${command}`);
    const setup = job.steps.findIndex(
      (step) =>
        required(step) &&
        step.uses === "./.github/actions/setup-preview" &&
        step.with?.["image-artifact-id"] === artifact,
    );
    assert.ok(setup >= 0, command);
    const step = job.steps.slice(setup + 1).find((step) => step.run?.includes(command));
    assert.ok(step && !step["continue-on-error"], command);
    // Shared smoke jobs keep running independent suites after a previous failure.
    const shared =
      job.steps.filter((step) =>
        /make (test-preview-|preview-contracts-check)/.test(step.run ?? ""),
      ).length > 1;
    if (shared || step.if !== undefined) {
      assert.ok(job.steps[setup].id, command);
      assert.equal(
        String(step.if)
          .replace(/\s/g, "")
          .replace(/^\$\{\{|\}\}$/g, ""),
        `!cancelled()&&steps.${job.steps[setup].id}.outcome=='success'`,
        command,
      );
    }
    checkStepCommand(step, command, dir, { ...workflow.env, ...job.env });
  }
});

test("only the publication job can write dependency updates", () => {
  const workflow = load(
    readFileSync(join(root, ".github/workflows/dependency-updates.yml"), "utf8"),
  );
  assert.ok(Object.hasOwn(workflow.jobs, "publish"));
  const events = workflow.on;
  assert.ok(
    !(
      typeof events === "string" ? [events] : Array.isArray(events) ? events : Object.keys(events)
    ).includes("pull_request_target"),
  );
  for (const [name, job] of Object.entries(workflow.jobs)) {
    const permissions = job.permissions ?? workflow.permissions;
    assert.ok(permissions, `${name} must declare or inherit explicit permissions`);
    for (const scope of ["contents", "pull-requests"]) {
      assert.equal(
        permissions === "write-all" || permissions?.[scope] === "write",
        name === "publish",
        `${name} ${scope}`,
      );
    }
  }
});
