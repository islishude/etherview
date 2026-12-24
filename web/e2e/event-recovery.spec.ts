import { expect, test } from "@playwright/test";

const operationHash = `0x${"12".repeat(32)}`;

test("block pagination survives indexing publications but stops on a reorg", async ({ page }) => {
  await page.setViewportSize({ width: 320, height: 850 });
  await page.clock.install();
  await page.addInitScript(() => {
    window.EventSource = class extends EventSource {
      constructor(url: string | URL, options?: EventSourceInit) {
        super(url, options);
        Object.assign(window, { chainEvents: this });
      }
    };
  });
  let head = "2";
  await page.route("**/api/v1/blocks?*", async (route) => {
    if (new URL(route.request().url()).searchParams.has("cursor")) return route.continue();
    const response = await route.fetch();
    const body = await response.json();
    body.data[0].number = head;
    await route.fulfill({ response, json: body });
  });
  await page.goto("/blocks");
  const next = page.getByRole("button", { name: "Next page" });
  await expect(next).toBeEnabled();
  await page.evaluate(() => {
    const data = JSON.stringify({
      reason: "browsing_publication",
      stage: "core",
      block_number: "3",
    });
    Reflect.get(window, "chainEvents").dispatchEvent(new MessageEvent("status", { data }));
  });
  await page.clock.runFor(300);
  await expect(next).toBeEnabled();
  await next.click();
  await expect(page.getByRole("table").getByRole("link", { name: "1", exact: true })).toBeVisible();
  const previous = page.getByRole("button", { name: "Previous page" });
  await expect(previous).toBeEnabled();
  head = "3";
  await page.clock.fastForward(5_000);
  await previous.click();
  await expect(next).toBeEnabled();
  const block = page.getByRole("table").getByRole("link");
  await expect(block).toHaveText("2");
  await expect(previous).toBeDisabled();
  expect((await previous.boundingBox())!.y).toBe((await next.boundingBox())!.y);
  await page.setViewportSize({ width: 1280, height: 850 });
  await next.click();
  await expect(previous).toBeEnabled();
  await page.evaluate(() => {
    Reflect.get(window, "chainEvents").dispatchEvent(new MessageEvent("reorg"));
  });
  await expect(page.getByText("Data changed", { exact: true })).toBeVisible();
  await expect(previous).toBeDisabled();
  await page.getByRole("button", { name: "Refresh", exact: true }).click();
  await expect(next).toBeEnabled();
  await expect(block).toHaveText("3");
});

test("home withdraws an orphan while its same-height replacement is unavailable", async ({
  context,
  page,
}) => {
  await context.addCookies([
    { name: "etherview_e2e_home", value: `reorg-${Date.now()}`, url: "http://127.0.0.1:4173" },
  ]);
  const block = page.getByRole("link", { name: "#2", exact: true });
  const previous = `/blocks/0x${"2".repeat(64)}`;
  const replacement = `/blocks/0x${"3".padStart(64, "0")}`;
  let release = () => {};
  const recovered = new Promise<void>((resolve) => {
    release = resolve;
  });
  let attempts = 0;
  await page.route(
    "**/api/v1/home?min_event_id=f1c13d90-62df-4502-811a-a777f38bce24.2",
    async (route) => {
      if (++attempts === 1) {
        await route.fulfill({
          status: 503,
          json: {
            error: { code: "home_snapshot_unavailable", message: "Retry", request_id: "home" },
          },
        });
        return;
      }
      await recovered;
      await route.continue();
    },
  );
  const events = page.waitForResponse("**/api/v1/events");
  await page.goto("/");
  await events;
  await expect(block).toHaveAttribute("href", previous);
  await page.evaluate(() => fetch("/__e2e/home/reorg", { method: "POST" }));
  await expect.poll(() => attempts).toBe(2);
  await expect(block).toHaveCount(0);
  await expect(page.locator('a[href^="/tx/"]')).toHaveCount(0);
  release();
  await expect(block).toHaveAttribute("href", replacement);
  await expect(page.locator('a[href^="/tx/"]')).toHaveCount(1);
  expect(attempts).toBe(2);
});

test("native EventSource recovers from an expired cursor without duplicate instances", async ({
  page,
  context,
}) => {
  await page.addInitScript(() => {
    const Native = window.EventSource;
    const state = { created: 0, active: 0, maximum: 0, opened: 0 };
    Object.assign(window, { eventSourceProbe: state });
    window.EventSource = class extends Native {
      private counted = true;
      constructor(url: string | URL, options?: EventSourceInit) {
        super(url, options);
        state.created++;
        state.active++;
        state.maximum = Math.max(state.maximum, state.active);
        this.addEventListener("open", () => {
          state.opened++;
        });
        this.addEventListener("error", () => {
          if (this.readyState === Native.CLOSED) this.releaseCount();
        });
      }
      private releaseCount() {
        if (this.counted) state.active--;
        this.counted = false;
      }
      override close() {
        this.releaseCount();
        super.close();
      }
    };
  });
  const cursors: (string | undefined)[] = [];
  let blockReads = 0;
  page.on("request", (request) => {
    if (new URL(request.url()).pathname === "/api/v1/blocks") blockReads++;
  });
  await context.addCookies([
    { name: "etherview_e2e_home", value: `recovery-${Date.now()}`, url: "http://127.0.0.1:4173" },
  ]);
  page.on("request", (request) => {
    if (new URL(request.url()).pathname === "/api/v1/events") {
      const index = cursors.length;
      cursors.push(undefined);
      void request.allHeaders().then((headers) => {
        cursors[index] = headers["last-event-id"];
      });
    }
  });
  // The app-level stream can open before the lazy page has any query observers.
  // Force that order rather than depending on the runner's chunk-loading speed.
  let releasePage = () => {};
  const pageReady = new Promise<void>((resolve) => {
    releasePage = resolve;
  });
  await page.route("**/assets/pages-*.js", async (route) => {
    await pageReady;
    await route.continue();
  });
  await page.goto("/blocks", { waitUntil: "domcontentloaded" });
  await expect
    .poll(() => page.evaluate(() => Reflect.get(window, "eventSourceProbe").opened))
    .toBe(1);
  expect(blockReads).toBe(0);
  releasePage();
  await expect(page.getByRole("table").getByRole("link", { name: "2", exact: true })).toBeVisible();
  // Stop interception before checking native reconnect request headers.
  await page.unroute("**/assets/pages-*.js");
  const beforeHead = blockReads;
  await page.evaluate(() => fetch("/__e2e/home/head", { method: "POST" }));
  await page.waitForTimeout(350);
  expect(blockReads).toBe(beforeHead);
  const beforeRecovery = blockReads;
  await page.evaluate(() => fetch("/__e2e/events/expire", { method: "POST" }));
  await expect.poll(() => cursors.length, { timeout: 10000 }).toBe(3);
  await expect
    .poll(() => cursors)
    .toEqual([undefined, "f1c13d90-62df-4502-811a-a777f38bce24.2", undefined]);
  await expect
    .poll(() => page.evaluate(() => Reflect.get(window, "eventSourceProbe").opened))
    .toBe(2);
  await expect(page.getByText(/Data changed/)).toBeVisible();
  expect(blockReads).toBe(beforeRecovery);
  await page.getByRole("button", { name: "Refresh", exact: true }).click();
  await expect.poll(() => blockReads).toBeGreaterThan(beforeRecovery);
  const probe = await page.evaluate(() => Reflect.get(window, "eventSourceProbe"));
  expect(probe.created).toBe(2);
  expect(probe.maximum).toBe(1);
  expect(probe.active).toBe(1);
});

test("UserOperation snapshots require manual refresh after heads and reorgs", async ({
  context,
  page,
}) => {
  await context.addCookies([
    { name: "etherview_e2e_home", value: `userop-${Date.now()}`, url: "http://127.0.0.1:4173" },
  ]);
  let listReads = 0;
  let detailReads = 0;
  let orphaned = false;
  await page.route(`**/api/v1/user-operations/${operationHash}`, async (route) => {
    detailReads++;
    if (orphaned) {
      await route.fulfill({
        status: 404,
        contentType: "application/json",
        body: JSON.stringify({
          error: {
            code: "not_found",
            message: "UserOperation not found",
            request_id: "reorg-test",
          },
        }),
      });
    } else {
      await route.continue();
    }
  });
  page.on("request", (request) => {
    if (new URL(request.url()).pathname === "/api/v1/user-operations") listReads++;
  });
  await page.goto("/user-operations");
  await expect(page.getByRole("table").getByRole("link", { name: /0x121212/u })).toBeVisible();
  const beforeHead = listReads;
  await page.evaluate(() => fetch("/__e2e/home/head", { method: "POST" }));
  await page.waitForTimeout(350);
  expect(listReads).toBe(beforeHead);
  await page
    .getByRole("table")
    .getByRole("link", { name: /0x121212/u })
    .click();
  await expect(page.getByText("paymaster rejected", { exact: true }).first()).toBeVisible();
  const beforeDetailHead = detailReads;
  await page.evaluate(() => fetch("/__e2e/home/head", { method: "POST" }));
  await page.waitForTimeout(350);
  expect(detailReads).toBe(beforeDetailHead);
  orphaned = true;
  await page.evaluate(() => fetch("/__e2e/home/reorg", { method: "POST" }));
  await expect(page.getByText(/Data changed/)).toBeVisible();
  expect(detailReads).toBe(beforeDetailHead);
  await page.getByRole("button", { name: "Refresh", exact: true }).click();
  await expect(page.getByText("paymaster rejected", { exact: true })).toHaveCount(0);
  await expect(page.getByText("0xdeadbeef", { exact: true })).toHaveCount(0);
  await expect(page.getByText("Indexed entity not found", { exact: true })).toBeVisible();
});
