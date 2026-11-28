import { execFileSync } from "node:child_process";
import { mkdirSync, mkdtempSync, renameSync, rmSync, writeFileSync } from "node:fs";
import { dirname, join, resolve } from "node:path";

import { build } from "esbuild";

const [outputArgument] = process.argv.slice(2);
if (!outputArgument) {
  throw new Error("usage: node build-sea.mjs <output>");
}

const output = resolve(outputArgument);
mkdirSync(dirname(output), { recursive: true });
const buildDirectory = mkdtempSync(join(dirname(output), ".etherview-solcjs-sea-"));
const executable = join(buildDirectory, "etherview-solcjs");
const bundle = join(buildDirectory, "compile.cjs");
const config = join(buildDirectory, "sea-config.json");

try {
  const bundleResult = await build({
    entryPoints: [resolve("compile.mjs")],
    outfile: bundle,
    bundle: true,
    platform: "node",
    loader: { ".py": "text" },
    target: "node26",
    format: "cjs",
    sourcemap: false,
    legalComments: "eof",
    logLevel: "info",
    metafile: true,
  });
  const bundleInputs = Object.keys(bundleResult.metafile.inputs).map((path) =>
    path.replaceAll("\\", "/"),
  );
  const includesBundleInput = (input) =>
    bundleInputs.some((path) => path === input || path.endsWith(`/${input}`));
  if (
    !includesBundleInput("node_modules/solc/wrapper.js") ||
    includesBundleInput("node_modules/solc/soljson.js")
  ) {
    throw new Error("SEA bundle must contain solc/wrapper without a default soljson");
  }
  if (bundleInputs.some((path) => /node_modules\/(adm-zip|tar-stream)\//.test(path))) {
    throw new Error("SEA bundle must not contain build-only archive tooling");
  }

  writeFileSync(
    config,
    `${JSON.stringify(
      {
        main: bundle,
        mainFormat: "commonjs",
        output: executable,
        disableExperimentalSEAWarning: true,
        useSnapshot: false,
        useCodeCache: false,
        execArgv: [
          "--permission",
          "--disable-sigusr1",
          "--no-addons",
          "--no-global-search-paths",
          "--max-old-space-size=384",
        ],
        execArgvExtension: "cli",
      },
      null,
      2,
    )}\n`,
    { mode: 0o600 },
  );

  execFileSync(process.execPath, ["--build-sea", config], { stdio: "inherit" });
  if (process.platform === "darwin") {
    execFileSync("codesign", ["--force", "--sign", "-", executable], { stdio: "inherit" });
  }
  renameSync(executable, output);
} finally {
  rmSync(buildDirectory, { recursive: true, force: true });
}
