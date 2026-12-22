import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { createRequire } from "node:module";

const { chromium, expect } = createRequire(new URL("../../../web/package.json", import.meta.url))(
  "@playwright/test",
);
const day = 86400;
const iso = (seconds) => new Date(seconds * 1000).toISOString().replace(".000Z", "Z");

export async function charts({ rpc, api, mine, creation, request, until }) {
  const tip = await rpc("eth_getBlockByNumber", "latest", false);
  const start = (Math.floor(Number(tip.timestamp) / day) + 1) * day;
  const at = async (time, txs) => {
    await rpc("evm_setNextBlockTimestamp", time);
    return mine(txs.map((name) => ({ data: creation(name) })));
  };
  await at(start, ["Coin"]);
  const [last] = await at(start + day, ["Coin", "Coin", "Batch"]);
  const cutoff = start + 2 * day;
  const [successor] = await at(cutoff, ["Child"]);
  await at(cutoff + 10, ["Child"]);
  const [head] = await at(cutoff + 20, ["Child", "Child"]);
  const root = "stats/charts/";
  const range = new URLSearchParams({
    from_time: iso(start),
    to_time: iso(cutoff),
    interval: "day",
  });
  const report = await until("two complete UTC days", async () => {
    const response = await fetch(api + "/api/v1/" + root + "overview");
    if (response.status === 503) return;
    assert.equal(response.status, 200);
    const { data } = await response.json();
    if (data.metrics.find((m) => m.metric === "nft-transfers")?.to_time === iso(cutoff))
      return data;
  });
  const series = new Map();
  for (const [metric, counts] of [
    ["erc20-transfers", ["2", "4"]],
    ["nft-transfers", ["0", "3"]],
    ["transactions", ["1", "3"]],
  ]) {
    const preview = report.metrics.find((m) => m.metric === metric);
    assert.deepEqual([preview.previous_value, preview.current_value], counts);
    const { data } = await request(root + metric + "?" + range);
    assert.match(preview.rule_version, /^[0-9]+$/);
    assert.equal(preview.rule_version, data.rule_version);
    assert.deepEqual(
      data.points.map((p) => p.value),
      counts,
    );
    // Empty hours are proven by the blocks bracketing the gap. The
    // successor contributes to the coverage range but not the day totals.
    assert.equal(data.points[1].from_block, String(Number(last.blockNumber)));
    assert.equal(data.points[1].to_block, String(Number(successor.blockNumber)));
    assert.equal(data.points[1].bucket_end, iso(cutoff));
    series.set(metric, data);
  }
  const live = Number(head.blockNumber);
  const recent = await until("summary at live head", async () => {
    const { data } = await request("stats/summary?from_block=" + (live - 1) + "&to_block=" + live);
    if (data.snapshot.block_hash === head.blockHash) return data;
  });
  assert.equal(Number(recent.average_tps), 3 / 20);
  const block = await rpc("eth_getBlockByHash", last.blockHash, false);
  const utilization = await request(root + "gas-utilization?" + range);
  assert.ok(
    Math.abs(
      Number(utilization.data.points[1].value) -
        (100 * Number(block.gasUsed)) / Number(block.gasLimit),
    ) < 0.000001,
  );
  const browser = await chromium.launch({
    channel: process.env.PLAYWRIGHT_USE_BUNDLED === "1" ? undefined : "chrome",
  });
  try {
    const page = await browser.newPage({ baseURL: api, locale: "en-US", reducedMotion: "reduce" });
    const metric = "erc20-transfers";
    await page.goto("/charts/" + metric + "?range=custom&" + range);
    const canvas = page.locator(".chart-detail-panel canvas").first();
    await expect(canvas).toBeVisible();
    await canvas.scrollIntoViewIfNeeded();
    const box = await canvas.boundingBox();
    await page.mouse.move(box.x + box.width / 2, box.y + box.height / 2);
    await page.mouse.wheel(0, -500);
    const download = page.waitForEvent("download");
    await page.getByRole("button", { name: "Download CSV" }).click();
    const file = await download;
    const expected = series
      .get(metric)
      .points.map((p) =>
        [p.bucket_start, p.bucket_end, p.value, p.partial, p.from_block, p.to_block].join(","),
      );
    assert.deepEqual(
      readFileSync(await file.path(), "utf8")
        .trim()
        .split("\n"),
      ["bucket_start,bucket_end,value,partial,from_block,to_block", ...expected],
    );
    await page.goto("/");
    const home = (await request("home")).data;
    assert.equal(home.status.indexed_block, String(live));
    const ratio =
      home.blocks.reduce((v, b) => v + Number(b.gas_used), 0) /
      home.blocks.reduce((v, b) => v + Number(b.gas_limit), 0);
    const text = await page.locator(".block-activity-values dd").nth(1).innerText();
    assert.ok(Math.abs(parseFloat(text) - 100 * ratio) < 0.01, text);
  } finally {
    await browser.close();
  }
  console.log(
    "daily token counts and CSV agree across zoom, latest TPS and utilization extend past cutoff",
  );
  return Array.from(series, ([metric, data]) => ({
    metric,
    version: data.rule_version,
    points: data.points.map((p) => [p.value, p.partial, p.from_block, p.to_block]),
  }));
}
