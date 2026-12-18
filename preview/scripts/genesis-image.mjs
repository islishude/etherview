import { spawnSync } from "node:child_process";
import path from "node:path";
import { pathToFileURL } from "node:url";

export const genesisRevision = "21fc29f7acf06ca26ebad88a9566cc942087c6d5"; // v0.0.4
export const generatorImage = `etherview-preview-ethgen:${genesisRevision}`;

export function ensureGenesisImage(env = process.env, { checkOnly = false } = {}) {
  const docker = env.DOCKER || "docker";
  const available = spawnSync(docker, ["image", "inspect", generatorImage], { stdio: "ignore" });
  if (available.status === 0) return;
  if (checkOnly) throw new Error("Preview ethgen image is missing. Run make preview-images first");

  const result = spawnSync(
    docker,
    [
      "buildx",
      "build",
      "--load",
      "-t",
      generatorImage,
      `https://github.com/islishude/eth-genesis-generator.git#${genesisRevision}`,
    ],
    { env: { ...process.env, ...env }, stdio: "inherit" },
  );
  if (result.error || result.status !== 0)
    throw new Error(`Preview ethgen image build failed: ${result.error?.message ?? result.status}`);
}

if (process.argv[1] && import.meta.url === pathToFileURL(path.resolve(process.argv[1])).href) {
  try {
    ensureGenesisImage(process.env, { checkOnly: process.argv[2] === "check" });
  } catch (error) {
    console.error(error.message);
    process.exitCode = 1;
  }
}
