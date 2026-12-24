import type { QueryClient } from "@tanstack/react-query";

export type ChainEventType = "head" | "reorg" | "status" | "names";
export interface ChainQueryMeta extends Record<string, unknown> {
  refreshPolicy?: "live" | "manual";
  pagination?: string;
  chainEvents?: readonly ChainEventType[];
}

declare module "@tanstack/react-query" {
  interface Register {
    queryMeta: ChainQueryMeta;
  }
}

export const chainQueryMeta: ChainQueryMeta = { chainEvents: ["head", "reorg"] };
export const statusQueryMeta: ChainQueryMeta = { chainEvents: ["head", "reorg", "status"] };
export const userOperationQueryMeta: ChainQueryMeta = {
  ...statusQueryMeta,
};
const observedEvents = new WeakMap<QueryClient, string>();

export function validEventID(value: string): boolean {
  const match =
    /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}[.](0|[1-9][0-9]{0,18})$/.exec(
      value,
    );
  return match !== null && BigInt(match[1]!) <= 9223372036854775807n;
}

export function eventWatermark(client: QueryClient): string {
  return observedEvents.get(client) ?? "0";
}

// A restored backup may reuse any number, including one above the old floor.
export function meetsEventFloor(value: string, floor: string): boolean {
  if (floor === "0") return true;
  const [dataset, number] = value.split(".");
  const [previous, minimum] = floor.split(".");
  return dataset === previous && BigInt(number!) >= BigInt(minimum!);
}

export function forgetEventFloor(client: QueryClient, rejected: string): void {
  if (eventWatermark(client) === rejected) observedEvents.delete(client);
}

export function observeEvent(client: QueryClient, value: string): boolean {
  if (!validEventID(value)) return false;
  const floor = eventWatermark(client);
  const changed = floor !== "0" && floor.split(".")[0] !== value.split(".")[0];
  if (changed || meetsEventFloor(value, floor)) observedEvents.set(client, value);
  return changed;
}
