import { readFileSync } from "node:fs";
import { chromium, expect } from "@playwright/test";

// Sessions come from the disposable SIWE fixture over stdin, never argv.
const [baseURL, hash] = process.argv.slice(2);
const [user, admin] = JSON.parse(readFileSync(0, "utf8"));
const browser = await chromium.launch({
  channel: process.env.PLAYWRIGHT_USE_BUNDLED === "1" ? undefined : "chrome",
});
try {
  const context = await browser.newContext({
    baseURL,
    permissions: ["clipboard-read", "clipboard-write"],
    colorScheme: "light",
    locale: "en-US",
  });
  const page = await context.newPage();
  const login = async ({ Name: name, Value: value }) =>
    context.addCookies([{ name, value, url: baseURL, httpOnly: true }]);
  await login(user);
  await page.goto("/block/1?tab=transactions#main-content");
  await expect(page).toHaveURL("/blocks/1?tab=transactions#main-content");
  await expect(page.getByRole("tab", { name: "Transactions", exact: true })).toHaveAttribute(
    "aria-selected",
    "true",
  );
  const config = (await (await page.request.get("/api/v1/config")).json()).data;
  expect(config.chain_id).toBe("1");
  expect(config.features.ethereum_mainnet_token_icons).toBeFalsy();
  expect(config.features.api_billing).toBeFalsy();
  await expect
    .poll(() =>
      page
        .locator(".brand-mark")
        .evaluate((img) => img.naturalWidth > 0 && new URL(img.src).origin === location.origin),
    )
    .toBe(true);
  await page.goto("/tx/" + hash);
  await page.locator(".page-header").getByRole("button", { name: "Copy", exact: true }).click();
  await expect.poll(() => page.evaluate(() => navigator.clipboard.readText())).toBe(hash);
  await page.getByRole("button", { name: "Switch color theme" }).click();
  await page.getByRole("button", { name: "切换到中文" }).click();
  await page.reload();
  await expect(page.locator("html")).toHaveAttribute("data-theme", "dark");
  await expect(page.locator("html")).toHaveAttribute("lang", /^zh/);
  await page.locator(".language-control").click();
  const privateReads = [];
  page.on("request", (r) => {
    if (/\/api\/v1\/(status|admin\/billing\/)/.test(r.url())) privateReads.push(r.url());
  });
  await page.goto("/status");
  await expect(page.getByText("Administrator access is required.")).toBeVisible();
  expect(privateReads).toEqual([]);
  await login(admin);
  await page.goto("/admin/users");
  await expect(page).toHaveURL(/\/account\?tab=admin&section=users$/);
  await expect(page.locator(".admin-user-list")).toBeVisible();
  await page.goto("/admin/billing");
  await expect(
    page.getByRole("heading", { name: "Prepaid API billing is disabled" }),
  ).toBeVisible();
  expect(privateReads.filter((url) => url.includes("/billing/"))).toEqual([]);
  await page.addInitScript(() => {
    window.additions = [];
    const provider = {
      async request({ method, params }) {
        if (method === "eth_chainId") return "0x2";
        if (method === "eth_accounts" || method === "eth_requestAccounts")
          return ["0x2222222222222222222222222222222222222222"];
        if (method === "wallet_addEthereumChain") {
          window.additions.push(params);
          return null;
        }
        throw Error(method);
      },
      on() {},
      removeListener() {},
    };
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
  await page.goto("/");
  await page.locator(".wallet-summary").click();
  expect(config.wallet_add_chain.rpc_urls).toEqual(["https://rpc.example.org"]);
  await expect(page.locator(".wallet-option")).toBeVisible();
  await page.getByRole("button", { name: "Add " + config.chain_name + " network" }).click();
  await expect
    .poll(() => page.evaluate(() => window.additions))
    .toEqual([
      [
        {
          chainId: "0x1",
          chainName: config.chain_name,
          nativeCurrency: {
            name: config.native_name,
            symbol: config.native_symbol,
            decimals: config.native_decimals,
          },
          rpcUrls: ["https://rpc.example.org"],
        },
      ],
    ]);
} finally {
  await browser.close();
}
