import assert from "node:assert/strict";
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import test from "node:test";
import { fileURLToPath } from "node:url";
import { build } from "vite";

test("production build checks lazy feature and worker dependency cycles", async (t) => {
  const root = mkdtempSync(join(tmpdir(), "etherview-lazy-cycle-"));
  t.after(() => rmSync(root, { recursive: true, force: true }));
  mkdirSync(join(root, "src"));
  writeFileSync(join(root, "index.html"), '<script type="module" src="/src/main.ts"></script>');
  writeFileSync(
    join(root, "src/main.ts"),
    'export const name = "push"; window.onclick = () => import("./lazy").then(m => m.run());',
  );
  writeFileSync(
    join(root, "src/lazy.ts"),
    'import { name } from "./main"; export function run() { document.title = name; }',
  );
  const configFile = fileURLToPath(new URL("../vite.config.ts", import.meta.url));
  await assert.rejects(
    build({ root, configFile, logLevel: "silent" }),
    /application dependency cycle/,
  );
  writeFileSync(join(root, "src/lazy.ts"), 'export function run() { document.title = "push"; }');
  await build({ root, configFile, logLevel: "silent" });
  writeFileSync(
    join(root, "src/main.ts"),
    'import url from "./worker?worker&url"; new Worker(url);',
  );
  writeFileSync(
    join(root, "src/worker.ts"),
    'import { send } from "./send"; export const name = "push"; self.onmessage = () => send();',
  );
  writeFileSync(
    join(root, "src/send.ts"),
    'import { name } from "./worker"; export function send() { self.postMessage(name); }',
  );
  await assert.rejects(
    build({ root, configFile, logLevel: "silent" }),
    /application dependency cycle/,
  );
});
