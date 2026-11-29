import { createHash, X509Certificate } from "node:crypto";
import { readFileSync } from "node:fs";
import { chromium } from "@playwright/test";

export function launchPreviewBrowser(binding, certificate) {
  const key = new X509Certificate(readFileSync(certificate)).publicKey.export({
    type: "spki",
    format: "der",
  });
  const fingerprint = createHash("sha256").update(key).digest("base64");
  return chromium.launch({
    channel: process.env.PLAYWRIGHT_USE_BUNDLED === "1" ? undefined : "chrome",
    args: [
      `--host-resolver-rules=MAP *.etherview.localhost ${binding}, EXCLUDE localhost`,
      `--ignore-certificate-errors-spki-list=${fingerprint}`,
      "--no-proxy-server",
    ],
  });
}
