import assert from "node:assert/strict";
import { createRequire } from "node:module";
const { chromium, expect } = createRequire(new URL("../../../web/package.json", import.meta.url))(
  "@playwright/test",
);
const { encodeFunctionData } = createRequire(
  new URL("../../../preview/contracts/package.json", import.meta.url),
)("viem");

export async function interact({ api, from, rpc, address, abi }) {
  const browser = await chromium.launch({
    channel: process.env.PLAYWRIGHT_USE_BUNDLED === "1" ? undefined : "chrome",
  });
  try {
    const page = await browser.newPage({ baseURL: api });
    page.setDefaultTimeout(12000);
    let receiptHash;
    let reads = 0;
    let sent;
    await page.exposeFunction("localRequest", async ({ method, params }) => {
      if (method === "eth_chainId") return "0x1";
      if (method === "eth_accounts" || method === "eth_requestAccounts") return [from];
      assert.ok(["eth_call", "eth_sendTransaction"].includes(method), method);
      const read = method === "eth_call";
      const data = encodeFunctionData({ abi, functionName: read ? "counter" : "bump" });
      assert.equal(params[0].to.toLowerCase(), address.toLowerCase());
      assert.equal(params[0].data, data);
      const tx = { from, to: address, data };
      if (read) {
        reads++;
        assert.equal(params[1]?.requireCanonical, true);
        assert.match(params[1].blockHash, /^0x[0-9a-f]{64}$/i);
        if (sent) assert.equal(params[1].blockHash, receiptHash);
        return rpc(method, params[0], params[1]);
      }
      assert.equal(sent, undefined);
      sent = await rpc(method, tx);
      await rpc("evm_mine");
      const receipt = await rpc("eth_getTransactionReceipt", sent);
      assert.equal(receipt.status, "0x1");
      receiptHash = receipt.blockHash;
      return sent;
    });
    await connect(page, address);
    async function read(value) {
      await page.getByRole("tab", { name: "Read contract", exact: true }).click();
      await page.getByRole("button", { name: "Read contract" }).click();
      await expect(page.locator(".abi-output").getByText(value, { exact: true })).toBeVisible();
    }
    await read("1");
    await page.getByRole("tab", { name: "Write contract", exact: true }).click();
    await page.getByRole("button", { name: "Send transaction" }).click();
    await expect.poll(() => sent).toBeTruthy();
    await expect(page.getByRole("link", { name: sent })).toHaveAttribute(
      "href",
      "/tx/" + sent + "?tab=overview",
    );
    // A submitted transaction may not be visible to the explorer yet.
    // No provider read is allowed at the old snapshot in this interval.
    const pending = "**/api/v1/transactions/" + sent;
    await page.route(pending, (route) =>
      route.fulfill({ status: 503, json: { error: { code: "not_ready" } } }),
    );
    await page.getByRole("tab", { name: "Read contract", exact: true }).click();
    await page.getByRole("button", { name: "Read contract" }).click();
    await expect(
      page.getByText("The selected block does not yet include your transaction.", { exact: false }),
    ).toBeVisible();
    assert.equal(reads, 1);
    await page.unroute(pending);
    await expect
      .poll(
        async () => {
          const response = await page.request.get("/api/v1/contracts/" + address + "/proxy");
          const { data } = await response.json();
          return data?.interaction_id && data.snapshot.block_hash;
        },
        { timeout: 90000 },
      )
      .toBe(receiptHash);
    await read("2");
    assert.equal(reads, 2);
    console.log("wallet read, write receipt and new value agree");
  } finally {
    await browser.close();
  }
}

export async function connect(page, address) {
  await page.addInitScript(() => {
    const provider = { request: window.localRequest, on() {}, removeListener() {} };
    const detail = {
      provider,
      info: {
        uuid: "00000000-0000-4000-8000-000000000001",
        name: "Fixture Wallet",
        rdns: "org.etherview.fixture",
        icon: "data:image/svg+xml,<svg xmlns='http://www.w3.org/2000/svg'/>",
      },
    };
    window.addEventListener("eip6963:requestProvider", () =>
      window.dispatchEvent(new CustomEvent("eip6963:announceProvider", { detail })),
    );
  });
  await page.goto("/address/" + address + "#code");
  await page.locator(".wallet-summary").click();
  await page.locator(".wallet-option").click();
}
