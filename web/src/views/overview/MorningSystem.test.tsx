// @vitest-environment jsdom
// Overview Tokens & YesterdayParts manager switching: refetches /usage/days and /usage/day when the shown assistant
// changes, clears previous assistant data on the first render, and discards aborted/out-of-order responses.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

const hub = vi.hoisted(() => ({
  respond: null as ((path: string, init?: { signal?: AbortSignal }) => Promise<unknown> | undefined) | null,
}));

vi.mock("../../lib/api", async (orig) => {
  const real = await orig<typeof import("../../lib/api")>();
  return {
    ...real,
    api: (path: string, init?: { signal?: AbortSignal }) => {
      const custom = hub.respond?.(path, init);
      if (custom) return custom;
      if (path.split("?")[0] === "/usage/windows") return Promise.resolve({ accounts: [] });
      return Promise.reject(new Error(`MorningSystem test: unmocked api path ${path}`));
    },
  };
});

const storeFake = vi.hoisted(() => ({
  features: ["usage_day"] as string[],
}));

vi.mock("../../lib/store", async (orig) => {
  const real = await orig<typeof import("../../lib/store")>();
  return {
    ...real,
    useStore: <T,>(select: (s: typeof storeFake) => T): T => select(storeFake),
  };
});

vi.hoisted(() => {
  const g = globalThis as Record<string, unknown>;
  g.IS_REACT_ACT_ENVIRONMENT = true;
  g.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} };
  g.matchMedia ??= (q: string) => ({ matches: false, media: q, addEventListener() {}, removeEventListener() {} });
  Object.defineProperty(HTMLElement.prototype, "clientWidth", { configurable: true, get: () => 360 });
});

import { chooseManager, resetManagerChoice, shownManager } from "../../lib/manager-choice";
import { formatTokens } from "../../lib/tokens";
import { localDayKey } from "./charts/token-week";
import { Tokens } from "./MorningSystem";

interface Deferred<T = unknown> {
  promise: Promise<T>;
  resolve: (value: T) => void;
  reject: (err: unknown) => void;
}

function deferred<T = unknown>(): Deferred<T> {
  let resolve!: (value: T) => void;
  let reject!: (err: unknown) => void;
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

const DAY_MS = 86_400_000;

function daysAnswer(yesterday: string, today: string, yesterdayTokens: number) {
  return {
    usage: {
      zone: "UTC",
      days: [
        { date: yesterday, cache_read: yesterdayTokens },
        { date: today, cache_read: 1_000 },
      ],
    },
  };
}

function dayAnswer(yesterday: string, machineName: string, totalTokens: number) {
  const tokens = { cache_read: totalTokens };
  return {
    usage: {
      date: yesterday,
      total: tokens,
      machines: [{ key: machineName, name: machineName, tokens }],
      models: [],
    },
  };
}

let host: HTMLDivElement;
let root: Root;

beforeEach(() => {
  hub.respond = null;
  storeFake.features = ["usage_day"];
  resetManagerChoice();
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  hub.respond = null;
  resetManagerChoice();
});

describe("MorningSystem Tokens manager switching", () => {
  it("refetches /usage/days and /usage/day on assistant switch, clears stale data immediately, and ignores out-of-order responses", async () => {
    const yesterday = localDayKey(new Date(Date.now() - DAY_MS));
    const today = localDayKey(new Date());
    const pending = new Map<string, { gate: Deferred; signal?: AbortSignal }>();
    hub.respond = (path, init) => {
      if (path.startsWith("/usage/days") || path === "/usage/day") {
        const key = `${shownManager()}:${path}`;
        const gate = deferred();
        pending.set(key, { gate, signal: init?.signal });
        return gate.promise;
      }
      return undefined;
    };

    await act(async () => root.render(<Tokens />));
    await act(async () => {});
    expect(pending.has("assistant:/usage/days?days=8")).toBe(true);

    await act(async () => {
      pending.get("assistant:/usage/days?days=8")!.gate.resolve(daysAnswer(yesterday, today, 500_000));
    });
    await act(async () => {});
    expect(host.textContent).toContain(formatTokens(500_000));
    expect(pending.has("assistant:/usage/day")).toBe(true);

    await act(async () => {
      pending.get("assistant:/usage/day")!.gate.resolve(dayAnswer(yesterday, "HomeMac", 500_000));
    });
    await act(async () => {});
    expect(host.textContent).toContain("HomeMac");

    // Switching assistants immediately clears previous assistant's usage and starts fresh fetches.
    await act(async () => chooseManager("m-1"));
    await act(async () => {});
    expect(host.textContent).not.toContain(formatTokens(500_000));
    expect(host.textContent).not.toContain("HomeMac");
    expect(pending.has("m-1:/usage/days?days=8")).toBe(true);

    // Switching again before m-1 resolves aborts m-1 and ignores its late /usage/days response.
    await act(async () => chooseManager("m-2"));
    await act(async () => {});
    expect(pending.get("m-1:/usage/days?days=8")!.signal?.aborted).toBe(true);
    expect(pending.has("m-2:/usage/days?days=8")).toBe(true);

    await act(async () => {
      pending.get("m-2:/usage/days?days=8")!.gate.resolve(daysAnswer(yesterday, today, 120_000));
    });
    await act(async () => {});
    expect(pending.has("m-2:/usage/day")).toBe(true);
    await act(async () => {
      pending.get("m-2:/usage/day")!.gate.resolve(dayAnswer(yesterday, "WorkMac", 120_000));
    });
    await act(async () => {});
    expect(host.textContent).toContain(formatTokens(120_000));
    expect(host.textContent).toContain("WorkMac");

    await act(async () => {
      pending.get("m-1:/usage/days?days=8")!.gate.resolve(daysAnswer(yesterday, today, 999_000));
    });
    await act(async () => {});
    expect(host.textContent).toContain(formatTokens(120_000));
    expect(host.textContent).toContain("WorkMac");
    expect(host.textContent).not.toContain(formatTokens(999_000));

    // Late /usage/day response from an abandoned assistant must also be aborted and discarded.
    await act(async () => chooseManager("m-3"));
    await act(async () => {});
    await act(async () => {
      pending.get("m-3:/usage/days?days=8")!.gate.resolve(daysAnswer(yesterday, today, 300_000));
    });
    await act(async () => {});
    expect(pending.has("m-3:/usage/day")).toBe(true);

    await act(async () => chooseManager("m-4"));
    await act(async () => {});
    expect(pending.get("m-3:/usage/day")!.signal?.aborted).toBe(true);
    await act(async () => {
      pending.get("m-4:/usage/days?days=8")!.gate.resolve(daysAnswer(yesterday, today, 400_000));
    });
    await act(async () => {});
    await act(async () => {
      pending.get("m-4:/usage/day")!.gate.resolve(dayAnswer(yesterday, "FourthMac", 400_000));
    });
    await act(async () => {});
    expect(host.textContent).toContain("FourthMac");

    await act(async () => {
      pending.get("m-3:/usage/day")!.gate.resolve(dayAnswer(yesterday, "StaleDayMac", 300_000));
    });
    await act(async () => {});
    expect(host.textContent).toContain("FourthMac");
    expect(host.textContent).not.toContain("StaleDayMac");
  });
});
