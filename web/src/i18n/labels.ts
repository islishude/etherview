import type { useTranslation } from "react-i18next";
import type { SearchResult, VerificationJob } from "@/api/types";

export type Translate = ReturnType<typeof useTranslation>["t"];

export function transactionTypeLabel(value: string | undefined, t: Translate): string {
  if (!value) return "—";
  const normalized = value.trim().toLowerCase();
  const parsed = normalized.startsWith("0x")
    ? Number.parseInt(normalized.slice(2), 16)
    : Number.parseInt(normalized, 10);
  if (!Number.isNaN(parsed)) {
    switch (String(parsed)) {
      case "0":
        return t("transactionType.legacy");
      case "1":
        return t("transactionType.accessList");
      case "2":
        return t("transactionType.dynamicFee");
      case "3":
        return t("transactionType.blob");
      case "4":
        return t("transactionType.eip7702");
    }
  }
  return value;
}

export function accountTypeLabel(value: string, t: Translate): string {
  switch (value) {
    case "eoa":
      return t("accountType.eoa");
    case "contract":
      return t("accountType.contract");
    case "delegated_eoa":
      return t("accountType.delegatedEoa");
    case "unknown":
      return t("accountType.unknown");
    default:
      return t("accountType.unknown");
  }
}

export function stageLabel(value: string, t: Translate): string {
  switch (value) {
    case "core":
      return t("stage.core");
    case "token":
      return t("stage.token");
    case "stats":
    case "statistics":
      return t("stage.stats");
    case "trace":
      return t("stage.trace");
    case "metadata":
      return t("stage.metadata");
    case "state":
      return t("stage.state");
    case "user_operations":
      return t("feature.userOperations");
    default:
      return value;
  }
}

export function stageStateLabel(value: string, t: Translate): string {
  switch (value) {
    case "complete":
      return t("stageState.complete");
    case "pending":
      return t("stageState.pending");
    case "unavailable":
      return t("stageState.unavailable");
    case "failed":
      return t("stageState.failed");
    default:
      return value;
  }
}

export function tokenStandardLabel(value: string, t: Translate): string {
  switch (value) {
    case "erc20":
      return t("tokenStandard.erc20");
    case "erc721":
      return t("tokenStandard.erc721");
    case "erc1155":
      return t("tokenStandard.erc1155");
    default:
      return t("tokenStandard.unknown");
  }
}

export function confidenceLabel(value: string, t: Translate): string {
  switch (value) {
    case "verified":
      return t("confidence.verified");
    case "high":
      return t("confidence.high");
    case "inferred":
      return t("confidence.inferred");
    case "guess":
      return t("confidence.guess");
    case "rpc_exact":
      return t("confidence.rpcExact");
    default:
      return value;
  }
}

export function tokenEventKindLabel(value: string, t: Translate): string {
  switch (value) {
    case "transfer":
      return t("tokenEvent.transfer");
    case "mint":
      return t("tokenEvent.mint");
    case "burn":
      return t("tokenEvent.burn");
    case "approval":
      return t("tokenEvent.approval");
    case "approval_for_all":
      return t("tokenEvent.approvalForAll");
    default:
      return value;
  }
}

export function featureLabel(value: string, t: Translate): string {
  switch (value) {
    case "consensus":
      return t("feature.consensus");
    case "blobs":
      return t("feature.blobs");
    case "state_diff":
      return t("feature.stateDiff");
    case "x402_topups":
      return t("feature.topups");
    case "api_billing":
      return t("feature.billing");
    case "user_auth":
      return t("feature.login");
    case "user_api_keys":
      return t("feature.apiKeys");
    case "ens":
      return "ENS";
    case "ethereum_mainnet_token_icons":
      return t("feature.tokenIcons");
    case "trace":
      return t("feature.trace");
    case "mempool":
      return t("feature.mempool");
    case "historical_state":
      return t("feature.historicalState");
    case "verification":
      return t("feature.verification");
    case "sourcify":
      return t("feature.sourcify");
    case "nft_metadata":
      return t("feature.nftMetadata");
    case "pricing":
      return t("feature.pricing");
    case "user_operations":
      return t("feature.userOperations");
    default:
      return value;
  }
}

export function verificationJobStatusLabel(value: VerificationJob["status"], t: Translate): string {
  switch (value) {
    case "queued":
      return t("verificationStatus.queued");
    case "running":
      return t("verificationStatus.running");
    case "succeeded":
      return t("verificationStatus.succeeded");
    case "failed":
      return t("verificationStatus.failed");
    case "cancelled":
      return t("verificationStatus.cancelled");
  }
}

export function verificationMatchLabel(value: string | undefined, t: Translate): string {
  switch (value) {
    case "full":
      return t("verificationMatch.full");
    case "partial":
      return t("verificationMatch.partial");
    default:
      return "—";
  }
}

export function verificationLanguageLabel(value: string, t: Translate): string {
  switch (value) {
    case "solidity":
      return t("verificationLanguage.solidity");
    case "yul":
      return t("verificationLanguage.yul");
    case "geas":
      return t("verificationLanguage.geas");
    case "vyper":
      return t("verificationLanguage.vyper");
    default:
      return value;
  }
}

export function searchKindLabel(value: SearchResult["kind"], t: Translate): string {
  switch (value) {
    case "name":
      return t("names.name");
    case "block":
      return t("searchKind.block");
    case "transaction":
      return t("searchKind.transaction");
    case "user_operation":
      return t("searchKind.user_operation");
    case "address":
      return t("searchKind.address");
    case "contract":
      return t("searchKind.contract");
    case "token":
      return t("searchKind.token");
    case "nft":
      return t("searchKind.nft");
    case "label":
      return t("searchKind.label");
  }
}

export function yesNo(value: boolean, t: Translate): string {
  return value ? t("common.yes") : t("common.no");
}
