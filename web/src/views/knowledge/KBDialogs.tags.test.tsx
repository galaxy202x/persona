// @vitest-environment jsdom
// The tag editor saves on Enter in its tags field: a fast second Enter while the first save is out must not save again.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { initI18n } from "../../i18n";
import { setToken } from "../../lib/api";
import type { KBEntry, KBMomentRef } from "../../lib/kb";
import { createPrng } from "../../test/mbt-engine";
import { DayDialog, MomentDialog, TagEditor } from "./KBDialogs";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
type Request = { url: string; init: RequestInit; resolve: (value: Response) => void; reject: (err: unknown) => void };
let requests: Request[];
let host: HTMLDivElement;
let root: Root;
const saved = vi.fn();
const closed = vi.fn();
const entry: KBEntry = { kind: "people", id: "example", name: "Example entry", importance: "P1", relevance: 50, tags: ["existing"] };
const entryB: KBEntry = { kind: "projects", id: "proj-b", name: "Project B", importance: "P2", relevance: 80, tags: ["beta"], project_kind: "work", status: "active" };

const puts = () => requests.filter((r) => r.init.method === "PUT");
const enter = () => act(() => {
  document.querySelector<HTMLInputElement>("[role=dialog] input[aria-label=Tags]")!.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true }));
});
const flush = async () => {
  for (let i = 0; i < 6; i++) await act(async () => { await Promise.resolve(); });
};

beforeEach(async () => {
  await initI18n("en");
  setToken("synthetic-owner-a");
  saved.mockClear();
  closed.mockClear();
  requests = [];
  vi.stubGlobal("matchMedia", (q: string) => ({ matches: false, media: q, addEventListener() {}, removeEventListener() {} }));
  vi.stubGlobal("fetch", vi.fn((url: string, init: RequestInit) => new Promise<Response>((resolve, reject) => requests.push({ url, init, resolve, reject }))));
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});
afterEach(async () => {
  await act(async () => root.unmount());
  host.remove();
  vi.unstubAllGlobals();
});

it("saves once for a fast double Enter in the tags field", async () => {
  await act(async () => root.render(<TagEditor entry={entry} open onClose={closed} onSaved={saved} />));
  await enter();
  await enter();
  expect(puts()).toHaveLength(1);
  expect(puts()[0].url).toContain("/kb/people/example");
  await act(async () => {
    puts()[0].resolve(new Response("{}", { status: 200, headers: { "Content-Type": "application/json" } }));
  });
  expect(saved).toHaveBeenCalledTimes(1);
  expect(closed).toHaveBeenCalledTimes(1);
});

it("blocks same-tick synchronous double submits in TagEditor and fences stale saves across entry switches and close", async () => {
  await act(async () => root.render(<TagEditor entry={entry} open onClose={closed} onSaved={saved} />));
  const input = document.querySelector<HTMLInputElement>("[role=dialog] input[aria-label=Tags]")!;
  const saveBtn = [...document.querySelectorAll<HTMLButtonElement>("[role=dialog] button")].find((b) => b.textContent?.trim() === "Save")!;

  // Same-tick synchronous Enter + Enter + Save click must issue only ONE PUT.
  act(() => {
    input.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true }));
    input.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true }));
    saveBtn.click();
  });
  expect(puts()).toHaveLength(1);

  // Switch entry while entry A's PUT is still in flight.
  await act(async () => root.render(<TagEditor entry={entryB} open onClose={closed} onSaved={saved} />));
  await flush();
  expect(document.querySelector<HTMLInputElement>("[role=dialog] input[aria-label=Tags]")!.value).toBe("beta");

  // Entry A's PUT settles late: must NOT call onSaved/onClose on Entry B's dialog.
  await act(async () => {
    puts()[0].resolve(new Response("{}", { status: 200, headers: { "Content-Type": "application/json" } }));
  });
  await flush();
  expect(saved).not.toHaveBeenCalled();
  expect(closed).not.toHaveBeenCalled();

  // Start Entry B save, then close dialog and reject late: must NOT leak error on reopen.
  const saveBtnB = [...document.querySelectorAll<HTMLButtonElement>("[role=dialog] button")].find((b) => b.textContent?.trim() === "Save")!;
  act(() => saveBtnB.click());
  expect(puts()).toHaveLength(2);
  await act(async () => root.render(<TagEditor entry={entryB} open={false} onClose={closed} onSaved={saved} />));
  await act(async () => {
    puts()[1].reject(new Error("stale-b-error"));
  });
  await flush();
  await act(async () => root.render(<TagEditor entry={entryB} open onClose={closed} onSaved={saved} />));
  await flush();
  expect(document.body.textContent).not.toContain("stale-b-error");
});

it("drops already-aborted stale responses in DayDialog and MomentDialog", async () => {
  // 1. DayDialog: switch from day1 to day2 while day1's fetch is pending; resolving day1 late must not overwrite day2.
  await act(async () => root.render(<DayDialog chat="c1" chatName="Chat 1" day="2026-12-01" onClose={() => {}} />));
  await flush();
  const day1Req = requests[0]!;
  await act(async () => root.render(<DayDialog chat="c1" chatName="Chat 1" day="2026-12-02" onClose={() => {}} />));
  await flush();
  const day2Req = requests[1]!;
  await act(async () => {
    day2Req.resolve(new Response(JSON.stringify({ day: "2026-12-02", messages: [{ n: 1, text: "09:00 Alice: day2-fresh" }] }), {
      status: 200, headers: { "Content-Type": "application/json" },
    }));
  });
  await flush();
  expect(document.body.textContent).toContain("day2-fresh");

  // Resolve aborted day1Req late: must NOT overwrite day2-fresh!
  await act(async () => {
    day1Req.reject(new Error("day1-stale-error"));
  });
  await flush();
  expect(document.body.textContent).toContain("day2-fresh");
  expect(document.body.textContent).not.toContain("day1-stale-error");

  // 2. MomentDialog: switch from m1 to m2 while m1's fetch is pending; rejecting m1 late with a non-abort error must not leak into m2.
  requests.length = 0;
  const m1: KBMomentRef = { id: "m1", feed: "Feed 1" };
  const m2: KBMomentRef = { id: "m2", feed: "Feed 2" };
  await act(async () => root.render(<MomentDialog moment={m1} onClose={() => {}} />));
  await flush();
  const m1Req = requests[0]!;
  await act(async () => root.render(<MomentDialog moment={m2} onClose={() => {}} />));
  await flush();
  const m2Req = requests[1]!;
  await act(async () => {
    m2Req.resolve(new Response(JSON.stringify({ markdown: "# Title\n\nmoment2-fresh" }), {
      status: 200, headers: { "Content-Type": "application/json" },
    }));
  });
  await flush();
  expect(document.body.textContent).toContain("moment2-fresh");

  await act(async () => {
    m1Req.reject(new Error("moment1-stale-error"));
  });
  await flush();
  expect(document.body.textContent).toContain("moment2-fresh");
  expect(document.body.textContent).not.toContain("moment1-stale-error");
});

it("maintains single-flight TagEditor saves and stale-response isolation across seeded KBDialogs interleavings", async () => {
  const entries: KBEntry[] = [
    { kind: "people", id: "e1", name: "Entry 1", importance: "P1", relevance: 50, tags: ["t1"] },
    { kind: "people", id: "e2", name: "Entry 2", importance: "P2", relevance: 60, tags: ["t2"] },
    { kind: "projects", id: "e3", name: "Entry 3", importance: "P0", relevance: 90, tags: ["t3"], project_kind: "work", status: "active" },
  ];
  const days = ["2026-12-01", "2026-12-02", "2026-12-03"] as const;
  const moments: KBMomentRef[] = [
    { id: "m1", feed: "Moments 1" },
    { id: "m2", feed: "Moments 2" },
    { id: "m3", feed: "Moments 3" },
  ];

  const hits = {
    duplicateTagSaveBlocked: 0,
    staleTagSaveDropped: 0,
    staleDayDropped: 0,
    staleMomentDropped: 0,
    abaSwitch: 0,
    unmountSettledSafely: 0,
  };

  for (let seed = 1; seed <= 16; seed++) {
    const rng = createPrng(seed * 4813);
    requests = [];

    interface TrackedReq {
      kind: "tag-put" | "day-get" | "moment-get";
      targetId: string;
      epoch: number;
      req: Request;
    }

    const tracked: TrackedReq[] = [];
    let mounted = true;
    let tagOpen = true;
    let tagEntry = entries[0]!;
    let prevEntryId = "";
    let tagEpoch = 1;
    let activeDay: string | null = days[0];
    let dayEpoch = 1;
    let activeMoment: KBMomentRef | null = moments[0]!;
    let momentEpoch = 1;
    let savedCount = 0;
    let closedCount = 0;

    vi.stubGlobal("fetch", vi.fn((url: string, init: RequestInit) => new Promise<Response>((resolve, reject) => {
      const req: Request = { url, init, resolve, reject };
      requests.push(req);
      if (init.method === "PUT") {
        tracked.push({ kind: "tag-put", targetId: tagEntry.id, epoch: tagEpoch, req });
      } else if (url.includes("/days/")) {
        tracked.push({ kind: "day-get", targetId: activeDay ?? "", epoch: dayEpoch, req });
      } else if (url.includes("/moments/")) {
        tracked.push({ kind: "moment-get", targetId: activeMoment?.id ?? "", epoch: momentEpoch, req });
      }
    })));

    const renderAll = () => {
      act(() => root.render(
        <>
          <TagEditor entry={tagEntry} open={tagOpen} onClose={() => { closedCount += 1; }} onSaved={() => { savedCount += 1; }} />
          <DayDialog chat="chat-1" chatName="Chat" day={activeDay} onClose={() => {}} />
          <MomentDialog moment={activeMoment} onClose={() => {}} />
        </>,
      ));
    };

    renderAll();
    await flush();

    for (let step = 0; step < 26; step++) {
      const roll = rng.int(100);
      if (!mounted) {
        if (tracked.length > 0 && rng.bool(0.7)) {
          const [item] = tracked.splice(rng.int(tracked.length), 1);
          const sBefore = savedCount;
          const cBefore = closedCount;
          if (item!.kind === "tag-put") {
            item!.req.resolve(new Response("{}", { status: 200, headers: { "Content-Type": "application/json" } }));
          } else if (item!.kind === "day-get") {
            item!.req.resolve(new Response(JSON.stringify({ day: item!.targetId, messages: [{ n: 1, text: `09:00 A: msg-${item!.targetId}` }] }), { status: 200, headers: { "Content-Type": "application/json" } }));
          } else {
            item!.req.resolve(new Response(JSON.stringify({ markdown: `# H\n\nbody-${item!.targetId}` }), { status: 200, headers: { "Content-Type": "application/json" } }));
          }
          await flush();
          expect(savedCount).toBe(sBefore);
          expect(closedCount).toBe(cBefore);
          hits.unmountSettledSafely += 1;
        } else {
          host = document.createElement("div");
          document.body.append(host);
          root = createRoot(host);
          mounted = true;
          tagOpen = true;
          tagEpoch += 1;
          dayEpoch += 1;
          momentEpoch += 1;
          renderAll();
          await flush();
        }
        continue;
      }

      if (roll < 18) {
        // Switch TagEditor entry or toggle open (including ABA).
        if (tagOpen && rng.bool(0.25)) {
          tagOpen = false;
        } else {
          const others = entries.filter((e) => e.id !== tagEntry.id);
          const next = prevEntryId && prevEntryId !== tagEntry.id && rng.bool(0.45)
            ? entries.find((e) => e.id === prevEntryId)!
            : rng.pick(others);
          if (next.id === prevEntryId) hits.abaSwitch += 1;
          prevEntryId = tagEntry.id;
          tagEntry = next;
          tagOpen = true;
        }
        tagEpoch += 1;
        renderAll();
        await flush();
      } else if (roll < 34) {
        // Switch DayDialog day or MomentDialog moment.
        if (rng.bool(0.5)) {
          const nextDay = rng.bool(0.2) ? null : rng.pick(days.filter((d) => d !== activeDay));
          activeDay = nextDay;
          dayEpoch += 1;
        } else {
          const nextMoment = rng.bool(0.2) ? null : rng.pick(moments.filter((m) => m.id !== activeMoment?.id));
          activeMoment = nextMoment;
          momentEpoch += 1;
        }
        renderAll();
        await flush();
      } else if (roll < 39) {
        act(() => root.unmount());
        host.remove();
        mounted = false;
        tagEpoch += 1;
        dayEpoch += 1;
        momentEpoch += 1;
      } else if (roll < 60 && tagOpen) {
        const input = document.querySelector<HTMLInputElement>("[role=dialog] input[aria-label=Tags]");
        if (input) {
          const before = tracked.filter((t) => t.kind === "tag-put").length;
          act(() => {
            input.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true }));
            input.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true }));
          });
          const after = tracked.filter((t) => t.kind === "tag-put").length;
          expect(after - before).toBeLessThanOrEqual(1);
          if (after - before === 1) hits.duplicateTagSaveBlocked += 1;
          await flush();
        }
      } else if (tracked.length > 0) {
        const staleIdx = tracked.findIndex((t) =>
          t.kind === "tag-put" ? (!tagOpen || t.epoch !== tagEpoch)
            : t.kind === "day-get" ? (!activeDay || t.epoch !== dayEpoch)
            : (!activeMoment || t.epoch !== momentEpoch),
        );
        const idx = staleIdx >= 0 && rng.bool(0.6) ? staleIdx : rng.int(tracked.length);
        const [item] = tracked.splice(idx, 1);
        const isStale = item!.kind === "tag-put"
          ? (!tagOpen || item!.epoch !== tagEpoch)
          : item!.kind === "day-get"
            ? (!activeDay || item!.epoch !== dayEpoch)
            : (!activeMoment || item!.epoch !== momentEpoch);
        const sBefore = savedCount;
        const cBefore = closedCount;
        const fail = rng.bool(0.35);

        if (fail) {
          item!.req.reject(new Error(`err-${item!.targetId}`));
        } else if (item!.kind === "tag-put") {
          item!.req.resolve(new Response("{}", { status: 200, headers: { "Content-Type": "application/json" } }));
        } else if (item!.kind === "day-get") {
          item!.req.resolve(new Response(JSON.stringify({ day: item!.targetId, messages: [{ n: 1, text: `09:00 A: msg-${item!.targetId}` }] }), { status: 200, headers: { "Content-Type": "application/json" } }));
        } else {
          item!.req.resolve(new Response(JSON.stringify({ markdown: `# H\n\nbody-${item!.targetId}` }), { status: 200, headers: { "Content-Type": "application/json" } }));
        }
        await flush();

        if (isStale) {
          expect(savedCount).toBe(sBefore);
          expect(closedCount).toBe(cBefore);
          if (item!.kind === "tag-put") hits.staleTagSaveDropped += 1;
          else if (item!.kind === "day-get") {
            if (activeDay && item!.targetId !== activeDay) expect(document.body.textContent).not.toContain(`msg-${item!.targetId}`);
            hits.staleDayDropped += 1;
          } else {
            if (activeMoment && item!.targetId !== activeMoment.id) expect(document.body.textContent).not.toContain(`body-${item!.targetId}`);
            hits.staleMomentDropped += 1;
          }
        }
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

  expect(hits.duplicateTagSaveBlocked).toBeGreaterThanOrEqual(6);
  expect(hits.staleTagSaveDropped).toBeGreaterThanOrEqual(3);
  expect(hits.staleDayDropped).toBeGreaterThanOrEqual(3);
  expect(hits.staleMomentDropped).toBeGreaterThanOrEqual(3);
  expect(hits.abaSwitch).toBeGreaterThanOrEqual(3);
  expect(hits.unmountSettledSafely).toBeGreaterThanOrEqual(3);
});
