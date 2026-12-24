import { QueryClient, QueryClientProvider, QueryObserver } from "@tanstack/react-query";
import { markBrowsingQuery, snapshotInvalid } from "@/api/browsingState";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import {
  createMemoryHistory,
  createRootRoute,
  createRoute,
  createRouter,
  RouterContextProvider,
} from "@tanstack/react-router";
import {
  encodeErrorResult,
  encodeFunctionData,
  encodeFunctionResult,
  getAddress,
  toHex,
  type Abi,
  type Hex,
} from "viem";
import { beforeEach, describe, expect, it, vi } from "vitest";

import { usePublicConfig } from "@/api/publicConfig";
import i18n from "@/i18n";
import { getAddressDelegation } from "@/contracts/delegation";
import {
  getContractProxyResponse,
  getVerifiedContractArtifact,
  getSubmittedWritePosition,
} from "@/contracts/proxy";
import {
  buildContractInteractionTargets,
  buildDelegatedEOAInteractionTarget,
  type ContractInteractionTarget,
  type ProxyDetails,
  type ProxyDetailsResponse,
} from "@/contracts/targets";
import { WalletBoundaryError } from "@/wallet/eip6963";
import { useWallet } from "@/wallet/WalletProvider";

import { AbiFunctionExplorer } from "./AbiFunctionForm";
import erc1820RegistryABI from "./testdata/erc1820-registry-abi.json";
import historicalABIs from "./testdata/historical-solidity-abi.json";

vi.mock("@/api/publicConfig", () => ({
  usePublicConfig: vi.fn(),
}));

vi.mock("@/contracts/proxy", () => ({
  getSubmittedWritePosition: vi.fn(),
  getContractProxyResponse: vi.fn(),
  getVerifiedContractArtifact: vi.fn(async () => directArtifact()),
}));

vi.mock("@/contracts/delegation", () => ({
  getAddressDelegation: vi.fn(),
}));

vi.mock("@/wallet/WalletProvider", () => ({
  useWallet: vi.fn(),
}));

const PROXY = getAddress("0xdc64a140aa3e981100a9beca4e685f962f0cf6c9");
const IMPLEMENTATION = getAddress("0x5fbdb2315678afecb367f032d93f642f64180aa3");
const ADMIN = getAddress("0xe7f1725e7734ce288f8367e1bb143e90bb3f0512");
const ACCOUNT = getAddress("0x70997970c51812dc3a010c7d01b50e0d17dc79c8");
const OTHER = getAddress("0x3c44cdddb6a900fa2b585dd299e03d12fa4293bc");
const PROXY_HASH = `0x${"11".repeat(32)}`;
const IMPLEMENTATION_HASH = `0x${"22".repeat(32)}`;
const ADMIN_HASH = `0x${"66".repeat(32)}`;
const BLOCK_HASH = `0x${"33".repeat(32)}`;
const TRANSACTION_HASH = `0x${"44".repeat(32)}` as Hex;
const NEXT_TRANSACTION_HASH = `0x${"55".repeat(32)}` as Hex;
const BINDING_ID = "11111111-1111-4111-8111-111111111111";
const NEXT_BINDING_ID = "22222222-2222-4222-8222-222222222222";

const activeWallet = Object.freeze({
  uuid: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa",
  name: "Test Wallet",
  account: ACCOUNT,
  chainID: "31337",
  revision: 7,
});

const overloadABI = [
  {
    type: "function",
    name: "lookup",
    stateMutability: "view",
    inputs: [{ name: "id", type: "uint256" }],
    outputs: [{ name: "label", type: "string" }],
  },
  {
    type: "function",
    name: "lookup",
    stateMutability: "view",
    inputs: [{ name: "owner", type: "address" }],
    outputs: [{ name: "balance", type: "uint256" }],
  },
] as const satisfies Abi;

const configureABI = [
  {
    type: "function",
    name: "configure",
    stateMutability: "nonpayable",
    inputs: [
      {
        name: "config",
        type: "tuple",
        components: [
          { name: "owner", type: "address" },
          { name: "threshold", type: "uint8" },
        ],
      },
      {
        name: "batches",
        type: "tuple[][]",
        components: [
          { name: "recipient", type: "address" },
          { name: "amount", type: "uint256" },
        ],
      },
    ],
    outputs: [],
  },
] as const satisfies Abi;

const multipleOutputABI = [
  {
    type: "function",
    name: "summary",
    stateMutability: "view",
    inputs: [],
    outputs: [
      { name: "total", type: "uint256" },
      { name: "owner", type: "address" },
      { name: "enabled", type: "bool" },
    ],
  },
] as const satisfies Abi;

const erc20DecimalsABI = [
  {
    type: "function",
    name: "decimals",
    stateMutability: "view",
    inputs: [],
    outputs: [{ name: "", type: "uint8" }],
  },
] as const satisfies Abi;

const payableABI = [
  {
    type: "function",
    name: "deposit",
    stateMutability: "payable",
    inputs: [],
    outputs: [],
  },
  {
    type: "function",
    name: "setLimit",
    stateMutability: "nonpayable",
    inputs: [{ name: "limit", type: "uint256" }],
    outputs: [],
  },
] as const satisfies Abi;

const oversizedFixedInputABI = [
  {
    type: "function",
    name: "configureHugeFixed",
    stateMutability: "nonpayable",
    inputs: [{ name: "values", type: "uint256[65][65]" }],
    outputs: [],
  },
] as const satisfies Abi;

const oversizedDynamicItemABI = [
  {
    type: "function",
    name: "configureHugeDynamic",
    stateMutability: "nonpayable",
    inputs: [{ name: "values", type: "uint256[65][65][]" }],
    outputs: [],
  },
] as const satisfies Abi;

const uupsABI = [
  {
    type: "function",
    name: "proxiableUUID",
    stateMutability: "view",
    inputs: [],
    outputs: [{ name: "slot", type: "bytes32" }],
  },
  {
    type: "function",
    name: "value",
    stateMutability: "view",
    inputs: [],
    outputs: [{ name: "current", type: "uint256" }],
  },
  {
    type: "function",
    name: "upgradeToAndCall",
    stateMutability: "payable",
    inputs: [
      { name: "newImplementation", type: "address" },
      { name: "data", type: "bytes" },
    ],
    outputs: [],
  },
] as const satisfies Abi;

const uupsABIWithCustomError = [
  {
    type: "error",
    name: "Unauthorized",
    inputs: [{ name: "account", type: "address" }],
  },
  ...uupsABI,
] as const satisfies Abi;

const malformedWriteUUIDABI = [
  {
    type: "function",
    name: "proxiableUUID",
    stateMutability: "nonpayable",
    inputs: [],
    outputs: [{ name: "slot", type: "bytes32" }],
  },
] as const satisfies Abi;

const proxyAdminABI = [
  {
    type: "function",
    name: "transferOwnership",
    stateMutability: "nonpayable",
    inputs: [{ name: "newOwner", type: "address" }],
    outputs: [],
  },
  {
    type: "function",
    name: "renounceOwnership",
    stateMutability: "nonpayable",
    inputs: [],
    outputs: [],
  },
  {
    type: "function",
    name: "upgradeAndCall",
    stateMutability: "payable",
    inputs: [
      { name: "proxy", type: "address" },
      { name: "implementation", type: "address" },
      { name: "data", type: "bytes" },
    ],
    outputs: [],
  },
] as const satisfies Abi;

const beaconManagementABI = [
  {
    type: "function",
    name: "upgradeTo",
    stateMutability: "nonpayable",
    inputs: [{ name: "newImplementation", type: "address" }],
    outputs: [],
  },
] as const satisfies Abi;

describe("AbiFunctionExplorer", () => {
  beforeEach(async () => {
    vi.clearAllMocks();
    await i18n.changeLanguage("en");
    vi.mocked(usePublicConfig).mockReturnValue({
      data: { chain_id: "31337" },
    } as ReturnType<typeof usePublicConfig>);
    vi.mocked(getVerifiedContractArtifact).mockResolvedValue(
      directArtifact() as Awaited<ReturnType<typeof getVerifiedContractArtifact>>,
    );
    vi.mocked(getContractProxyResponse).mockResolvedValue(proxyResponse());
  });

  it("reads a direct contract at the newly published hash without remounting", async () => {
    const readContract = vi.fn().mockResolvedValue("0x" + "7".padStart(64, "0"));
    mockWallet({ readContract });
    renderExplorer(erc20DecimalsABI, "read", directTargets());
    const user = userEvent.setup();
    const button = screen.getByRole("button", { name: "Read contract" });
    await user.click(button);
    await waitFor(() => expect(readContract).toHaveBeenCalledTimes(1));
    const block_hash = "0x" + "ef".repeat(32);
    vi.mocked(getContractProxyResponse).mockResolvedValue(
      proxyResponse(
        uupsDetails({
          snapshot: { chain_id: "31337", block_number: "21", block_hash },
          interaction_id: "advanced",
        }),
      ),
    );
    await user.click(button);
    await waitFor(() => expect(readContract).toHaveBeenCalledTimes(2));
    expect(readContract.mock.calls.map(([call]) => call.blockHash)).toEqual([
      BLOCK_HASH,
      block_hash,
    ]);
  });

  it("waits for inclusion and the same canonical block before reading a submitted write", async () => {
    const readContract = vi.fn().mockResolvedValue("0x" + "7".padStart(64, "0"));
    mockWallet({ readContract });
    const hash = "0x" + "ef".repeat(32);
    vi.mocked(getSubmittedWritePosition)
      .mockResolvedValueOnce(undefined)
      .mockResolvedValue({ number: 21n, hash });
    renderExplorer(erc20DecimalsABI, "read", directTargets(), undefined, false, TRANSACTION_HASH);
    const user = userEvent.setup();
    const button = screen.getByRole("button", { name: "Read contract" });
    const waitForInclusion = async () => {
      await user.click(button);
      expect(await screen.findByRole("alert")).toHaveTextContent(
        "does not yet include your transaction",
      );
      expect(readContract).not.toHaveBeenCalled();
    };
    await waitForInclusion();
    expect(getSubmittedWritePosition).toHaveBeenCalledWith(TRANSACTION_HASH);
    for (const [block_number, block_hash] of [
      ["20", BLOCK_HASH],
      ["21", BLOCK_HASH],
      ["21", hash],
    ] as const) {
      vi.mocked(getContractProxyResponse).mockResolvedValue(
        proxyResponse(
          uupsDetails({
            snapshot: { chain_id: "31337", block_number, block_hash },
          }),
        ),
      );
      if (block_hash === hash) await user.click(button);
      else await waitForInclusion();
    }
    await waitFor(() => expect(readContract).toHaveBeenCalledTimes(1));
    expect(readContract.mock.calls[0]?.[0].blockHash).toBe(hash);
  });

  it.each(["cancel", "changed", "owner changed", "confirmed"] as const)(
    "verifies the actual proxy on the generic ProxyAdmin form: %s",
    async (action) => {
      const direct = uupsDetails({
        address: ADMIN,
        interaction_code_hash: ADMIN_HASH,
        status: "not_detected",
      });
      const artifact = directArtifact(ADMIN);
      artifact.target.code_hash = ADMIN_HASH;
      artifact.source.code_hash = ADMIN_HASH;
      vi.mocked(getVerifiedContractArtifact).mockResolvedValue(
        artifact as Awaited<ReturnType<typeof getVerifiedContractArtifact>>,
      );
      const managed = managementDetails("transparent");
      vi.mocked(getContractProxyResponse).mockImplementation(async (address) =>
        proxyResponse(address === ADMIN ? direct : managed),
      );
      const readContract = vi.fn(async () => ("0x" + ACCOUNT.slice(2).padStart(64, "0")) as Hex);
      const { sendTransaction } = mockWallet({ readContract });
      renderExplorer(
        proxyAdminABI,
        "write",
        buildContractInteractionTargets(ADMIN, direct, artifact).filter(
          (t) => t.kind === "contract",
        ),
      );
      const user = userEvent.setup();
      const card = await openFunctionCard(user, "upgradeAndCall(address,address,bytes)");
      await user.type(card.getByLabelText(/^proxy/u), PROXY);
      await user.type(card.getByLabelText(/^implementation/u), IMPLEMENTATION);
      await user.type(card.getByLabelText(/^data/u), "0x");
      await user.click(card.getByRole("button", { name: "Send transaction" }));
      const dialog = await screen.findByRole("alertdialog");
      expect(dialog).toHaveTextContent(PROXY);
      expect(dialog).toHaveTextContent(ADMIN);
      expect(sendTransaction).not.toHaveBeenCalled();
      expect(readContract).toHaveBeenCalledWith(
        { to: ADMIN, data: "0x8da5cb5b", blockHash: BLOCK_HASH },
        "31337",
      );
      if (action === "owner changed") {
        direct.snapshot.block_hash = managed.snapshot.block_hash = "0x" + "55".repeat(32);
        readContract.mockResolvedValue(("0x" + ADMIN.slice(2).padStart(64, "0")) as Hex);
      }
      if (action === "changed") managed.interaction_id = "changed";
      await user.click(
        within(dialog).getByRole("button", { name: action === "cancel" ? "Cancel" : "Confirm" }),
      );
      await waitFor(() =>
        expect(card.getByRole("button", { name: "Send transaction" })).toBeEnabled(),
      );
      expect(sendTransaction).toHaveBeenCalledTimes(action === "confirmed" ? 1 : 0);
    },
  );

  it.each(["read", "write", "all"] as const)(
    "shows group headings only in all mode and keeps function types in %s mode",
    (mode) => {
      mockWallet();
      const types = ["view", "pure", "nonpayable", "payable"] as const;
      renderExplorer(
        types.map((stateMutability) => ({
          type: "function",
          name: `${stateMutability}Function`,
          stateMutability,
          inputs: [],
          outputs: [],
        })),
        mode,
        directTargets(),
      );
      expect(screen.queryAllByRole("heading", { level: 2 })).toHaveLength(mode === "all" ? 2 : 0);
      const visibleTypes =
        mode === "all" ? types : mode === "read" ? types.slice(0, 2) : types.slice(2);
      for (const type of visibleTypes) {
        const summary = screen.getByText(`${type}Function()`).closest("summary")!;
        expect(within(summary).getByText(type)).toBeVisible();
      }
    },
  );

  it("reads with a connected wallet even when an unrelated browsing snapshot is invalidated", async () => {
    const managerABI = [
      {
        type: "function",
        name: "getManager",
        stateMutability: "view",
        inputs: [{ type: "address" }],
        outputs: [{ type: "address" }],
      },
    ] as const;
    const readContract = vi.fn().mockResolvedValue(
      encodeFunctionResult({
        abi: managerABI,
        functionName: "getManager",
        result: OTHER,
      }),
    );
    mockWallet({ readContract });
    renderExplorer(erc1820RegistryABI, "read", directTargets(), undefined, true);
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
    expect(screen.getByText("interfaceHash(string)", { selector: "code" })).toBeVisible();
    expect(
      screen.queryByText("setManager(address,address)", { selector: "code" }),
    ).not.toBeInTheDocument();
    const user = userEvent.setup();
    const card = await openFunctionCard(user, "getManager(address)");
    await user.type(card.getByLabelText(/^_addr/u), ACCOUNT);
    await user.click(card.getByRole("button", { name: "Read contract" }));
    expect(await card.findByText(OTHER)).toBeVisible();
    expect(readContract).toHaveBeenCalledTimes(1);
    expect(readContract).toHaveBeenCalledWith(
      expect.objectContaining({
        to: PROXY,
        blockHash: BLOCK_HASH,
        data: encodeFunctionData({
          abi: managerABI,
          functionName: "getManager",
          args: [ACCOUNT],
        }),
      }),
      "31337",
    );
  });

  it("renders writes from the published ERC1820Registry ABI", async () => {
    mockWallet();
    renderExplorer(erc1820RegistryABI, "write", directTargets());
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
    expect(screen.queryByText("getManager(address)", { selector: "code" })).not.toBeInTheDocument();
    const card = await openFunctionCard(userEvent.setup(), "setManager(address,address)");
    expect(card.getByLabelText(/^_addr/u)).toBeVisible();
    expect(card.getByLabelText(/^_newManager/u)).toBeVisible();
  });

  it("reads a pre-stateMutability ABI and renders historical defaulted write forms", async () => {
    const readContract = vi.fn().mockResolvedValue(`0x${"7".padStart(64, "0")}`);
    mockWallet({ readContract });
    renderExplorer(
      [
        ...historicalABIs.find((fixture) => fixture.version === "0.4.15")!.abi,
        { name: "legacyWrite", inputs: [] },
      ],
      "all",
      directTargets(),
    );
    const user = userEvent.setup();
    const read = await openFunctionCard(user, "read()");
    await user.click(read.getByRole("button", { name: "Read contract" }));
    expect(await read.findByText("7")).toBeVisible();
    expect(readContract).toHaveBeenCalledTimes(1);
    const write = await openFunctionCard(user, "legacyWrite()");
    expect(write.queryByRole("button", { name: "Read contract" })).not.toBeInTheDocument();
    expect(screen.getByText("deposit()", { selector: "code" })).toBeVisible();
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  });

  it.each([{ constant: true }, { payable: true }])(
    "does not generate any forms for conflicting mutability flags %j",
    (flags) => {
      mockWallet();
      renderExplorer(
        erc1820RegistryABI.map((item, index) => (index === 0 ? { ...item, ...flags } : item)),
        "all",
        directTargets(),
      );
      expect(screen.getByRole("alert")).toHaveTextContent("The published ABI is malformed");
      expect(
        screen.queryByText("getManager(address)", { selector: "code" }),
      ).not.toBeInTheDocument();
      expect(
        screen.queryByText("setManager(address,address)", { selector: "code" }),
      ).not.toBeInTheDocument();
    },
  );

  it("keeps overload signatures separate and submits viem-encoded calldata for each", async () => {
    const uintCall = encodeFunctionData({
      abi: [overloadABI[0]],
      functionName: "lookup",
      args: [17n],
    });
    const addressCall = encodeFunctionData({
      abi: [overloadABI[1]],
      functionName: "lookup",
      args: [OTHER],
    });
    const readContract = vi.fn(async ({ data }: { data: Hex }) => {
      if (data === uintCall) {
        return encodeFunctionResult({
          abi: [overloadABI[0]],
          functionName: "lookup",
          result: "seventeen",
        });
      }
      if (data === addressCall) {
        return encodeFunctionResult({
          abi: [overloadABI[1]],
          functionName: "lookup",
          result: 99n,
        });
      }
      throw new Error(`unexpected calldata ${data}`);
    });
    mockWallet({ readContract });
    renderExplorer(overloadABI, "read", directTargets());
    const user = userEvent.setup();

    const uintCard = await openFunctionCard(user, "lookup(uint256)");
    await user.type(uintCard.getByLabelText(/^id/u), "17");
    await user.click(uintCard.getByRole("button", { name: "Read contract" }));
    expect(await uintCard.findByText("seventeen")).toBeVisible();

    const addressCard = await openFunctionCard(user, "lookup(address)");
    await user.type(addressCard.getByLabelText(/^owner/u), OTHER);
    await user.click(addressCard.getByRole("button", { name: "Read contract" }));
    expect(await addressCard.findByText("99")).toBeVisible();

    expect(readContract).toHaveBeenCalledTimes(2);
    expect(readContract.mock.calls.map(([call]) => call.data)).toEqual([uintCall, addressCall]);
  });

  it("labels parameters with their ABI types and copies encoded calldata", async () => {
    const user = userEvent.setup();
    const writeText = mockClipboard();
    mockWallet();
    renderExplorer(overloadABI, "read", directTargets());
    const card = await openFunctionCard(user, "lookup(uint256)");
    const input = card.getByLabelText(/^id/u);

    expect(input).toHaveAccessibleName(/id.*uint256/u);

    await user.type(input, "17");
    await user.click(card.getByRole("button", { name: "Copy calldata" }));

    expect(writeText).toHaveBeenCalledWith(
      encodeFunctionData({
        abi: [overloadABI[0]],
        functionName: "lookup",
        args: [17n],
      }),
    );
    expect(card.getByRole("button", { name: "Copied" })).toBeVisible();
  });

  it("does not render the transaction target address in the form", async () => {
    mockWallet();
    renderExplorer(overloadABI, "read", directTargets());
    const user = userEvent.setup();
    const card = await openFunctionCard(user, "lookup(uint256)");

    expect(card.queryByText("Actual call target")).not.toBeInTheDocument();
    expect(card.queryByText(PROXY)).not.toBeInTheDocument();
  });

  it("fills address parameters from the connected wallet with Self", async () => {
    mockWallet();
    renderExplorer(overloadABI, "read", directTargets());
    const user = userEvent.setup();
    const card = await openFunctionCard(user, "lookup(address)");
    const input = card.getByLabelText(/^owner/u);

    await user.click(card.getByRole("button", { name: "Use current wallet address" }));

    expect(input).toHaveValue(ACCOUNT);
  });

  it("reports invalid arguments when calldata is copied before the form is complete", async () => {
    const user = userEvent.setup();
    const writeText = mockClipboard();
    mockWallet();
    renderExplorer(overloadABI, "read", directTargets());
    const card = await openFunctionCard(user, "lookup(uint256)");

    await user.click(card.getByRole("button", { name: "Copy calldata" }));

    expect(await card.findByRole("alert")).toHaveTextContent(
      "The value at $[0] does not match its Solidity ABI type.",
    );
    expect(writeText).not.toHaveBeenCalled();
  });

  it("keeps calldata copying available while requiring a wallet for contract calls", async () => {
    const user = userEvent.setup();
    const writeText = mockClipboard();
    const readContract = vi.fn(async () => "0x" as Hex);
    mockWallet({
      active: undefined,
      getActiveWallet: vi.fn(() => undefined),
      readContract,
    });
    renderExplorer(overloadABI, "read", directTargets());
    const card = await openFunctionCard(user, "lookup(uint256)");

    expect(card.queryByRole("status")).not.toBeInTheDocument();
    expect(card.getByRole("button", { name: "Read contract" })).toBeDisabled();
    const actionTooltip = card.getByRole("button", { name: "Read contract" }).parentElement;
    await user.hover(actionTooltip as HTMLElement);
    expect(actionTooltip).toHaveAttribute(
      "aria-describedby",
      expect.stringContaining("action-hint"),
    );
    const tooltip = await card.findByRole("tooltip");
    expect(tooltip).toBeVisible();
    expect(tooltip).toHaveTextContent("Connect and authorize a wallet account first.");
    await user.click(document.body);
    expect(card.queryByRole("tooltip")).not.toBeInTheDocument();
    const addressCard = await openFunctionCard(user, "lookup(address)");
    expect(addressCard.getByRole("button", { name: "Use current wallet address" })).toBeDisabled();

    await user.type(card.getByLabelText(/^id/u), "17");
    await user.click(card.getByRole("button", { name: "Copy calldata" }));

    expect(writeText).toHaveBeenCalledWith(
      encodeFunctionData({
        abi: [overloadABI[0]],
        functionName: "lookup",
        args: [17n],
      }),
    );
    expect(readContract).not.toHaveBeenCalled();
  });

  it("edits tuple and nested dynamic-array values into real viem calldata", async () => {
    const sendTransaction = vi.fn(async () => TRANSACTION_HASH);
    mockWallet({ sendTransaction });
    const { history } = renderExplorer(configureABI, "write", directTargets());
    const user = userEvent.setup();
    const writeText = mockClipboard();
    const card = await openFunctionCard(user, "configure((address,uint8),(address,uint256)[][])");

    await user.type(card.getByLabelText(/^owner/u), ACCOUNT);
    await user.type(card.getByLabelText(/^threshold/u), "7");
    await user.click(card.getByRole("button", { name: "Add array item" }));
    await user.click(card.getAllByRole("button", { name: "Add array item" })[0]!);
    await user.type(card.getByLabelText(/^recipient/u), OTHER);
    await user.type(card.getByLabelText(/^amount/u), "9");
    await user.click(card.getByRole("button", { name: "Copy calldata" }));
    expect(writeText).toHaveBeenCalledWith(
      encodeFunctionData({
        abi: configureABI,
        functionName: "configure",
        args: [{ owner: ACCOUNT, threshold: 7 }, [[{ recipient: OTHER, amount: 9n }]]],
      }),
    );
    await user.click(card.getByRole("button", { name: "Send transaction" }));

    await waitFor(() => expect(sendTransaction).toHaveBeenCalledOnce());
    expect(sendTransaction).toHaveBeenCalledWith(
      {
        to: PROXY,
        data: encodeFunctionData({
          abi: configureABI,
          functionName: "configure",
          args: [{ owner: ACCOUNT, threshold: 7 }, [[{ recipient: OTHER, amount: 9n }]]],
        }),
      },
      "31337",
    );
    const transactionLink = await card.findByRole("link", { name: TRANSACTION_HASH });
    expect(transactionLink).toHaveAttribute("href", `/tx/${TRANSACTION_HASH}?tab=overview`);

    await user.click(transactionLink);

    await waitFor(() => {
      expect(history.location.href).toBe(`/tx/${TRANSACTION_HASH}?tab=overview`);
    });
  });

  it("decodes and renders multiple viem return values without numeric loss", async () => {
    const total = 11_579_208_923_731_619_542_357_098_500n;
    const readContract = vi.fn(async () =>
      encodeFunctionResult({
        abi: multipleOutputABI,
        functionName: "summary",
        result: [total, OTHER, true],
      }),
    );
    mockWallet({ readContract });
    renderExplorer(multipleOutputABI, "read", directTargets());
    const user = userEvent.setup();
    const card = await openFunctionCard(user, "summary()");

    await user.click(card.getByRole("button", { name: "Read contract" }));

    const output = await card.findByRole("status");
    expect(within(output).getByText(total.toString())).toBeVisible();
    expect(within(output).getByText(OTHER)).toBeVisible();
    expect(within(output).getByText("true")).toBeVisible();
  });

  it("decodes and renders an ERC-20 decimals() uint8 result", async () => {
    const readContract = vi.fn(async () =>
      encodeFunctionResult({
        abi: erc20DecimalsABI,
        functionName: "decimals",
        result: 18,
      }),
    );
    mockWallet({ readContract });
    vi.mocked(getContractProxyResponse).mockResolvedValue(
      proxyResponse(uupsDetails({ address: IMPLEMENTATION })),
    );
    renderExplorer(erc20DecimalsABI, "read", directTargets(IMPLEMENTATION));
    const user = userEvent.setup();
    const card = await openFunctionCard(user, "decimals()");

    await user.click(card.getByRole("button", { name: "Read contract" }));

    const output = await card.findByRole("status");
    expect(within(output).getByText("18")).toBeVisible();
    expect(readContract).toHaveBeenCalledWith(
      expect.objectContaining({ to: IMPLEMENTATION }),
      "31337",
    );
  });

  it("writes with a connected wallet after unrelated browsing invalidation and forwards payable value", async () => {
    const sendTransaction = vi.fn(async () => TRANSACTION_HASH);
    mockWallet({ sendTransaction });
    renderExplorer(payableABI, "write", directTargets(), undefined, true);
    const user = userEvent.setup();
    const writeText = mockClipboard();
    const payable = await openFunctionCard(user, "deposit()");
    const nonpayable = await openFunctionCard(user, "setLimit(uint256)");

    expect(payable.getByLabelText(/^Native value \(wei\)/u)).toBeVisible();
    expect(nonpayable.queryByLabelText(/^Native value \(wei\)/u)).not.toBeInTheDocument();
    await user.type(payable.getByLabelText(/^Native value \(wei\)/u), "15");
    await user.click(payable.getByRole("button", { name: "Copy calldata" }));
    expect(writeText).toHaveBeenCalledWith(
      encodeFunctionData({
        abi: [payableABI[0]],
        functionName: "deposit",
      }),
    );
    await user.click(payable.getByRole("button", { name: "Send transaction" }));

    await waitFor(() => expect(sendTransaction).toHaveBeenCalledOnce());
    expect(sendTransaction).toHaveBeenCalledWith(
      {
        to: PROXY,
        data: encodeFunctionData({
          abi: [payableABI[0]],
          functionName: "deposit",
        }),
        value: toHex(15n),
      },
      "31337",
    );
  });

  it("contains an oversized fixed input shape inside its function card", () => {
    mockWallet();
    renderExplorer(oversizedFixedInputABI, "write", directTargets());

    const signature = screen.getByText("configureHugeFixed(uint256[65][65])", { selector: "code" });
    const card = signature.closest("details");
    expect(card).toBeInstanceOf(HTMLDetailsElement);
    expect(within(card as HTMLDetailsElement).getByRole("alert")).toHaveTextContent(
      "expanded array or tuple inputs exceed the browser work limit",
    );
    expect(screen.queryByRole("button", { name: "Send transaction" })).toBeNull();
  });

  it("rejects an oversized dynamic item without crashing or mutating the form", async () => {
    mockWallet();
    renderExplorer(oversizedDynamicItemABI, "write", directTargets());
    const user = userEvent.setup();
    const card = await openFunctionCard(user, "configureHugeDynamic(uint256[65][65][])");

    await user.click(card.getByRole("button", { name: "Add array item" }));

    expect(card.getByRole("alert")).toHaveTextContent(
      "expanded array or tuple inputs exceed the browser work limit",
    );
    expect(card.queryByLabelText(/^#0/u)).toBeNull();
    expect(card.getByRole("button", { name: "Send transaction" })).toBeEnabled();
  });

  it("calls proxiableUUID directly on the implementation and other UUPS reads through the proxy", async () => {
    const uuidResult = `0x${"aa".repeat(32)}` as Hex;
    const readContract = vi.fn(async ({ data }: { data: Hex }) => {
      if (
        data ===
        encodeFunctionData({
          abi: [uupsABI[0]],
          functionName: "proxiableUUID",
        })
      ) {
        return encodeFunctionResult({
          abi: [uupsABI[0]],
          functionName: "proxiableUUID",
          result: uuidResult,
        });
      }
      return encodeFunctionResult({
        abi: [uupsABI[1]],
        functionName: "value",
        result: 42n,
      });
    });
    mockWallet({ readContract });
    renderExplorer(uupsABI, "read", implementationTargets());
    const user = userEvent.setup();

    const uuidCard = await openFunctionCard(user, "proxiableUUID()");
    expect(uuidCard.getByText(/called directly on the implementation/u)).toBeVisible();
    await user.click(uuidCard.getByRole("button", { name: "Read contract" }));
    await waitFor(() => expect(readContract).toHaveBeenCalledTimes(1));
    expect(readContract.mock.calls[0]?.[0]).toMatchObject({ to: IMPLEMENTATION });

    const valueCard = await openFunctionCard(user, "value()");
    await user.click(valueCard.getByRole("button", { name: "Read contract" }));
    await waitFor(() => expect(readContract).toHaveBeenCalledTimes(2));
    expect(readContract.mock.calls[1]?.[0]).toMatchObject({ to: PROXY });
    expect(getContractProxyResponse).toHaveBeenCalledTimes(2);
    expect(getContractProxyResponse).toHaveBeenNthCalledWith(1, PROXY);
    expect(getContractProxyResponse).toHaveBeenNthCalledWith(2, PROXY);
  });

  it("never exposes a malformed state-changing proxiableUUID through the direct UUPS target", () => {
    const sendTransaction = vi.fn(async () => TRANSACTION_HASH);
    mockWallet({ sendTransaction });

    renderExplorer(malformedWriteUUIDABI, "write", implementationTargets());

    expect(
      screen.getByText("This ABI has no callable state-changing functions for this target."),
    ).toBeVisible();
    expect(screen.queryByText("proxiableUUID()", { selector: "code" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Send transaction" })).toBeNull();
    expect(sendTransaction).not.toHaveBeenCalled();
  });

  it.each([
    [OTHER, ACCOUNT, true, 0],
    [PROXY, OTHER, true, 0],
    [PROXY, ACCOUNT, false, 0],
    [PROXY, ACCOUNT, true, 1],
  ] as const)(
    "binds ProxyAdmin proxy %s owner %s and separate confirmation %s",
    async (proxy, owner, confirmed, sends) => {
      vi.mocked(getContractProxyResponse).mockResolvedValue(
        proxyResponse(managementDetails("transparent")),
      );
      const readContract = vi.fn(async () => `0x${owner.slice(2).padStart(64, "0")}` as Hex);
      const { sendTransaction } = mockWallet({ readContract });

      renderExplorer(proxyAdminABI, "write", managementTargets("transparent"));
      const user = userEvent.setup();
      const card = await openFunctionCard(user, "upgradeAndCall(address,address,bytes)");
      await user.type(card.getByLabelText(/^proxy/u), proxy);
      await user.type(card.getByLabelText(/^implementation/u), IMPLEMENTATION);
      await user.type(card.getByLabelText(/^data/u), "0x");
      await user.click(card.getByRole("button", { name: "Send transaction" }));
      if (proxy === PROXY && owner === ACCOUNT) await respondToManagement(user, confirmed);
      await waitFor(() =>
        expect(card.getByRole("button", { name: "Send transaction" })).toBeEnabled(),
      );
      expect(sendTransaction).toHaveBeenCalledTimes(sends);
      if (sends) {
        expect(readContract).toHaveBeenCalledWith(
          { to: ADMIN, data: "0x8da5cb5b", blockHash: BLOCK_HASH },
          "31337",
        );
      }
    },
  );

  it("marks ownership management calls as high risk without overstating Transparent scope", async () => {
    mockWallet();
    renderExplorer(proxyAdminABI, "write", managementTargets("transparent"));
    const user = userEvent.setup();

    const transfer = await openFunctionCard(user, "transferOwnership(address)");
    expect(transfer.getByText(/high-risk ownership operation/iu)).toBeVisible();
    expect(transfer.queryByText(ADMIN)).not.toBeInTheDocument();

    const renounce = await openFunctionCard(user, "renounceOwnership()");
    expect(renounce.getByText(/high-risk ownership operation/iu)).toBeVisible();

    const upgrade = await openFunctionCard(user, "upgradeAndCall(address,address,bytes)");
    expect(upgrade.getByText(/high-risk upgrade operation/iu)).toBeVisible();
    expect(upgrade.queryByText(/affects 3 linked proxies/iu)).toBeNull();
  });

  it("shows the shared Beacon impact only for an actual Beacon upgrade", async () => {
    mockWallet();
    renderExplorer(beaconManagementABI, "write", managementTargets("beacon"));
    const user = userEvent.setup();
    const upgrade = await openFunctionCard(user, "upgradeTo(address)");

    expect(upgrade.getByText(/high-risk upgrade operation/iu)).toBeVisible();
    expect(upgrade.queryByText(ADMIN)).not.toBeInTheDocument();
  });

  it("performs a fresh binding GET before every bound write", async () => {
    const sendTransaction = vi
      .fn()
      .mockResolvedValueOnce(TRANSACTION_HASH)
      .mockResolvedValueOnce(NEXT_TRANSACTION_HASH);

    const { readContract } = mockWallet({ sendTransaction });
    renderExplorer(uupsABI, "write", implementationTargets());
    const user = userEvent.setup();
    const card = await openFunctionCard(user, "upgradeToAndCall(address,bytes)");
    await user.type(card.getByLabelText(/^newImplementation/u), OTHER);
    await user.type(card.getByLabelText(/^data/u), "0x");

    await user.click(card.getByRole("button", { name: "Send transaction" }));
    await respondToManagement(user, true);
    await waitFor(() => expect(sendTransaction).toHaveBeenCalledTimes(1));
    await user.click(card.getByRole("button", { name: "Send transaction" }));
    await respondToManagement(user, true);
    await waitFor(() => expect(sendTransaction).toHaveBeenCalledTimes(2));

    expect(getContractProxyResponse).toHaveBeenCalledTimes(4);
    expect(readContract).toHaveBeenCalledTimes(2);
    expect(readContract).toHaveBeenCalledWith(
      { ...sendTransaction.mock.calls[0]![0], blockHash: BLOCK_HASH },
      "31337",
    );

    expect(vi.mocked(getContractProxyResponse).mock.invocationCallOrder[0]).toBeLessThan(
      sendTransaction.mock.invocationCallOrder[0]!,
    );
    expect(vi.mocked(getContractProxyResponse).mock.invocationCallOrder[3]).toBeLessThan(
      sendTransaction.mock.invocationCallOrder[1]!,
    );
    expect(sendTransaction.mock.calls.map(([transaction]) => transaction.to)).toEqual([
      PROXY,
      PROXY,
    ]);
  });

  it.each(["revert", "cancel", "withdraw"])("stops a UUPS upgrade on %s", async (reason) => {
    const readContract = vi.fn(async () => {
      if (reason === "revert") throw new Error("not authorized");
      return "0x" as Hex;
    });
    const { sendTransaction } = mockWallet({ readContract });
    if (reason === "withdraw")
      vi.mocked(getContractProxyResponse)
        .mockResolvedValueOnce(proxyResponse())
        .mockResolvedValueOnce(proxyResponse(uupsDetails({ interaction_id: undefined })));
    renderExplorer(uupsABI, "write", implementationTargets());
    const user = userEvent.setup();
    const card = await openFunctionCard(user, "upgradeToAndCall(address,bytes)");
    await user.type(card.getByLabelText(/^newImplementation/u), OTHER);
    await user.type(card.getByLabelText(/^data/u), "0x");
    await user.click(card.getByRole("button", { name: "Send transaction" }));
    if (reason !== "revert") await respondToManagement(user, reason !== "cancel");
    await screen.findByRole("alert");
    expect(readContract).toHaveBeenCalledOnce();

    expect(sendTransaction).not.toHaveBeenCalled();
  });

  it("allows delegated reads across canonical-tip advancement while retaining the authority target", async () => {
    const binding = {
      authority: PROXY,
      status: "delegated" as const,
      delegate: IMPLEMENTATION,
      delegate_code_hash: IMPLEMENTATION_HASH,
      chain_id: "31337",
      block_number: "12",
      block_hash: BLOCK_HASH,
    };
    vi.mocked(getAddressDelegation).mockResolvedValue({
      ...binding,
      block_number: "13",
      block_hash: `0x${"77".repeat(32)}`,
    });
    const readContract = vi.fn(async () =>
      encodeFunctionResult({
        abi: [uupsABI[1]],
        functionName: "value",
        result: 42n,
      }),
    );
    mockWallet({ readContract });
    renderExplorer([uupsABI[1]], "read", [buildDelegatedEOAInteractionTarget(PROXY, binding)]);
    const user = userEvent.setup();
    const card = await openFunctionCard(user, "value()");

    await user.click(card.getByRole("button", { name: "Read contract" }));

    expect(await card.findByText("42")).toBeVisible();
    expect(getAddressDelegation).toHaveBeenCalledWith(PROXY);
    expect(readContract).toHaveBeenCalledWith(expect.objectContaining({ to: PROXY }), "31337");
  });

  it("keeps the displayed target when a fresh read sees a transient unavailable proxy stage", async () => {
    vi.mocked(getContractProxyResponse)
      .mockResolvedValueOnce(
        proxyResponse({
          address: PROXY,
          status: "unavailable",
          snapshot: {
            chain_id: "31337",
            block_number: "21",
            block_hash: `0x${"77".repeat(32)}`,
          },
          evidence: [],
        }),
      )
      .mockResolvedValue(proxyResponse());
    const readContract = vi.fn(async () =>
      encodeFunctionResult({
        abi: [uupsABI[1]],
        functionName: "value",
        result: 42n,
      }),
    );
    const onBindingChanged = vi.fn();
    mockWallet({ readContract });
    renderExplorer([uupsABI[1]], "read", implementationTargets(), onBindingChanged);
    const user = userEvent.setup();
    const card = await openFunctionCard(user, "value()");

    await user.click(card.getByRole("button", { name: "Read contract" }));

    expect(await screen.findByRole("alert")).toHaveTextContent(
      "The latest proxy stage is temporarily unavailable",
    );
    expect(onBindingChanged).not.toHaveBeenCalled();
    expect(readContract).not.toHaveBeenCalled();

    await user.click(card.getByRole("button", { name: "Read contract" }));

    expect(await card.findByText("42")).toBeVisible();
    expect(getContractProxyResponse).toHaveBeenCalledTimes(2);
    expect(readContract).toHaveBeenCalledOnce();
    expect(onBindingChanged).not.toHaveBeenCalled();
  });

  it("blocks a changed binding before send and requests a visible refresh", async () => {
    vi.mocked(getContractProxyResponse).mockResolvedValue(
      proxyResponse(uupsDetails({ binding_id: NEXT_BINDING_ID })),
    );
    const sendTransaction = vi.fn(async () => TRANSACTION_HASH);
    const onBindingChanged = vi.fn();
    mockWallet({ sendTransaction });
    renderExplorer(uupsABI, "write", implementationTargets(), onBindingChanged);
    const user = userEvent.setup();
    const card = await openFunctionCard(user, "upgradeToAndCall(address,bytes)");
    await user.type(card.getByLabelText(/^newImplementation/u), OTHER);
    await user.type(card.getByLabelText(/^data/u), "0x");
    await user.click(card.getByRole("button", { name: "Send transaction" }));

    expect(await screen.findByRole("alert")).toHaveTextContent(
      "The verified proxy binding or target changed",
    );
    expect(onBindingChanged).toHaveBeenCalledOnce();
    expect(getContractProxyResponse).toHaveBeenCalledOnce();
    expect(sendTransaction).not.toHaveBeenCalled();
  });

  it("decodes bounded revert data while keeping an unknown outcome sticky and single-shot", async () => {
    const revertData = encodeErrorResult({
      abi: uupsABIWithCustomError,
      errorName: "Unauthorized",
      args: [ACCOUNT],
    });
    const sendTransaction = vi.fn(async () => {
      throw new WalletBoundaryError("TRANSACTION_OUTCOME_UNKNOWN", revertData);
    });

    mockWallet({ sendTransaction });
    renderExplorer(uupsABIWithCustomError, "write", implementationTargets());
    const user = userEvent.setup();
    const card = await openFunctionCard(user, "upgradeToAndCall(address,bytes)");
    await user.type(card.getByLabelText(/^newImplementation/u), OTHER);
    await user.type(card.getByLabelText(/^data/u), "0x");
    await user.click(card.getByRole("button", { name: "Send transaction" }));
    await respondToManagement(user, true);

    const alert = await card.findByRole("alert");
    expect(alert).toHaveTextContent(/outcome is unknown/u);
    expect(alert).toHaveTextContent(`Unauthorized(address): ${ACCOUNT}`);
    expect(getContractProxyResponse).toHaveBeenCalledTimes(2);
    expect(sendTransaction).toHaveBeenCalledOnce();
  });

  it("decodes a bounded revert reported before submission without changing its outcome class", async () => {
    const revertData = encodeErrorResult({
      abi: uupsABIWithCustomError,
      errorName: "Unauthorized",
      args: [ACCOUNT],
    });
    const sendTransaction = vi.fn(async () => {
      throw new WalletBoundaryError("USER_REJECTED", revertData);
    });

    mockWallet({ sendTransaction });
    renderExplorer(uupsABIWithCustomError, "write", implementationTargets());
    const user = userEvent.setup();
    const card = await openFunctionCard(user, "upgradeToAndCall(address,bytes)");
    await user.type(card.getByLabelText(/^newImplementation/u), OTHER);
    await user.type(card.getByLabelText(/^data/u), "0x");
    await user.click(card.getByRole("button", { name: "Send transaction" }));
    await respondToManagement(user, true);

    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent(/wallet request was rejected/iu);
    expect(alert).toHaveTextContent(/wallet also reported revert data/iu);
    expect(alert).toHaveTextContent(`Unauthorized(address): ${ACCOUNT}`);
    expect(alert).not.toHaveTextContent(/outcome is unknown/iu);
    expect(sendTransaction).toHaveBeenCalledOnce();
  });
});

function renderExplorer(
  abi: unknown,
  mode: "read" | "write" | "all",
  targets: readonly ContractInteractionTarget[],
  onBindingChanged?: () => void,
  invalidBrowsing = false,
  lastWrite?: Hex,
) {
  const client = new QueryClient();
  if (invalidBrowsing) {
    const observer = new QueryObserver(client, {
      queryKey: ["unrelated-address-activity"],
      initialData: { value: 1 },
      staleTime: Infinity,
      meta: { chainEvents: ["status"] },
    });
    observer.subscribe(() => {});
    const query = client.getQueryCache().find({ queryKey: ["unrelated-address-activity"] })!;
    markBrowsingQuery(query);
    expect(query.isActive()).toBe(true);
    expect(snapshotInvalid(query)).toBe(true);
  }
  const rootRoute = createRootRoute();
  const transactionRoute = createRoute({
    getParentRoute: () => rootRoute,
    path: "/tx/$hash",
    validateSearch: (search: Record<string, unknown>) => ({
      tab: search.tab === "overview" ? ("overview" as const) : undefined,
    }),
    component: () => null,
  });
  const history = createMemoryHistory({ initialEntries: ["/"] });
  const router = createRouter({
    history,
    routeTree: rootRoute.addChildren([transactionRoute]),
  });
  render(
    <QueryClientProvider client={client}>
      <RouterContextProvider router={router}>
        <AbiFunctionExplorer
          abi={abi}
          mode={mode}
          lastWrite={lastWrite}
          onBindingChanged={onBindingChanged}
          targets={targets}
        />
      </RouterContextProvider>
    </QueryClientProvider>,
  );
  return { history };
}

async function respondToManagement(user: ReturnType<typeof userEvent.setup>, confirmed: boolean) {
  const dialog = await screen.findByRole("alertdialog");
  expect(dialog).toHaveTextContent(PROXY);
  expect(dialog).toHaveTextContent(ACCOUNT);
  expect(within(dialog).getByRole("button", { name: "Cancel" })).toHaveFocus();
  await user.click(within(dialog).getByRole("button", { name: confirmed ? "Confirm" : "Cancel" }));
}

async function openFunctionCard(user: ReturnType<typeof userEvent.setup>, signature: string) {
  const signatureElement = screen.getByText(signature, { selector: "code" });
  const details = signatureElement.closest("details");
  if (!(details instanceof HTMLDetailsElement)) {
    throw new Error(`missing ${signature} details`);
  }
  if (!details.open) {
    const summary = signatureElement.closest("summary");
    if (!summary) throw new Error(`missing ${signature} summary`);
    await user.click(summary);
  }
  return within(details);
}

function directArtifact(address = PROXY) {
  return {
    resolution: "exact_address" as const,
    target: {
      address,
      chain_id: "31337",
      block_number: "20",
      block_hash: BLOCK_HASH,
      code_hash: PROXY_HASH,
    },
    source: {
      address,
      valid_from_block: "1",
      code_hash: PROXY_HASH,
      created_at: "2026-01-01T00:00:00Z",
    },
  };
}

function directTargets(address = PROXY): readonly ContractInteractionTarget[] {
  return buildContractInteractionTargets(address, uupsDetails(), directArtifact(address)).filter(
    (target) => target.kind === "contract",
  );
}

function implementationTargets(): readonly ContractInteractionTarget[] {
  return buildContractInteractionTargets(PROXY, uupsDetails()).filter(
    (target) =>
      target.kind === "implementation_as_proxy" || target.kind === "uups_implementation_direct",
  );
}

function managementTargets(
  pattern: "transparent" | "beacon",
): readonly ContractInteractionTarget[] {
  return buildContractInteractionTargets(PROXY, managementDetails(pattern)).filter(
    (target) => target.kind === "transparent_proxy_admin" || target.kind === "beacon_management",
  );
}

function mockWallet(
  overrides: Partial<ReturnType<typeof useWallet>> = {},
): ReturnType<typeof useWallet> {
  const state = {
    providers: [],
    active: activeWallet,
    connecting: false,
    addingChain: false,
    discover: vi.fn(),
    connect: vi.fn(async () => activeWallet),
    addChain: vi.fn(async () => {}),
    disconnect: vi.fn(),
    getActiveWallet: vi.fn(() => activeWallet),
    isActiveWallet: vi.fn(() => true),
    readContract: vi.fn(async () => "0x" as Hex),
    sendTransaction: vi.fn(async () => TRANSACTION_HASH),
    signSIWEChallenge: vi.fn(async () => `0x${"11".repeat(65)}` as Hex),
    ...overrides,
  } as ReturnType<typeof useWallet>;
  vi.mocked(useWallet).mockReturnValue(state);
  return state;
}

function mockClipboard() {
  const writeText = vi.fn(async () => {});
  Object.defineProperty(navigator.clipboard, "writeText", {
    configurable: true,
    value: writeText,
    writable: true,
  });
  return writeText;
}

function uupsDetails(overrides: Partial<ProxyDetails> = {}): ProxyDetails {
  return {
    address: PROXY,
    status: "verified",
    interaction_id: "preview",
    interaction_code_hash: PROXY_HASH,
    snapshot: {
      chain_id: "31337",
      block_number: "20",
      block_hash: BLOCK_HASH,
    },
    mechanism: "eip1967",
    pattern: "uups",
    standard_version: "5.6.1",
    evidence_state: "exact",
    confidence: "verified",
    proxy: {
      address: PROXY,
      code_hash: PROXY_HASH,
      verification_state: "verified",
      artifact_resolution: "exact_address",
      artifact_kind: "erc1967_proxy",
      standard_version: "5.6.1",
    },
    implementation: {
      address: IMPLEMENTATION,
      code_hash: IMPLEMENTATION_HASH,
      verification_state: "verified",
      artifact_resolution: "exact_address",
      artifact_kind: "uups_implementation",
      standard_version: "5.6.1",
    },
    implementation_interaction: {
      mechanism: "eip1967",
      pattern: "uups",
      proxy: {
        address: PROXY,
        code_hash: PROXY_HASH,
        verification_state: "verified",
        artifact_resolution: "exact_address",
        artifact_kind: "erc1967_proxy",
        standard_version: "5.6.1",
      },
      implementation: {
        address: IMPLEMENTATION,
        code_hash: IMPLEMENTATION_HASH,
        verification_state: "verified",
        artifact_resolution: "exact_address",
        artifact_kind: "uups_implementation",
        standard_version: "5.6.1",
      },
    },
    binding_id: BINDING_ID,
    evidence: [],
    ...overrides,
  };
}

function managementDetails(pattern: "transparent" | "beacon"): ProxyDetails {
  const managementIdentity = {
    address: ADMIN,
    code_hash: ADMIN_HASH,
    verification_state: "verified" as const,
    artifact_resolution: "exact_address" as const,
    artifact_kind:
      pattern === "transparent" ? ("proxy_admin" as const) : ("upgradeable_beacon" as const),
    standard_version: "5.6.1" as const,
  };
  return uupsDetails({
    pattern,
    implementation: {
      address: IMPLEMENTATION,
      code_hash: IMPLEMENTATION_HASH,
      verification_state: "verified",
      artifact_resolution: "exact_address",
    },
    ...(pattern === "transparent" ? { admin: managementIdentity } : { beacon: managementIdentity }),
    management: {
      kind: pattern === "transparent" ? "proxy_admin" : "upgradeable_beacon",
      target: managementIdentity,
      affected_proxy_count: pattern === "transparent" ? "3" : "4",
    },
  });
}

function proxyResponse(data: ProxyDetails = uupsDetails()): ProxyDetailsResponse {
  return {
    data,
    meta: {
      chain_id: "31337",
      request_id: "request-1",
    },
  };
}
