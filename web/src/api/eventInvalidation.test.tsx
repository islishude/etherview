import { queryWithdrawn } from "./browsingState";
import { subscribeNames } from "@/ens/nameEvents";
import {
  chainQueryMeta,
  statusQueryMeta,
  userOperationQueryMeta,
  eventWatermark,
} from "./chainEvents";
import { QueryClient, QueryClientProvider, useQuery } from "@tanstack/react-query";
import { act, render, renderHook } from "@testing-library/react";
import type { ReactNode } from "react";
import { useCursorHistory } from "./pagination";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import { ChainEventInvalidation, shouldInvalidateFromChainEvent } from "./eventInvalidation";

class FakeEventSource {
  static instances: FakeEventSource[] = [];

  static CLOSED = 2;
  readyState = 0;
  onerror?: () => void;
  onopen?: () => void;
  closed = false;
  private readonly listeners = new Map<string, Set<EventListener>>();

  constructor(readonly url: string | URL) {
    FakeEventSource.instances.push(this);
  }

  addEventListener(type: string, listener: EventListenerOrEventListenerObject | null) {
    if (typeof listener !== "function") return;
    const listeners = this.listeners.get(type) ?? new Set<EventListener>();
    listeners.add(listener);
    this.listeners.set(type, listeners);
  }

  removeEventListener(type: string, listener: EventListenerOrEventListenerObject | null) {
    if (typeof listener === "function") this.listeners.get(type)?.delete(listener);
  }

  close() {
    this.closed = true;
  }

  emit(type: "head" | "reorg" | "status" | "names", lastEventId = "1", data = "{}") {
    for (const listener of this.listeners.get(type) ?? [])
      listener(
        new MessageEvent(type, {
          lastEventId: "f1c13d90-62df-4502-811a-a777f38bce24." + lastEventId,
          data,
        }),
      );
  }
}

describe("durable chain event invalidation", () => {
  beforeEach(() => {
    vi.useFakeTimers();
    FakeEventSource.instances = [];
    vi.stubGlobal("EventSource", FakeEventSource as unknown as typeof EventSource);
  });

  afterEach(() => {
    vi.unstubAllGlobals();
    vi.useRealTimers();
  });

  it("uses one same-origin event source and coalesces a runtime-event burst", async () => {
    const queryClient = new QueryClient();
    const invalidate = vi.spyOn(queryClient, "invalidateQueries").mockResolvedValue();
    const view = render(
      <QueryClientProvider client={queryClient}>
        <ChainEventInvalidation />
      </QueryClientProvider>,
    );
    expect(FakeEventSource.instances).toHaveLength(1);
    const source = FakeEventSource.instances[0]!;
    expect(String(source.url)).toBe("/api/v1/events");

    await act(async () => {
      source.emit("status");
      source.emit("head");
      await vi.advanceTimersByTimeAsync(250);
    });
    expect(invalidate).toHaveBeenCalledTimes(1);
    view.unmount();
    expect(source.closed).toBe(true);
  });

  it("batches replay events delivered in separate tasks and cancels pending batches", async () => {
    const client = new QueryClient();
    const invalidate = vi.spyOn(client, "invalidateQueries").mockResolvedValue();
    const view = render(
      <QueryClientProvider client={client}>
        <ChainEventInvalidation />
      </QueryClientProvider>,
    );
    const source = FakeEventSource.instances[0]!;
    await act(async () => {
      for (let n = 0; n < 20; n++) {
        source.emit(
          "status",
          String(n + 1),
          '{"reason":"browsing_publication","block_number":"50"}',
        );
        await vi.advanceTimersByTimeAsync(5);
      }
    });
    expect(invalidate).not.toHaveBeenCalled();
    await act(async () => {
      await vi.advanceTimersByTimeAsync(150);
    });
    expect(invalidate).toHaveBeenCalledTimes(1);
    await act(async () => {
      source.emit("head", "21");
      await vi.advanceTimersByTimeAsync(250);
    });
    expect(invalidate).toHaveBeenCalledTimes(2);
    source.emit("head", "22");
    view.unmount();
    await vi.advanceTimersByTimeAsync(1000);
    expect(invalidate).toHaveBeenCalledTimes(2);
  });

  it("reconnects closed streams with bounded backoff and cleans up timers", async () => {
    vi.useFakeTimers();
    const client = new QueryClient();
    const view = render(
      <QueryClientProvider client={client}>
        <ChainEventInvalidation />
      </QueryClientProvider>,
    );
    const first = FakeEventSource.instances[0]!;
    await act(async () => {
      first.onerror?.();
      await vi.advanceTimersByTimeAsync(1000);
    });
    expect(FakeEventSource.instances).toHaveLength(1);
    await act(async () => {
      first.readyState = 2;
      first.onerror?.();
      await vi.advanceTimersByTimeAsync(999);
    });
    expect(first.closed).toBe(true);
    expect(FakeEventSource.instances).toHaveLength(1);
    await act(async () => {
      await vi.advanceTimersByTimeAsync(1);
    });
    const second = FakeEventSource.instances[1]!;
    await act(async () => {
      second.readyState = 2;
      second.onerror?.();
      await vi.advanceTimersByTimeAsync(1999);
    });
    expect(FakeEventSource.instances).toHaveLength(2);
    view.unmount();
    await vi.advanceTimersByTimeAsync(60_000);
    expect(FakeEventSource.instances).toHaveLength(2);
  });

  it("tracks lossless event versions per client and marks orphan user operation snapshots without refetching", async () => {
    const client = new QueryClient();
    const other = new QueryClient();
    client.setQueryDefaults(["user-operation"], { meta: userOperationQueryMeta });
    client.setQueryData(["user-operation", "hash"], { canonical: true });
    const view = render(
      <QueryClientProvider client={client}>
        <ChainEventInvalidation />
      </QueryClientProvider>,
    );
    await act(async () => {
      FakeEventSource.instances[0]!.emit("reorg", "9007199254740993");
      await vi.advanceTimersByTimeAsync(0);
    });
    expect(eventWatermark(client)).toBe("f1c13d90-62df-4502-811a-a777f38bce24.9007199254740993");
    expect(eventWatermark(other)).toBe("0");
    expect(client.getQueryData(["user-operation", "hash"])).toEqual({ canonical: true });
    expect(client.getQueryState(["user-operation", "hash"])?.isInvalidated).toBe(true);
    expect(shouldInvalidateFromChainEvent("head", userOperationQueryMeta)).toBe(true);
    view.unmount();
  });

  it("withdraws the cached home snapshot before a reorg or reconnect refresh", async () => {
    const client = new QueryClient();
    const view = render(
      <QueryClientProvider client={client}>
        <ChainEventInvalidation />
      </QueryClientProvider>,
    );
    const source = FakeEventSource.instances[0]!;
    source.onopen?.();
    client.setQueryData(["home"], "old branch");
    await act(async () => {
      source.emit("head", "8");
      source.emit("reorg", "9");
      await vi.advanceTimersByTimeAsync(0);
    });
    expect(client.getQueryData(["home"])).toBeUndefined();
    expect(eventWatermark(client)).toBe("f1c13d90-62df-4502-811a-a777f38bce24.9");
    client.setQueryData(["home"], "possibly outdated");
    await act(async () => {
      source.onopen?.();
      await vi.advanceTimersByTimeAsync(0);
    });
    expect(client.getQueryData(["home"])).toBeUndefined();
    view.unmount();
  });

  it("separates progress and publication refresh from invalidation, reorg and reconnect", async () => {
    const client = new QueryClient();
    const notices = vi.fn();
    const unsubscribe = subscribeNames(client, notices);
    const view = render(
      <QueryClientProvider client={client}>
        <ChainEventInvalidation />
      </QueryClientProvider>,
    );
    const source = FakeEventSource.instances[0]!;
    const emit = async (type: "names" | "status" | "reorg", data: string) => {
      await act(async () => {
        source.emit(type, "1", data);
        await vi.advanceTimersByTimeAsync(250);
      });
    };
    await emit("status", '{"reason":"names_progress","source":"1"}');
    expect(notices).not.toHaveBeenCalled();
    await emit("names", '{"publication":"9007199254740993"}');
    expect(notices).toHaveBeenLastCalledWith("refresh");
    await emit("names", '{"directory":"2"}');
    expect(notices).toHaveBeenLastCalledWith("refresh");
    await emit("names", '{"history":true,"invalidated":false}');
    expect(notices).toHaveBeenLastCalledWith("refresh");
    await act(async () => {
      source.emit("names", "3", '{"source":"1","invalidated":true}');
      source.emit("names", "4", '{"publication":"4"}');
      await vi.advanceTimersByTimeAsync(0);
    });
    expect(notices).toHaveBeenLastCalledWith("invalidate");
    for (const data of [
      "{}",
      "bad JSON",
      '{"publication":2}',
      '{"history":true}',
      '{"history":"true","invalidated":false}',
    ]) {
      await emit("names", data);
      expect(notices).toHaveBeenLastCalledWith("invalidate");
    }
    await emit("reorg", "{}");
    expect(notices).toHaveBeenLastCalledWith("invalidate");
    notices.mockClear();
    await act(async () => {
      source.onopen?.();
      await vi.advanceTimersByTimeAsync(250);
    });
    expect(notices).not.toHaveBeenCalled();
    await act(async () => {
      source.onopen?.();
      await vi.advanceTimersByTimeAsync(250);
    });
    expect(notices).toHaveBeenCalledExactlyOnceWith("invalidate");
    view.unmount();
    unsubscribe();
  });

  it("invalidates chain queries without waking unrelated account work", () => {
    expect(shouldInvalidateFromChainEvent("status", statusQueryMeta)).toBe(true);
    expect(shouldInvalidateFromChainEvent("status", chainQueryMeta)).toBe(false);
    expect(shouldInvalidateFromChainEvent("head", chainQueryMeta)).toBe(true);
    expect(shouldInvalidateFromChainEvent("reorg", chainQueryMeta)).toBe(true);
    expect(shouldInvalidateFromChainEvent("head", undefined)).toBe(false);
    expect(shouldInvalidateFromChainEvent("head", undefined)).toBe(false);
  });

  it("marks affected browsing pages without dropping data or changing cursors", async () => {
    const client = new QueryClient();
    const wrapper = ({ children }: { children: ReactNode }) => (
      <QueryClientProvider client={client}>{children}</QueryClientProvider>
    );
    const pager = renderHook(() => useCursorHistory("address-tokens"), { wrapper });
    act(() => pager.result.current.next("old-revision"));
    expect(pager.result.current.page).toBe(2);
    client.setQueryDefaults(["address-tokens"], {
      meta: { ...statusQueryMeta },
    });
    client.setQueryData(["address-tokens", "address"], {
      pages: [{ items: ["old-publication"], meta: { next_cursor: "old-revision" } }],
      pageParams: [undefined],
      meta: { browsing: { from_block: "0", to_block: "100" } },
    });
    const observer = renderHook(
      () =>
        useQuery({
          queryKey: ["address-tokens", "address"],
          enabled: false,
          queryFn: async () => {
            throw new Error("disabled observer must not fetch");
          },
        }),
      { wrapper },
    );
    client.setQueryData(["account"], { name: "unchanged" });
    const view = render(
      <QueryClientProvider client={client}>
        <ChainEventInvalidation />
      </QueryClientProvider>,
    );
    await act(async () => {
      FakeEventSource.instances[0]!.emit("status");
      await vi.advanceTimersByTimeAsync(250);
    });
    expect(pager.result.current.page).toBe(2);
    await act(async () => {
      FakeEventSource.instances[0]!.emit(
        "status",
        "2",
        '{"reason":"browsing_publication","block_number":"101"}',
      );
      await vi.advanceTimersByTimeAsync(250);
    });
    expect(pager.result.current.page).toBe(2);
    expect(client.getQueryData(["address-tokens", "address"])).toBeDefined();
    await act(async () => {
      FakeEventSource.instances[0]!.emit(
        "status",
        "3",
        '{"reason":"browsing_publication","block_number":"50"}',
      );
      await vi.advanceTimersByTimeAsync(250);
    });
    expect(client.getQueryData(["address-tokens", "address"])).toBeDefined();
    expect(client.getQueryState(["address-tokens", "address"])?.isInvalidated).toBe(true);
    expect(pager.result.current.page).toBe(2);
    expect(pager.result.current.request.cursor).toBe("old-revision");
    expect(client.getQueryData(["account"])).toEqual({ name: "unchanged" });
    view.unmount();
    observer.unmount();
    pager.unmount();
  });
  it("marks DeFi publications stale and withdraws them on reorg without rereading", async () => {
    const client = new QueryClient();
    const key = ["address", "0xabc", "defi-positions"];
    client.setQueryDefaults(key, { meta: { ...statusQueryMeta } });
    client.setQueryData(key, { data: { positions: ["snapshot"] } });
    const queryFn = vi.fn(async () => ({ data: { positions: ["unexpected"] } }));
    const wrapper = ({ children }: { children: ReactNode }) => (
      <QueryClientProvider client={client}>{children}</QueryClientProvider>
    );
    const observer = renderHook(() => useQuery({ queryKey: key, queryFn, staleTime: Infinity }), {
      wrapper,
    });
    const view = render(<ChainEventInvalidation />, { wrapper });
    await act(async () => {
      FakeEventSource.instances[0]!.emit(
        "status",
        "1",
        '{"reason":"defi_publication","block_number":"99"}',
      );
      await vi.advanceTimersByTimeAsync(250);
    });
    expect(client.getQueryState(key)?.isInvalidated).toBe(true);
    expect(client.getQueryData(key)).toEqual({ data: { positions: ["snapshot"] } });
    expect(queryFn).not.toHaveBeenCalled();
    await act(async () => {
      FakeEventSource.instances[0]!.emit("reorg", "2");
      await vi.advanceTimersByTimeAsync(250);
    });
    expect(queryFn).not.toHaveBeenCalled();
    expect(queryWithdrawn(client.getQueryCache().find({ queryKey: key })!)).toBe(true);
    view.unmount();
    observer.unmount();
  });
});
