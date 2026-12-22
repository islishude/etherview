import assert from "node:assert/strict";
import { createRequire } from "node:module";
const { chromium, expect } = createRequire(new URL("../../../web/package.json", import.meta.url))(
  "@playwright/test",
);
const { encodeDeployData, encodeFunctionData, getAddress } = createRequire(
  new URL("../../../preview/contracts/package.json", import.meta.url),
)("viem");
const png = Buffer.from(
  "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII=",
  "base64",
);
export async function media({ api, key, origin, rpc, mine, contracts, creation, until }) {
  const abi = contracts.Picture.abi;
  const uri = origin + "/picture/";
  const [deployed] = await mine([
    { data: encodeDeployData({ abi, bytecode: creation("Picture"), args: [uri + "initial"] }) },
  ]);
  const token = getAddress(deployed.contractAddress);
  const root = api + "/api/v1/nfts/" + token + "/1/";
  async function document(hash, name, stale = false) {
    return until("canonical metadata " + name, async () => {
      const res = await fetch(root + "metadata");
      if ([404, 409, 503].includes(res.status)) return;
      assert.equal(res.status, 200);
      const { data } = await res.json();
      if (
        data.observation.block_hash !== hash ||
        data.name !== name ||
        data.content_stale !== stale
      )
        return;
      assert.equal(data.content_observation.block_hash, stale ? deployed.blockHash : hash);
      assert.equal(data.image.url, uri + name + ".png");
      return data;
    });
  }
  const first = await document(deployed.blockHash, "initial");
  assert.equal((await fetch(root + "media")).status, 401);
  const read = () => fetch(root + "media", { headers: { "X-API-Key": key } });
  const image = await read();
  assert.equal(image.status, 200);
  assert.equal(image.headers.get("x-etherview-media-state"), "available");
  assert.deepEqual(Buffer.from(await image.arrayBuffer()), png);
  const update = async (name) =>
    (
      await mine([
        {
          to: token,
          data: encodeFunctionData({ abi, functionName: "update", args: [uri + name] }),
        },
      ])
    )[0];
  const bad = await update("missing");
  await document(bad.blockHash, "initial", true);
  assert.equal((await read()).status, 503);
  const browser = await chromium.launch({
    channel: process.env.PLAYWRIGHT_USE_BUNDLED === "1" ? undefined : "chrome",
  });
  try {
    const page = await browser.newPage({ baseURL: api });
    const visits = [];
    await page.context().route(first.image.url, async (route) => {
      visits.push(route.request().url());
      await route.fulfill({ contentType: "image/png", body: png });
    });
    await page.goto("/nft/" + token + "/1");
    await page
      .getByRole("button", { name: "Review unverified external image target " + first.image.url })
      .click();
    const link = page.getByRole("alertdialog").getByRole("link", { name: "Open in new tab" });
    await expect(link).toHaveAttribute("rel", "external noopener noreferrer");
    assert.deepEqual(visits, []);
    const popup = page.waitForEvent("popup");
    await link.click();
    await (await popup).waitForLoadState("domcontentloaded");
    assert.deepEqual(visits, [first.image.url]);
  } finally {
    await browser.close();
  }
  // Only replace the last non-finalized height. A new source at the
  // same height must lose all authority when its branch is withdrawn.
  const beforeRefresh = await rpc("evm_snapshot");
  const fresh = await update("refreshed");
  await document(fresh.blockHash, "refreshed");
  assert.equal((await read()).status, 200);
  assert.equal(await rpc("evm_revert", beforeRefresh), true);
  await mine([{ data: creation("Child") }]);
  await document(bad.blockHash, "initial", true);
  assert.equal((await read()).status, 503);
  console.log("stale display, consent, authenticated image and withdrawn refresh agree");
}
