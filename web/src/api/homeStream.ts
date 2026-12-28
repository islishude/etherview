import * as sdk from "./heyapi/sdk.gen";
import {
  eventWatermark,
  forgetEventFloor,
  meetsEventFloor,
  observeEvent,
  statusQueryMeta,
  validEventID,
} from "./chainEvents";
import { useQuery, useQueryClient } from "@tanstack/react-query";

import { ApiError, apiClient, requireEnvelope } from "./client";
import type { BlockSummary, ChainStatus, HomeSnapshotResponse, TransactionSummary } from "./types";

const MAX_HOME_SNAPSHOT_BYTES = 2 * 1024 * 1024;
const quantityPattern = /^(0|[1-9][0-9]*)$/;
const hashPattern = /^0x[0-9a-fA-F]{64}$/;
const addressPattern = /^0x[0-9a-fA-F]{40}$/;
const inputPattern = /^0x[0-9a-fA-F]*$/;
const dateTimePattern = /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d{1,9})?(?:Z|[+-]\d{2}:\d{2})$/;
const stageStates = new Set(["complete", "pending", "unavailable", "failed"]);
const finalityStates = new Set(["pending", "latest", "safe", "finalized", "orphan"]);
const transactionStates = new Set(["pending", "success", "failed", "unknown"]);

export interface HomeStreamSnapshot {
  status: ChainStatus & {
    coverage_start?: string;
    coverage_end?: string;
  };
  blocks: BlockSummary[];
  transactions: TransactionSummary[];
}

export interface HomeStreamState {
  data?: HomeStreamSnapshot;
  error?: Error;
  isPending: boolean;
}

export function useHomeSnapshot(): HomeStreamState {
  const queryClient = useQueryClient();
  const query = useQuery({
    queryKey: ["home"],
    meta: { ...statusQueryMeta, refreshPolicy: "live" },
    queryFn: async ({ signal }) => {
      const floor = eventWatermark(queryClient);
      const result = await sdk.getHomeSnapshot({
        client: apiClient,
        query: { min_event_id: floor },
        signal,
      });
      signal.throwIfAborted();
      if (
        floor !== "0" &&
        result.response?.status === 400 &&
        result.error?.error?.code === "invalid_event_id"
      ) {
        forgetEventFloor(queryClient, floor);
        throw new ApiError(503, undefined, {
          code: "home_snapshot_unavailable",
          message: "Home snapshot dataset changed",
        });
      }
      const response = validateHomeSnapshot(requireEnvelope(result));
      if (!meetsEventFloor(response.event_id, eventWatermark(queryClient))) {
        throw new ApiError(503, undefined, {
          code: "home_snapshot_unavailable",
          message: "Home snapshot is behind its event",
        });
      }
      observeEvent(queryClient, response.event_id);
      return {
        status: {
          ...response.data.status,
          coverage_start: response.meta.coverage_start,
          coverage_end: response.meta.coverage_end,
        },
        blocks: response.data.blocks,
        transactions: response.data.transactions,
      };
    },
    retry: (attempt, error) =>
      attempt < 3 &&
      error instanceof ApiError &&
      error.status === 503 &&
      error.code === "home_snapshot_unavailable",
    retryDelay: (attempt) => Math.min(250 * 2 ** attempt, 2_000),
    staleTime: Number.POSITIVE_INFINITY,
  });
  return {
    data: query.data,
    error: query.error ?? undefined,
    isPending: query.isPending,
  };
}

export function validateHomeSnapshot(parsed: unknown): HomeSnapshotResponse {
  // The SDK already decoded the response. The budget applies to its compact JSON.
  const encoded = JSON.stringify(parsed);
  if (
    encoded === undefined ||
    new TextEncoder().encode(encoded).byteLength > MAX_HOME_SNAPSHOT_BYTES
  ) {
    throw new Error("Home snapshot exceeds its size limit");
  }
  const response = objectWithKeys(
    parsed,
    ["data", "meta", "event_id"],
    ["data", "meta", "event_id"],
  );
  if (typeof response.event_id !== "string" || !validEventID(response.event_id))
    throw new Error("Invalid home event ID");
  const data = objectWithKeys(
    response.data,
    ["status", "blocks", "transactions"],
    ["status", "blocks", "transactions"],
  );
  validateStatus(data.status);
  validateArray(data.blocks, 6, validateBlock, "blocks");
  validateArray(data.transactions, 6, validateTransaction, "transactions");
  validateMeta(response.meta);
  const typed = parsed as HomeSnapshotResponse;
  if (typed.data.status.chain_id !== typed.meta.chain_id) {
    throw new Error("Home snapshot chain identity differs");
  }
  if (
    typed.data.status.coverage_start !== undefined &&
    typed.data.status.coverage_start !== typed.meta.coverage_start
  )
    throw new Error("Home snapshot coverage differs");
  return typed;
}

function validateStatus(value: unknown): void {
  const record = objectWithKeys(
    value,
    [
      "chain_id",
      "core_ready",
      "latest_block",
      "indexed_block",
      "highest_covered_block",
      "observed_at",
      "coverage_start",
      "consensus",
      "backfill_complete",
      "safe_block",
      "finalized_block",
      "lag",
      "completeness",
      "native_balance",
    ],
    [
      "chain_id",
      "core_ready",
      "latest_block",
      "indexed_block",
      "backfill_complete",
      "lag",
      "completeness",
      "native_balance",
    ],
  );
  quantity(record.chain_id, "status.chain_id");
  boolean(record.core_ready, "status.core_ready");
  quantity(record.latest_block, "status.latest_block");
  quantity(record.indexed_block, "status.indexed_block");
  optional(record, "highest_covered_block", quantity);
  optional(record, "observed_at", timestamp);
  optional(record, "coverage_start", quantity);
  boolean(record.backfill_complete, "status.backfill_complete");
  optional(record, "safe_block", quantity);
  optional(record, "finalized_block", quantity);
  quantity(record.lag, "status.lag");
  validateCompleteness(record.completeness);
  validateNativeBalance(record.native_balance);
  optional(record, "consensus", validateConsensusOverview);
}

function validateNativeBalance(value: unknown): void {
  const heights = ["indexed_through", "highest_indexed_block", "first_gap"];
  const fields = ["genesis_complete", "coverage_complete", "gap_ranges", ...heights];
  const record = objectWithKeys(value, fields, fields);
  boolean(record.genesis_complete, "native_balance.genesis_complete");
  boolean(record.coverage_complete, "native_balance.coverage_complete");
  quantity(record.gap_ranges, "native_balance.gap_ranges");
  for (const key of heights) {
    if (record[key] !== null) quantity(record[key], `native_balance.${key}`);
  }
}

function validateConsensusOverview(value: unknown): void {
  const record = objectWithKeys(
    value,
    [
      "state",
      "code",
      "slot",
      "epoch",
      "root",
      "justified",
      "finalized",
      "syncing",
      "execution_optimistic",
      "observed_at",
      "stale_at",
      "stale",
      "blobs_enabled",
      "blob_state",
      "blob_code",
    ],
    ["state", "stale", "blobs_enabled", "blob_state"],
  );
  const states = new Set([
    "disabled",
    "pending",
    "complete",
    "not_applicable",
    "unavailable",
    "failed",
  ]);
  enumeration(record.state, states, "consensus.state");
  enumeration(record.blob_state, states, "consensus.blob_state");
  boolean(record.stale, "consensus.stale");
  boolean(record.blobs_enabled, "consensus.blobs_enabled");
  for (const key of ["slot", "epoch"]) optional(record, key, quantity);
  for (const key of ["code", "blob_code"])
    optional(record, key, (v, label) => stringPattern(v, /^[a-z0-9_]{1,64}$/, label));
  optional(record, "root", hash);
  optional(record, "observed_at", timestamp);
  optional(record, "stale_at", timestamp);
  for (const key of ["syncing", "execution_optimistic"]) optional(record, key, boolean);
  for (const key of ["justified", "finalized"])
    optional(record, key, (v) => {
      const checkpoint = objectWithKeys(v, ["epoch", "root"], ["epoch", "root"]);
      quantity(checkpoint.epoch, "checkpoint.epoch");
      hash(checkpoint.root, "checkpoint.root");
    });
}

function validateBlock(value: unknown): void {
  const record = objectWithKeys(
    value,
    [
      "hash",
      "number",
      "parent_hash",
      "timestamp",
      "miner",
      "transaction_count",
      "gas_used",
      "gas_limit",
      "base_fee_per_gas",
      "slot_number",
      "slot_number_source",
      "block_access_list_hash",
      "withdrawals",
      "canonical",
      "finality",
      "completeness",
    ],
    [
      "hash",
      "number",
      "parent_hash",
      "timestamp",
      "transaction_count",
      "canonical",
      "finality",
      "completeness",
    ],
  );
  hash(record.hash, "block.hash");
  quantity(record.number, "block.number");
  hash(record.parent_hash, "block.parent_hash");
  timestamp(record.timestamp, "block.timestamp");
  optional(record, "miner", address);
  nonNegativeInteger(record.transaction_count, "block.transaction_count");
  optional(record, "gas_used", quantity);
  optional(record, "gas_limit", quantity);
  optional(record, "base_fee_per_gas", quantity);
  optional(record, "slot_number", quantity);
  if (record.slot_number_source !== undefined)
    enumeration(
      record.slot_number_source,
      new Set(["consensus", "execution"]),
      "block.slot_number_source",
    );
  optional(record, "block_access_list_hash", hash);
  optional(record, "withdrawals", validateWithdrawals);
  boolean(record.canonical, "block.canonical");
  enumeration(record.finality, finalityStates, "block.finality");
  validateCompleteness(record.completeness);
}

function validateTransaction(value: unknown): void {
  const record = objectWithKeys(
    value,
    [
      "hash",
      "block_timestamp",
      "confirmations",
      "block_hash",
      "block_number",
      "transaction_index",
      "from",
      "to",
      "contract_address",
      "nonce",
      "value",
      "gas",
      "gas_used",
      "base_fee_per_gas",
      "blob_base_fee_per_gas",
      "effective_gas_price",
      "tx_fee_wei",
      "gas_price",
      "max_fee_per_gas",
      "max_priority_fee_per_gas",
      "max_fee_per_blob_gas",
      "access_list",
      "blob_versioned_hashes",
      "burned_wei",
      "type",
      "input",
      "status",
      "canonical",
      "finality",
      "completeness",
    ],
    ["hash", "from", "nonce", "value", "gas", "input", "canonical", "finality", "completeness"],
  );
  hash(record.hash, "transaction.hash");
  optional(record, "block_timestamp", timestamp);
  optional(record, "confirmations", quantity);
  optional(record, "block_hash", hash);
  optional(record, "block_number", quantity);
  optional(record, "transaction_index", nonNegativeInteger);
  address(record.from, "transaction.from");
  if (record.to !== undefined && record.to !== null) {
    address(record.to, "transaction.to");
  }
  optional(record, "contract_address", address);
  quantity(record.nonce, "transaction.nonce");
  quantity(record.value, "transaction.value");
  quantity(record.gas, "transaction.gas");
  for (const key of [
    "gas_used",
    "base_fee_per_gas",
    "blob_base_fee_per_gas",
    "effective_gas_price",
    "tx_fee_wei",
    "gas_price",
    "max_fee_per_gas",
    "max_priority_fee_per_gas",
    "max_fee_per_blob_gas",
    "burned_wei",
  ] as const) {
    optional(record, key, quantity);
  }
  optional(record, "access_list", validateAccessList);
  optional(record, "blob_versioned_hashes", validateHashes);
  optional(record, "type", stringValue);
  stringPattern(record.input, inputPattern, "transaction.input");
  if (record.status !== undefined) {
    enumeration(record.status, transactionStates, "transaction.status");
  }
  boolean(record.canonical, "transaction.canonical");
  enumeration(record.finality, finalityStates, "transaction.finality");
  validateCompleteness(record.completeness);
}

function validateWithdrawals(value: unknown, label: string): void {
  validateList(
    value,
    (item) => {
      const record = objectWithKeys(
        item,
        ["index", "validator_index", "address", "amount"],
        ["index", "validator_index", "address", "amount"],
      );
      quantity(record.index, `${label}.index`);
      quantity(record.validator_index, `${label}.validator_index`);
      address(record.address, `${label}.address`);
      quantity(record.amount, `${label}.amount`);
    },
    label,
  );
}

function validateAccessList(value: unknown, label: string): void {
  validateList(
    value,
    (item) => {
      const record = objectWithKeys(item, ["address", "storage_keys"], ["address", "storage_keys"]);
      address(record.address, `${label}.address`);
      validateHashes(record.storage_keys, `${label}.storage_keys`);
    },
    label,
  );
}

function validateHashes(value: unknown, label: string): void {
  validateList(value, (item) => hash(item, label), label);
}

function validateCompleteness(value: unknown): void {
  const required = ["core", "trace", "metadata", "state", "user_operations"];
  const record = objectWithKeys(value, [...required, "state_diff"], required);
  for (const key of Object.keys(record)) {
    enumeration(record[key], stageStates, `completeness.${key}`);
  }
}

function validateMeta(value: unknown): void {
  const record = objectWithKeys(
    value,
    ["request_id", "chain_id", "coverage_start", "coverage_end"],
    ["request_id", "chain_id", "coverage_start", "coverage_end"],
  );
  stringValue(record.request_id, "meta.request_id");
  quantity(record.chain_id, "meta.chain_id");
  quantity(record.coverage_start, "meta.coverage_start");
  quantity(record.coverage_end, "meta.coverage_end");
}

function validateArray(
  value: unknown,
  maximum: number,
  validate: (item: unknown) => void,
  label: string,
): void {
  if (!Array.isArray(value) || value.length > maximum) {
    throw new Error(`Invalid ${label}`);
  }
  value.forEach(validate);
}

function validateList(value: unknown, validate: (item: unknown) => void, label: string): void {
  if (!Array.isArray(value)) {
    throw new Error(`Invalid ${label}`);
  }
  value.forEach(validate);
}

function objectWithKeys(
  value: unknown,
  allowed: readonly string[],
  required: readonly string[],
): Record<string, unknown> {
  if (typeof value !== "object" || value === null || Array.isArray(value)) {
    throw new Error("Expected object");
  }
  const record = value as Record<string, unknown>;
  for (const key of Object.keys(record)) {
    if (!allowed.includes(key)) throw new Error("Object shape is invalid");
    // Normalize numbers on the freshly decoded envelope as JSON serialization did.
    const field = record[key];
    if (typeof field === "number") {
      if (!Number.isFinite(field)) record[key] = null;
      else if (Object.is(field, -0)) record[key] = 0;
    }
  }
  if (required.some((key) => !Object.hasOwn(record, key))) {
    throw new Error("Object shape is invalid");
  }
  return record;
}

function optional(
  record: Record<string, unknown>,
  key: string,
  validate: (value: unknown, label: string) => void,
): void {
  if (record[key] !== undefined) {
    validate(record[key], key);
  }
}

function quantity(value: unknown, label: string): void {
  stringPattern(value, quantityPattern, label);
}

function hash(value: unknown, label: string): void {
  stringPattern(value, hashPattern, label);
}

function address(value: unknown, label: string): void {
  stringPattern(value, addressPattern, label);
}

function timestamp(value: unknown, label: string): void {
  stringValue(value, label);
  if (!dateTimePattern.test(value as string) || Number.isNaN(Date.parse(value as string))) {
    throw new Error(`Invalid ${label}`);
  }
}

function stringValue(value: unknown, label: string): void {
  if (typeof value !== "string") {
    throw new Error(`Invalid ${label}`);
  }
}

function stringPattern(value: unknown, pattern: RegExp, label: string): void {
  if (typeof value !== "string" || !pattern.test(value)) {
    throw new Error(`Invalid ${label}`);
  }
}

function boolean(value: unknown, label: string): void {
  if (typeof value !== "boolean") {
    throw new Error(`Invalid ${label}`);
  }
}

function nonNegativeInteger(value: unknown, label: string): void {
  if (typeof value !== "number" || !Number.isSafeInteger(value) || value < 0) {
    throw new Error(`Invalid ${label}`);
  }
}

function enumeration(value: unknown, allowed: Set<string>, label: string): void {
  if (typeof value !== "string" || !allowed.has(value)) {
    throw new Error(`Invalid ${label}`);
  }
}
