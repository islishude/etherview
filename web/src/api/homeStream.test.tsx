import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";

import { eventWatermark, observeEvent } from "./chainEvents";

import { parseHomeSnapshot, useHomeSnapshot } from "./homeStream";
import type { Completeness, HomeSnapshotResponse } from "./types";

const prefix = "f1c13d90-62df-4502-811a-a777f38bce24.";

function Probe() {
  const stream = useHomeSnapshot();
  if (stream.data) {
    return (
      <output>
        {stream.data.status.latest_block}:
        {stream.data.blocks.map((block) => block.number).join(",")}
      </output>
    );
  }
  if (stream.error) return <output>error</output>;
  return <output>pending</output>;
}

describe("home snapshot query", () => {
  afterEach(() => {
    vi.unstubAllGlobals();
  });

  it("fetches one same-origin atomic snapshot and replaces it after invalidation", async () => {
    const fetcher = vi
      .fn<typeof fetch>()
      .mockResolvedValueOnce(Response.json(snapshot("10", ["10", "9"])))
      .mockResolvedValueOnce(Response.json(snapshot("11", ["11"])));
    vi.stubGlobal("fetch", fetcher);
    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <QueryClientProvider client={queryClient}>
        <Probe />
      </QueryClientProvider>,
    );
    expect(screen.getByText("pending")).toBeVisible();
    expect(await screen.findByText("10:10,9")).toBeVisible();
    expect(String(fetcher.mock.calls[0]?.[0])).toBe("/api/v1/home?min_event_id=0");

    await act(async () => {
      await queryClient.invalidateQueries({ queryKey: ["home"] });
    });
    expect(await screen.findByText("11:11")).toBeVisible();
    expect(screen.queryByText(/10,9/)).not.toBeInTheDocument();
    expect(fetcher).toHaveBeenCalledTimes(2);
    expect(String(fetcher.mock.calls[1]?.[0])).toBe(`/api/v1/home?min_event_id=${prefix}10`);
    expect(eventWatermark(queryClient)).toBe(prefix + "11");
    expect(eventWatermark(new QueryClient())).toBe("0");
  });

  it("discards a late snapshot below the event watermark and retries with the new floor", async () => {
    let finishOld!: (response: Response) => void;
    const first = new Promise<Response>((resolve) => {
      finishOld = resolve;
    });
    const fetcher = vi
      .fn<typeof fetch>()
      .mockReturnValueOnce(first)
      .mockResolvedValueOnce(Response.json(snapshot("11", ["11"])));
    vi.stubGlobal("fetch", fetcher);
    const client = new QueryClient();
    render(
      <QueryClientProvider client={client}>
        <Probe />
      </QueryClientProvider>,
    );
    await waitFor(() => expect(fetcher).toHaveBeenCalledTimes(1));
    await act(async () => {
      observeEvent(client, prefix + "11");
      finishOld(Response.json(snapshot("10", ["10"])));
    });
    expect(screen.queryByText("10:10")).not.toBeInTheDocument();
    expect(await screen.findByText("11:11")).toBeVisible();
    expect(String(fetcher.mock.calls[1]?.[0])).toBe(`/api/v1/home?min_event_id=${prefix}11`);
  });

  it("restarts at zero when the restored dataset rejects a higher old floor", async () => {
    const client = new QueryClient();
    observeEvent(client, "8fa93fb8-639b-43ab-a737-d3d850d27b62.90");
    const fetcher = vi
      .fn<typeof fetch>()
      .mockResolvedValueOnce(
        Response.json(
          { error: { code: "invalid_event_id", message: "stale", request_id: "home" } },
          { status: 400 },
        ),
      )
      .mockResolvedValueOnce(Response.json(snapshot("1", ["1"])));
    vi.stubGlobal("fetch", fetcher);
    render(
      <QueryClientProvider client={client}>
        <Probe />
      </QueryClientProvider>,
    );
    expect(await screen.findByText("1:1")).toBeVisible();
    expect(String(fetcher.mock.calls[1]?.[0])).toBe("/api/v1/home?min_event_id=0");
    expect(eventWatermark(client)).toBe(prefix + "1");
  });

  it("shows an error when the snapshot is unavailable", async () => {
    vi.stubGlobal(
      "fetch",
      vi
        .fn<typeof fetch>()
        .mockResolvedValue(
          Response.json({ error: { code: "NOT_READY", message: "not ready" } }, { status: 503 }),
        ),
    );
    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <QueryClientProvider client={queryClient}>
        <Probe />
      </QueryClientProvider>,
    );
    expect(await screen.findByText("error")).toBeVisible();
  });

  it("rejects oversized, unknown, partial, and overlong payloads", () => {
    const valid = snapshot("10", ["10"]);
    expect(parseHomeSnapshot(JSON.stringify(valid)).data.blocks).toHaveLength(1);
    expect(() => parseHomeSnapshot(JSON.stringify({ ...valid, unknown: true }))).toThrow();
    expect(() =>
      parseHomeSnapshot(
        JSON.stringify({
          ...valid,
          data: { ...valid.data, blocks: Array.from({ length: 7 }, () => valid.data.blocks[0]) },
        }),
      ),
    ).toThrow();
    expect(() =>
      parseHomeSnapshot(
        JSON.stringify({
          ...valid,
          data: { ...valid.data, transactions: [{ hash: `0x${"01".repeat(32)}` }] },
        }),
      ),
    ).toThrow();
    expect(() => parseHomeSnapshot(" ".repeat(2 * 1024 * 1024 + 1))).toThrow();
  });

  it.each(["0", "18446744073709551615"])("preserves block slot %s in home snapshots", (slot) => {
    const valid = snapshot("10", ["10"]);
    const raw = {
      ...valid,
      data: { ...valid.data, blocks: [{ ...valid.data.blocks[0], slot_number: slot }] },
    };
    expect(parseHomeSnapshot(JSON.stringify(raw)).data.blocks[0]?.slot_number).toBe(slot);
    for (const invalid of [0, null, "0x1", "-1", "01"]) {
      expect(() =>
        parseHomeSnapshot(
          JSON.stringify({
            ...raw,
            data: { ...raw.data, blocks: [{ ...raw.data.blocks[0], slot_number: invalid }] },
          }),
        ),
      ).toThrow();
    }
  });

  it("accepts protocol block and typed-transaction fields", () => {
    const valid = snapshot("10", ["10"]);
    const completeness = valid.data.status.completeness;
    const parsed = parseHomeSnapshot(
      JSON.stringify({
        ...valid,
        data: {
          ...valid.data,
          blocks: [
            {
              ...valid.data.blocks[0],
              withdrawals: [
                {
                  index: "1",
                  validator_index: "2",
                  address: `0x${"11".repeat(20)}`,
                  amount: "3",
                },
              ],
            },
          ],
          transactions: [
            {
              hash: `0x${"22".repeat(32)}`,
              from: `0x${"33".repeat(20)}`,
              to: `0x${"44".repeat(20)}`,
              nonce: "1",
              value: "0",
              gas: "21000",
              base_fee_per_gas: "5",
              blob_base_fee_per_gas: "6",
              max_fee_per_blob_gas: "7",
              access_list: [
                {
                  address: `0x${"55".repeat(20)}`,
                  storage_keys: [`0x${"66".repeat(32)}`],
                },
              ],
              blob_versioned_hashes: [`0x${"77".repeat(32)}`],
              input: "0x",
              canonical: true,
              finality: "safe",
              completeness,
            },
          ],
        },
      }),
    );

    expect(parsed.data.blocks[0]?.withdrawals).toHaveLength(1);
    expect(parsed.data.transactions[0]?.access_list).toHaveLength(1);
    expect(parsed.data.transactions[0]?.base_fee_per_gas).toBe("5");
    expect(parsed.data.transactions[0]?.blob_base_fee_per_gas).toBe("6");
  });

  it("rejects malformed protocol fields", () => {
    const valid = snapshot("10", ["10"]);
    const status = valid.data.status;
    for (const invalid of [
      { ...status, native_balance: { ...status.native_balance, first_gap: 10 } },
      { ...status, completeness: { ...status.completeness, state_diff: "unknown" } },
    ]) {
      expect(() =>
        parseHomeSnapshot(JSON.stringify({ ...valid, data: { ...valid.data, status: invalid } })),
      ).toThrow();
    }
    expect(() =>
      parseHomeSnapshot(
        JSON.stringify({
          ...valid,
          data: {
            ...valid.data,
            blocks: [
              {
                ...valid.data.blocks[0],
                withdrawals: [
                  {
                    index: "1",
                    validator_index: "2",
                    address: `0x${"11".repeat(20)}`,
                    amount: "3",
                    unknown: true,
                  },
                ],
              },
            ],
          },
        }),
      ),
    ).toThrow();
  });
});

it("accepts consensus snapshots and exact slot sources without relaxing unknown fields", () => {
  const raw = snapshot("10", ["10"]);
  const consensus = {
    state: "complete",
    blob_state: "pending",
    stale: false,
    blobs_enabled: true,
    slot: "9007199254740993",
    epoch: "281474976710656",
    root: `0x${"11".repeat(32)}`,
    justified: { epoch: "1", root: `0x${"11".repeat(32)}` },
    execution_optimistic: false,
  };
  const payload = {
    ...raw,
    data: {
      ...raw.data,
      status: { ...raw.data.status, consensus },
      blocks: raw.data.blocks.map((block) => ({
        ...block,
        slot_number: "9007199254740993",
        slot_number_source: "consensus",
      })),
    },
  };
  const result = parseHomeSnapshot(JSON.stringify(payload));
  expect(result.data.status.consensus?.slot).toBe("9007199254740993");
  expect(result.data.blocks[0]?.slot_number_source).toBe("consensus");
  expect(() =>
    parseHomeSnapshot(
      JSON.stringify({
        ...payload,
        data: {
          ...payload.data,
          status: { ...payload.data.status, consensus: { ...consensus, endpoint: "secret" } },
        },
      }),
    ),
  ).toThrow();
  expect(() =>
    parseHomeSnapshot(
      JSON.stringify({
        ...payload,
        data: {
          ...payload.data,
          status: { ...payload.data.status, consensus: { ...consensus, slot: 9007199254740992 } },
        },
      }),
    ),
  ).toThrow();
});

function snapshot(latest: string, blockNumbers: string[]): HomeSnapshotResponse {
  const completeness: Completeness = {
    core: "complete",
    trace: "unavailable",
    metadata: "pending",
    state: "complete",
    state_diff: "pending",
    user_operations: "unavailable",
  };
  return {
    event_id: prefix + latest,
    data: {
      status: {
        chain_id: "1",
        core_ready: true,
        coverage_start: "0",
        observed_at: "2026-01-02T04:05:06Z",
        latest_block: latest,
        indexed_block: latest,
        backfill_complete: true,
        lag: "0",
        native_balance: {
          genesis_complete: true,
          indexed_through: latest,
          highest_indexed_block: latest,
          coverage_complete: true,
          first_gap: null,
          gap_ranges: "0",
        },
        completeness,
      },
      blocks: blockNumbers.map((number) => ({
        hash: `0x${number.padStart(64, "0")}`,
        number,
        parent_hash: `0x${"00".repeat(32)}`,
        timestamp: "2026-01-01T00:00:00Z",
        transaction_count: 0,
        canonical: true,
        finality: "latest",
        completeness,
      })),
      transactions: [],
    },
    meta: {
      request_id: "home-test",
      chain_id: "1",
      coverage_start: "0",
      coverage_end: latest,
    },
  };
}
