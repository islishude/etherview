import { useQueryClient, type QueryClient } from "@tanstack/react-query";
import { act, screen, within, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, afterEach, expect, it, vi } from "vitest";
import i18n from "@/i18n";
import { markBrowsingQuery } from "@/api/browsingState";
import {
  completeness,
  configResponse,
  envelope,
  notFound,
  renderExplorer,
  requestURL,
} from "@/test/corePageFixtures";
import type { DeFiPositionsPage } from "@/api/heyapi/types.gen";
const owner = `0x${"11".repeat(20)}`;
const token = `0x${"22".repeat(20)}`;
const hash = `0x${"ab".repeat(32)}`;
let data: DeFiPositionsPage;
let requests: URL[];
let failure: boolean;
let pending: Promise<void> | undefined;
let nextCursor: string | undefined;
beforeEach(async () => {
  await i18n.changeLanguage("en");
  requests = [];
  failure = false;
  pending = undefined;
  nextCursor = undefined;
  data = {
    summary: {
      protocols: "1",
      positions: "1",
      liquidity: "0",
      lending: "1",
      staking: "0",
      withdrawal: "0",
      out_of_range: "0",
      claimable: "0",
      unresolved: "0",
    },
    deployments: [
      {
        protocol: "aave-v3",
        deployment: "aave",
        state: "complete",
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
    ],
  };
  vi.stubGlobal(
    "fetch",
    vi.fn(async (input: RequestInfo | URL) => {
      const url = requestURL(input);
      requests.push(url);
      if (url.pathname === "/api/v1/config") return configResponse();
      if (url.pathname === `/api/v1/addresses/${owner}`)
        return envelope({
          address: owner,
          type: "eoa",
          balance: "0",
          nonce: "0",
          at_block: hash,
          completeness: completeness(),
        });
      if (url.pathname.endsWith("/defi-positions")) {
        await pending;
        if (failure)
          return Response.json(
            { error: { code: "query_failed", message: "Unavailable", request_id: "test" } },
            { status: 503 },
          );
        return envelope(data, {
          next_cursor: url.searchParams.has("cursor") ? undefined : nextCursor,
        });
      }
      if (url.pathname.endsWith("/erc20-balances")) return envelope([]);
      return notFound();
    }),
  );
});
afterEach(() => vi.unstubAllGlobals());
it("deep-links direct positions without fetching token or NFT balances", async () => {
  renderExplorer(`/address/${owner}?tab=assets&asset=defi`);
  expect(await screen.findByText("9.007199254740993123")).toBeVisible();
  const region = screen.getByRole("region", { name: "DeFi positions" });
  expect(within(region).getByRole("heading", { name: "Debt" })).toBeVisible();
  expect(
    within(region).queryByRole("heading", { name: "Underlying assets" }),
  ).not.toBeInTheDocument();
  expect(requests.some((url) => /\/(nfts|erc20-balances)$/.test(url.pathname))).toBe(false);
  expect(screen.getByRole("link", { name: "DeFi" })).toHaveAttribute("aria-current", "page");
});
it.each(["scanning", "partial", "unavailable", "not_configured"] as const)(
  "never claims no assets for %s coverage",
  async (state) => {
    data.positions = [];
    data.summary.positions = "0";
    data.deployments[0]!.state = state;
    renderExplorer(`/address/${owner}?tab=assets&asset=defi`);
    expect(await screen.findByRole("status")).toBeVisible();
    expect(screen.queryByText("Positions")).not.toBeInTheDocument();
    expect(
      screen.queryByText("No positions in the selected completed snapshots."),
    ).not.toBeInTheDocument();
  },
);
it("queries only after opening DeFi and filters through the generated client", async () => {
  const user = userEvent.setup();
  renderExplorer(`/address/${owner}?tab=assets`);
  await screen.findByRole("link", { name: "DeFi" });
  expect(requests.some((url) => url.pathname.endsWith("/defi-positions"))).toBe(false);
  await user.click(screen.getByRole("link", { name: "DeFi" }));
  await screen.findByRole("heading", { name: "Aave V3" });
  await user.selectOptions(screen.getByLabelText("Protocol"), "aave-v3");
  await waitFor(() =>
    expect(requests.some((url) => url.searchParams.get("protocol") === "aave-v3")).toBe(true),
  );
});
it("shows a typed query error without stale balances", async () => {
  failure = true;
  renderExplorer(`/address/${owner}?tab=assets&asset=defi`);
  await screen.findByText("Explorer API is not available yet");
  expect(screen.queryByText("9.007199254740993123")).not.toBeInTheDocument();
});
it("localizes the new tab and quantity groups", async () => {
  await i18n.changeLanguage("zh");
  renderExplorer(`/address/${owner}?tab=assets&asset=defi`);
  expect(await screen.findByRole("heading", { name: "债务" })).toBeVisible();
  expect(screen.getByLabelText("协议")).toBeVisible();
});

it.each([
  ["uniswap-v2", "liquidity", "UNI-V2", "LP tokens held"],
  ["curve", "liquidity", "3CRV", "LP tokens held"],
  ["aave-v3", "supply", "aUSDC", "Receipt tokens held"],
  ["aave-v3", "borrow", "variableDebtUSDC", "Debt tokens"],
  ["lido", "staking", "wstETH", "Tokens held"],
] as const)(
  "shows %s %s receipt holdings separately from underlying quantities",
  async (protocol, kind, symbol, label) => {
    data.deployments[0]!.protocol = protocol;
    data.positions[0] = {
      ...data.positions[0]!,
      protocol,
      kind,
      receipt_asset: {
        kind: "erc20",
        address: token,
        amount: "12345000000000000000",
        decimals: 18,
        symbol,
      },
      assets:
        kind === "borrow"
          ? []
          : [
              {
                kind: "erc20",
                address: owner,
                amount: "250000000000000000",
                decimals: 18,
                symbol: "WETH",
              },
              {
                kind: "erc20",
                address: `0x${"33".repeat(20)}`,
                amount: "800000000",
                decimals: 6,
                symbol: "USDC",
              },
            ],
      debts: kind === "borrow" ? data.positions[0]!.debts : [],
    };
    renderExplorer(`/address/${owner}?tab=assets&asset=defi`);
    await screen.findByRole("article");
    if (protocol === "aave-v3") {
      expect(screen.getByText(label)).not.toBeVisible();
      await userEvent.click(screen.getByLabelText("Position details"));
    }
    expect(await screen.findByRole("heading", { name: label })).toBeVisible();
    expect(screen.getByText("12.345", { exact: true })).toBeVisible();
    const card = screen.getByRole("article");
    expect(within(card).getAllByRole("link", { name: symbol })[0]).toHaveAttribute(
      "href",
      `/token/${token}`,
    );
    if (protocol === "uniswap-v2") {
      expect(within(card).getByRole("heading", { name: "WETH / USDC" })).toBeVisible();
      expect(within(card).getByText("0.25", { exact: true })).toBeVisible();
      expect(within(card).getByText("800", { exact: true })).toBeVisible();
      expect(within(card).queryByText("ETH", { exact: true })).not.toBeInTheDocument();
    }
  },
);

it.each(["uniswap-v3", "uniswap-v4"] as const)(
  "shows %s NFT identity, fee and range without an LP balance",
  async (protocol) => {
    data.deployments[0]!.protocol = protocol;
    data.positions[0] = {
      ...data.positions[0]!,
      protocol,
      kind: "liquidity-nft",
      token_id: "9007199254740993123",
      fee: 3000,
      range: {
        lower_tick: -60,
        upper_tick: 60,
        current_tick: 0,
        sqrt_price_x96: "79228162514264337593543950336",
        in_range: true,
      },
      assets: [{ kind: "erc20", address: token, amount: "0", decimals: 6, symbol: "USDC" }],
      debts: [],
      claimable: [
        { kind: "erc20", address: token, amount: "1000000", decimals: 6, symbol: "USDC" },
      ],
      limitations: ["recorded_claimable_may_include_principal"],
    };
    renderExplorer(`/address/${owner}?tab=assets&asset=defi`);
    expect(await screen.findByText("Position NFT #9,007,199,254,740,993,123")).toBeVisible();
    expect(screen.getByText("Fee: 0.3%")).toBeVisible();
    expect(screen.getByText("In range", { exact: true })).toBeVisible();
    expect(screen.getByRole("heading", { name: "Recorded claimable" })).toBeVisible();
    expect(screen.queryByRole("heading", { name: "LP tokens held" })).not.toBeInTheDocument();
    expect(
      within(screen.getByRole("article")).getByText("0", {
        selector: ".defi-quantity",
        exact: true,
      }),
    ).toBeVisible();
  },
);

it.each(["pending", "claimable", "claimed"] as const)(
  "shows Lido %s requests without ERC-20 receipts",
  async (state) => {
    data.deployments[0]!.protocol = "lido";
    const requested = {
      kind: "erc20" as const,
      address: token,
      amount: "1500000000000000000",
      decimals: 18,
      symbol: "stETH",
    };
    data.positions[0] = {
      ...data.positions[0]!,
      protocol: "lido",
      kind: "withdrawal",
      token_id: "42",
      state,
      debts: [],
      assets: state === "pending" ? [requested] : [],
      receipt_amount: requested.amount,
      requested_asset: state === "pending" ? undefined : requested,
      claim:
        state === "claimed"
          ? {
              receiver: token,
              amount_wei: "1498000000000000000",
              transaction_hash: hash,
              block_hash: hash,
              log_index: "3",
            }
          : undefined,
      claimable: state === "claimable" ? [{ kind: "native", amount: "1498000000000000000" }] : [],
    };
    renderExplorer(`/address/${owner}?tab=assets&asset=defi`);
    expect(await screen.findByText("Withdrawal request #42")).toBeVisible();
    expect(screen.getByRole("heading", { name: "Requested amount" })).toBeVisible();
    if (state === "claimable") {
      await userEvent.click(screen.getByLabelText("Position details"));
      const terms = screen.getAllByRole("term");
      for (const [role, raw] of [
        ["Requested amount · stETH", token + " · 1500000000000000000 Raw units"],
        ["Recorded claimable · ETH", "1498000000000000000 Raw units"],
      ] as const) {
        expect(
          terms.find((term) => term.textContent === role)?.nextElementSibling,
        ).toHaveTextContent(raw);
      }
    } else {
      expect(screen.queryByRole("heading", { name: "Recorded claimable" })).not.toBeInTheDocument();
      if (state === "claimed") {
        expect(screen.getByText("Paid 1.498 ETH")).toBeVisible();
        await userEvent.click(screen.getByLabelText("Position details"));
        expect(screen.getByRole("link", { name: hash })).toHaveAttribute(
          "href",
          `/tx/${hash}?tab=logs`,
        );
        expect(screen.getByText("Recipient").nextElementSibling).toHaveTextContent(token);
      }
    }
    expect(screen.queryByRole("heading", { name: "Receipt tokens held" })).not.toBeInTheDocument();
  },
);

it("keeps unknown precision atomic and distinguishes same-symbol token addresses", async () => {
  data.positions[0]!.debts = [
    { kind: "erc20", address: token, amount: "9007199254740993123", symbol: "SAME" },
    { kind: "erc20", address: owner, amount: "0", symbol: "SAME" },
  ];
  renderExplorer(`/address/${owner}?tab=assets&asset=defi`);
  expect(await screen.findByText(/9,007,199,254,740,993,123/)).toBeVisible();
  const card = screen.getByRole("article");
  expect(within(card).getByText("0x222222…222222")).toBeVisible();
  expect(within(card).getByText("0x111111…111111")).toBeVisible();
  expect(
    within(card)
      .getAllByRole("link", { name: "SAME" })
      .map((link) => link.getAttribute("href")),
  ).toEqual(expect.arrayContaining([`/token/${token}`, `/token/${owner}`]));
});

it("keeps matching token addresses visible on chain ID 1 without confirmed Mainnet identity", async () => {
  const usdc = "0xa0b86991c6218b36c1d19d4a2e9eb0ce3606eb48";
  data.positions[0]!.debts = [
    { kind: "erc20", address: usdc, amount: "1000000", decimals: 6, symbol: "USDC" },
  ];
  renderExplorer(`/address/${owner}?tab=assets&asset=defi`);
  const article = await screen.findByRole("article");
  expect(within(article).getByText("0xa0b869…06eb48")).toBeVisible();
  expect(article.querySelector("img")).toBeNull();
});

it("does not invent pair assets for unsupported hooks", async () => {
  data.deployments[0]!.protocol = "uniswap-v4";
  data.positions[0] = {
    ...data.positions[0]!,
    protocol: "uniswap-v4",
    kind: "liquidity-nft",
    token_id: "1",
    state: "unsupported",
    assets: [],
    debts: [],
    limitations: ["hook_accounting_not_supported"],
  };
  renderExplorer(`/address/${owner}?tab=assets&asset=defi`);
  expect(await screen.findByText("Unsupported accounting")).toBeVisible();
  expect(screen.queryByRole("heading", { name: "Underlying assets" })).not.toBeInTheDocument();
  expect(
    within(screen.getByRole("article")).queryByText("0", { exact: true }),
  ).not.toBeInTheDocument();
});

it("uses the full summary across pages and scopes alert and category queries", async () => {
  const user = userEvent.setup();
  nextCursor = "another-page";
  data.summary = { ...data.summary, positions: "103", liquidity: "102", out_of_range: "2" };
  renderExplorer(`/address/${owner}?tab=assets&asset=defi`);
  expect(await screen.findByText("103")).toBeVisible();
  await user.click(screen.getByRole("button", { name: "Next page" }));
  await screen.findByRole("button", { name: "Previous page" });
  expect(requests.at(-1)?.searchParams.get("cursor")).toBe("another-page");
  expect(screen.getByText("103")).toBeVisible();
  await user.click(screen.getByRole("button", { name: "2 out of range" }));
  await waitFor(() => expect(requests.at(-1)?.searchParams.get("filter")).toBe("out_of_range"));
  expect(requests.at(-1)?.searchParams.has("cursor")).toBe(false);
  await user.selectOptions(screen.getByLabelText("Protocol"), "uniswap-v3");
  await user.click(screen.getByRole("tab", { name: "Liquidity" }));
  await waitFor(() => expect(requests.at(-1)?.searchParams.get("filter")).toBe("liquidity"));
  expect(requests.at(-1)?.searchParams.get("protocol")).toBe("uniswap-v3");
});

it("quotes the pool from Q96 and keeps the exclusive upper tick outside when inverted", async () => {
  data.deployments[0]!.protocol = "uniswap-v3";
  data.positions[0] = {
    ...data.positions[0]!,
    protocol: "uniswap-v3",
    kind: "liquidity-nft",
    debts: [],
    assets: [
      { kind: "erc20", address: token, amount: "0", decimals: 8, symbol: "AAA" },
      { kind: "erc20", address: owner, amount: "1", decimals: 6, symbol: "BBB" },
    ],
    range: {
      lower_tick: -60,
      upper_tick: 0,
      current_tick: 0,
      in_range: false,
      sqrt_price_x96: "79228162514264337593543950336",
    },
  };
  renderExplorer(`/address/${owner}?tab=assets&asset=defi`);
  expect(await screen.findByText("Above range")).toBeVisible();
  expect(screen.getByText("Current ≈ 100 BBB / AAA")).toBeVisible();
  await userEvent.click(screen.getByLabelText("Invert price quote"));
  expect(screen.getByText("Below range")).toBeVisible();
  expect(screen.getByText("Current ≈ 0.01 AAA / BBB")).toBeVisible();
});

it("positions the quote within one tick and distinguishes the raw balance roles", async () => {
  const asset = {
    kind: "erc20" as const,
    address: token,
    amount: "101",
    decimals: 6,
    symbol: "AAA",
  };
  data.deployments[0]!.protocol = "uniswap-v3";
  data.positions[0] = {
    ...data.positions[0]!,
    protocol: "uniswap-v3",
    kind: "liquidity-nft",
    debts: [],
    assets: [asset, { ...asset, address: owner, symbol: "BBB" }],
    unsettled_fees: [{ ...asset, amount: "202" }],
    claimable: [{ ...asset, amount: "303" }],
    limitations: ["recorded_claimable_may_include_principal"],
    range: {
      lower_tick: 0,
      upper_tick: 1,
      current_tick: 0,
      in_range: true,
      sqrt_price_x96: "79231331640764908167047692094",
    },
  };
  renderExplorer(`/address/${owner}?tab=assets&asset=defi`);
  const article = await screen.findByRole("article");
  expect(within(article).getByText("Current ≈ 1.00008 BBB / AAA")).toBeVisible();
  // The square root encodes a price 80% through this tick on the log axis.
  const fraction = () => {
    const band = article.querySelector("rect[x][width$='%']")!;
    const x = parseFloat(article.querySelector("circle[cx$='%']")!.getAttribute("cx")!);
    return (x - parseFloat(band.getAttribute("x")!)) / parseFloat(band.getAttribute("width")!);
  };
  expect(fraction()).toBeCloseTo(0.8, 3);
  await userEvent.click(screen.getByLabelText("Invert price quote"));
  expect(fraction()).toBeCloseTo(0.2, 3);
  await userEvent.click(screen.getByLabelText("Position details"));
  for (const [role, raw] of [
    ["Underlying assets", "101"],
    ["Unsettled fees", "202"],
    ["Recorded claimable", "303"],
  ] as const) {
    const term = within(article)
      .getAllByRole("term")
      .find((el) => el.textContent === role + " · AAA");
    expect(term?.nextElementSibling).toHaveTextContent(token + " · " + raw);
  }
});

it("keeps focus through a pending attention query and clearing its filter in Chinese", async () => {
  await i18n.changeLanguage("zh");
  const user = userEvent.setup();
  data.summary.out_of_range = "2";
  renderExplorer(`/address/${owner}?tab=assets&asset=defi`);
  const button = await screen.findByRole("button", { name: "2 个仓位超出区间" });
  let release!: () => void;
  pending = new Promise<void>((resolve) => {
    release = resolve;
  });
  button.focus();
  await user.keyboard("{Enter}");
  const panel = screen.getByRole("tabpanel", { name: "超出区间" });
  expect(panel).toHaveFocus();
  release();
  await within(panel).findByRole("article");
  expect(panel).toHaveFocus();
  await user.tab({ shift: true });
  expect(screen.getByRole("button", { name: "超出区间 · 清除筛选" })).toHaveFocus();
  await user.tab({ shift: true });
  await user.tab({ shift: true });
  expect(screen.getByRole("tab", { name: "全部仓位" })).toHaveFocus();
  expect(panel).toHaveAccessibleName("超出区间");
  await user.tab();
  await user.tab();
  expect(screen.getByRole("button", { name: "超出区间 · 清除筛选" })).toHaveFocus();
  await user.keyboard("{Enter}");
  expect(screen.getByRole("tabpanel", { name: "全部仓位" })).toHaveFocus();
});

function renderPortfolioWithClient() {
  let client!: QueryClient;
  function CaptureClient() {
    client = useQueryClient();
    return null;
  }
  renderExplorer(`/address/${owner}?tab=assets&asset=defi`, <CaptureClient />);
  return client;
}

it("reveals the remaining compact position when a collapsed group refreshes", async () => {
  data.deployments[0]!.protocol = "uniswap-v2";
  const lp = {
    ...data.positions[0]!,
    protocol: "uniswap-v2" as const,
    kind: "liquidity" as const,
    assets: data.positions[0]!.debts,
    debts: [],
  };
  data.positions = [lp, { ...lp, id: "other" }];
  const client = renderPortfolioWithClient();
  await userEvent.click(await screen.findByRole("button", { name: "Uniswap V2" }));
  expect(screen.queryByRole("article")).not.toBeInTheDocument();
  data.positions = [lp];
  await act(() => client.refetchQueries({ queryKey: ["address", owner, "defi-positions"] }));
  expect(await screen.findByRole("article")).toBeVisible();
});

it("keeps the final page in response order with page-local counts after publication", async () => {
  nextCursor = "page-two";
  const pool = {
    ...data.positions[0]!,
    protocol: "uniswap-v2" as const,
    deployment: "v2",
    kind: "liquidity" as const,
    assets: data.positions[0]!.debts,
    debts: [],
  };
  data.deployments = [
    { ...data.deployments[0]!, protocol: "uniswap-v2", deployment: "v2" },
    { ...data.deployments[0]!, protocol: "curve", deployment: "curve" },
  ];
  data.positions = Array.from({ length: 25 }, (_, i) => ({
    ...pool,
    protocol: "curve",
    deployment: "curve",
    id: String(i),
  }));
  data.summary = {
    ...data.summary,
    protocols: "2",
    positions: "27",
    lending: "0",
    liquidity: "27",
  };
  const client = renderPortfolioWithClient();
  const panel = await screen.findByRole("tabpanel", { name: "All positions" });
  const next = await within(panel).findByRole("button", { name: "Next page" });
  data.positions = [
    { ...pool, protocol: "curve", deployment: "curve", id: "25" },
    { ...pool, id: "26" },
  ];
  await userEvent.click(next);
  await within(panel).findByRole("button", { name: "Previous page" });
  const active = client.getQueryCache().findAll({
    queryKey: ["address", owner, "defi-positions"],
    type: "active",
  });
  await act(async () => active.forEach((query) => markBrowsingQuery(query)));
  expect(within(panel).queryByRole("button", { name: "Previous page" })).not.toBeInTheDocument();
  expect(within(panel).getAllByText("1 on this page")).toHaveLength(2);
  const groups = within(panel).getAllByRole("heading", { level: 3 });
  expect(groups.map((heading) => heading.textContent)).toEqual(["Curve", "Uniswap V2"]);
});
