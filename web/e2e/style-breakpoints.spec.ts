import { expect, test, type Locator } from "@playwright/test";

test("narrow layouts keep result labels and upgrade history inside their panels", async ({
  page,
}) => {
  await page.setViewportSize({ width: 320, height: 850 });
  await page.goto("/search?q=activity");
  const label = page.locator(".search-result strong").first();
  await expect(label).toBeVisible();
  expect.soft(await label.evaluate((el) => el.scrollWidth - el.clientWidth)).toBeLessThanOrEqual(1);

  await page.goto(`/address/0x3${"0".repeat(38)}3#upgrades`);
  const history = page.locator(".proxy-history");
  await expect(history.locator(".history-card").first()).toBeVisible();
  expect(await history.evaluate((el) => el.scrollWidth - el.clientWidth)).toBeLessThanOrEqual(1);
});

async function expectColumns(locator: Locator, count: number) {
  await expect(locator).toBeVisible();
  await expect
    .poll(() =>
      locator.evaluate(
        (element) => getComputedStyle(element).gridTemplateColumns.split(" ").length,
      ),
    )
    .toBe(count);
}

test("feature styles retain grid transitions on both sides of their breakpoints", async ({
  page,
}) => {
  await page.emulateMedia({ reducedMotion: "reduce" });
  await page.goto("/");
  const participants = page.locator(".transaction-participant .address-identity-value");
  await expect(participants.first()).toBeVisible();
  for (const width of [1024, 1023, 1022, 981, 980, 979, 768, 767, 766, 320]) {
    await page.setViewportSize({ width, height: 1000 });
    expect(
      await participants.evaluateAll((items) =>
        items.every((item) => item.scrollWidth <= item.clientWidth + 1),
      ),
      `Short addresses should fit the recent transactions panel at ${width}px`,
    ).toBe(true);
    const summary = page.locator(".home-indexing-summary");
    await expect(summary.locator("dd")).toHaveCount(5);
    const activityBounds = await page.locator(".activity-grid").boundingBox();
    const summaryBounds = await summary.boundingBox();
    expect(activityBounds).not.toBeNull();
    expect(summaryBounds!.y).toBeGreaterThanOrEqual(activityBounds!.y + activityBounds!.height);
    await expectColumns(page.locator(".consensus-overview-metrics"), width > 767 ? 2 : 1);
  }

  await page.goto("/blocks/1");
  for (const width of [981, 980, 979, 768, 767, 766]) {
    await page.setViewportSize({ width, height: 1000 });
    await expectColumns(page.locator(".detail-grid").first(), width > 980 ? 2 : 1);
    await expectColumns(page.locator(".detail-grid .detail-item").first(), width > 767 ? 2 : 1);
  }

  const transaction = `0x${"a".repeat(64)}`;
  await page.goto(`/tx/${transaction}`);
  for (const width of [768, 767, 766]) {
    await page.setViewportSize({ width, height: 1000 });
    const row = page.locator(".transaction-detail-row.detail-item").first();
    await expectColumns(row, width > 767 ? 2 : 1);
    await expect(row).toHaveCSS("gap", width > 767 ? "16px" : "4.8px");
  }
  await page.goto(`/tx/${transaction}?tab=trace`);
  for (const width of [768, 767, 766, 390, 320]) {
    await page.setViewportSize({ width, height: 1000 });
    await expectColumns(page.locator(".transaction-trace-summary").first(), width > 767 ? 4 : 1);
    for (const frame of await page.locator(".transaction-trace-frame").all()) {
      expect(
        await frame.evaluate((element) => element.scrollWidth - element.clientWidth),
        `Trace addresses stay inside the call frame at ${width}px`,
      ).toBeLessThanOrEqual(1);
    }
  }
  await page.route(`**/api/v1/transactions/${transaction}/logs*`, async (route) => {
    const response = await route.fetch();
    const envelope = await response.json();
    // Include an indexed value so the topic format selector participates in layout.
    const log = envelope.data.items[0];
    log.topics.push(`0x${"2a".padStart(64, "0")}`);
    log.decoding.arguments[0].indexed = true;
    log.data = "0x";
    await route.fulfill({ response, json: envelope });
  });
  await page.goto(`/tx/${transaction}?tab=logs`);
  await page.locator(".transaction-log-details > summary").first().click();
  for (const width of [768, 767, 766]) {
    await page.setViewportSize({ width, height: 1000 });
    await expectColumns(
      page.locator(".transaction-log-provenance-grid").first(),
      width > 767 ? 2 : 1,
    );
    await expectColumns(
      page.locator(".transaction-topic-convertible").first(),
      width > 767 ? 3 : 2,
    );
    expect(
      await page.evaluate(() => document.documentElement.scrollWidth - innerWidth),
    ).toBeLessThanOrEqual(1);
  }
});
