import type { Translate } from "@/i18n/labels";
import { Badge } from "@/components/ui/badge";
import { AlertDialog } from "@/components/ui/alert-dialog";
import { Alert } from "@/components/ui/alert";
import { Label } from "@/components/ui/label";
import { Input } from "@/components/ui/input";
import { Button } from "@/components/ui/button";
import { Message } from "@/components/Message";
import { ChevronRight } from "lucide-react";
import { UIIcon } from "@/components/UIIcon";
import { AbiInputEditor, replaceRootNode } from "./AbiInputEditor";
import { useEffect, useId, useMemo, useRef, useState, type SubmitEvent } from "react";
import { Link } from "@tanstack/react-router";
import { useTranslation } from "react-i18next";
import {
  decodeFunctionResult,
  encodeFunctionData,
  toHex,
  toFunctionSelector,
  type Abi,
  type Hex,
} from "viem";

import { usePublicConfig } from "@/api/publicConfig";
import { copyTextToClipboard } from "@/components/CopyButton";
import {
  AbiFormError,
  assertAbiInputTreeWithinLimits,
  createAbiInputTree,
  decodeRevert,
  formatAbiResult,
  parseAbiArguments,
  parseVerifiedABI,
  partitionAbiFunctions,
  type AbiFunctionEntry,
  type AbiInputNode,
  type FormattedAbiOutput,
} from "@/contracts/abi";
import {
  getContractProxyResponse,
  getVerifiedContractArtifact,
  getSubmittedWritePosition,
} from "@/contracts/proxy";
import { getAddressDelegation } from "@/contracts/delegation";
import {
  assertInteractionFunctionAllowed,
  captureInteractionFence,
  InteractionFenceError,
  isManagementSignature,
  type ManagementTarget,
  isInteractionFunctionAllowed,
  refreshInteractionTarget,
  submitFencedTransaction,
  type ContractInteractionTarget,
} from "@/contracts/targets";
import { chainsMatch, WalletBoundaryError, walletErrorTranslationKey } from "@/wallet/eip6963";
import { useWallet } from "@/wallet/WalletProvider";

export interface AbiFunctionExplorerProps {
  abi: unknown;
  mode: "read" | "write" | "all";
  targets: readonly ContractInteractionTarget[];
  onBindingChanged?: () => void;
  lastWrite?: string;
  onSubmitted?: (hash: string) => void;
}

interface AbiInputTreeState {
  readonly tree?: readonly AbiInputNode[];
  readonly limitError: boolean;
}

export function AbiFunctionExplorer({
  abi: rawABI,
  mode,
  targets,
  onBindingChanged,
  lastWrite,
  onSubmitted,
}: AbiFunctionExplorerProps) {
  const { t } = useTranslation();
  const parsed = useMemo(() => {
    try {
      const abi = parseVerifiedABI(rawABI);
      const functions = partitionAbiFunctions(abi);
      return { abi, functions, ambiguousSelectors: ambiguousFunctionSelectors(functions) };
    } catch (error) {
      return { error };
    }
  }, [rawABI]);

  if (parsed.error || !parsed.abi || !parsed.functions) {
    return (
      <p className="form-error" role="alert">
        {t("contracts.functions.invalidABI")}
      </p>
    );
  }

  const sections = mode === "all" ? (["read", "write"] as const) : ([mode] as const);
  return (
    <div className="abi-function-explorer">
      {parsed.ambiguousSelectors && parsed.ambiguousSelectors.size > 0 ? (
        <p className="chain-warning" role="status">
          {t("contracts.functions.selectorCollision", { count: parsed.ambiguousSelectors.size })}
        </p>
      ) : null}
      {sections.map((section) => {
        const entries = parsed.functions?.[section] ?? [];
        const callable = entries.flatMap((entry) => {
          const target = targetForFunction(targets, entry, parsed.ambiguousSelectors);
          return target ? [{ entry, target }] : [];
        });
        return (
          <section className="abi-function-section" key={section}>
            {mode === "all" ? (
              <h2>
                {section === "read" ? t("contracts.readFunctions") : t("contracts.writeFunctions")}
              </h2>
            ) : null}
            {callable.length === 0 ? (
              <p className="quiet">
                {section === "read"
                  ? t("contracts.functions.noReadFunctions")
                  : t("contracts.functions.noWriteFunctions")}
              </p>
            ) : (
              <div className="abi-function-list">
                {callable.map(({ entry, target }, index) => (
                  <AbiFunctionCard
                    abi={parsed.abi as Abi}
                    entry={entry}
                    index={index}
                    key={`${target.kind}:${entry.signature}`}
                    lastWrite={lastWrite}
                    onSubmitted={onSubmitted}
                    onBindingChanged={onBindingChanged}
                    target={target}
                  />
                ))}
              </div>
            )}
          </section>
        );
      })}
    </div>
  );
}

function AbiFunctionCard({
  abi,
  entry,
  target,
  index,
  onBindingChanged,
  lastWrite,
  onSubmitted,
}: {
  abi: Abi;
  entry: AbiFunctionEntry;
  target: ContractInteractionTarget;
  index: number;
  onBindingChanged?: () => void;
  lastWrite?: string;
  onSubmitted?: (hash: string) => void;
}) {
  const { t } = useTranslation();
  const wallet = useWallet();
  const publicConfig = usePublicConfig();
  const formID = useId();
  const [inputState, setInputState] = useState<AbiInputTreeState>(() => {
    try {
      return { tree: createAbiInputTree(entry.fn.inputs), limitError: false };
    } catch {
      return { limitError: true };
    }
  });
  const [value, setValue] = useState("");
  const [pending, setPending] = useState(false);
  const [copyingCalldata, setCopyingCalldata] = useState(false);
  const [calldataCopied, setCalldataCopied] = useState(false);
  const calldataCopiedTimeoutRef = useRef<number | undefined>(undefined);
  const [result, setResult] = useState<
    | { kind: "read"; outputs: readonly FormattedAbiOutput[]; context: string }
    | { kind: "write"; hash: Hex; context: string }
  >();
  const [error, setError] = useState<{
    message: string;
    context: string;
    sticky?: boolean;
    inline?: boolean;
  }>();
  const expectedChainID = publicConfig.data?.chain_id;
  const context = interactionContext(target, expectedChainID, wallet.active);
  const visibleResult = result?.context === context ? result : undefined;
  const visibleError = error && (error.sticky || error.context === context) ? error : undefined;
  const write = entry.fn.stateMutability !== "view" && entry.fn.stateMutability !== "pure";
  const highRisk = isManagementSignature(entry.signature);
  const { activeContext, confirmation, setConfirmation } = useManagementConfirmation(context);
  const ownershipRisk = isOwnershipRiskFunction(entry.signature);
  const actionDisabledReason = !wallet.active
    ? t("wallet.errors.notConnected")
    : !expectedChainID
      ? t("wallet.errors.chainUnavailable")
      : !chainsMatch(wallet.active.chainID, expectedChainID)
        ? t("wallet.errors.chainMismatch")
        : undefined;
  const tree = inputState.tree;

  useEffect(() => {
    if (!calldataCopied) return;
    calldataCopiedTimeoutRef.current = window.setTimeout(() => {
      setCalldataCopied(false);
    }, 1200);
    return () => {
      if (calldataCopiedTimeoutRef.current !== undefined) {
        window.clearTimeout(calldataCopiedTimeoutRef.current);
      }
    };
  }, [calldataCopied]);

  if (!tree) {
    return (
      <details className="abi-function-card" open={index === 0}>
        <FunctionSummary entry={entry} />
        <p className="form-error" role="alert">
          {t("contracts.functions.inputShapeLimit")}
        </p>
      </details>
    );
  }

  const updateTree = (next: readonly AbiInputNode[]) => {
    try {
      assertAbiInputTreeWithinLimits(next);
      setInputState({ tree: next, limitError: false });
    } catch {
      setInputState((current) => ({ ...current, limitError: true }));
    }
  };

  const submit = async (event: SubmitEvent<HTMLFormElement>) => {
    event.preventDefault();
    if (pending) return;
    setResult(undefined);
    setError(undefined);
    let encoded: EncodedFunctionCall;
    try {
      encoded = encodeFunctionCall(entry, tree, value);
      assertInteractionFunctionAllowed(target, entry.signature, write);
    } catch (cause) {
      setError({
        context,
        inline: true,
        message:
          cause instanceof AbiFormError
            ? t("contracts.functions.invalidInput", { path: cause.path })
            : t("contracts.functions.invalidValue"),
      });
      return;
    }

    const active = wallet.getActiveWallet();
    if (!active || !expectedChainID) {
      setError({ context, message: t("wallet.errors.notConnected") });
      return;
    }

    let fence;
    try {
      fence = captureInteractionFence(target, expectedChainID, active);
    } catch (cause) {
      setError({ context, message: interactionErrorMessage(cause, t) });
      return;
    }

    setPending(true);
    try {
      if (entry.fn.stateMutability === "view" || entry.fn.stateMutability === "pure") {
        const inclusion = lastWrite ? await getSubmittedWritePosition(lastWrite) : undefined;
        if (lastWrite && !inclusion) {
          setError({ context, inline: true, message: t("contracts.functions.awaitInclusion") });
          return;
        }
        const freshTarget = await refreshInteractionTarget({
          fence,
          getCurrentWallet: wallet.getActiveWallet,
          loadFreshProxy: getContractProxyResponse,
          loadFreshDelegation: getAddressDelegation,
          requireExactDelegationSnapshot: write,
        });
        assertInteractionFunctionAllowed(freshTarget, entry.signature, write);
        if (!freshTarget.blockHash) throw new InteractionFenceError("FRESH_BINDING_REQUIRED");
        if (
          inclusion &&
          (!freshTarget.blockNumber ||
            BigInt(freshTarget.blockNumber) < inclusion.number ||
            (BigInt(freshTarget.blockNumber) === inclusion.number &&
              freshTarget.blockHash.toLowerCase() !== inclusion.hash))
        ) {
          setError({ context, inline: true, message: t("contracts.functions.awaitInclusion") });
          return;
        }
        const output = await wallet.readContract(
          { ...walletCall(freshTarget, encoded), blockHash: freshTarget.blockHash },
          expectedChainID,
        );
        const decoded = decodeFunctionResult({
          abi: entry.abi,
          functionName: entry.fn.name,
          data: output,
        });
        const completedContext = interactionContext(
          target,
          expectedChainID,
          wallet.getActiveWallet(),
        );
        if (completedContext !== context) {
          setError({
            context: completedContext,
            message: t("wallet.errors.sessionChanged"),
          });
        } else {
          setResult({
            kind: "read",
            outputs: formatAbiResult(entry.fn, decoded),
            context,
          });
        }
      } else {
        const outcome = await submitFencedTransaction({
          signature: entry.signature,
          loadArtifact: getVerifiedContractArtifact,
          proxyArgument: String(encoded.args[0]),
          authorizeManagement: (management, phase) =>
            confirmManagement(
              management,
              entry,
              encoded,
              wallet,
              active.account,
              expectedChainID,
              t,
              phase === "recheck"
                ? undefined
                : (description) =>
                    new Promise<boolean>((finish) => {
                      if (activeContext.current !== context) {
                        finish(false);
                        return;
                      }
                      setConfirmation({ context, description, finish });
                    }),
            ),
          fence,
          getCurrentWallet: wallet.getActiveWallet,
          loadFreshProxy: getContractProxyResponse,
          loadFreshDelegation: getAddressDelegation,
          send: (freshTarget, chainID) =>
            wallet.sendTransaction(walletCall(freshTarget, encoded), chainID),
        });
        if (outcome.status === "submitted") {
          onSubmitted?.(outcome.transactionHash);
          setResult({ kind: "write", hash: outcome.transactionHash, context });
        } else if (outcome.status === "unknown") {
          const decoded = decodeWalletRevert(abi, outcome.error);
          setError({
            context,
            message: decoded
              ? t("contracts.functions.unknownWithRevert", { reason: decoded.display })
              : t("wallet.errors.transactionOutcomeUnknown"),
            sticky: true,
          });
        } else {
          if (bindingChanged(outcome.error)) onBindingChanged?.();
          const decoded = decodeWalletRevert(abi, outcome.error);
          setError({
            context,
            message: decoded
              ? t("contracts.functions.reportedRevert", {
                  outcome: interactionErrorMessage(outcome.error, t),
                  reason: decoded.display,
                })
              : interactionErrorMessage(outcome.error, t),
          });
        }
      }
    } catch (cause) {
      if (bindingChanged(cause)) onBindingChanged?.();
      const decoded =
        cause instanceof WalletBoundaryError ? decodeRevert(abi, cause.revertData) : undefined;
      setError({
        context,
        message: decoded
          ? t("contracts.functions.reverted", { reason: decoded.display })
          : interactionErrorMessage(cause, t),
      });
    } finally {
      setPending(false);
    }
  };

  const copyCalldata = async () => {
    if (copyingCalldata) return;
    setError(undefined);
    setCopyingCalldata(true);
    try {
      const { calldata } = encodeFunctionCall(entry, tree, value);
      await copyTextToClipboard(calldata);
      setCalldataCopied(true);
    } catch (cause) {
      setCalldataCopied(false);
      setError({
        context,
        inline: cause instanceof AbiFormError,
        message:
          cause instanceof AbiFormError
            ? t("contracts.functions.invalidInput", { path: cause.path })
            : t("contracts.functions.copyFailed"),
      });
    } finally {
      setCopyingCalldata(false);
    }
  };

  return (
    <details className="abi-function-card" open={index === 0}>
      <FunctionSummary entry={entry} />
      {confirmation?.context === context && (
        <AlertDialog
          title={t("contracts.functions.reviewManagement")}
          description={t("contracts.functions.checkManagement")}
          cancelLabel={t("contracts.functions.cancel")}
          confirmLabel={t("contracts.functions.confirm")}
          destructive
          onClose={() => setConfirmation(undefined)}
          onConfirm={() => confirmation.finish(true)}
        >
          <div className="whitespace-pre-wrap wrap-anywhere font-mono text-sm">
            {confirmation.description}
          </div>
        </AlertDialog>
      )}
      <form
        aria-busy={pending}
        className="abi-function-form"
        onSubmit={(event) => void submit(event)}
      >
        {highRisk ? (
          <p className="risk-notice" role="note">
            {t(
              ownershipRisk
                ? "contracts.functions.ownershipRisk"
                : "contracts.functions.upgradeRisk",
            )}
          </p>
        ) : null}
        {target.kind === "uups_implementation_direct" ? (
          <Alert asChild>
            <p className="context-note" role="note">
              {t("contracts.functions.uupsDirect")}
            </p>
          </Alert>
        ) : null}
        {inputState.limitError ? (
          <p className="form-error" role="alert">
            {t("contracts.functions.inputShapeLimit")}
          </p>
        ) : null}
        {tree.map((node, parameterIndex) => (
          <AbiInputEditor
            disabled={pending}
            formID={formID}
            key={parameterIndex}
            node={node}
            onChange={(next) => updateTree(replaceRootNode(tree, parameterIndex, next))}
            onLimitError={() => setInputState((current) => ({ ...current, limitError: true }))}
            parameter={entry.fn.inputs[parameterIndex]!}
            path={[parameterIndex]}
            selfAddress={wallet.active?.account}
          />
        ))}
        {entry.payable ? (
          <Label className="abi-scalar-input" htmlFor={`${formID}-value`}>
            <span className="abi-input-heading">
              <span>{t("contracts.functions.nativeValue")}</span>
              <small>uint256 · wei</small>
            </span>
            <Input
              disabled={pending}
              id={`${formID}-value`}
              inputMode="numeric"
              maxLength={78}
              onChange={(event) => setValue(event.target.value)}
              pattern="[0-9]*"
              value={value}
            />
          </Label>
        ) : null}
        <div className="abi-function-actions">
          <FunctionSubmit
            pending={pending}
            write={write}
            highRisk={highRisk}
            actionDisabledReason={actionDisabledReason}
          />
          <Button
            variant="outline"
            aria-label={calldataCopied ? t("common.copied") : t("contracts.functions.copyCalldata")}
            className="button secondary"
            disabled={copyingCalldata}
            onClick={() => void copyCalldata()}
            type="button"
          >
            {calldataCopied ? t("common.copied") : t("contracts.functions.copyCalldata")}
          </Button>
        </div>
      </form>
      {visibleError ? (
        visibleError.sticky || visibleError.inline ? (
          <p className="form-error" role="alert">
            {visibleError.message}
          </p>
        ) : (
          <Message type="error">{visibleError.message}</Message>
        )
      ) : null}
      {visibleResult?.kind === "write" ? (
        <output className="call-result" role="status">
          <span>{t("wallet.transactionHash")}</span>
          <Link params={{ hash: visibleResult.hash }} search={{ tab: "overview" }} to="/tx/$hash">
            <code>{visibleResult.hash}</code>
          </Link>
        </output>
      ) : null}
      {visibleResult?.kind === "read" ? (
        <output className="abi-output" role="status">
          <strong>{t("wallet.result")}</strong>
          {visibleResult.outputs.length === 0 ? (
            <span>{t("contracts.functions.noOutputs")}</span>
          ) : (
            visibleResult.outputs.map((output) => (
              <span key={output.index}>
                <small>
                  {output.name || `#${output.index}`} · {output.type}
                </small>
                <code>{output.display}</code>
              </span>
            ))
          )}
        </output>
      ) : null}
    </details>
  );
}

function useManagementConfirmation(context: string) {
  const [confirmation, setConfirmation] = useState<{
    description: string;
    context: string;
    finish: (approved: boolean) => void;
  }>();
  const activeContext = useRef<string | undefined>(context);
  useEffect(() => {
    activeContext.current = context;
    return () => {
      activeContext.current = undefined;
    };
  }, [context]);
  useEffect(() => {
    if (confirmation && confirmation.context !== context) setConfirmation(undefined);
    return () => confirmation?.finish(false);
  }, [context, confirmation]);
  return { activeContext, confirmation, setConfirmation };
}

function FunctionSubmit({
  pending,
  write,
  highRisk,
  actionDisabledReason,
}: {
  pending: boolean;
  write: boolean;
  highRisk: boolean;
  actionDisabledReason: string | undefined;
}) {
  const { t } = useTranslation();
  const formID = useId();
  const [actionHintVisible, setActionHintVisible] = useState(false);
  const actionTooltipRef = useRef<HTMLSpanElement | null>(null);
  useEffect(() => {
    if (!actionHintVisible || !actionDisabledReason) return;
    const dismissOnOutsidePointer = (event: PointerEvent) => {
      const target = event.target;
      if (!(target instanceof Node) || !actionTooltipRef.current?.contains(target)) {
        setActionHintVisible(false);
      }
    };
    document.addEventListener("pointerdown", dismissOnOutsidePointer);
    return () => document.removeEventListener("pointerdown", dismissOnOutsidePointer);
  }, [actionDisabledReason, actionHintVisible]);

  return (
    <span
      aria-describedby={
        actionDisabledReason && actionHintVisible ? `${formID}-action-hint` : undefined
      }
      className={`abi-action-tooltip${actionHintVisible ? " is-open" : ""}`}
      onBlur={(event) => {
        const relatedTarget = event.relatedTarget;
        if (!(relatedTarget instanceof Node) || !event.currentTarget.contains(relatedTarget)) {
          setActionHintVisible(false);
        }
      }}
      onFocus={() => setActionHintVisible(true)}
      onMouseEnter={() => setActionHintVisible(true)}
      onMouseLeave={() => setActionHintVisible(false)}
      ref={actionTooltipRef}
      tabIndex={actionDisabledReason ? 0 : undefined}
    >
      <Button
        variant={highRisk ? "destructive" : "default"}
        className={highRisk ? "button danger" : "button primary"}
        disabled={actionDisabledReason !== undefined || pending}
        type="submit"
      >
        {pending
          ? t("contracts.functions.pending")
          : !write
            ? t("actions.read")
            : t("actions.write")}
      </Button>
      {actionDisabledReason && actionHintVisible ? (
        <span className="abi-action-tooltip-text" id={`${formID}-action-hint`} role="tooltip">
          {actionDisabledReason}
        </span>
      ) : null}
    </span>
  );
}

function FunctionSummary({ entry }: { entry: AbiFunctionEntry }) {
  return (
    <summary>
      <code>{entry.signature}</code>
      <Badge variant="status" className="function-mutability border-0">
        {entry.fn.stateMutability}
      </Badge>
      <UIIcon icon={ChevronRight} className="native-disclosure-icon" />
    </summary>
  );
}

function targetForFunction(
  targets: readonly ContractInteractionTarget[],
  entry: AbiFunctionEntry,
  ambiguousSelectors: ReadonlySet<string> = new Set(),
): ContractInteractionTarget | undefined {
  const write = entry.fn.stateMutability !== "view" && entry.fn.stateMutability !== "pure";
  try {
    if (ambiguousSelectors.has(toFunctionSelector(entry.signature).toLowerCase())) {
      return undefined;
    }
  } catch {
    return undefined;
  }
  return targets.find((target) => isInteractionFunctionAllowed(target, entry.signature, write));
}

function ambiguousFunctionSelectors(functions: {
  read: readonly AbiFunctionEntry[];
  write: readonly AbiFunctionEntry[];
}): ReadonlySet<string> {
  const signatures = new Map<string, Set<string>>();
  for (const entry of [...functions.read, ...functions.write]) {
    try {
      const selector = toFunctionSelector(entry.signature).toLowerCase();
      const candidates = signatures.get(selector) ?? new Set<string>();
      candidates.add(entry.signature);
      signatures.set(selector, candidates);
    } catch {
      continue;
    }
  }
  return new Set(
    [...signatures.entries()]
      .filter(([, candidates]) => candidates.size > 1)
      .map(([selector]) => selector),
  );
}

interface EncodedFunctionCall {
  readonly args: readonly unknown[];
  readonly callValue?: Hex;
  readonly calldata: Hex;
}

function walletCall(target: ContractInteractionTarget, encoded: EncodedFunctionCall) {
  return {
    to: target.transactionTarget,
    data: encoded.calldata,
    ...(encoded.callValue === undefined ? {} : { value: encoded.callValue }),
  };
}

async function confirmManagement(
  management: ManagementTarget,
  entry: AbiFunctionEntry,
  encoded: EncodedFunctionCall,
  wallet: ReturnType<typeof useWallet>,
  account: string,
  expectedChainID: string,
  t: Translate,
  confirm?: (description: string) => Promise<boolean>,
): Promise<boolean> {
  if (
    management.kind === "transparent_proxy_admin" &&
    entry.signature === "upgradeAndCall(address,address,bytes)" &&
    String(encoded.args[0]).toLowerCase() !== management.proxyAddress.toLowerCase()
  )
    return false;
  if (!management.blockHash) return false;
  if (management.kind === "implementation_as_proxy") {
    // Authorization lives in the implementation. Simulate the exact calldata
    // as the active account against the bound proxy, including payable value.
    await wallet.readContract(
      { ...walletCall(management, encoded), blockHash: management.blockHash },
      expectedChainID,
    );
  } else {
    const owner = await wallet.readContract(
      {
        to: management.transactionTarget,
        data: toFunctionSelector("owner()"),
        blockHash: management.blockHash,
      },
      expectedChainID,
    );
    if (owner.toLowerCase() !== "0x" + account.slice(2).toLowerCase().padStart(64, "0"))
      return false;
  }
  if (!confirm) return true;
  return confirm(
    t("contracts.functions.confirmManagement", {
      signature: entry.signature,
      manager: management.transactionTarget,
      proxy: management.kind === "contract" ? "—" : management.proxyAddress,
      owner: account,
      args: encoded.args.map(String).join(", "),
      value: encoded.callValue ?? "0x0",
      count:
        management.kind === "implementation_as_proxy" ||
        (management.kind === "transparent_proxy_admin" && entry.fn.name === "upgradeAndCall")
          ? "1"
          : management.kind === "contract"
            ? "—"
            : (management.affectedProxyCount ?? "—"),
    }),
  );
}

function encodeFunctionCall(
  entry: AbiFunctionEntry,
  tree: readonly AbiInputNode[],
  value: string,
): EncodedFunctionCall {
  const args = parseAbiArguments(entry.fn.inputs, tree);
  const callValue = entry.payable ? parseNativeValue(value) : undefined;
  const calldata = encodeFunctionData({
    abi: entry.abi,
    functionName: entry.fn.name,
    args,
  });
  return { args, callValue, calldata };
}

function parseNativeValue(value: string): Hex | undefined {
  if (value === "") return undefined;
  if (!/^(?:0|[1-9][0-9]{0,77})$/u.test(value)) {
    throw new AbiFormError("INVALID_ABI_VALUE", "$value");
  }
  const parsed = BigInt(value);
  if (parsed >= 1n << 256n) {
    throw new AbiFormError("INVALID_ABI_VALUE", "$value");
  }
  return toHex(parsed);
}

function interactionContext(
  target: ContractInteractionTarget,
  chainID: string | undefined,
  wallet: { uuid: string; account: string; chainID: string; revision: number } | undefined,
): string {
  return JSON.stringify([
    target.kind,
    target.transactionTarget,
    interactionBindingContext(target),
    chainID ?? "",
    wallet?.uuid ?? "",
    wallet?.account ?? "",
    wallet?.chainID ?? "",
    wallet?.revision ?? 0,
  ]);
}

function interactionBindingContext(target: ContractInteractionTarget): readonly string[] | string {
  if (!target.requiresFreshBinding)
    return [target.abiCodeHash ?? "", target.deployment ?? "", target.interactionId ?? ""];
  if (target.kind === "delegated_eoa") {
    return [
      target.delegationChainID,
      target.delegationBlockNumber,
      target.delegationBlockHash,
      target.abiAddress,
      target.abiCodeHash ?? "",
    ];
  }
  if (target.kind === "diamond_facet") {
    return [
      target.proxyChainID,
      target.proxyAddress,
      target.abiAddress,
      target.abiCodeHash ?? "",
      ...target.facetSelectors,
    ];
  }
  return [
    target.bindingId ?? "",
    target.proxyCodeHash,
    target.abiAddress,
    target.abiCodeHash ?? "",
    target.abiArtifactResolution ?? "",
    target.beaconAddress ?? "",
    target.beaconCodeHash ?? "",
    target.cwiaSchemaSHA256 ?? "",
  ];
}

function isOwnershipRiskFunction(signature: string): boolean {
  return /^(?:transferOwnership\(|renounceOwnership\()/u.test(signature);
}

function decodeWalletRevert(abi: Abi, error: unknown) {
  return error instanceof WalletBoundaryError ? decodeRevert(abi, error.revertData) : undefined;
}

function bindingChanged(error: unknown): boolean {
  return (
    error instanceof InteractionFenceError &&
    ["BINDING_CHANGED", "TARGET_CHANGED", "FRESH_PROXY_REQUIRED"].includes(error.code)
  );
}

function interactionErrorMessage(error: unknown, t: Translate): string {
  if (error instanceof WalletBoundaryError) {
    return t(walletErrorTranslationKey(error.code));
  }
  if (error instanceof InteractionFenceError) {
    if (bindingChanged(error)) return t("contracts.functions.bindingChanged");
    if (error.code === "FRESH_PROXY_UNAVAILABLE") {
      return t("contracts.functions.proxyTemporarilyUnavailable");
    }
    if (["CHAIN_CHANGED"].includes(error.code)) return t("wallet.errors.chainMismatch");
    if (["ACCOUNT_CHANGED"].includes(error.code)) return t("wallet.errors.accountChanged");
    if (["PROVIDER_CHANGED", "PROVIDER_REVISION_CHANGED"].includes(error.code)) {
      return t("wallet.errors.sessionChanged");
    }
  }
  if (error instanceof AbiFormError) {
    return t("contracts.functions.invalidInput", { path: error.path });
  }
  return t("wallet.errors.requestFailed");
}
