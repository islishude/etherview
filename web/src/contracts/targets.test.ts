import { getAddress, toFunctionSelector } from "viem";
import { describe, expect, it, vi } from "vitest";

import { WalletBoundaryError } from "@/wallet/eip6963";

import {
  assertFreshInteractionFence,
  assertFreshDelegationFence,
  assertInteractionFunctionAllowed,
  buildContractInteractionTargets,
  buildDelegatedEOAInteractionTarget,
  captureInteractionFence,
  type ContractInteractionTarget,
  InteractionFenceError,
  type InteractionFenceErrorCode,
  isInteractionFunctionAllowed,
  PROXIABLE_UUID_SIGNATURE,
  type ProxyDetails,
  type ProxyDetailsResponse,
  refreshInteractionTarget,
  submitFencedTransaction,
  type WalletInteractionSession,
} from "./targets";

const PROXY = getAddress("0xdc64a140aa3e981100a9beca4e685f962f0cf6c9");
const IMPLEMENTATION = getAddress("0x5fbdb2315678afecb367f032d93f642f64180aa3");
const ADMIN = getAddress("0xe7f1725e7734ce288f8367e1bb143e90bb3f0512");
const BEACON = getAddress("0x9fe46736679d2d9a65f0992f2272de9f3c7fa6e0");
const FACET = getAddress("0x0165878a594ca255338adfa4d48449f69242eb8f");
const ACCOUNT = getAddress("0x70997970c51812dc3a010c7d01b50e0d17dc79c8");
const OTHER = getAddress("0x3c44cdddb6a900fa2b585dd299e03d12fa4293bc");
const PROXY_HASH = `0x${"11".repeat(32)}`;
const IMPLEMENTATION_HASH = `0x${"22".repeat(32)}`;
const ADMIN_HASH = `0x${"33".repeat(32)}`;
const BEACON_HASH = `0x${"44".repeat(32)}`;
const BLOCK_HASH = `0x${"55".repeat(32)}`;
const TRANSACTION_HASH = `0x${"66".repeat(32)}`;
const CWIA_SCHEMA_HASH = `0x${"77".repeat(32)}`;
const BINDING_ID = "11111111-1111-4111-8111-111111111111";
const NEXT_BINDING_ID = "22222222-2222-4222-8222-222222222222";

const wallet: WalletInteractionSession = Object.freeze({
  uuid: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa",
  account: ACCOUNT,
  chainID: "31337",
  revision: 7,
});

describe("contract interaction targets", () => {
  it("keeps delegated EOA transactions on the authority and fences the full tip binding for writes", async () => {
    const binding = {
      authority: PROXY,
      status: "delegated" as const,
      delegate: IMPLEMENTATION,
      delegate_code_hash: IMPLEMENTATION_HASH,
      chain_id: "31337",
      block_number: "12",
      block_hash: BLOCK_HASH,
    };
    const target = buildDelegatedEOAInteractionTarget(PROXY, binding);
    expect(target).toMatchObject({
      kind: "delegated_eoa",
      transactionTarget: PROXY,
      abiAddress: IMPLEMENTATION,
      abiCodeHash: IMPLEMENTATION_HASH,
    });
    const fence = captureInteractionFence(target, "31337", wallet);
    expect(assertFreshDelegationFence(fence, wallet, binding)).toEqual(target);

    await expect(
      refreshInteractionTarget({
        fence,
        getCurrentWallet: () => wallet,
        loadFreshDelegation: async () => ({ ...binding, block_number: "13" }),
      }),
    ).rejects.toMatchObject({ code: "BINDING_CHANGED" });

    await expect(
      refreshInteractionTarget({
        fence,
        getCurrentWallet: () => wallet,
        loadFreshDelegation: async () => ({ ...binding, block_number: "13" }),
        requireExactDelegationSnapshot: false,
      }),
    ).resolves.toMatchObject({
      kind: "delegated_eoa",
      delegationBlockNumber: "13",
    });

    await expect(
      refreshInteractionTarget({
        fence,
        getCurrentWallet: () => wallet,
        loadFreshDelegation: async () => ({ ...binding, delegate_code_hash: PROXY_HASH }),
        requireExactDelegationSnapshot: false,
      }),
    ).rejects.toMatchObject({ code: "BINDING_CHANGED" });
  });

  it("opens ordinary implementation interaction without exposing verified management", () => {
    const unverified = proxyDetails("uups", {
      status: "detected_unverified",
      binding_id: undefined,
    });

    expect(buildContractInteractionTargets(PROXY)).toEqual([
      {
        kind: "contract",
        transactionTarget: PROXY,
        abiAddress: PROXY,
        supportsWrites: true,
        requiresFreshBinding: false,
      },
    ]);
    for (const details of [unverified, { ...unverified, status: "verified" as const }]) {
      const targets = buildContractInteractionTargets(PROXY.toLowerCase(), details);
      expect(targets.map(({ kind }) => kind)).toEqual(["contract", "implementation_as_proxy"]);
      const implementation = targetOfKind(targets, "implementation_as_proxy");
      expect(isInteractionFunctionAllowed(implementation, "value()")).toBe(true);
      expect(isInteractionFunctionAllowed(implementation, "setValue(uint256)", true)).toBe(false);
      expect(isInteractionFunctionAllowed(implementation, "upgradeToAndCall(address,bytes)")).toBe(
        false,
      );
      expect(Object.isFrozen(targets)).toBe(true);
      expect(Object.isFrozen(targets[0])).toBe(true);
    }
  });

  it.each(["transparent", "beacon", "uups", "clone"] as const)(
    "blocks ordinary writes when the %s binding disappears but detection remains",
    async (pattern) => {
      const loaded = proxyDetails(pattern);
      const target = targetOfKind(
        buildContractInteractionTargets(PROXY, loaded),
        "implementation_as_proxy",
      );
      const fresh = { ...loaded, status: "detected_unverified" as const, binding_id: undefined };
      const send = vi.fn();
      const result = await submitFencedTransaction({
        fence: captureInteractionFence(target, "31337", wallet),
        signature: "setValue(uint256)",
        getCurrentWallet: () => wallet,
        loadFreshProxy: async () => proxyResponse(fresh),
        send,
      });
      expect(result).toMatchObject({ status: "not_submitted", error: { code: "BINDING_CHANGED" } });
      expect(send).not.toHaveBeenCalled();
      const next = targetOfKind(
        buildContractInteractionTargets(PROXY, fresh),
        "implementation_as_proxy",
      );
      expect(next.supportsWrites).toBe(false);
    },
  );

  it("keeps code-hash implementation artifacts readable but never write-authorized", () => {
    for (const pattern of ["uups", "clone", "beacon"] as const) {
      const base = proxyDetails(pattern);
      const implementation = {
        ...base.implementation!,
        verification_state: "unverified" as const,
        artifact_resolution: "code_hash" as const,
      };
      const details = proxyDetails(pattern, {
        status: "detected_unverified",
        binding_id: undefined,
        implementation,
        implementation_interaction: {
          ...base.implementation_interaction!,
          implementation,
        },
      });
      const target = targetOfKind(
        buildContractInteractionTargets(PROXY, details),
        "implementation_as_proxy",
      );
      expect(target).toMatchObject({
        abiArtifactResolution: "code_hash",
        supportsWrites: false,
      });
      expect(isInteractionFunctionAllowed(target, "value()", false)).toBe(true);
      expect(isInteractionFunctionAllowed(target, "setValue(uint256)", true)).toBe(false);
    }
  });

  it("builds UUPS as-proxy and UUID-only direct implementation targets", () => {
    const targets = buildContractInteractionTargets(PROXY, proxyDetails("uups"));
    expect(targets.map(({ kind }) => kind)).toEqual([
      "contract",
      "implementation_as_proxy",
      "uups_implementation_direct",
    ]);

    const asProxy = targetOfKind(targets, "implementation_as_proxy");
    expect(asProxy).toMatchObject({
      transactionTarget: PROXY,
      abiAddress: IMPLEMENTATION,
      proxyAddress: PROXY,
      proxyCodeHash: PROXY_HASH,
      proxyChainID: "31337",
      proxyPattern: "uups",
      supportsWrites: true,
      requiresFreshBinding: true,
    });
    const direct = targetOfKind(targets, "uups_implementation_direct");
    expect(direct).toMatchObject({
      transactionTarget: IMPLEMENTATION,
      abiAddress: IMPLEMENTATION,
      supportsWrites: false,
    });
    expect(isInteractionFunctionAllowed(asProxy, PROXIABLE_UUID_SIGNATURE)).toBe(false);
    expect(isInteractionFunctionAllowed(asProxy, "upgradeToAndCall(address,bytes)")).toBe(true);
    expect(isInteractionFunctionAllowed(direct, PROXIABLE_UUID_SIGNATURE)).toBe(true);
    expect(isInteractionFunctionAllowed(direct, PROXIABLE_UUID_SIGNATURE, true)).toBe(false);
    expect(isInteractionFunctionAllowed(direct, "upgradeToAndCall(address,bytes)")).toBe(false);
    expect(() => assertInteractionFunctionAllowed(asProxy, PROXIABLE_UUID_SIGNATURE)).toThrow(
      expect.objectContaining({ code: "FUNCTION_NOT_ALLOWED" }),
    );
    expect(() => assertInteractionFunctionAllowed(direct, PROXIABLE_UUID_SIGNATURE, true)).toThrow(
      expect.objectContaining({ code: "FUNCTION_NOT_ALLOWED" }),
    );
  });

  it("requires a valid current proxy code identity before creating bound targets", () => {
    const base = proxyDetails("uups");
    for (const proxyIdentity of [
      undefined,
      identity(OTHER, PROXY_HASH),
      identity(PROXY, "0x1234"),
    ]) {
      const targets = buildContractInteractionTargets(
        PROXY,
        proxyDetails("uups", {
          implementation_interaction:
            proxyIdentity === undefined
              ? undefined
              : { ...base.implementation_interaction!, proxy: proxyIdentity },
        }),
      );
      expect(targets.map(({ kind }) => kind)).not.toContain("implementation_as_proxy");
    }
  });

  it("uses only the exact verified immutable Transparent ProxyAdmin", () => {
    const details = proxyDetails("transparent");
    const targets = buildContractInteractionTargets(PROXY, details);
    expect(targets.map(({ kind }) => kind)).toEqual([
      "contract",
      "implementation_as_proxy",
      "transparent_proxy_admin",
    ]);
    expect(targetOfKind(targets, "transparent_proxy_admin")).toMatchObject({
      transactionTarget: ADMIN,
      abiAddress: ADMIN,
      abiCodeHash: ADMIN_HASH,
      affectedProxyCount: "1",
    });

    const mismatchedAdmin = proxyDetails("transparent", {
      admin: identity(OTHER, ADMIN_HASH, "proxy_admin"),
    });
    expect(buildContractInteractionTargets(PROXY, mismatchedAdmin).map(({ kind }) => kind)).toEqual(
      ["contract", "implementation_as_proxy"],
    );

    const unverifiedManager = proxyDetails("transparent", {
      management: {
        kind: "proxy_admin",
        target: {
          ...identity(ADMIN, ADMIN_HASH, "proxy_admin"),
          verification_state: "unverified",
          artifact_resolution: "code_hash",
        },
        affected_proxy_count: "1",
      },
    });
    expect(
      buildContractInteractionTargets(PROXY, unverifiedManager).map(({ kind }) => kind),
    ).toEqual(["contract", "implementation_as_proxy"]);
  });

  it("uses the verified UpgradeableBeacon as the shared management target", () => {
    const targets = buildContractInteractionTargets(PROXY, proxyDetails("beacon"));
    expect(targets.map(({ kind }) => kind)).toEqual([
      "contract",
      "implementation_as_proxy",
      "beacon_management",
    ]);
    expect(targetOfKind(targets, "beacon_management")).toMatchObject({
      transactionTarget: BEACON,
      abiAddress: BEACON,
      abiCodeHash: BEACON_HASH,
      affectedProxyCount: "2",
    });
  });

  it("treats an exact Clone as an implementation-as-proxy target without management", () => {
    const targets = buildContractInteractionTargets(PROXY, proxyDetails("clone"));
    expect(targets.map(({ kind }) => kind)).toEqual(["contract", "implementation_as_proxy"]);
    expect(targetOfKind(targets, "implementation_as_proxy")).toMatchObject({
      transactionTarget: PROXY,
      abiAddress: IMPLEMENTATION,
      proxyCodeHash: PROXY_HASH,
      proxyPattern: "clone",
      supportsWrites: true,
    });
    expect(targetOfKind(targets, "implementation_as_proxy")).not.toHaveProperty("standardVersion");
  });

  it("requires a decoded verified CWIA schema only for writes and fences its digest", () => {
    const unavailable = cwiaProxyDetails({
      immutable_args_decoding: {
        status: "schema_unavailable",
        reason: "ast_unavailable",
        arguments: [],
      },
    });
    const readOnly = targetOfKind(
      buildContractInteractionTargets(PROXY, unavailable),
      "implementation_as_proxy",
    );
    expect(readOnly).toMatchObject({
      proxyMechanism: "cwia",
      proxyPattern: "clone",
      bindingId: BINDING_ID,
      supportsWrites: false,
    });
    expect(isInteractionFunctionAllowed(readOnly, "owner()", false)).toBe(true);
    expect(isInteractionFunctionAllowed(readOnly, "setValue(uint256)", true)).toBe(false);

    const decoded = cwiaProxyDetails();
    const writable = targetOfKind(
      buildContractInteractionTargets(PROXY, decoded),
      "implementation_as_proxy",
    );
    expect(writable).toMatchObject({
      proxyMechanism: "cwia",
      bindingId: BINDING_ID,
      cwiaSchemaSHA256: CWIA_SCHEMA_HASH,
      supportsWrites: true,
    });
    expect(isInteractionFunctionAllowed(writable, "setValue(uint256)", true)).toBe(true);

    const fence = captureInteractionFence(writable, "31337", wallet);
    const changed = cwiaProxyDetails({
      immutable_args_decoding: {
        ...decoded.immutable_args_decoding!,
        schema: {
          ...decoded.immutable_args_decoding!.schema!,
          sha256: `0x${"88".repeat(32)}`,
        },
      },
    });
    expectFenceCode(
      () => assertFreshInteractionFence(fence, wallet, proxyResponse(changed)),
      "TARGET_CHANGED",
    );

    const unverified = cwiaProxyDetails({
      status: "detected_unverified",
      confidence: "high",
      binding_id: undefined,
      immutable_args_decoding: {
        ...decoded.immutable_args_decoding!,
        schema_resolution: "code_hash",
      },
    });
    const unverifiedTargets = buildContractInteractionTargets(PROXY, unverified);
    expect(unverifiedTargets.map(({ kind }) => kind)).toEqual([
      "contract",
      "implementation_as_proxy",
    ]);
    const unverifiedRead = targetOfKind(unverifiedTargets, "implementation_as_proxy");
    expect(unverifiedRead).toMatchObject({
      proxyMechanism: "cwia",
      proxyPattern: "clone",
      supportsWrites: false,
    });
    expect(unverifiedRead).not.toHaveProperty("bindingId");
    expect(unverifiedRead).not.toHaveProperty("cwiaSchemaSHA256");
    expect(isInteractionFunctionAllowed(unverifiedRead, "owner()", false)).toBe(true);
    expect(isInteractionFunctionAllowed(unverifiedRead, "setValue(uint256)", true)).toBe(false);
    const unverifiedFence = captureInteractionFence(unverifiedRead, "31337", wallet);
    expect(assertFreshInteractionFence(unverifiedFence, wallet, proxyResponse(unverified))).toEqual(
      unverifiedRead,
    );

    const inexact = cwiaProxyDetails({
      ...unverified,
      evidence_state: "partial",
    });
    expect(buildContractInteractionTargets(PROXY, inexact).map(({ kind }) => kind)).toEqual([
      "contract",
    ]);
  });

  it("builds selector-scoped Diamond facet targets without inventing one implementation", () => {
    const details = diamondProxyDetails();
    const targets = buildContractInteractionTargets(PROXY, details);
    expect(targets.map(({ kind }) => kind)).toEqual(["contract", "diamond_facet"]);
    const facet = targetOfKind(targets, "diamond_facet");
    expect(facet).toMatchObject({
      transactionTarget: PROXY,
      abiAddress: FACET,
      abiCodeHash: IMPLEMENTATION_HASH,
      proxyAddress: PROXY,
      proxyChainID: "31337",
      supportsWrites: true,
      requiresFreshBinding: true,
    });
    expect(isInteractionFunctionAllowed(facet, "setValue(uint256)", true)).toBe(true);
    expect(isInteractionFunctionAllowed(facet, "value()", false)).toBe(false);
    expect(details.implementation).toBeUndefined();
    expect(details.implementation_addresses).toEqual([FACET]);
  });

  it("disables Diamond facet interaction for partial snapshots and fences route changes", () => {
    const partial = diamondProxyDetails({ completeness: "partial", truncated: true });
    expect(buildContractInteractionTargets(PROXY, partial).map(({ kind }) => kind)).toEqual([
      "contract",
    ]);

    const loaded = diamondProxyDetails();
    const target = targetOfKind(buildContractInteractionTargets(PROXY, loaded), "diamond_facet");
    const fence = captureInteractionFence(target, "31337", wallet);
    const changed = diamondProxyDetails({ selectorFacet: OTHER });
    expectFenceCode(
      () => assertFreshInteractionFence(fence, wallet, proxyResponse(changed)),
      "TARGET_CHANGED",
    );
  });
});

describe("interaction fences", () => {
  it("freezes canonical chain, account, provider revision, target, and binding", () => {
    const target = targetOfKind(
      buildContractInteractionTargets(PROXY, proxyDetails("uups")),
      "implementation_as_proxy",
    );
    const fence = captureInteractionFence(target, "0x7a69", {
      ...wallet,
      account: ACCOUNT.toLowerCase(),
    });

    expect(fence).toMatchObject({
      chainID: "31337",
      account: ACCOUNT,
      providerUUID: wallet.uuid,
      providerRevision: 7,
      target: { kind: "implementation_as_proxy", transactionTarget: PROXY },
    });
    expect(Object.isFrozen(fence)).toBe(true);
    expect(Object.isFrozen(fence.target)).toBe(true);
  });

  it("accepts an advanced fresh snapshot only when every fenced identity still matches", () => {
    const loaded = proxyDetails("transparent");
    const target = targetOfKind(
      buildContractInteractionTargets(PROXY, loaded),
      "transparent_proxy_admin",
    );
    const fence = captureInteractionFence(target, "31337", wallet);
    const fresh = proxyResponse({
      ...loaded,
      snapshot: {
        ...loaded.snapshot,
        block_number: "99",
        block_hash: `0x${"77".repeat(32)}`,
      },
    });

    expect(assertFreshInteractionFence(fence, wallet, fresh)).toMatchObject({
      kind: "transparent_proxy_admin",
      bindingId: BINDING_ID,
      transactionTarget: ADMIN,
    });
    expect(assertFreshInteractionFence(fence, wallet, fresh.data)).toMatchObject({
      kind: "transparent_proxy_admin",
      bindingId: BINDING_ID,
    });
  });

  it.each([
    ["CHAIN_CHANGED", { ...wallet, chainID: "1" }],
    ["ACCOUNT_CHANGED", { ...wallet, account: OTHER }],
    ["PROVIDER_CHANGED", { ...wallet, uuid: "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb" }],
    ["PROVIDER_REVISION_CHANGED", { ...wallet, revision: 8 }],
  ] as const)("rejects a stale wallet with %s", (code, current) => {
    const fence = uupsFence();
    expectFenceCode(() => assertFreshInteractionFence(fence, current, proxyResponse()), code);
  });

  it("distinguishes fresh chain, UUPS management binding, target identity, and management scope", () => {
    const fence = uupsFence();
    expectFenceCode(
      () => assertFreshInteractionFence(fence, wallet, proxyResponse(undefined, "1")),
      "CHAIN_CHANGED",
    );
    expectFenceCode(
      () =>
        assertFreshInteractionFence(
          fence,
          wallet,
          proxyResponse(proxyDetails("uups", { binding_id: NEXT_BINDING_ID })),
        ),
      "BINDING_CHANGED",
    );
    expectFenceCode(
      () =>
        assertFreshInteractionFence(
          fence,
          wallet,
          proxyResponse(changedInteraction("implementation", `0x${"88".repeat(32)}`)),
        ),
      "TARGET_CHANGED",
    );
    expectFenceCode(
      () =>
        assertFreshInteractionFence(
          fence,
          wallet,
          proxyResponse(changedInteraction("proxy", `0x${"99".repeat(32)}`)),
        ),
      "TARGET_CHANGED",
    );

    const beacon = proxyDetails("beacon");
    const beaconFence = captureInteractionFence(
      targetOfKind(buildContractInteractionTargets(PROXY, beacon), "beacon_management"),
      "31337",
      wallet,
    );
    expectFenceCode(
      () =>
        assertFreshInteractionFence(
          beaconFence,
          wallet,
          proxyResponse({
            ...beacon,
            management: { ...beacon.management!, affected_proxy_count: "3" },
          }),
        ),
      "TARGET_CHANGED",
    );
  });

  it("distinguishes a transient unavailable proxy stage from a changed target", () => {
    const fence = uupsFence();
    const unavailable: ProxyDetails = {
      address: PROXY,
      status: "unavailable",
      snapshot: {
        chain_id: "31337",
        block_number: "21",
        block_hash: `0x${"77".repeat(32)}`,
      },
      evidence: [],
    };
    expectFenceCode(
      () => assertFreshInteractionFence(fence, wallet, proxyResponse(unavailable)),
      "FRESH_PROXY_UNAVAILABLE",
    );
    expectFenceCode(
      () =>
        assertFreshInteractionFence(
          fence,
          wallet,
          proxyResponse({ ...unavailable, status: "failed" }),
        ),
      "BINDING_CHANGED",
    );
  });

  it("fails closed when an implementation artifact resolution changes", () => {
    const exact = proxyDetails("clone");
    const codeHashImplementation = {
      ...exact.implementation!,
      verification_state: "unverified" as const,
      artifact_resolution: "code_hash" as const,
    };
    const codeHashOnly = proxyDetails("clone", {
      status: "detected_unverified",
      binding_id: undefined,
      implementation: codeHashImplementation,
      implementation_interaction: {
        ...exact.implementation_interaction!,
        implementation: codeHashImplementation,
      },
    });
    const target = targetOfKind(
      buildContractInteractionTargets(PROXY, codeHashOnly),
      "implementation_as_proxy",
    );
    const fence = captureInteractionFence(target, "31337", wallet);
    expectFenceCode(
      () => assertFreshInteractionFence(fence, wallet, proxyResponse(exact)),
      "TARGET_CHANGED",
    );
  });

  it("forces one fresh load for bound targets and rechecks wallet drift afterward", async () => {
    const fence = uupsFence();
    let current = wallet;
    const loadFreshProxy = vi.fn(async () => {
      current = { ...wallet, revision: 8 };
      return proxyResponse();
    });

    await expect(
      refreshInteractionTarget({
        fence,
        getCurrentWallet: () => current,
        loadFreshProxy,
      }),
    ).rejects.toMatchObject({ code: "PROVIDER_REVISION_CHANGED" });
    expect(loadFreshProxy).toHaveBeenCalledOnce();
    expect(loadFreshProxy).toHaveBeenCalledWith(PROXY);
  });

  it("reselects an exact canonical hash for a direct contract read", async () => {
    const direct = targetOfKind(buildContractInteractionTargets(PROXY), "contract");
    const fence = captureInteractionFence(direct, "31337", wallet);
    const loadFreshProxy = vi.fn(async () => proxyResponse());

    await expect(
      refreshInteractionTarget({
        fence,
        getCurrentWallet: () => wallet,
        loadFreshProxy,
      }),
    ).resolves.toMatchObject({ blockHash: BLOCK_HASH });
    expect(loadFreshProxy).toHaveBeenCalledWith(PROXY);
  });
});

describe("fenced transaction outcomes", () => {
  const artifact = {
    resolution: "exact_address" as const,
    target: {
      address: PROXY,
      code_hash: PROXY_HASH,
      chain_id: "31337",
      block_number: "12",
      block_hash: BLOCK_HASH,
    },
    source: {
      address: PROXY,
      code_hash: PROXY_HASH,
      valid_from_block: "1",
      created_at: "2026-01-01T00:00:00Z",
    },
  };

  it("submits a direct write only with the same deployment and current code", async () => {
    const direct = targetOfKind(
      buildContractInteractionTargets(PROXY, proxyDetails(), artifact),
      "contract",
    );
    const send = vi.fn(async () => TRANSACTION_HASH);
    const submit = (details: ProxyDetails, validFrom = "1") =>
      submitFencedTransaction({
        signature: "setValue(uint256)",
        fence: captureInteractionFence(direct, "31337", wallet),
        getCurrentWallet: () => wallet,
        loadFreshProxy: async () => details,
        loadArtifact: async () => ({
          ...artifact,
          source: { ...artifact.source, valid_from_block: validFrom },
        }),
        send,
      });
    expect(
      (await submit(proxyDetails("uups", { interaction_code_hash: IMPLEMENTATION_HASH }))).status,
    ).toBe("not_submitted");
    expect((await submit(proxyDetails("uups", { interaction_id: "reorg" }))).status).toBe(
      "not_submitted",
    );
    expect((await submit(proxyDetails(), "2")).status).toBe("not_submitted");
    expect(send).not.toHaveBeenCalled();
    expect((await submit(proxyDetails())).status).toBe("submitted");
    expect(send).toHaveBeenCalledOnce();
  });

  it("prevents delegated sends with an obsolete publication", async () => {
    const binding = {
      authority: PROXY,
      status: "delegated" as const,
      delegate: IMPLEMENTATION,
      delegate_code_hash: IMPLEMENTATION_HASH,
      chain_id: "31337",
      block_number: "12",
      block_hash: BLOCK_HASH,
      interaction_id: "preview",
    };
    const fence = captureInteractionFence(
      buildDelegatedEOAInteractionTarget(PROXY, binding),
      "31337",
      wallet,
    );
    const send = vi.fn(async () => TRANSACTION_HASH);
    for (const interaction_id of [undefined, "new"]) {
      const result = await submitFencedTransaction({
        signature: "setValue(uint256)",
        fence,
        getCurrentWallet: () => wallet,
        loadFreshDelegation: async () => ({ ...binding, interaction_id }),
        send,
      });
      expect(result.status).toBe("not_submitted");
    }
    expect(send).not.toHaveBeenCalled();
  });

  it.each(["contract", "implementation_as_proxy", "diamond_facet"] as const)(
    "blocks %s when Core outruns proxy publication",
    async (kind) => {
      const details =
        kind === "diamond_facet"
          ? { ...diamondProxyDetails(), interaction_id: "preview" }
          : proxyDetails();
      const target = targetOfKind(buildContractInteractionTargets(PROXY, details, artifact), kind);
      const send = vi.fn(async () => TRANSACTION_HASH);
      const stale = proxyResponse({ ...details });
      delete stale.data.interaction_id;
      const result = await submitFencedTransaction({
        signature: "setValue(uint256)",
        fence: captureInteractionFence(target, "31337", wallet),
        getCurrentWallet: () => wallet,
        loadFreshProxy: async () => stale,
        loadArtifact: async () => artifact,
        send,
      });
      expect(result.status).toBe("not_submitted");
      expect(send).not.toHaveBeenCalled();
    },
  );

  it("blocks a Diamond page opened during withdrawal even on repeated identical reads", async () => {
    const details = diamondProxyDetails();
    delete details.interaction_id;
    const facet = targetOfKind(buildContractInteractionTargets(PROXY, details), "diamond_facet");
    const send = vi.fn(async () => TRANSACTION_HASH);
    const outcome = await submitFencedTransaction({
      signature: "setValue(uint256)",
      fence: captureInteractionFence(facet, "31337", wallet),
      getCurrentWallet: () => wallet,
      loadFreshProxy: async () => proxyResponse(details),
      send,
    });
    expect(outcome.status).toBe("not_submitted");
    expect(send).not.toHaveBeenCalled();
  });

  it("submits exactly once after a matching fresh binding", async () => {
    const send = vi.fn(async () => TRANSACTION_HASH);
    const loadFreshProxy = vi.fn(async () => proxyResponse());
    const outcome = await submitFencedTransaction({
      signature: "setValue(uint256)",
      fence: uupsFence(),
      getCurrentWallet: () => wallet,
      loadFreshProxy,
      send,
    });

    expect(outcome).toMatchObject({
      status: "submitted",
      transactionHash: TRANSACTION_HASH,
      target: { kind: "implementation_as_proxy" },
    });
    expect(loadFreshProxy).toHaveBeenCalledOnce();
    expect(send).toHaveBeenCalledOnce();
    expect(send).toHaveBeenCalledWith(
      expect.objectContaining({ transactionTarget: PROXY }),
      "31337",
    );
  });

  it("blocks a changed implementation identity before send and never retries", async () => {
    const send = vi.fn(async () => TRANSACTION_HASH);
    const loadFreshProxy = vi.fn(async () =>
      proxyResponse(changedInteraction("implementation", `0x${"77".repeat(32)}`)),
    );
    const outcome = await submitFencedTransaction({
      signature: "setValue(uint256)",
      fence: uupsFence(),
      getCurrentWallet: () => wallet,
      loadFreshProxy,
      send,
    });

    expect(outcome).toMatchObject({
      status: "not_submitted",
      error: { code: "TARGET_CHANGED" },
    });
    expect(loadFreshProxy).toHaveBeenCalledOnce();
    expect(send).not.toHaveBeenCalled();
  });

  it.each([
    ["invalid hash", async () => "0x1234"],
    [
      "provider unknown outcome",
      async () => {
        throw new WalletBoundaryError("TRANSACTION_OUTCOME_UNKNOWN");
      },
    ],
  ])("keeps %s distinct as an unknown, non-retryable outcome", async (_label, send) => {
    const submit = vi.fn(send);
    const outcome = await submitFencedTransaction({
      signature: "setValue(uint256)",
      fence: uupsFence(),
      getCurrentWallet: () => wallet,
      loadFreshProxy: async () => proxyResponse(),
      send: submit,
    });

    expect(outcome.status).toBe("unknown");
    expect(submit).toHaveBeenCalledOnce();
  });

  it("marks wallet drift after send as unknown", async () => {
    let current = wallet;
    const send = vi.fn(async () => {
      current = { ...wallet, revision: 8 };
      return TRANSACTION_HASH;
    });
    const outcome = await submitFencedTransaction({
      signature: "setValue(uint256)",
      fence: uupsFence(),
      getCurrentWallet: () => current,
      loadFreshProxy: async () => proxyResponse(),
      send,
    });

    expect(outcome).toMatchObject({
      status: "unknown",
      error: { code: "PROVIDER_REVISION_CHANGED" },
    });
    expect(send).toHaveBeenCalledOnce();
  });

  it("keeps an explicit wallet rejection in the not-submitted state", async () => {
    const outcome = await submitFencedTransaction({
      signature: "setValue(uint256)",
      fence: uupsFence(),
      getCurrentWallet: () => wallet,
      loadFreshProxy: async () => proxyResponse(),
      send: async () => {
        throw new WalletBoundaryError("USER_REJECTED");
      },
    });

    expect(outcome).toMatchObject({
      status: "not_submitted",
      error: { code: "USER_REJECTED" },
    });
  });
});

function uupsFence() {
  return captureInteractionFence(
    targetOfKind(
      buildContractInteractionTargets(PROXY, proxyDetails("uups")),
      "implementation_as_proxy",
    ),
    "31337",
    wallet,
  );
}

function targetOfKind<Kind extends ContractInteractionTarget["kind"]>(
  targets: readonly ContractInteractionTarget[],
  kind: Kind,
): Extract<ContractInteractionTarget, { kind: Kind }> {
  const target = targets.find(
    (candidate): candidate is Extract<ContractInteractionTarget, { kind: Kind }> =>
      candidate.kind === kind,
  );
  if (!target) throw new Error(`missing ${kind} target`);
  return target;
}

function proxyDetails(
  pattern: NonNullable<ProxyDetails["pattern"]> = "uups",
  overrides: Partial<ProxyDetails> = {},
): ProxyDetails {
  const details: ProxyDetails = {
    interaction_id: "preview",
    interaction_code_hash: PROXY_HASH,
    address: PROXY,
    status: "verified",
    snapshot: {
      chain_id: "31337",
      block_number: "20",
      block_hash: BLOCK_HASH,
    },
    mechanism: pattern === "clone" ? "eip1167" : pattern === "beacon" ? "beacon" : "eip1967",
    pattern,
    ...(pattern === "clone" ? {} : { standard_version: "5.6.1" as const }),
    evidence_state: "exact",
    confidence: "verified",
    proxy:
      pattern === "clone" ? unverifiedIdentity(PROXY, PROXY_HASH) : identity(PROXY, PROXY_HASH),
    implementation: identity(
      IMPLEMENTATION,
      IMPLEMENTATION_HASH,
      pattern === "uups" ? "uups_implementation" : undefined,
    ),
    implementation_interaction: {
      mechanism: pattern === "clone" ? "eip1167" : pattern === "beacon" ? "beacon" : "eip1967",
      pattern,
      proxy:
        pattern === "clone" ? unverifiedIdentity(PROXY, PROXY_HASH) : identity(PROXY, PROXY_HASH),
      implementation: identity(
        IMPLEMENTATION,
        IMPLEMENTATION_HASH,
        pattern === "uups" ? "uups_implementation" : undefined,
      ),
      ...(pattern === "beacon"
        ? { beacon: identity(BEACON, BEACON_HASH, "upgradeable_beacon") }
        : {}),
    },
    binding_id: BINDING_ID,
    evidence: [],
    ...(pattern === "transparent"
      ? {
          admin: identity(ADMIN, ADMIN_HASH, "proxy_admin"),
          management: {
            kind: "proxy_admin" as const,
            target: identity(ADMIN, ADMIN_HASH, "proxy_admin"),
            affected_proxy_count: "1",
          },
        }
      : {}),
    ...(pattern === "beacon"
      ? {
          beacon: identity(BEACON, BEACON_HASH, "upgradeable_beacon"),
          management: {
            kind: "upgradeable_beacon" as const,
            target: identity(BEACON, BEACON_HASH, "upgradeable_beacon"),
            affected_proxy_count: "2",
          },
        }
      : {}),
  };
  return { ...details, ...overrides };
}

function cwiaProxyDetails(overrides: Partial<ProxyDetails> = {}): ProxyDetails {
  const clone = proxyDetails("clone");
  return {
    ...clone,
    mechanism: "cwia",
    immutable_args: `0x${"12".repeat(52)}`,
    immutable_args_decoding: {
      status: "decoded",
      schema_resolution: "exact_address",
      schema: {
        version: 2,
        source: "solidity_ast",
        encoding: "solady-cwia-offsets",
        helper_sha256: `0x${"bc".repeat(32)}`,
        sha256: CWIA_SCHEMA_HASH,
        fields: [
          {
            name: "owner",
            type: "address",
            offset: 0,
            role: "value",
            getters: ["owner()"],
            size: { kind: "fixed", bytes: 20 },
          },
          {
            name: "number",
            type: "uint256",
            offset: 20,
            role: "value",
            getters: ["number()"],
            size: { kind: "fixed", bytes: 32 },
          },
        ],
      },
      arguments: [
        { name: "owner", type: "address", offset: 0, length: 20, value: ACCOUNT },
        { name: "number", type: "uint256", offset: 20, length: 32, value: "42" },
      ],
    },
    implementation_interaction: {
      ...clone.implementation_interaction!,
      mechanism: "cwia",
    },
    ...overrides,
  };
}

function proxyResponse(
  data: ProxyDetails = proxyDetails("uups"),
  chainID = "31337",
): ProxyDetailsResponse {
  return {
    data,
    meta: {
      chain_id: chainID,
      request_id: "request-1",
    },
  };
}

function diamondProxyDetails({
  completeness = "complete",
  truncated = false,
  selectorFacet = FACET,
}: {
  completeness?: "complete" | "partial" | "unknown";
  truncated?: boolean;
  selectorFacet?: string;
} = {}): ProxyDetails {
  const selector = toFunctionSelector("setValue(uint256)").toLowerCase();
  const activeFacet = getAddress(selectorFacet);
  const outcome = {
    detector: "erc2535",
    detector_version: "1.0.0",
    priority: 150,
    family: "erc2535" as const,
    variant: "diamond",
    status: "confirmed" as const,
    confidence: "high" as const,
    proxy: PROXY,
    implementation_path: [],
    canonical_proxy_shell: false,
    implementation_has_code: false,
    official_singleton: false,
    singleton_changed: false,
    evidence: [],
    warnings: [],
    chain_id: "31337",
    block_number: "20",
    block_hash: BLOCK_HASH,
    targets: [
      {
        address: activeFacet,
        role: "facet" as const,
        selectors: [selector],
        code_exists: true,
        code_hash: IMPLEMENTATION_HASH,
      },
      {
        address: PROXY,
        role: "immutable" as const,
        selectors: [toFunctionSelector("facets()").toLowerCase()],
        code_exists: true,
      },
    ],
    diamond: {
      completeness,
      validation: completeness === "complete" ? ("full" as const) : ("sampled" as const),
      facets: [
        {
          address: activeFacet,
          role: "facet" as const,
          selectors: [selector],
          code_exists: true,
          code_hash: IMPLEMENTATION_HASH,
        },
        {
          address: PROXY,
          role: "immutable" as const,
          selectors: [toFunctionSelector("facets()").toLowerCase()],
          code_exists: true,
        },
      ],
      selector_to_facet: {
        [selector]: activeFacet,
        [toFunctionSelector("facets()").toLowerCase()]: PROXY,
      },
      implementation_addresses: [activeFacet],
      standard_diamond_cut: { status: "absent" as const },
      truncated,
      ...(truncated ? { truncation_reason: "test-limit" } : {}),
    },
  };
  return {
    address: PROXY,
    status: "detected_unverified",
    snapshot: { chain_id: "31337", block_number: "20", block_hash: BLOCK_HASH },
    implementation_addresses: [activeFacet],
    evidence: [],
    proxy_detection: {
      status: "confirmed",
      primary: outcome,
      outcomes: [outcome],
      conflicts: [],
    },
  };
}

function changedInteraction(subject: "proxy" | "implementation", codeHash: string): ProxyDetails {
  const details = proxyDetails("uups");
  return {
    ...details,
    implementation_interaction: {
      ...details.implementation_interaction!,
      [subject]: identity(
        subject === "proxy" ? PROXY : IMPLEMENTATION,
        codeHash,
        subject === "implementation" ? "uups_implementation" : undefined,
      ),
    },
  };
}

function identity(
  address: string,
  codeHash: string,
  artifactKind?: NonNullable<ProxyDetails["implementation"]>["artifact_kind"],
): NonNullable<ProxyDetails["implementation"]> {
  return {
    address,
    code_hash: codeHash,
    verification_state: "verified",
    artifact_resolution: "exact_address",
    ...(artifactKind === undefined
      ? {}
      : { artifact_kind: artifactKind, standard_version: "5.6.1" }),
  };
}

function unverifiedIdentity(address: string, codeHash: string): NonNullable<ProxyDetails["proxy"]> {
  return {
    address,
    code_hash: codeHash,
    verification_state: "unverified",
  };
}

function expectFenceCode(action: () => unknown, code: InteractionFenceErrorCode): void {
  try {
    action();
  } catch (error) {
    expect(error).toBeInstanceOf(InteractionFenceError);
    expect(error).toMatchObject({ code });
    return;
  }
  throw new Error(`expected ${code}`);
}
