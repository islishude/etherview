import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import test from "node:test";

import { runCompose } from "./compose.mjs";

const root = path.resolve(import.meta.dirname, "../..");

function render(args, overrides = {}, envFile = "/dev/null") {
  const env = { ...process.env, ...overrides };
  for (const key of ["COMPOSE_FILE", "COMPOSE_PROFILES", "COMPOSE_PROJECT_NAME"]) delete env[key];
  if (!Object.hasOwn(overrides, "ETHERVIEW_CONFIG_FILE")) delete env.ETHERVIEW_CONFIG_FILE;
  return JSON.parse(
    runCompose(["--env-file", envFile, ...args, "config", "--format", "json"], { env }),
  );
}

function assertApplicationPaths(service, config) {
  assert.equal(service.build.context, root, "build from the repository root");
  const mounts = service.volumes.filter((mount) => mount.target === "/etc/etherview/config.yaml");
  assert.equal(mounts.length, 1);
  assert.equal(mounts[0].source, path.join(root, config));
  assert.equal(mounts[0].read_only, true);
}

test("deadlock-gated databases keep health probes in the maintenance database", () => {
  for (const files of [
    ["e2e/integration/compose.yaml"],
    ["deploy/compose.yaml", "e2e/runtime/compose.yaml"],
  ]) {
    const config = render(["--project-directory", root, ...files.flatMap((file) => ["-f", file])]);
    const postgres = config.services.postgres;
    assert.notEqual(postgres.environment.POSTGRES_DB, "postgres");
    assert.deepEqual(postgres.healthcheck.test, [
      "CMD-SHELL",
      "pg_isready -U etherview -d postgres",
    ]);
  }
});

test("push private keys reach only the sending role in deployment", (t) => {
  const directory = fs.mkdtempSync(path.join(os.tmpdir(), "etherview-push-compose-"));
  t.after(() => fs.rmSync(directory, { recursive: true, force: true }));
  const file = path.join(directory, "push.env");
  fs.writeFileSync(
    file,
    "ETHERVIEW_PUSH_ENABLED=true\nETHERVIEW_PUSH_PUBLIC_KEY=public-fixture\n" +
      "ETHERVIEW_PUSH_CONTACT=mailto:operator@example.com\n" +
      "ETHERVIEW_PUSH_PRIVATE_KEY=private-fixture\nETHERVIEW_PUSH_PRIVATE_KEY_FILE=/run/push-key\n" +
      "ETHERVIEW_PUSH_UNSAFE_ALLOW_PRIVATE_NETWORKS=true\n",
  );
  for (const args of [
    ...["monolith", "distributed"].map((mode) => [
      "--project-directory",
      root,
      "-f",
      "deploy/compose.yaml",
      "--profile",
      mode,
    ]),
  ]) {
    // Clear the host's push overrides so this proves loading from one env file.
    const config = render(
      args,
      Object.fromEntries(
        Object.keys(process.env)
          .filter((key) => key.startsWith("ETHERVIEW_PUSH_"))
          .map((key) => [key, undefined]),
      ),
      file,
    );
    for (const [role, service] of Object.entries(config.services)) {
      const sender = role === "etherview" || role === "maintenance";
      assert.equal(
        service.environment?.ETHERVIEW_PUSH_UNSAFE_ALLOW_PRIVATE_NETWORKS,
        sender ? "true" : undefined,
        role,
      );
      assert.equal(
        service.environment?.ETHERVIEW_PUSH_PRIVATE_KEY,
        sender ? "private-fixture" : undefined,
        role,
      );
      assert.equal(
        service.environment?.ETHERVIEW_PUSH_PRIVATE_KEY_FILE,
        sender ? "/run/push-key" : undefined,
        role,
      );
      if (role === "api" || sender)
        assert.equal(service.environment.ETHERVIEW_PUSH_PUBLIC_KEY, "public-fixture");
    }
  }
});

test("deployment Compose passes branding only to the application build", () => {
  for (const args of [
    ["--project-directory", root, "-f", "deploy/compose.yaml", "--profile", "monolith"],
  ]) {
    for (const directory of ["", "branding/custom brand"]) {
      const config = render(args, { ETHERVIEW_WEB_BRANDING_DIR: directory });
      for (const service of Object.values(config.services)) {
        assert.equal(service.environment?.ETHERVIEW_WEB_BRANDING_DIR, undefined);
        if (service.build?.target === "production") {
          assert.equal(
            service.build.args.ETHERVIEW_WEB_BRANDING_DIR,
            directory || "web/branding/default",
          );
        }
      }
    }
  }
});

for (const mode of ["monolith", "distributed"]) {
  test(`deployment ${mode} retains root-relative paths and separate data`, () => {
    const args = ["--project-directory", root, "-f", "deploy/compose.yaml", "--profile", mode];
    const config = render(args);
    assert.equal(config.name, "etherview");
    const roles =
      mode === "monolith"
        ? ["etherview"]
        : ["api", "sync", "enrich", "trace", "metadata", "maintenance", "verification"];
    for (const role of [...roles, "migration"]) {
      assertApplicationPaths(config.services[role], "deploy/config.example.yaml");
    }
    for (const name of [
      "execution",
      "lighthouse",
      "validator",
      "ipfs",
      "preview-gateway",
      "archive-init",
    ]) {
      assert.equal(config.services[name], undefined);
    }
    for (const name of ["postgres-data", "compiler-cache"]) {
      assert.equal(config.volumes[name].name, `etherview_${name}`);
    }
    const override = render(args, { ETHERVIEW_CONFIG_FILE: "./custom/config.yaml" });
    assertApplicationPaths(override.services[roles[0]], "custom/config.yaml");
  });
}

test("deployment overlays keep repository-root build contexts and mounts", () => {
  const config = render(
    [
      "--project-directory",
      root,
      "-f",
      "deploy/compose.yaml",
      "-f",
      "e2e/runtime/compose.yaml",
      "--profile",
      "distributed",
    ],
    { ANVIL_ARGS: "" },
  );
  assertApplicationPaths(config.services.api, "deploy/config.example.yaml");
  assert.ok(config.services["runtime-fixture"]);
  const connectionSetting = config.services.postgres.command.find((arg) =>
    arg.startsWith("max_connections="),
  );
  const maxConnections = Number(connectionSetting?.split("=")[1]);
  const applicationConfig = fs.readFileSync(path.join(root, "deploy/config.example.yaml"), "utf8");
  const writerConnections = Number(applicationConfig.match(/^  max_connections: (\d+)$/m)?.[1]);
  // Six doubled roles plus trace, with room for the test pool and probes.
  assert.ok(writerConnections > 0);
  assert.ok(maxConnections >= 13 * writerConnections + 40, "runtime replica connection budget");
});

for (const mode of ["monolith", "distributed"]) {
  for (const suite of ["runtime", "hardhat3", "vyper"]) {
    test(`${suite} ${mode} publishes only ephemeral loopback ports`, () => {
      const files = ["deploy/compose.yaml", "e2e/runtime/compose.yaml"];
      if (suite !== "runtime") files.push("e2e/runtime/verification.compose.yaml");
      if (suite === "hardhat3") files.push("e2e/hardhat3/compose.yaml");
      if (suite === "vyper") files.push("e2e/runtime/vyper.compose.yaml");
      const config = render(
        ["--project-directory", root, ...files.flatMap((file) => ["-f", file]), "--profile", mode],
        {
          ANVIL_ARGS: "",
          ETHERVIEW_PORT: "18080",
          ETHERVIEW_METRICS_PORT: "19090",
          ETHERVIEW_HARDHAT3_IMAGE: "etherview-hardhat3:local",
          ETHERVIEW_HARDHAT3_API_SERVICE: mode === "monolith" ? "etherview" : "api",
          ETHERVIEW_HARDHAT3_ARTIFACT_DIR: "/tmp/etherview-compose-port-regression",
        },
      );
      const owner = mode === "monolith" ? "etherview" : "api";
      assert.deepEqual(
        config.services[owner].ports.map((port) => port.target).sort(),
        [8080, 9090],
      );
      for (const [name, service] of Object.entries(config.services)) {
        for (const port of service.ports ?? []) {
          assert.equal(port.host_ip, "127.0.0.1", `${name}: mixed wildcard/loopback allocation`);
          assert.equal(port.published, "0", `${name}: fixed port cannot scale or run in parallel`);
        }
      }
    });
  }
}

for (const key of [
  "ETHERVIEW_BYTECODE_DB_UNSAFE_ALLOW_PRIVATE_NETWORKS",
  "ETHERVIEW_SOURCIFY_UNSAFE_ALLOW_PRIVATE_NETWORKS",
]) {
  test(`${key} reaches both deployment topologies`, () => {
    for (const value of [undefined, "false", "true"]) {
      for (const [args, owner] of [
        [
          ["--project-directory", root, "-f", "deploy/compose.yaml", "--profile", "monolith"],
          "etherview",
        ],
        [
          ["--project-directory", root, "-f", "deploy/compose.yaml", "--profile", "distributed"],
          "api",
        ],
      ]) {
        const config = render(args, { [key]: value });
        assert.equal(config.services[owner].environment[key], value ?? null);
      }
    }
  });
}

test("image navigation origins preserve defaults and reach API in every topology", () => {
  const key = "ETHERVIEW_METADATA_IMAGE_NAVIGATION_ALLOWED_ORIGINS";
  for (const value of [undefined, "", "https://ipfs.etherview.localhost,https://127.0.0.1:8443"]) {
    for (const [args, owner] of [
      [
        ["--project-directory", root, "-f", "deploy/compose.yaml", "--profile", "monolith"],
        "etherview",
      ],
      [
        ["--project-directory", root, "-f", "deploy/compose.yaml", "--profile", "distributed"],
        "api",
      ],
    ]) {
      const config = render(args, { [key]: value });
      assert.equal(config.services[owner].environment[key], value ?? null);
    }
  }
});

test("Preview unified env preserves role isolation, custom paths and host precedence", (t) => {
  const directory = fs.mkdtempSync(path.join(os.tmpdir(), "etherview-preview-env-"));
  t.after(() => fs.rmSync(directory, { recursive: true, force: true }));
  fs.copyFileSync(path.join(root, "compose.yaml"), path.join(directory, "compose.yaml"));
  fs.cpSync(path.join(root, "preview/compose"), path.join(directory, "preview/compose"), {
    recursive: true,
  });
  fs.mkdirSync(path.join(directory, ".local"));
  const fixture = {
    ETHERVIEW_TURNSTILE_ENABLED: "true",
    ETHERVIEW_TURNSTILE_SITE_KEY: "public-fixture",
    ETHERVIEW_TURNSTILE_SECRET_KEY: "private-fixture",
    ETHERVIEW_PUSH_PRIVATE_KEY: "push-private-fixture",
    UNRELATED_SECRET: "never-injected",
  };
  const env = { ...process.env, COMPOSE_DISABLE_ENV_FILE: "true" };
  for (const key of Object.keys(env)) {
    if (key.startsWith("COMPOSE_") && key !== "COMPOSE_DISABLE_ENV_FILE") delete env[key];
    if (key.startsWith("ETHERVIEW_TURNSTILE_") || key.startsWith("ETHERVIEW_PUSH_"))
      delete env[key];
  }
  const composeCommand = process.env.COMPOSE || ".github/scripts/compose.sh";
  const compose = fs.existsSync(path.resolve(root, composeCommand))
    ? path.resolve(root, composeCommand)
    : composeCommand;
  for (const file of [".local/preview.env", ".local/custom preview.env"]) {
    for (const present of [false, true]) {
      fs.writeFileSync(
        path.join(directory, file),
        present
          ? Object.entries(fixture)
              .map(([key, value]) => `${key}=${value}\n`)
              .join("")
          : "",
      );
      for (const hostOverride of [false, true]) {
        const selectedEnv = { ...env };
        if (hostOverride) selectedEnv.ETHERVIEW_TURNSTILE_SECRET_KEY = "host-secret";
        const direct = JSON.parse(
          runCompose(["--env-file", file, "-f", "compose.yaml", "config", "--format", "json"], {
            cwd: directory,
            env: selectedEnv,
          }),
        );
        // Render using the real lifecycle target's exported settings, without stopping services.
        const made = spawnSync(
          "make",
          [
            "--no-print-directory",
            "-f",
            path.join(root, "Makefile"),
            "-f",
            "-",
            "stop-preview",
            `COMPOSE=${compose}`,
            ...(file === ".local/preview.env" ? [] : [`PREVIEW_ENV_FILE=${file}`]),
          ],
          {
            cwd: directory,
            env: selectedEnv,
            encoding: "utf8",
            input: "stop-preview:\n\t@$(COMPOSE) -f compose.yaml config --format json\n",
          },
        );
        assert.equal(made.status, 0, "Make configuration rendering succeeds");
        for (const config of [direct, JSON.parse(made.stdout)]) {
          for (const [name, service] of Object.entries(config.services)) {
            for (const [key, value] of Object.entries(fixture)) {
              const owner = key.startsWith("ETHERVIEW_TURNSTILE_")
                ? "api"
                : key === "ETHERVIEW_PUSH_PRIVATE_KEY"
                  ? "maintenance"
                  : undefined;
              const expected =
                name === owner
                  ? hostOverride && key === "ETHERVIEW_TURNSTILE_SECRET_KEY"
                    ? "host-secret"
                    : present
                      ? value
                      : undefined
                  : undefined;
              assert.equal(service.environment?.[key] ?? undefined, expected, `${name}: ${key}`);
            }
            assert.equal(
              service.environment?.ETHERVIEW_TURNSTILE_SECRET_KEY_FILE ?? undefined,
              undefined,
            );
          }
        }
      }
    }
  }
});

test("facilitator deployments share production image and override its entrypoint", () => {
  for (const image of ["etherview:local", "registry.example/etherview:custom"]) {
    for (const file of [
      "compose.yaml",
      "e2e/x402local/compose.yaml",
      "deploy/facilitator/compose.yaml",
    ]) {
      const document = render(["-f", file, "--profile", "monolith", "--profile", "distributed"], {
        ETHERVIEW_IMAGE: image,
      });
      const service = document.services["x402-facilitator"];
      assert.equal(service.image, image);
      assert.equal(service.build.context, root);
      assert.equal(service.build.target, "production");
      assert.ok(!service.build.dockerfile || service.build.dockerfile === "Dockerfile");
      assert.deepEqual(service.entrypoint, ["/x402facilitator"]);
      assert.doesNotMatch(JSON.stringify(service.secrets ?? []), /x402-(geth|anvil)/);
    }
  }
});

test("only standalone facilitator explicitly inherits X402 credential environment", () => {
  const names = [
    "X402_DATABASE_URL",
    "X402_DATABASE_URL_FILE",
    "X402_BEARER_TOKEN",
    "X402_BEARER_TOKEN_FILE",
  ];
  const absent = Object.fromEntries(names.map((name) => [name, undefined]));
  const supplied = Object.fromEntries(names.map((name) => [name, `fixture-${name}`]));
  for (const file of [
    "compose.yaml",
    "e2e/x402local/compose.yaml",
    "deploy/facilitator/compose.yaml",
  ]) {
    const args = ["-f", file, "--profile", "monolith", "--profile", "distributed"];
    for (const service of Object.values(render(args, absent).services)) {
      // Compose renders an unbound passthrough as null, not an empty value.
      for (const name of names) assert.equal(service.environment?.[name] ?? undefined, undefined);
    }
    for (const [role, service] of Object.entries(render(args, supplied).services)) {
      for (const name of names) {
        assert.equal(
          service.environment?.[name],
          file === "deploy/facilitator/compose.yaml" && role === "x402-facilitator"
            ? supplied[name]
            : undefined,
        );
      }
    }
  }
});

test("Preview runs Rundler directly after Reth health, with an independent Go verification helper", () => {
  const config = render(["-f", "compose.yaml", "--profile", "genesis-verify"]);
  const bundler = config.services.bundler;
  assert.match(bundler.image, /^alchemyplatform\/rundler:v/);
  assert.equal(bundler.entrypoint ?? undefined, undefined);
  assert.match(bundler.user, /^[1-9]\d*(?::\d+)?$/);
  assert.equal(bundler.command[0], "node");
  assert.ok(!bundler.command.some((arg) => arg.startsWith("--") && arg.includes("unsafe")));
  assert.equal(bundler.command[bundler.command.indexOf("--enabled_entry_points") + 1], "v0.9");
  assert.equal(bundler.command[bundler.command.indexOf("--rpc.api") + 1], "eth");
  assert.equal(bundler.depends_on.execution.condition, "service_healthy");
  assert.equal(bundler.volumes.length, 1, "Rundler may only mount its read-only configuration");
  const [configMount] = bundler.volumes;
  assert.equal(configMount.source, path.join(root, "preview/rundler.toml"));
  assert.equal(configMount.target, "/config/rundler.toml");
  assert.equal(configMount.read_only, true);
  assert.match(bundler.environment.SIGNER_PRIVATE_KEYS, /^[0-9a-f]{64}$/);
  const helper = config.services["genesis-verify"];
  assert.equal(helper.ports?.length ?? 0, 0);
  assert.ok(!helper.volumes.some((mount) => mount.source?.endsWith("/docker.sock")));
  assert.ok(!Object.keys(helper.environment ?? {}).some((key) => /DATABASE_URL|PEPPER/.test(key)));
  assert.equal(helper.build.context, root);
  assert.equal(helper.build.dockerfile, "tools/genesis-verify/Dockerfile");
  assert.equal(helper.entrypoint ?? undefined, undefined);
  assert.equal(helper.read_only, true);
  assert.deepEqual(helper.cap_drop, ["ALL"]);
  assert.deepEqual(helper.profiles, ["genesis-verify"]);
  assert.equal(
    helper.volumes.find((mount) => mount.target === "/verification").source,
    path.join(root, "preview/verification"),
  );
  assert.ok(helper.volumes.every((mount) => mount.read_only));
  const overridden = render(["-f", "compose.yaml", "--profile", "genesis-verify"], {
    PREVIEW_BUNDLER_IMAGE: "registry.example/rundler:test",
    PREVIEW_NETWORK_DIR: "./relative-network",
  });
  assert.equal(overridden.services.bundler.image, "registry.example/rundler:test");
  assert.equal(
    overridden.services["genesis-verify"].volumes.find(
      (mount) => mount.target === "/config/genesis.json",
    ).source,
    path.join(root, "relative-network/metadata/genesis.json"),
  );
  assert.equal(
    overridden.services["genesis-verify"].image,
    config.services["genesis-verify"].image,
  );
});

test("Preview uses the same default Reth release for both chains", () => {
  const args = ["-f", "compose.yaml"];
  const defaults = render(args, { PREVIEW_EXECUTION_IMAGE: undefined });
  assert.match(defaults.services.reth.image, /^ghcr\.io\/paradigmxyz\/reth:v/);
  assert.equal(defaults.services.execution.image, defaults.services.reth.image);

  const override = "registry.example/reth:preview-execution";
  const overridden = render(args, { PREVIEW_EXECUTION_IMAGE: override });
  assert.equal(overridden.services.execution.image, override);
  assert.equal(overridden.services.reth.image, defaults.services.reth.image);
});

test("Preview API and enrich share the same immutable DeFi network manifest", () => {
  const config = render(["-f", "compose.yaml"], {
    PREVIEW_NETWORK_DIR: "/tmp/preview-defi-network",
  });
  for (const role of ["api", "enrich"]) {
    const mounts = config.services[role].volumes.filter(
      (m) => m.target === "/etc/etherview/defi/current.json",
    );
    assert.equal(mounts.length, 1, role);
    assert.equal(mounts[0].source, "/tmp/preview-defi-network/metadata/defi.json", role);
    assert.equal(mounts[0].read_only, true, role);
  }
});
