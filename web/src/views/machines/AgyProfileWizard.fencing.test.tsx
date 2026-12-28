// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../i18n";
import type { AgyProfilesResponse, AgyProfileView } from "../../lib/agy-profiles";
import { createPrng } from "../../test/mbt-engine";

interface DeferredAdd {
  mid: string;
  id: string;
  ownerAtStart: string;
  resolve: (res: AgyProfilesResponse) => void;
  reject: (err: unknown) => void;
}

interface DeferredRead {
  mid: string;
  ownerAtStart: string;
  signal?: AbortSignal;
  aborted: boolean;
  resolve: (res: AgyProfilesResponse) => void;
  reject: (err: unknown) => void;
}

const harness = vi.hoisted(() => ({
  currentOwner: "owner-a",
  ownerListeners: new Set<() => void>(),
  adds: [] as DeferredAdd[],
  reads: [] as DeferredRead[],
}));

const setOwner = (next: string) => {
  harness.currentOwner = next;
  harness.ownerListeners.forEach((fn) => fn());
};

vi.hoisted(() => {
  window.matchMedia ??= ((query: string) => ({
    matches: false,
    media: query,
    addEventListener() {},
    removeEventListener() {},
    addListener() {},
    removeListener() {},
    dispatchEvent: () => false,
  })) as typeof window.matchMedia;
});

vi.mock("../../lib/api", async (orig) => ({
  ...(await orig<typeof import("../../lib/api")>()),
  credentialOwner: () => harness.currentOwner,
  subscribeCredentialOwner: (listener: () => void) => {
    harness.ownerListeners.add(listener);
    return () => harness.ownerListeners.delete(listener);
  },
}));

vi.mock("../../lib/agy-profiles", async (orig) => ({
  ...(await orig<typeof import("../../lib/agy-profiles")>()),
  addAgyProfile: (mid: string, body: { id: string; display_name?: string }) =>
    new Promise<AgyProfilesResponse>((resolve, reject) => {
      harness.adds.push({
        mid,
        id: body.id,
        ownerAtStart: harness.currentOwner,
        resolve,
        reject,
      });
    }),
  loadAgyProfiles: (mid: string, signal?: AbortSignal) =>
    new Promise<AgyProfilesResponse>((resolve, reject) => {
      const req: DeferredRead = {
        mid,
        ownerAtStart: harness.currentOwner,
        signal,
        aborted: Boolean(signal?.aborted),
        resolve,
        reject,
      };
      signal?.addEventListener("abort", () => {
        req.aborted = true;
        reject(new DOMException("Aborted", "AbortError"));
      });
      harness.reads.push(req);
    }),
}));

const { AgyProfileWizard } = await import("./AgyProfileWizard");

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

const makeProfile = (id: string, signedIn = false): AgyProfileView => ({
  id,
  launcher: `agy@${id}`,
  signed_in: signedIn,
  login_command: `personad node agy-profile login ${id}`,
  headless_login_command: `personad node agy-profile login ${id} --no-browser`,
});

const flush = async () => {
  await act(async () => {
    await Promise.resolve();
    await Promise.resolve();
    await Promise.resolve();
  });
};

const dialog = () => document.body.querySelector<HTMLElement>('[role="dialog"]');

const typeProfileId = (value: string) => {
  const input = dialog()?.querySelector<HTMLInputElement>("[data-add-id]");
  if (!input) return false;
  act(() => {
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(input, value);
    input.dispatchEvent(new Event("input", { bubbles: true }));
  });
  return true;
};

beforeEach(async () => {
  await initI18n("en");
  harness.currentOwner = "owner-a";
  harness.ownerListeners.clear();
  harness.adds.length = 0;
  harness.reads.length = 0;
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.useRealTimers();
});

describe("AgyProfileWizard concurrency and scope fencing", () => {
  it("blocks duplicate synchronous addAgyProfile submissions on rapid double submit", async () => {
    const onChange = vi.fn();
    act(() => root.render(<AgyProfileWizard mid="m1" onChange={onChange} onClose={() => {}} />));
    await flush();

    expect(typeProfileId("work")).toBe(true);
    const submitBtn = dialog()!.querySelector<HTMLButtonElement>('button[type="submit"]')!;
    act(() => {
      submitBtn.click();
      submitBtn.click();
    });
    expect(harness.adds).toHaveLength(1);
  });

  it("resets busy and wizard state synchronously on mid and credentialOwner switches so busy never deadlocks", async () => {
    const onChange = vi.fn();
    const onClose = vi.fn();

    act(() => root.render(<AgyProfileWizard mid="m1" onChange={onChange} onClose={onClose} />));
    await flush();
    expect(typeProfileId("work")).toBe(true);
    act(() => dialog()!.querySelector<HTMLButtonElement>('button[type="submit"]')!.click());
    expect(harness.adds).toHaveLength(1);
    const addM1 = harness.adds.shift()!;

    // Switch mid in place while addM1 is in flight: busy must clear, input must reset, and dialog must be interactive.
    act(() => root.render(<AgyProfileWizard mid="m2" onChange={onChange} onClose={onClose} />));
    await flush();
    const inputM2 = dialog()!.querySelector<HTMLInputElement>("[data-add-id]")!;
    expect(inputM2.disabled).toBe(false);
    expect(inputM2.value).toBe("");

    // Late resolution of addM1 must NOT leak into m2 or call onChange.
    addM1.resolve({ profiles: [makeProfile("work")] });
    await flush();
    expect(onChange).not.toHaveBeenCalled();
    expect(dialog()!.querySelector<HTMLInputElement>("[data-add-id]")).not.toBeNull();

    // Start submit on m2, switch credential owner -> busy must clear and stale m2 response must be ignored.
    expect(typeProfileId("lab")).toBe(true);
    act(() => dialog()!.querySelector<HTMLButtonElement>('button[type="submit"]')!.click());
    expect(harness.adds).toHaveLength(1);
    const addOwnerA = harness.adds.shift()!;

    await act(async () => setOwner("owner-b"));
    await flush();
    const inputOwnerB = dialog()!.querySelector<HTMLInputElement>("[data-add-id]")!;
    expect(inputOwnerB.disabled).toBe(false);
    expect(inputOwnerB.value).toBe("");

    addOwnerA.resolve({ profiles: [makeProfile("lab")] });
    await flush();
    expect(onChange).not.toHaveBeenCalled();
  });

  it("does not abort or restart verification polling when parent re-renders with a new inline onChange callback", async () => {
    const initial = makeProfile("work", false);
    const onChange1 = vi.fn();
    const onChange2 = vi.fn();

    act(() =>
      root.render(<AgyProfileWizard mid="m1" initialProfile={initial} onChange={onChange1} onClose={() => {}} />),
    );
    await flush();

    // Advance 2500ms, then re-render with a fresh inline onChange callback: timer must NOT reset.
    await act(async () => { vi.advanceTimersByTime(2500); });
    act(() =>
      root.render(<AgyProfileWizard mid="m1" initialProfile={initial} onChange={onChange2} onClose={() => {}} />),
    );
    await act(async () => { vi.advanceTimersByTime(500); });
    await flush();

    expect(harness.reads).toHaveLength(1);
    const poll = harness.reads.shift()!;
    expect(poll.aborted).toBe(false);

    // Resolving poll invokes the latest onChange2 callback.
    const verified = { profiles: [makeProfile("work", true)] };
    poll.resolve(verified);
    await flush();
    expect(onChange1).not.toHaveBeenCalled();
    expect(onChange2).toHaveBeenCalledWith(verified);
  });

  it("satisfies concurrency, busy-recovery, and scope invariants across bounded interleavings (16 seeds)", async () => {
    const mids = ["m1", "m2"];
    const hits = {
      dupSubmitBlocked: 0,
      liveAddCommitted: 0,
      staleAddDropped: 0,
      livePollVerified: 0,
      stalePollDropped: 0,
      midSwitch: 0,
      ownerSwitch: 0,
      unmountDrop: 0,
    };

    for (let seed = 1; seed <= 16; seed++) {
      const rng = createPrng(seed * 8191);
      harness.currentOwner = "owner-a";
      harness.adds.length = 0;
      harness.reads.length = 0;

      let activeMidIdx = 0;
      let mounted = true;
      let scopeGen = 0;
      const delivered: AgyProfilesResponse[] = [];
      const addGen = new WeakMap<DeferredAdd, number>();
      const readGen = new WeakMap<DeferredRead, number>();

      const tag = () => {
        for (const a of harness.adds) if (!addGen.has(a)) addGen.set(a, scopeGen);
        for (const r of harness.reads) if (!readGen.has(r)) readGen.set(r, scopeGen);
      };

      const renderCur = () => {
        const mid = mids[activeMidIdx]!;
        act(() =>
          root.render(
            <AgyProfileWizard
              mid={mid}
              onChange={(res) => delivered.push(res)}
              onClose={() => {}}
            />,
          ),
        );
      };

      renderCur();
      await flush();

      for (let step = 0; step < 36; step++) {
        const roll = rng.int(100);
        if (!mounted) {
          if (harness.adds.length > 0 && rng.bool(0.75)) {
            const [op] = harness.adds.splice(rng.int(harness.adds.length), 1);
            const before = delivered.length;
            op!.resolve({ profiles: [makeProfile(op!.id, false)] });
            await flush();
            expect(delivered.length).toBe(before);
            hits.unmountDrop += 1;
          } else {
            host = document.createElement("div");
            document.body.append(host);
            root = createRoot(host);
            mounted = true;
            scopeGen += 1;
            renderCur();
            await flush();
          }
          continue;
        }

        if (roll < 13) {
          activeMidIdx = activeMidIdx === 0 ? 1 : 0;
          scopeGen += 1;
          hits.midSwitch += 1;
          renderCur();
          await flush();
          // After switching mid, wizard must never remain stuck busy.
          const input = dialog()?.querySelector<HTMLInputElement>("[data-add-id]");
          expect(input).not.toBeNull();
          expect(input!.disabled).toBe(false);
        } else if (roll < 21) {
          const nextOwner = harness.currentOwner === "owner-a" ? "owner-b" : "owner-a";
          scopeGen += 1;
          hits.ownerSwitch += 1;
          await act(async () => setOwner(nextOwner));
          await flush();
          const input = dialog()?.querySelector<HTMLInputElement>("[data-add-id]");
          expect(input).not.toBeNull();
          expect(input!.disabled).toBe(false);
        } else if (roll < 28) {
          act(() => root.unmount());
          host.remove();
          mounted = false;
          scopeGen += 1;
        } else if (roll < 56) {
          const input = dialog()?.querySelector<HTMLInputElement>("[data-add-id]");
          if (input && !input.disabled) {
            typeProfileId(`p${step}`);
            const btn = dialog()!.querySelector<HTMLButtonElement>('button[type="submit"]')!;
            const before = harness.adds.length;
            act(() => {
              btn.click();
              btn.click();
            });
            expect(harness.adds.length - before).toBeLessThanOrEqual(1);
            if (harness.adds.length - before === 1) hits.dupSubmitBlocked += 1;
            await flush();
            tag();
          } else {
            await act(async () => { vi.advanceTimersByTime(3000); });
            await flush();
            tag();
          }
        } else if (roll < 72 && harness.reads.length > 0) {
          const liveIdx = harness.reads.findIndex((r) => !r.aborted);
          const idx = liveIdx >= 0 && rng.bool(0.75) ? liveIdx : rng.int(harness.reads.length);
          const [r] = harness.reads.splice(idx, 1);
          const g = readGen.get(r!) ?? -1;
          const isCur = g === scopeGen && r!.ownerAtStart === harness.currentOwner && r!.mid === mids[activeMidIdx];
          const before = delivered.length;
          if (r!.aborted) {
            if (!isCur) hits.stalePollDropped += 1;
            continue;
          }
          const pendingCode = dialog()?.querySelector("code")?.textContent ?? "";
          const match = /login\s+([a-z0-9]+)/.exec(pendingCode);
          const pid = match?.[1] ?? "other";
          r!.resolve({ profiles: [makeProfile(pid, true)] });
          await flush();
          if (isCur) {
            expect(delivered.length).toBe(before + 1);
            hits.livePollVerified += 1;
          } else {
            expect(delivered.length).toBe(before);
            hits.stalePollDropped += 1;
          }
        } else if (harness.adds.length > 0) {
          const idx = rng.int(harness.adds.length);
          const [op] = harness.adds.splice(idx, 1);
          const g = addGen.get(op!) ?? -1;
          const isCur = g === scopeGen && op!.ownerAtStart === harness.currentOwner && op!.mid === mids[activeMidIdx];
          const before = delivered.length;
          const fail = rng.bool(0.25);
          if (fail) op!.reject(new Error("add failed"));
          else op!.resolve({ profiles: [makeProfile(op!.id, false)] });
          await flush();
          if (isCur && !fail) {
            expect(delivered.length).toBe(before + 1);
            hits.liveAddCommitted += 1;
          } else {
            expect(delivered.length).toBe(before);
            if (!isCur) hits.staleAddDropped += 1;
          }
        } else {
          await act(async () => { vi.advanceTimersByTime(3000); });
          await flush();
          tag();
        }
      }

      if (mounted) {
        act(() => root.unmount());
        host.remove();
      }
      host = document.createElement("div");
      document.body.append(host);
      root = createRoot(host);
    }

    expect(hits.dupSubmitBlocked).toBeGreaterThanOrEqual(8);
    expect(hits.liveAddCommitted).toBeGreaterThanOrEqual(4);
    expect(hits.staleAddDropped).toBeGreaterThanOrEqual(3);
    expect(hits.livePollVerified).toBeGreaterThanOrEqual(2);
    expect(hits.midSwitch).toBeGreaterThanOrEqual(3);
    expect(hits.ownerSwitch).toBeGreaterThanOrEqual(3);
    expect(hits.unmountDrop).toBeGreaterThanOrEqual(1);
  });
});
