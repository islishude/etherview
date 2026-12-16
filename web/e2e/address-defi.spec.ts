import { expect, test } from "@playwright/test";
import AxeBuilder from "@axe-core/playwright";
import { appearanceCases, collectBrowserErrors, configureAppearance } from "./appearance";
import type { DeFiPositionsPage } from "../src/api/heyapi/types.gen";

const owner = `0x${"1".repeat(40)}`;
const token = `0x${"2".repeat(40)}`;
const hash = `0x${"ab".repeat(32)}`;
const fixture: DeFiPositionsPage = {
  summary: {
    protocols: "6",
    positions: "9",
    liquidity: "5",
    lending: "2",
    staking: "1",
    withdrawal: "1",
    out_of_range: "1",
    claimable: "1",
    unresolved: "1",
  },
  deployments: [
    {
      protocol: "aave-v3",
      deployment: "aave",
      updated_at: "2026-12-01T12:34:56Z",
      state: "complete",
      block_number: "99",
      block_hash: hash,
    },
    {
      protocol: "uniswap-v4",
      deployment: "uniswap",
      state: "partial",
      block_number: "99",
      block_hash: hash,
    },
  ],
  positions: [
    {
      id: "loan",
      protocol: "aave-v3",
      deployment: "aave",
      owner,
      kind: "borrow",
      contract: token,
      assets: [],
      debts: [{ kind: "erc20", address: token, amount: "9007199254740993123", decimals: 18 }],
      claimable: [],
      unsettled_fees: [],
      state: "available",
      limitations: [],
      block_number: "99",
      block_hash: hash,
    },
    {
      id: "lp",
      protocol: "uniswap-v4",
      deployment: "uniswap",
      owner,
      kind: "liquidity-nft",
      contract: token,
      token_id: (2n ** 256n - 1n).toString(),
      pool_id: hash,
      hook: token,
      assets: [],
      debts: [],
      claimable: [],
      unsettled_fees: [],
      state: "unsupported",
      limitations: ["hook_accounting_not_supported"],
      block_number: "99",
      block_hash: hash,
    },
  ],
};

const receipt = {
  kind: "erc20" as const,
  address: token,
  amount: "12345000000000000000",
  decimals: 18,
  symbol: "UNI-V2",
};
const underlying = [
  {
    kind: "erc20" as const,
    address: "0xc02aaa39b223fe8d0a0e5c4f27ead9083c756cc2",
    amount: "250000000000000000",
    decimals: 18,
    symbol: "WETH",
  },
  {
    kind: "erc20" as const,
    address: "0xa0b86991c6218b36c1d19d4a2e9eb0ce3606eb48",
    amount: "800000000",
    decimals: 6,
    symbol: "USDC",
  },
];
for (const protocol of ["uniswap-v2", "uniswap-v3", "curve", "lido"] as const) {
  fixture.deployments.push({
    protocol,
    deployment: protocol,
    state: "complete",
    block_number: "99",
    block_hash: hash,
  });
  fixture.positions.push({
    ...fixture.positions[0]!,
    id: protocol,
    protocol,
    deployment: protocol,
    kind:
      protocol === "lido" ? "staking" : protocol === "uniswap-v3" ? "liquidity-nft" : "liquidity",
    receipt_asset:
      protocol === "uniswap-v3"
        ? undefined
        : {
            ...receipt,
            symbol: protocol === "lido" ? "wstETH" : protocol === "curve" ? "3CRV" : "UNI-V2",
          },
    token_id: protocol === "uniswap-v3" ? "42" : undefined,
    fee: protocol === "uniswap-v3" ? 3000 : undefined,
    range:
      protocol === "uniswap-v3"
        ? {
            lower_tick: -196950,
            upper_tick: -193890,
            current_tick: -195486,
            sqrt_price_x96: "4509798141663897281450541",
            in_range: true,
          }
        : undefined,
    assets: protocol === "lido" ? [{ ...underlying[0]!, symbol: "stETH" }] : underlying,
    debts: [],
    limitations: protocol === "curve" ? ["metapool_underlying_expanded"] : [],
  });
}
fixture.positions[0]!.receipt_asset = {
  ...receipt,
  amount: "9007199254740993123",
  symbol: "variableDebtUSDC",
};

const lp = fixture.positions.find((p) => p.protocol === "uniswap-v3")!;
lp.claimable = underlying.map((a) => ({ ...a, amount: "0" }));
lp.limitations = ["recorded_claimable_may_include_principal"];
lp.unsettled_fees = [
  { ...underlying[0]!, amount: "3000000000000000" },
  { ...underlying[1]!, amount: "12360000" },
];
const loan = fixture.positions[0]!;
loan.debts[0]!.symbol = "USDC";
const stake = fixture.positions.find((p) => p.protocol === "lido")!;
stake.receipt_asset!.address = "0x7f39c581f595b53c5cb19bd0b3f8da6c935e2ca0";
const steth = {
  ...underlying[0]!,
  symbol: "stETH",
  address: "0xae7ab96520de3a18e5e111b5eaab095312d7fe84",
  amount: "1500000000000000000",
};
stake.assets = [{ ...steth, amount: "14980000000000000000" }];
fixture.positions.push(
  {
    ...lp,
    id: "outside",
    claimable: [lp.claimable[0]!, { ...lp.claimable[1]!, amount: "1020000" }],
    token_id: "128518",
    fee: 500,
    range: { ...lp.range!, lower_tick: -197690, upper_tick: -195920, in_range: false },
    assets: [
      { ...underlying[0]!, amount: "0" },
      { ...underlying[1]!, amount: "2450000000" },
    ],
  },
  {
    ...loan,
    id: "deposit",
    kind: "supply",
    receipt_asset: { ...receipt, symbol: "aWETH", amount: "2500000000000000000" },
    debts: [],
    assets: [{ ...underlying[0]!, amount: "2500000000000000000" }],
    collateral: true,
  },
  {
    ...stake,
    id: "exit",
    kind: "withdrawal",
    receipt_asset: undefined,
    token_id: "1025",
    state: "claimable",
    requested_asset: steth,
    assets: [],
    claimable: [{ kind: "native", amount: "1498000000000000000" }],
  },
);

for (const appearance of appearanceCases) {
  test(`address DeFi ${appearance.width}px ${appearance.language} ${appearance.theme}`, async ({
    page,
  }, testInfo) => {
    await configureAppearance(page, appearance);
    const errors = collectBrowserErrors(page);
    const requests: string[] = [];
    page.on("request", (request) => {
      const url = new URL(request.url());
      if (/\/(erc20-balances|nfts|defi-positions)$/.test(url.pathname)) requests.push(url.pathname);
    });
    await page.route(`**/api/v1/addresses/${owner}/defi-positions?*`, async (route) => {
      const protocol = new URL(route.request().url()).searchParams.get("protocol");
      const filter = new URL(route.request().url()).searchParams.get("filter");
      const positions = fixture.positions.filter((p) => !protocol || p.protocol === protocol);
      await route.fulfill({
        json: {
          data: {
            summary: protocol
              ? {
                  ...fixture.summary,
                  protocols: "1",
                  positions: "2",
                  liquidity: "0",
                  staking: "0",
                  withdrawal: "0",
                  claimable: "0",
                  out_of_range: "0",
                  unresolved: "0",
                }
              : fixture.summary,
            deployments: fixture.deployments.filter((d) => !protocol || d.protocol === protocol),
            positions: positions.filter(
              (p) => !filter || (filter === "out_of_range" && p.range?.in_range === false),
            ),
          },
          meta: { request_id: "defi-browser", chain_id: "1" },
        },
      });
    });
    await page.goto(`/address/${owner}?tab=assets&asset=defi`);
    await expect(page.locator(".defi-position")).toHaveCount(fixture.positions.length);
    await expect(page.getByText("9.007199254740993123", { exact: true }).first()).toBeVisible();
    expect(requests.some((path) => /\/(erc20-balances|nfts)$/.test(path))).toBe(false);
    const v2 = page
      .getByRole("article")
      .filter({ has: page.getByRole("link", { name: "UNI-V2", exact: true }) });
    await expect(v2.getByRole("heading", { name: "WETH / USDC" })).toBeVisible();
    await expect(v2.getByRole("heading", { name: "WETH / USDC" }).locator("img")).toHaveCount(2);
    await expect(v2.getByText("12.345", { exact: true })).toBeVisible();
    await expect(v2.getByText("0.25", { exact: true })).toBeVisible();
    await expect(v2.getByText("800", { exact: true })).toBeVisible();
    const exit = page
      .getByRole("article")
      .filter({ has: page.getByRole("heading", { name: /#1,025/ }) });
    for (const [label, amount, symbol] of [
      [/^(Requested amount|申请数量)$/, "1.5", "stETH"],
      [/^(Recorded claimable|已记账待领取)$/, "1.498", "ETH"],
    ] as const) {
      const group = exit
        .locator(".defi-amounts")
        .filter({ has: page.getByRole("heading", { name: label }) });
      await expect(group.getByText(amount, { exact: true })).toBeVisible();
      await expect(group.getByText(symbol, { exact: true })).toBeVisible();
    }
    const selected = page.getByRole("link", { name: "DeFi", exact: true });
    await expect(selected).toHaveAttribute("aria-current", "page");
    const published = page.locator('time[datetime="2026-12-01T12:34:56Z"]');
    await expect(published).toHaveCount(2);
    await expect(published.first()).toBeVisible();
    await page.locator(".defi-coverage summary").click();
    await expect(published.last()).toBeVisible();
    await expect(published.last()).toHaveText(await published.first().innerText());
    await page.locator(".defi-coverage summary").click();
    const ranges = page.locator(".defi-position").filter({ has: page.locator(".defi-range") });
    await expect(ranges.first().locator(".defi-balances h5")).toHaveCount(2);
    await expect(ranges.first().locator(".defi-note")).toHaveCount(0);
    await expect(ranges.last().locator(".defi-balances h5")).toHaveCount(3);
    await expect(ranges.last().locator(".defi-note")).toBeVisible();
    await page.locator(".defi-position summary").last().click();
    await expect(page.locator(".defi-details").last()).toBeVisible();
    expect(
      await page.evaluate(() => document.documentElement.scrollWidth - innerWidth),
    ).toBeLessThanOrEqual(1);
    expect(
      (
        await new AxeBuilder({ page })
          .withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa"])
          .analyze()
      ).violations,
    ).toEqual([]);
    await page.locator(".defi-position summary").last().click();
    await expect(page.locator(".defi-details").last()).toBeHidden();
    await page.locator("#defi-protocol").focus();
    await page.evaluate(() => window.scrollTo(0, 0));
    const screenshot = testInfo.outputPath("defi.png");
    await page.screenshot({ path: screenshot, fullPage: true });
    await testInfo.attach("DeFi", { path: screenshot, contentType: "image/png" });
    await page.locator(".defi-attention button").first().click();
    await expect(page.locator(".defi-position")).toHaveCount(1);
    await expect(page.locator(".defi-range .defi-warning")).toBeVisible();
    await expect(page.locator(".defi-overview dd").nth(1)).toHaveText("9");
    await page.locator(".defi-attention button").first().click();
    await page.locator("#defi-protocol").selectOption("aave-v3");
    await expect(page.locator(".defi-position")).toHaveCount(2);
    await expect(page.locator(".defi-loans")).toBeVisible();
    await page.reload();
    await expect(selected).toHaveAttribute("aria-current", "page");
    await expect(page.locator(".defi-position")).toHaveCount(fixture.positions.length);
    expect(errors).toEqual([]);
  });
}
