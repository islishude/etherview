import { withVerificationSession } from "../../test/verificationSession";
import { uploadFiles } from "@/test/verificationUpload";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { createMemoryHistory, RouterProvider } from "@tanstack/react-router";
import axe from "axe-core";
import { fireEvent, render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import i18n from "@/i18n";
import { makeRouter } from "@/router";
import { AuthProvider } from "@/auth/AuthProvider";
import { ThemeProvider } from "@/theme/ThemeProvider";
import { WalletProvider } from "@/wallet/WalletProvider";

vi.mock("echarts/core", () => ({
  use: vi.fn(),
  init: vi.fn(() => ({ setOption: vi.fn(), resize: vi.fn(), dispose: vi.fn() })),
}));
vi.mock("echarts/charts", () => ({ LineChart: {} }));
vi.mock("echarts/components", () => ({
  DataZoomComponent: {},
  GridComponent: {},
  LegendComponent: {},
  TooltipComponent: {},
}));
vi.mock("echarts/renderers", () => ({ CanvasRenderer: {} }));

const address = `0x${"12".repeat(20)}`;
const owner = `0x${"34".repeat(20)}`;
const blockHash = `0x${"56".repeat(32)}`;
const codeHash = `0x${"78".repeat(32)}`;
const meta = { request_id: "capability-pages-test", chain_id: "1" };

describe("P50 capability pages", () => {
  beforeEach(async () => {
    await i18n.changeLanguage("en");
    document.title = "Etherview";
  });

  afterEach(() => {
    vi.unstubAllGlobals();
  });

  it("renders authenticated genesis accounts with string quantities and cursor paging", async () => {
    const cursor = "genesis:snapshot+next/page?2";
    const fetcher = vi.fn(async (input: RequestInfo | URL) => {
      const path = String(input);
      const request = new URL(path, "http://etherview.test");
      if (path === "/api/v1/config") return configResponse({});
      if (
        request.pathname === "/api/v1/genesis/accounts" &&
        request.searchParams.get("limit") === "25" &&
        !request.searchParams.get("cursor")
      ) {
        return Response.json({
          data: [
            {
              address,
              type: "contract",
              balance: "1000000000000000000",
              nonce: "3",
              code_hash: codeHash,
              storage_root: blockHash,
              block_hash: blockHash,
            },
          ],
          meta: { ...meta, next_cursor: cursor },
        });
      }
      if (
        request.pathname === "/api/v1/genesis/accounts" &&
        request.searchParams.get("cursor") === cursor
      ) {
        return Response.json({ data: [], meta });
      }
      return apiError("not_found", 404);
    });
    vi.stubGlobal("fetch", fetcher);
    renderExplorer("/genesis");

    expect(await screen.findByRole("heading", { name: "Genesis accounts" })).toBeVisible();
    expect(await screen.findByText("1", { exact: true })).toBeVisible();
    expect(screen.getByText("Contract account")).toBeVisible();
    expect(screen.getByRole("link", { name: "0x121212…121212" })).toHaveAttribute(
      "href",
      `/address/${address}`,
    );
    await userEvent.setup().click(screen.getByRole("button", { name: "Next page" }));
    expect(await screen.findByText("The authenticated genesis allocation is empty.")).toBeVisible();
    expect(fetcher).toHaveBeenCalledWith(
      "/api/v1/genesis/accounts?limit=25&cursor=genesis%3Asnapshot%2Bnext%2Fpage%3F2",
      expect.anything(),
    );
  });

  it("round-trips token cursors and recovers an invalid canonical snapshot", async () => {
    const cursor = "tokens:snapshot+next/page?2&rank=1";
    let firstPageRequests = 0;
    const fetcher = vi.fn(async (input: RequestInfo | URL) => {
      const path = String(input);
      if (path === "/api/v1/config") return configResponse({});
      if (path === "/api/v1/tokens?limit=25") {
        firstPageRequests += 1;
        return Response.json({
          data: [tokenContract("Token One")],
          meta: { ...meta, next_cursor: cursor },
        });
      }
      if (
        path === "/api/v1/tokens?limit=25&cursor=tokens%3Asnapshot%2Bnext%2Fpage%3F2%26rank%3D1"
      ) {
        return apiError("invalid_cursor", 400);
      }
      return apiError("not_found", 404);
    });
    vi.stubGlobal("fetch", fetcher);
    renderExplorer("/tokens");

    expect(await screen.findByText("Token One")).toBeVisible();
    const user = userEvent.setup();
    await user.click(screen.getByRole("button", { name: "Next page" }));
    expect(await screen.findByText("This page cursor is no longer valid")).toBeVisible();
    expect(fetcher).toHaveBeenCalledWith(
      "/api/v1/tokens?limit=25&cursor=tokens%3Asnapshot%2Bnext%2Fpage%3F2%26rank%3D1",
      expect.anything(),
    );

    await user.click(screen.getByRole("button", { name: "Restart from the first page" }));
    expect(await screen.findByText("Token One")).toBeVisible();
    expect(firstPageRequests).toBe(2);
  });

  it("links exact ERC-1155 balances to the shared metadata instance route", async () => {
    const tokenID = "340282366920938463463374607431768211455";
    const balance =
      "115792089237316195423570985008687907853269984665640564039457584007913129639935";
    const cursor = "nft-owner:snapshot+next/page?2";
    const fetcher = vi.fn(async (input: RequestInfo | URL) => {
      const path = String(input);
      if (path === "/api/v1/config") return configResponse({});
      if (path === `/api/v1/addresses/${owner}`) {
        return Response.json({
          data: {
            address: owner,
            at_block: blockHash,
            balance: "0",
            nonce: "0",
            type: "eoa",
            completeness: completeness(),
          },
          meta,
        });
      }
      if (path === `/api/v1/addresses/${owner}/nfts?limit=25`) {
        return Response.json({
          data: [
            {
              chain_id: "1",
              owner,
              token_address: address,
              token_id: tokenID,
              balance,
              confidence: "rpc_exact",
            },
          ],
          meta: { ...meta, coverage_end: "999", next_cursor: cursor },
        });
      }
      if (
        path ===
        `/api/v1/addresses/${owner}/nfts?limit=25&cursor=nft-owner%3Asnapshot%2Bnext%2Fpage%3F2`
      ) {
        return Response.json({ data: [], meta: { ...meta, coverage_end: "999" } });
      }
      return apiError("not_found", 404);
    });
    vi.stubGlobal("fetch", fetcher);
    renderExplorer(`/address/${owner}?tab=assets&asset=nfts`);

    expect(await screen.findByRole("heading", { name: "Canonical NFT balances" })).toBeVisible();
    expect(await screen.findByTitle(tokenID)).toBeVisible();
    expect(screen.getByTitle(tokenID)).toHaveAttribute("href", `/nft/${address}/${tokenID}`);
    expect(
      screen.getByText(`Quantity: ${new Intl.NumberFormat("en").format(BigInt(balance))}`),
    ).toBeVisible();
    expect(screen.getByText("Exact RPC observation")).toBeVisible();
    expect(screen.getByText("Holdings at block #999")).toBeVisible();
    expect(screen.getByRole("link", { name: "0x121212…121212" })).toHaveAttribute(
      "href",
      `/token/${address}`,
    );

    await userEvent.setup().click(screen.getByRole("button", { name: "Next page" }));
    expect(await screen.findByText("No NFT holdings.")).toBeVisible();
    expect(fetcher).toHaveBeenCalledWith(
      `/api/v1/addresses/${owner}/nfts?limit=25&cursor=nft-owner%3Asnapshot%2Bnext%2Fpage%3F2`,
      expect.anything(),
    );
  });

  it("renders bounded ERC-721 metadata and confirms every external image navigation", async () => {
    const tokenID = "9007199254740993";
    const imageURL = "https://media.example/nft/very-long-image-name.png?signature=public-token";
    const requested: string[] = [];
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL) => {
        const path = String(input);
        requested.push(path);
        if (path === `/api/v1/tokens/${address}`) {
          return Response.json({
            data: { ...tokenContract("Collectible contract"), standard: "erc721" },
            meta,
          });
        }
        if (path === `/api/v1/nfts/${address}/${tokenID}`) {
          return Response.json({
            data: {
              chain_id: "1",
              token_address: address,
              token_id: tokenID,
              owner,
              balance: "1",
              confidence: "rpc_exact",
              snapshot: { chain_id: "1", block_number: "520", block_hash: blockHash },
            },
            meta,
          });
        }
        if (path === `/api/v1/nfts/${address}/${tokenID}/metadata`) {
          return Response.json({
            data: {
              chain_id: "1",
              token_address: address,
              token_id: tokenID,
              state: "available",
              observation: { chain_id: "1", block_number: "519", block_hash: blockHash },
              content_observation: { chain_id: "1", block_number: "519", block_hash: blockHash },
              content_stale: false,
              name: "<img src=x onerror=alert(1)>",
              name_truncated: false,
              description: "**plain text only**",
              description_truncated: true,
              attributes: [
                { trait_type: "Level", value: "9007199254740993", display_type: "number" },
              ],
              omitted_attribute_count: 2,
              image: { state: "available", url: imageURL, source_scheme: "https" },
            },
            meta,
          });
        }
        return apiError("not_found", 404);
      }),
    );
    renderExplorer(`/nft/${address}/${tokenID}`);

    expect(
      await screen.findByRole("heading", { name: "<img src=x onerror=alert(1)>", level: 1 }),
    ).toBeVisible();
    expect(screen.getByRole("heading", { name: "NFT instance", level: 2 })).toBeVisible();
    const instance = within(screen.getByRole("region", { name: "NFT instance" }));
    expect(instance.getByText("Collection name").nextElementSibling).toHaveTextContent(
      "Collectible contract",
    );
    expect(instance.getByText("Collection symbol").nextElementSibling).toHaveTextContent("TOK");
    expect(await screen.findByRole("heading", { name: "NFT ownership", level: 2 })).toBeVisible();
    const metadataRegion = screen.getByRole("region", { name: "NFT metadata" });
    expect(within(metadataRegion).getByText("**plain text only**")).toBeVisible();
    expect(within(metadataRegion).getByText("9007199254740993")).toBeVisible();
    expect(
      within(metadataRegion).getByText("2 non-standard or over-limit traits were omitted."),
    ).toBeVisible();
    expect(within(metadataRegion).queryByRole("img")).toBeNull();
    expect(document.querySelector("img[src='x']")).toBeNull();
    expect(requested).not.toContain(`/api/v1/nfts/${address}/${tokenID}/media`);
    expect(requested.every((path) => path.startsWith("/api/v1/"))).toBe(true);

    const user = userEvent.setup();
    const review = within(metadataRegion).getByRole("button", {
      name: `Review unverified external image target ${imageURL}`,
    });
    expect(review).toHaveTextContent("media.example/nft/very-long-image-name.png");
    expect(review).not.toHaveTextContent("signature");
    await user.click(review);
    const dialog = screen.getByRole("alertdialog", { name: "Open an unverified external link?" });
    expect(dialog).toHaveTextContent("connects your browser directly to a third party");
    const external = within(dialog).getByRole("link", { name: "Open in new tab" });
    expect(external).toHaveAttribute("href", imageURL);
    expect(external).toHaveAttribute("target", "_blank");
    expect(external).toHaveAttribute("rel", "external noopener noreferrer");
    expect(external).toHaveAttribute("referrerpolicy", "no-referrer");
    expect(requested.every((path) => path.startsWith("/api/v1/"))).toBe(true);

    await user.keyboard("{Escape}");
    expect(screen.queryByRole("alertdialog")).toBeNull();
    expect(review).toHaveFocus();
    await user.click(review);
    expect(
      screen.getByRole("alertdialog", { name: "Open an unverified external link?" }),
    ).toBeVisible();
  });

  it("supports ERC-1155 metadata without requesting a unique owner", async () => {
    const tokenID = "42";
    const requested: string[] = [];
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL) => {
        const path = String(input);
        requested.push(path);
        if (path === `/api/v1/tokens/${address}`) {
          return Response.json({
            data: { ...tokenContract("Shared collectible"), standard: "erc1155" },
            meta,
          });
        }
        if (path === `/api/v1/nfts/${address}/${tokenID}/metadata`) {
          return Response.json({
            data: {
              chain_id: "1",
              token_address: address,
              token_id: tokenID,
              state: "available",
              observation: { chain_id: "1", block_number: "519", block_hash: blockHash },
              content_observation: { chain_id: "1", block_number: "519", block_hash: blockHash },
              content_stale: false,
              name: "Shared collectible #42",
              name_truncated: false,
              description_truncated: false,
              attributes: [],
              omitted_attribute_count: 0,
              image: { state: "missing" },
            },
            meta,
          });
        }
        return apiError("not_found", 404);
      }),
    );
    renderExplorer(`/nft/${address}/${tokenID}`);

    expect(
      await screen.findByRole("heading", { name: "Shared collectible #42", level: 1 }),
    ).toBeVisible();
    const instance = within(screen.getByRole("region", { name: "NFT instance" }));
    expect(instance.getByText("Collection name").nextElementSibling).toHaveTextContent(
      "Shared collectible",
    );
    expect(instance.getByText("Collection symbol").nextElementSibling).toHaveTextContent("TOK");
    expect(screen.getByText(/ERC-1155 tokens may have multiple holders/)).toBeVisible();
    expect(screen.getByText("The metadata document has no image link")).toBeVisible();
    expect(screen.getByText(/No standard scalar traits are available/)).toBeVisible();
    expect(requested).not.toContain(`/api/v1/nfts/${address}/${tokenID}`);
  });

  it("keeps a terminal metadata state distinct from a fabricated document", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL) => {
        const path = String(input);
        if (path === `/api/v1/tokens/${address}`) {
          return Response.json({
            data: {
              ...tokenContract("Unsafe collectible"),
              name: undefined,
              symbol: undefined,
              standard: "erc1155",
            },
            meta,
          });
        }
        if (path === `/api/v1/nfts/${address}/7/metadata`) {
          return Response.json({
            data: {
              chain_id: "1",
              token_address: address,
              token_id: "7",
              state: "unsafe",
              observation: { chain_id: "1", block_number: "519", block_hash: blockHash },
              content_stale: false,
              name_truncated: false,
              description_truncated: false,
              attributes: [],
              omitted_attribute_count: 0,
              image: { state: "unavailable" },
            },
            meta,
          });
        }
        return apiError("not_found", 404);
      }),
    );
    renderExplorer(`/nft/${address}/7`);

    const metadataRegion = await screen.findByRole("region", { name: "NFT metadata" });
    expect(
      (await within(metadataRegion).findAllByText("Rejected as unsafe")).length,
    ).toBeGreaterThan(0);
    expect(
      within(metadataRegion).getByText("No metadata document is inferred from this state."),
    ).toBeVisible();
    expect(within(metadataRegion).queryByText("Traits")).toBeNull();
    const instance = within(screen.getByRole("region", { name: "NFT instance" }));
    expect(instance.getByText("Collection name").nextElementSibling).toHaveTextContent("—");
    expect(instance.getByText("Collection symbol").nextElementSibling).toHaveTextContent("—");
  });

  it("keeps prior canonical metadata visible with a bilingual refresh warning", async () => {
    const tokenID = "8";
    const latestHash = `0x${"91".repeat(32)}`;
    const contentHash = `0x${"92".repeat(32)}`;
    const imageURL = "https://media.example/prior.png?version=1";
    const requested: string[] = [];
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL) => {
        const path = String(input);
        requested.push(path);
        if (path === `/api/v1/tokens/${address}`) {
          return Response.json({
            data: { ...tokenContract("Refreshable collectible"), standard: "erc1155" },
            meta,
          });
        }
        if (path === `/api/v1/nfts/${address}/${tokenID}/metadata`) {
          return Response.json({
            data: {
              chain_id: "1",
              token_address: address,
              token_id: tokenID,
              state: "pending",
              observation: { chain_id: "1", block_number: "520", block_hash: latestHash },
              content_observation: { chain_id: "1", block_number: "519", block_hash: contentHash },
              content_stale: true,
              name: "Prior collectible #8",
              name_truncated: false,
              description: "Last available canonical content",
              description_truncated: false,
              attributes: [{ trait_type: "Version", value: "1" }],
              omitted_attribute_count: 0,
              image: { state: "available", url: imageURL, source_scheme: "https" },
            },
            meta,
          });
        }
        return apiError("not_found", 404);
      }),
    );
    renderExplorer(`/nft/${address}/${tokenID}`);

    expect(
      await screen.findByRole("heading", { name: "Prior collectible #8", level: 1 }),
    ).toBeVisible();
    const metadataRegion = screen.getByRole("region", { name: "NFT metadata" });
    expect(
      within(metadataRegion).getByText("A newer metadata refresh is not available yet"),
    ).toBeVisible();
    expect(within(metadataRegion).getByText(/refresh at block 520 is Pending/)).toHaveTextContent(
      "block 519",
    );
    expect(within(metadataRegion).getByText("Last available canonical content")).toBeVisible();
    expect(within(metadataRegion).getByText("Version")).toBeVisible();
    expect(
      within(metadataRegion).getByRole("button", {
        name: `Review unverified external image target ${imageURL}`,
      }),
    ).toBeVisible();
    expect(within(metadataRegion).queryByRole("img")).toBeNull();
    expect(requested).not.toContain(`/api/v1/nfts/${address}/${tokenID}/media`);

    await userEvent.setup().click(screen.getByRole("button", { name: "切换到中文" }));
    const localized = screen.getByRole("region", { name: "NFT 元数据" });
    expect(within(localized).getByText("较新的元数据刷新尚不可用")).toBeVisible();
    expect(within(localized).getByText(/区块 520 的刷新状态为处理中/)).toHaveTextContent(
      "区块 519",
    );
  });

  it("keeps NFT stage loss distinct from an authoritative empty balance page", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL) => {
        const path = String(input);
        if (path === "/api/v1/config") return configResponse({});
        if (path === `/api/v1/addresses/${owner}`) {
          return Response.json({
            data: {
              address: owner,
              at_block: blockHash,
              balance: "0",
              nonce: "0",
              type: "eoa",
              completeness: { ...completeness(), state: "unavailable" },
            },
            meta,
          });
        }
        if (path === `/api/v1/addresses/${owner}/nfts?limit=25`) {
          return Response.json(
            {
              error: {
                code: "stage_unavailable",
                message: "token state unavailable",
                details: {
                  stage: "token",
                  state: "unavailable",
                  block_number: "999",
                  block_hash: blockHash,
                },
                request_id: "nft-stage-test",
              },
            },
            { status: 503 },
          );
        }
        return apiError("not_found", 404);
      }),
    );
    renderExplorer(`/address/${owner}?tab=assets&asset=nfts`);

    expect(await screen.findByText("This data is currently unavailable.")).toBeVisible();
    expect(screen.queryByText("stage_unavailable")).not.toBeInTheDocument();
    expect(screen.queryByText("No NFT holdings.")).toBeNull();
  });

  it("keeps durable verification reads available when new submissions are disabled", async () => {
    const jobID = "123e4567-e89b-42d3-a456-426614174000";
    const secret = "ev_live_read_only";
    const fetcher = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const path = String(input);
      if (path === "/api/v1/config") {
        return configResponse({ verification: false, sourcify: false });
      }
      if (path === `/api/v1/verification-jobs/${jobID}`) {
        expect(new Headers(init?.headers).get("X-API-Key")).toBeNull();
        return Response.json({
          data: {
            id: jobID,
            kind: "address",
            status: "succeeded",
            outcome: {
              kind: "verification_success",
              file_name: "src/A.sol",
              contract_name: "A",
              language: "solidity",
              compiler_version: "0.8.30",
              settings: {},
              sources: {},
              compilation_artifacts: {},
              creation_code_artifacts: {},
              runtime_code_artifacts: {},
              libraries: {},
              is_blueprint: false,
              runtime_match: { match_type: "full", transformations: [], values: {} },
            },
            created_at: "2026-07-20T10:00:00Z",
            updated_at: "2026-07-20T10:00:01Z",
          },
          meta,
        });
      }
      return apiError("not_found", 404);
    });
    vi.stubGlobal("fetch", fetcher);
    renderExplorer(`/verify?job=${jobID}`);

    expect(await screen.findByText(/disabled new public verification submissions/)).toBeVisible();
    expect(screen.queryByRole("heading", { name: "Verification request" })).toBeNull();
    expect(screen.queryByRole("heading", { name: "Open a durable verification job" })).toBeNull();
    await userEvent.setup().click(await screen.findByText("Technical details"));

    expect(await screen.findByText("succeeded")).toBeVisible();
    expect(screen.getAllByText("full").length).toBeGreaterThan(0);
    expect(
      fetcher.mock.calls.some(([input]) => String(input) === "/api/v1/verification/jobs"),
    ).toBe(false);
    expect(
      String(fetcher.mock.calls.find(([input]) => String(input).includes(jobID))?.[0]),
    ).not.toContain(secret);

    const scan = await axe.run(document, {
      runOnly: { type: "tag", values: ["wcag2a", "wcag2aa", "wcag21a", "wcag21aa"] },
      rules: { "color-contrast": { enabled: false } },
    });
    expect(scan.violations, JSON.stringify(scan.violations, null, 2)).toEqual([]);
  });

  it("loads published artifacts independently of the submission feature flag", async () => {
    const fetcher = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const path = String(input);
      if (path === "/api/v1/config") return configResponse({ verification: false });
      if (path === `/api/v1/addresses/${address}`) {
        return Response.json({
          data: {
            address,
            type: "contract",
            balance: "0",
            nonce: "0",
            code_hash: codeHash,
            at_block: blockHash,
            completeness: {},
          },
          meta,
        });
      }
      if (path === `/api/v1/contracts/${address}/verification`) {
        expect(new Headers(init?.headers).get("X-API-Key")).toBeNull();
        return Response.json({
          data: {
            resolution: "exact_address",
            target: {
              chain_id: "1",
              address,
              code_hash: codeHash,
              block_number: "520",
              block_hash: blockHash,
            },
            source: {
              address,
              code_hash: codeHash,
              valid_from_block: "500",
              created_at: "2026-07-20T10:00:00Z",
            },
            language: "solidity",
            compiler_version: "0.8.30",
            file_name: "src/ReadOnly.sol",
            kind: "verification_success",
            runtime_match: { match_type: "full", transformations: [], values: {} },
            contract_name: "ReadOnlyArtifact",
            abi: [],
            sources: {},
            settings: {},
            compilation_artifacts: {},
            creation_code_artifacts: {},
            runtime_code_artifacts: {},
            libraries: {},
            is_blueprint: false,
          },
          meta,
        });
      }
      if (path === `/api/v1/contracts/${address}/proxy`) {
        return Response.json({
          data: {
            address,
            status: "not_detected",
            snapshot: { chain_id: "1", block_number: "520", block_hash: blockHash },
            evidence: [],
          },
          meta,
        });
      }
      if (path === "/api/v1/status") return statusResponse("520", "500");
      return apiError("not_found", 404);
    });
    vi.stubGlobal("fetch", fetcher);
    renderExplorer(`/address/${address}#code`);

    expect(await screen.findAllByText(/no API key is required/)).not.toHaveLength(0);
    expect(
      await screen.findByRole("heading", { name: "ReadOnlyArtifact", level: 2 }),
    ).toBeVisible();
    expect(screen.queryByLabelText(/^Etherview API Key(?!\s*[(（])/)).not.toBeInTheDocument();
    expect(
      screen.queryByRole("heading", { name: "Public verification is unavailable" }),
    ).toBeNull();
  });

  it("submits Vyper multipart with its target and native optimization mode", async () => {
    const fetcher = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const path = String(input);
      if (path === "/api/v1/config") return configResponse({ verification: true });
      if (path.includes("/verifier/compilers")) {
        const language = new URL(path, "http://etherview.test").searchParams.get("language");
        return Response.json({
          data: {
            language,
            versions: language === "vyper" ? ["0.4.3"] : ["0.8.30"],
            capabilities:
              language === "vyper"
                ? {
                    "0.4.3": {
                      optimization_modes: ["none", "gas", "codesize"],
                      evm_versions: ["prague"],
                      default_evm_version: "prague",
                      bytecode_metadata: true,
                      enable_decimals: true,
                    },
                  }
                : undefined,
          },
          meta,
        });
      }
      if (path === "/api/v1/verification-jobs/local" && init?.method === "POST") {
        return apiError("queued-for-test", 503);
      }
      return apiError("not_found", 404);
    });
    vi.stubGlobal("fetch", fetcher);
    renderExplorer("/verify");
    fireEvent.change(await screen.findByLabelText("Language"), { target: { value: "vyper" } });
    expect(await screen.findByDisplayValue("0.4.3")).toBeVisible();
    fireEvent.change(screen.getByLabelText("Input format"), { target: { value: "multipart" } });
    fireEvent.change(screen.getByLabelText("Address"), { target: { value: address } });
    fireEvent.change(screen.getByLabelText("Optimization mode"), { target: { value: "codesize" } });
    await uploadFiles(screen.getByLabelText("Source files"), {
      "A.vy": "@external\ndef value() -> uint256:\n    return 42\n",
    });
    await userEvent.setup().click(screen.getByRole("button", { name: "Submit verification" }));
    const submitted = fetcher.mock.calls.find(
      ([input, init]) =>
        String(input) === "/api/v1/verification-jobs/local" && init?.method === "POST",
    );
    expect(submitted).toBeDefined();
    expect(JSON.parse(String(submitted?.[1]?.body))).toMatchObject({
      language: "vyper",
      compiler_version: "0.4.3",
      input_kind: "multipart",
      target_file: "A.vy",
      optimization_mode: "codesize",
    });
    expect(String(submitted?.[1]?.body)).not.toContain("optimization_runs");
  });

  it("rejects nested duplicate Standard JSON keys before submission", async () => {
    const fetcher = vi.fn(async (input: RequestInfo | URL) => {
      if (String(input) === "/api/v1/config") {
        return configResponse({ verification: true, sourcify: true });
      }
      return apiError("not_found", 404);
    });
    vi.stubGlobal("fetch", fetcher);
    renderExplorer("/verify");

    const duplicateInput =
      '{"language":"Solidity","sources":{},"settings":{"optimizer":true,"\\u006fptimizer":false}}';
    await uploadFiles(await screen.findByLabelText(/^Standard JSON input/), {
      "input.json": duplicateInput,
    });
    expect(screen.queryByText(/Sourcify upload/)).toBeNull();
    await userEvent.setup().click(screen.getByRole("button", { name: "Submit verification" }));

    expect(await screen.findByRole("alert")).toHaveTextContent(
      "Standard JSON input contains a duplicate key and was not submitted.",
    );
    expect(
      fetcher.mock.calls.some(
        ([input]) => String(input).includes("/verification") && String(input).includes(address),
      ),
    ).toBe(false);
    expect(fetcher.mock.calls.some(([input]) => String(input).includes("/sourcify"))).toBe(false);
  });

  it.each([
    ['{"settings":{"runs":9007199254740993}}', "an integer beyond JavaScript precision"],
    ['{"settings":{"runs":-0}}', "negative zero"],
  ])("rejects non-round-tripping Standard JSON numbers: %s (%s)", async (standardJSON) => {
    const fetcher = vi.fn(async (input: RequestInfo | URL) => {
      if (String(input) === "/api/v1/config") {
        return configResponse({ verification: true });
      }
      return apiError("not_found", 404);
    });
    vi.stubGlobal("fetch", fetcher);
    renderExplorer("/verify");

    await uploadFiles(await screen.findByLabelText(/^Standard JSON input/), {
      "input.json": standardJSON,
    });
    await userEvent.setup().click(screen.getByRole("button", { name: "Submit verification" }));

    expect(await screen.findByRole("alert")).toHaveTextContent(
      "Standard JSON numbers must be safe integers so the submitted compiler input is not changed.",
    );
    expect(
      fetcher.mock.calls.some(([input]) => String(input) === "/api/v1/verification/jobs"),
    ).toBe(false);
  });

  it("renders categorized historical analytics and localizes the overview", async () => {
    const hugeBurn =
      "115792089237316195423570985008687907853269984665640564039457584007913129639935";
    const fetcher = vi.fn(async (input: RequestInfo | URL) => {
      const path = String(input);
      if (path === "/api/v1/config") return configResponse({});
      if (path === "/api/v1/stats/charts/overview") {
        return Response.json({
          data: {
            generated_at: "2026-07-20T10:00:00Z",
            snapshot: { chain_id: "1", block_number: "520", block_hash: blockHash },
            coverage: {
              available_from: "2026-01-01T00:00:00Z",
              available_to: "2026-07-20T10:00:00Z",
              complete: true,
              dirty_hours: "0",
              backfill_state: "complete",
              backfill_progress: "100",
            },
            metrics: [
              {
                metric: "transactions",
                to_time: "2026-07-20T09:00:00Z",
                current_value: hugeBurn,
                previous_value: "1",
                change_percent: "5",
                points: [],
              },
              {
                metric: "average-tps",
                to_time: "2026-07-20T10:00:00Z",
                current_value: "1.416666666666666667",
                previous_value: "1",
                change_percent: "41.666667",
                points: [],
              },
              {
                metric: "execution-fees",
                to_time: "2026-07-20T10:00:00Z",
                current_value: "1000000000000000000",
                previous_value: "1",
                change_percent: "1",
                points: [],
              },
              {
                metric: "gas-utilization",
                to_time: "2026-07-20T10:00:00Z",
                current_value: "72.5",
                previous_value: "70",
                change_percent: "3.571429",
                points: [],
              },
            ],
            pending: false,
          },
          meta,
        });
      }
      return apiError("not_found", 404);
    });
    vi.stubGlobal("fetch", fetcher);
    renderExplorer("/charts");

    expect(await screen.findByRole("heading", { name: "Overview stats" })).toBeVisible();
    expect(screen.getByRole("heading", { name: "Activity" })).toBeVisible();
    expect(document.querySelector('time[datetime="2026-07-20T09:00:00Z"]')).toBeVisible();
    expect(screen.getByRole("heading", { name: "Blocks & capacity" })).toBeVisible();
    expect(screen.getByRole("heading", { name: "Fees & burn" })).toBeVisible();
    expect(screen.getByRole("heading", { name: "Blob" })).toBeVisible();
    expect(screen.getAllByText("1.416666666666666667").length).toBeGreaterThan(0);
    expect(screen.getAllByText("1 ETH").length).toBeGreaterThan(0);
    expect(screen.getByRole("link", { name: "520" })).toHaveAttribute(
      "href",
      `/blocks/${blockHash}`,
    );
    expect(screen.getAllByRole("link", { name: /View chart/ })).toHaveLength(18);

    await userEvent.setup().click(screen.getByRole("button", { name: "切换到中文" }));
    expect(await screen.findByRole("heading", { name: "统计总览" })).toBeVisible();
    expect(screen.getByRole("heading", { name: "区块与容量" })).toBeVisible();
    expect(screen.getByRole("heading", { name: "费用与销毁" })).toBeVisible();
  });

  it("shows explicit rollup backfill state without fabricating zero cards", async () => {
    const fetcher = vi.fn(async (input: RequestInfo | URL) => {
      const path = String(input);
      if (path === "/api/v1/config") return configResponse({});
      if (path === "/api/v1/stats/charts/overview") {
        return Response.json({
          data: {
            generated_at: "2026-07-20T10:00:00Z",
            snapshot: { chain_id: "1", block_number: "520", block_hash: blockHash },
            coverage: {
              complete: false,
              dirty_hours: "21",
              backfill_state: "empty",
              backfill_progress: "0",
            },
            metrics: [],
            pending: true,
          },
          meta,
        });
      }
      return apiError("not_found", 404);
    });
    vi.stubGlobal("fetch", fetcher);
    renderExplorer("/charts");

    expect(await screen.findByText("Historical analytics are being rebuilt")).toBeVisible();
    expect(screen.getByText(/21 UTC hours await finality or recalculation/)).toBeVisible();
    expect(screen.queryByText("0", { exact: true })).not.toBeInTheDocument();
    expect(
      fetcher.mock.calls.some(([input]) => String(input).includes("/stats/charts/transactions")),
    ).toBe(false);
  });

  it.each([
    { enabled: true, coverage: "incomplete", visible: true },
    { enabled: true, coverage: "complete", visible: false },
    { enabled: true, coverage: undefined, visible: false },
    { enabled: false, coverage: "incomplete", visible: false },
  ])(
    "shows name history status only when applicable: %j",
    async ({ enabled, coverage, visible }) => {
      const fetcher = vi.fn(async (input: RequestInfo | URL) => {
        const path = String(input);
        if (path === "/api/v1/config") return configResponse({ ens: enabled });
        if (path === "/api/v1/status") {
          const body = await statusResponse("520", "500").json();
          body.data.names = coverage ? [{ state: "sync_pending", coverage }] : [];
          return Response.json(body);
        }
        return apiError("not_found", 404);
      });
      vi.stubGlobal("fetch", fetcher);
      renderExplorer("/status");
      await screen.findByRole("heading", { name: "Configured optional features" });
      const notice = "Name history syncing; verified names available.";
      if (visible) expect(await screen.findByText(notice)).toBeVisible();
      else expect(screen.queryByText(notice)).not.toBeInTheDocument();
      expect(
        fetcher.mock.calls.filter(([input]) => String(input) === "/api/v1/status"),
      ).toHaveLength(1);
      await userEvent.setup().click(screen.getByRole("button", { name: "切换到中文" }));
      const translated = "名称历史同步中，已验证名称可用。";
      if (visible) expect(await screen.findByText(translated)).toBeVisible();
      else expect(screen.queryByText(translated)).not.toBeInTheDocument();
    },
  );

  it("localizes sync facts separately from configured feature availability", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL) => {
        const path = String(input);
        if (path === "/api/v1/config") {
          return configResponse({
            historical_state: false,
            mempool: true,
            nft_metadata: false,
            sourcify: false,
            trace: true,
            verification: false,
          });
        }
        if (path === "/api/v1/status") return statusResponse("520", "500");
        return apiError("not_found", 404);
      }),
    );
    renderExplorer("/status");

    expect(
      await screen.findByRole("heading", { name: "Data capabilities and current completeness" }),
    ).toBeVisible();
    expect(screen.getByRole("heading", { name: "Configured optional features" })).toBeVisible();
    expect(screen.getByText("Core readiness")).toBeVisible();
    expect(screen.getByText("Lag (blocks)")).toBeVisible();
    expect(screen.getByText("Historical exact state")).toBeVisible();
    expect(screen.getByText("New public verification submissions")).toBeVisible();

    await userEvent.setup().click(screen.getByRole("button", { name: "切换到中文" }));
    expect(await screen.findByRole("heading", { name: "数据能力与当前完整度" })).toBeVisible();
    expect(screen.getByRole("heading", { name: "已配置的可选功能" })).toBeVisible();
    expect(screen.getByText("历史精确状态")).toBeVisible();
    expect(screen.getByText("新的公开验证提交")).toBeVisible();
  });
});

function renderExplorer(path: string) {
  if (path.startsWith("/verify") || path === "/status")
    vi.stubGlobal("fetch", withVerificationSession(fetch, path === "/status" ? "admin" : "user"));
  const router = makeRouter(createMemoryHistory({ initialEntries: [path] }));
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false, refetchOnWindowFocus: false } },
  });
  return render(
    <QueryClientProvider client={queryClient}>
      <ThemeProvider>
        <WalletProvider>
          <AuthProvider>
            <RouterProvider router={router} />
          </AuthProvider>
        </WalletProvider>
      </ThemeProvider>
    </QueryClientProvider>,
  );
}

function configResponse(features: Record<string, boolean>): Response {
  return Response.json({
    data: {
      chain_id: "1",
      chain_name: "Capability Testnet",
      native_symbol: "ETH",
      native_name: "Ether",
      native_decimals: 18,
      features,
    },
    meta,
  });
}

function statusResponse(indexed: string, coverageStart: string, ready = true): Response {
  return Response.json({
    data: {
      chain_id: "1",
      core_ready: ready,
      latest_block: ready ? "521" : "500",
      indexed_block: indexed,
      highest_covered_block: indexed,
      backfill_complete: ready,
      safe_block: ready ? "519" : undefined,
      finalized_block: ready ? "518" : undefined,
      lag: ready ? "1" : "500",
      completeness: completeness(),
    },
    meta: {
      ...meta,
      coverage_start: coverageStart,
      coverage_end: indexed,
    },
  });
}

function tokenContract(name: string) {
  return {
    chain_id: "1",
    address,
    code_hash: codeHash,
    standard: "erc20",
    confidence: "verified",
    name,
    symbol: "TOK",
    decimals: 18,
    total_supply: "340282366920938463463374607431768211455",
    metadata_state: "complete",
    observed_block_number: "520",
    observed_block_hash: blockHash,
    updated_at: "2026-07-20T10:00:00Z",
  };
}

function completeness() {
  return {
    core: "complete",
    trace: "unavailable",
    metadata: "complete",
    state: "complete",
    user_operations: "unavailable",
  };
}

function apiError(code: string, status: number): Response {
  return Response.json(
    {
      error: {
        code,
        message: code,
        request_id: "capability-pages-error",
      },
    },
    { status },
  );
}
