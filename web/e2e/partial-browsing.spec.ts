import { expect, test } from "@playwright/test";
import { configureAppearance } from "./appearance";

const address = "0x1111111111111111111111111111111111111111";
for (const locale of ["en", "zh"] as const) {
  test(`published browsing distinguishes partial, pending and empty in ${locale}`, async ({
    page,
  }) => {
    await configureAppearance(page, { width: 390, language: locale, theme: "light" });
    let state = "partial";
    await page.route(`**/api/v1/addresses/${address}/nft-transfers?*`, async (route) => {
      const response = await route.fetch();
      const envelope = await response.json();
      envelope.meta.browsing = {
        state,
        from_block: "0",
        to_block: "548",
        revision: "1",
        snapshot: { chain_id: "1", block_number: "548", block_hash: `0x${"ab".repeat(32)}` },
      };
      delete envelope.meta.coverage_start;
      delete envelope.meta.coverage_end;
      if (state !== "partial") envelope.data = [];
      await route.fulfill({ response, json: envelope });
    });
    await page.goto(`/address/${address}?tab=nft-transfers`);
    await expect(page.locator(".address-activity-table tbody tr").first()).toBeVisible();
    await expect(page.getByText(locale === "en" ? "Partial results" : "部分结果")).toBeVisible();
    await expect(page.getByText("stage_unavailable", { exact: true })).toHaveCount(0);
    state = "pending";
    await page.reload();
    await expect(
      page.getByText(
        locale === "en" ? "Data pending. Check back later." : "数据准备中，请稍后查看。",
      ),
    ).toBeVisible();
    await expect(page.locator(".address-activity-table")).toHaveCount(0);
    state = "complete";
    await page.reload();
    await expect(
      page.getByText(locale === "en" ? "No matching activity." : "没有匹配的活动。"),
    ).toBeVisible();
    await expect(
      page.getByText(
        locale === "en" ? "Data pending. Check back later." : "数据准备中，请稍后查看。",
      ),
    ).toHaveCount(0);
    expect(
      await page.evaluate(() => document.documentElement.scrollWidth - innerWidth),
    ).toBeLessThanOrEqual(1);
  });
}

test("transaction token events show a single local status until coverage is complete", async ({
  page,
}) => {
  const hash = "0x" + "a".repeat(64);
  let state = "pending";
  await page.route(`**/api/v1/transactions/${hash}/token-transfers*`, async (route) => {
    const response = await route.fetch();
    const body = await response.json();
    body.data.state = state;
    body.data.items = [];
    await route.fulfill({ response, json: body });
  });
  await page.goto(`/tx/${hash}?tab=token-transfers`);
  const panel = page.getByRole("tabpanel");
  await expect(panel).toHaveText("Data pending. Check back later.");
  state = "unavailable";
  await page.reload();
  await expect(panel).toHaveText("This data is currently unavailable.");
  state = "complete";
  await page.reload();
  await expect(panel).toHaveText("This transaction has no published token transfers.");
});

test("Core pages distinguish a connected suffix from a complete history", async ({ page }) => {
  let complete = false;
  await page.route(
    "**/api/v1/{blocks,transactions,addresses/*/transactions,addresses/*/withdrawals}?*",
    async (route) => {
      const response = await route.fetch();
      const envelope = await response.json();
      const blocks = new URL(route.request().url()).pathname === "/api/v1/blocks";
      if (!blocks) envelope.data = [];
      envelope.meta.browsing = {
        state: complete ? "complete" : "partial",
        from_block: complete ? "0" : "547",
        to_block: "548",
        revision: "1",
        snapshot: { chain_id: "1", block_number: "548", block_hash: `0x${"ab".repeat(32)}` },
      };
      await route.fulfill({ response, json: envelope });
    },
  );

  await page.goto("/blocks");
  await expect(page.getByText("Partial results", { exact: true })).toBeVisible();
  const partial = page.getByText("No matches in the available data.");
  for (const path of [
    "/transactions",
    `/address/${address}?tab=transactions`,
    `/address/${address}?tab=withdrawals`,
  ]) {
    await page.goto(path);
    await expect(partial).toBeVisible();
  }
  const absent = page.getByText("No withdrawals for this address.");
  await expect(absent).toHaveCount(0);
  complete = true;
  await page.reload();
  await expect(absent).toBeVisible();
  await expect(partial).toHaveCount(0);
});
