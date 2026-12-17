import { spawnSync } from "node:child_process";
import { pathToFileURL } from "node:url";

export function verifyPreview(spawn = spawnSync) {
  const docker = process.env.DOCKER || "docker";
  const cwd = new URL("../../", import.meta.url);
  const project = ["compose", "-f", "compose.yaml"];
  // Credential stays in memory and stdin, never command arguments, env, or files.
  const admin = (args) => {
    const { error, status, stdout } = spawn(
      docker,
      [
        ...project,
        "exec",
        "-T",
        "api",
        "/etherview",
        "admin",
        "api-key",
        ...args,
        "--config=/etc/etherview/config.yaml",
      ],
      { cwd, encoding: "utf8" },
    );
    if (error || status !== 0) throw new Error("Preview API key administration failed");
    return JSON.parse(stdout);
  };
  const key = admin([
    "create",
    "--name",
    "preview-genesis-verification",
    "--scope",
    "contract:verify",
    "--scope",
    "api:read",
  ]);
  try {
    const { error, status } = spawn(
      docker,
      [...project, "run", "--rm", "--no-deps", "-T", "genesis-verify"],
      {
        cwd,
        input: key.token,
        stdio: ["pipe", "inherit", "inherit"],
        timeout: 30 * 60 * 1000,
      },
    );
    if (error || status !== 0) throw new Error("Genesis verification failed");
  } finally {
    admin(["revoke", key.prefix]);
  }
}
if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href) {
  try {
    verifyPreview();
  } catch (error) {
    console.error(`preview-verify: ${error.message}`);
    process.exitCode = 1;
  }
}
