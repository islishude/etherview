import { expect, test } from "@playwright/test";
import { configureAppearance } from "./appearance";

test("blocks follow the server cursor past 1,000 rows to the last block", async ({ page }) => {
  test.setTimeout(90_000);
  await configureAppearance(page, { width: 1440, language: "zh", theme: "light" });
  await page.route("**/api/v1/blocks?*", async (route) => {
    const query = new URL(route.request().url()).searchParams;
    const first = Number(query.get("cursor") ?? 1000);
    const count = Math.min(first + 1, Number(query.get("limit")));
    const response = await route.fetch();
    const body = await response.json();
    const data = Array.from({ length: count }, (_, index) => ({
      ...body.data[0],
      number: String(first - index),
      hash: `0x${(first - index).toString(16).padStart(64, "0")}`,
    }));
    const next_cursor = first >= count ? String(first - count) : undefined;
    await route.fulfill({ json: { data, meta: { ...body.meta, next_cursor } } });
  });
  await page.goto("/blocks");
  const next = page.getByRole("button", { name: "下一页", exact: true });
  const previous = page.getByRole("button", { name: "上一页", exact: true });
  await expect(previous).toBeDisabled();
  const rows = page.locator("tbody tr");
  for (let first = 1000; first > 0; first -= 25) {
    await expect(rows.first().getByRole("link")).toHaveText(first.toLocaleString("zh"));
    await expect(next).toBeEnabled();
    await next.click();
  }
  await expect(rows).toHaveCount(1);
  await expect(rows.first().getByRole("link")).toHaveText("0");
  await expect(next).toBeDisabled();
  await previous.click();
  await expect(rows.last().getByRole("link")).toHaveText("1");
  await expect(previous).toBeEnabled();
  await expect(next).toBeEnabled();
});

for (const language of ["en", "zh"] as const) {
  for (const [resource, cap] of [
    ["transactions", 1000],
    ["user-operations", 1000],
    ["tokens", 150],
  ] as const) {
    test(`${resource} stops at ${cap} records in ${language}`, async ({ page }) => {
      test.setTimeout(90_000);
      await configureAppearance(page, { width: 1440, language, theme: "light" });
      const offsets: number[] = [];
      let template: Record<string, unknown> | undefined;
      let metadata: Record<string, unknown> = {};
      await page.route(`**/api/v1/${resource}?*`, async (route) => {
        const url = new URL(route.request().url());
        const offset = Number(url.searchParams.get("cursor") ?? 0);
        offsets.push(offset);
        if (!template) {
          const response = await route.fetch();
          const body = await response.json();
          template = body.data[0];
          metadata = body.meta;
        }
        const data = Array.from({ length: 25 }, (_, i) => ({
          ...template,
          hash: `0x${(offset + i + 1).toString(16).padStart(64, "0")}`,
          address: `0x${(offset + i + 1).toString(16).padStart(40, "0")}`,
        }));
        await route.fulfill({
          json: { data, meta: { ...metadata, next_cursor: String(offset + 25) } },
        });
      });
      await page.goto(`/${resource}`);
      const next = page.getByRole("button", {
        name: language === "en" ? "Next page" : "下一页",
        exact: true,
      });
      const previous = page.getByRole("button", {
        name: language === "en" ? "Previous page" : "上一页",
        exact: true,
      });
      await expect(
        page.getByText(
          language === "en"
            ? `Only the latest ${cap} records are shown.`
            : `仅展示最近 ${cap} 条记录。`,
          { exact: false },
        ),
      ).toBeVisible();
      for (let index = 1; index < cap / 25; index++) {
        await expect(next).toBeEnabled();
        await next.click();
        await expect(page.locator(".cursor-pagination")).toContainText(
          language === "en" ? `Page ${index + 1}` : `第 ${index + 1} 页`,
        );
      }
      await expect(next).toHaveCount(0);
      await expect(page.locator("tbody tr")).toHaveCount(25);
      expect(Math.max(...offsets)).toBe(cap - 25);
      await previous.click();
      await expect(next).toBeEnabled();
      await next.click();
      await expect(next).toHaveCount(0);
      expect(offsets).not.toContain(cap);
      await page.reload();
      await expect(previous).toHaveCount(0);
      await expect(next).toBeEnabled();
    });
  }
}
