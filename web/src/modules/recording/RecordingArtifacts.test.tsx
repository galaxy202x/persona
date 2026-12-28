// @vitest-environment jsdom
// Shared online-meeting artifacts on a recording detail: lists magic-share docs and chat images/files/links,
// opens external doc links safely, views downloaded chat images in the lightbox, shows unreadable reasons when
// permissions are missing, renders inline artifact citations and Referenced material in minutes, and refreshes
// on meeting_live "artifacts" events.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n, t } from "../../i18n";
import { credentialOwner, setToken } from "../../lib/api";
import type { KBDetailResponse, RecordingArtifact } from "../../lib/kb";
import { setRosterDefault } from "../../lib/manager-choice";
import { getState } from "../../lib/store";
import { optInModuleFeatures, optInModules } from "../../test/opt-in-modules";
import { runMbtAsync, type AsyncMbtModel } from "../../test/mbt-engine";
import { EntryDetail } from "../../views/knowledge/KBDetail";
import { recording } from "./module";
import { useRecordingImages, type PhotoImages } from "./RecordingPhotos";
import "./test-register";

const hub = vi.hoisted(() => ({ listeners: new Map<string, Set<(msg: Record<string, unknown>) => void>>() }));
vi.mock("../../lib/store", async (original) => ({
  ...await original<typeof import("../../lib/store")>(),
  onHubEvent: (type: string, l: (msg: Record<string, unknown>) => void) => {
    if (!hub.listeners.has(type)) hub.listeners.set(type, new Set());
    hub.listeners.get(type)!.add(l);
    return () => { hub.listeners.get(type)?.delete(l); };
  },
}));
vi.mock("../../ui/atoms", async (original) => ({ ...await original<typeof import("../../ui/atoms")>(), toast: vi.fn() }));
(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

type Req = { url: string; init: RequestInit; resolve: (value: Response) => void };
const id = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb";
const detailPath = `/api/v1/kb/recordings/${id}`;
const livePath = `/api/v1/recordings/${id}/live`;
const photosPath = `/api/v1/recordings/${id}/photos`;
const artifactsPath = `/api/v1/recordings/${id}/artifacts`;
const artifactImagePath = (n: number) => `${artifactsPath}/${n}`;
const started = new Date(2026, 10, 10, 14).toISOString();

let requests: Req[];
let host: HTMLDivElement;
let root: Root;
let urls: number;
const created = vi.fn((blob: Blob) => { void blob; return `blob:artifact-${++urls}`; });
const revoked = vi.fn();
const initial = { features: getState().features };

const pending = (path: string) => requests.filter((r) => r.url === path);
const reply = async (req: Req | undefined, body: unknown, status = 200) => act(async () => {
  expect(req, "expected request").toBeDefined();
  req!.resolve(new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } }));
});
const replyImage = async (req: Req | undefined) => act(async () => {
  expect(req, "expected image request").toBeDefined();
  req!.resolve(new Response(new Uint8Array([0x89, 0x50, 0x4e, 0x47]), { status: 200, headers: { "Content-Type": "image/png" } }));
});
const fire = (msg: Record<string, unknown>) => act(() => {
  hub.listeners.get(String(msg.type))?.forEach((l) => l(msg));
});

const sampleArtifacts = (): RecordingArtifact[] => [
  {
    n: 1,
    id: "share:sh_perf",
    kind: "doc",
    source: "magic_share",
    at: 12,
    sharer: "Alice",
    title: "Q3 Performance Report",
    url: "https://docs.example.com/docx/perf",
    content: "P99 latency improved from 420ms to 190ms after cache rollout.",
    has_image: false,
    cited: true,
    added_at: "2026-11-10T06:00:12Z",
  },
  {
    n: 2,
    id: "share:sh_budget",
    kind: "doc",
    source: "magic_share",
    at: 20,
    sharer: "Bob",
    title: "Restricted Budget",
    url: "https://docs.example.com/sheets/budget",
    unreadable_reason: "missing Feishu app permission (sheets:spreadsheet:readonly)",
    has_image: false,
    cited: true,
    added_at: "2026-11-10T06:00:20Z",
  },
  {
    n: 3,
    id: "chat_img:om1:img1",
    kind: "image",
    source: "chat",
    at: 35,
    sharer: "Carol",
    title: "CPU Chart",
    caption: "CPU drop after deploy",
    has_image: true,
    mime: "image/png",
    width: 16,
    height: 12,
    cited: true,
    added_at: "2026-11-10T06:00:35Z",
  },
];

const detailFixture = (minutes?: KBDetailResponse["detail"]["minutes"]): KBDetailResponse => ({
  detail: {
    kind: "recordings",
    id,
    path: `recordings/${id}`,
    meta: {
      title: "Q3 Performance Review",
      started_at: started,
      duration: 60,
      device: "lark",
      complete: true,
      kind: "meeting",
      revision: 3,
      minutes_state: minutes ? "ready" : "pending",
      updated: new Date(Date.now() - 60_000).toISOString(),
    },
    segments: [
      { start: 0, end: 8, text: "Alice: Let's review the Q3 performance report." },
      { start: 10, end: 18, text: "Bob: Keep the cache enabled and check Q4 budget." },
    ],
    ...(minutes ? { minutes } : {}),
  },
});

beforeEach(async () => {
  optInModules("recording");
  await initI18n("en", recording.locales!);
  localStorage.clear();
  setToken("synthetic-owner-a");
  setRosterDefault("assistant");
  history.replaceState(null, "", `/kb/recordings/${id}`);
  requests = [];
  urls = 0;
  vi.clearAllMocks();
  vi.stubGlobal("fetch", vi.fn((url: string, init: RequestInit) => new Promise<Response>((resolve) => requests.push({ url, init, resolve }))));
  Object.defineProperty(URL, "createObjectURL", { value: created, configurable: true });
  Object.defineProperty(URL, "revokeObjectURL", { value: revoked, configurable: true });
  vi.stubGlobal("ResizeObserver", class { observe() {} disconnect() {} unobserve() {} });
  Object.defineProperty(HTMLElement.prototype, "scrollTo", { value: vi.fn(), configurable: true });
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  Object.assign(getState(), { features: [...optInModuleFeatures("recording"), "meeting_attendance", "meeting_conversation", "meeting_photos"] });
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  hub.listeners.clear();
  Object.assign(getState(), initial);
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

describe("RecordingArtifacts", () => {
  it("lists shared docs and chat images, opens image lightbox, shows Feishu device label, inline citations, and Referenced material", async () => {
    const minutes: KBDetailResponse["detail"]["minutes"] = {
      version: 1,
      revision: 3,
      generated_at: "2026-11-10T14:05:00Z",
      title: "Q3 Performance Review",
      when: "2026-11-10 14:00",
      markdown: "# Q3 Performance Review\n\n## Referenced material\n- [M1] [Q3 Performance Report](https://docs.example.com/docx/perf)",
      overview: {
        headline: "Caching cut P99 latency by 55%.",
        conclusions: [
          { text: "P99 latency fell to 190ms per the performance report.", at: 12, artifact: 1 },
        ],
        groups: [{
          topics: [{
            title: "Performance",
            icon: "performance",
            bullets: [
              { text: "CPU dropped right after rollout.", at: 35, artifact: 3, who: "Carol" },
            ],
          }],
        }],
      },
      points: [{ text: "CPU dropped right after rollout.", at: 35, artifact: 3, who: "Carol" }],
      decisions: [{ text: "Keep cache enabled.", at: 12, artifact: 1 }],
      actions: [{ id: "a1", who: "Alice", what: "Share Q4 budget access", at: 20, artifact: 2 }],
      open: [{ text: "Confirm Q4 budget cluster count", at: 20, artifact: 2 }],
      references: [
        { n: 1, kind: "doc", title: "Q3 Performance Report", url: "https://docs.example.com/docx/perf", sharer: "Alice", at: 12, cited: true },
        { n: 2, kind: "doc", title: "Restricted Budget", url: "https://docs.example.com/sheets/budget", sharer: "Bob", at: 20, cited: true, unreadable_reason: "missing Feishu app permission (sheets:spreadsheet:readonly)" },
        { n: 3, kind: "image", title: "CPU Chart", sharer: "Carol", at: 35, cited: true, has_image: true },
      ],
    };

    act(() => {
      root.render(<EntryDetail kind="recordings" id={id} reloadKey={0} onToggleSidebar={() => {}} onBack={() => {}} onOpen={() => {}} onSaved={() => {}} />);
    });

    await reply(pending(detailPath).at(-1), detailFixture(minutes));
    await reply(pending(artifactsPath).at(-1), { artifacts: sampleArtifacts() });
    if (pending(livePath).length) await reply(pending(livePath).at(-1), { next: 2, fed: 2, revs: { artifacts: 3 } });
    if (pending(photosPath).length) await reply(pending(photosPath).at(-1), { photos: [] });

    // Device label says Feishu meeting bot, not phone or computer.
    expect(host.textContent).toContain(t("recording.device_lark"));

    // Shared material section renders all 3 artifacts.
    const section = host.querySelector<HTMLElement>("[data-recording-artifacts]");
    expect(section).not.toBeNull();
    const docLink = section!.querySelector<HTMLAnchorElement>('a[href="https://docs.example.com/docx/perf"]');
    expect(docLink).not.toBeNull();
    expect(docLink!.textContent).toContain("Q3 Performance Report");
    expect(docLink!.target).toBe("_blank");
    expect(docLink!.rel).toContain("noopener");

    // Unreadable document shows reason clearly.
    expect(section!.querySelector("[data-artifact-unreadable]")?.textContent).toContain("sheets:spreadsheet:readonly");

    // Collapsible document excerpt expands to show extracted content.
    const excerptBtn = [...section!.querySelectorAll("button")].find((b) => b.textContent?.includes(t("recording.artifact_content")));
    expect(excerptBtn).toBeDefined();
    act(() => excerptBtn!.click());
    expect(section!.textContent).toContain("420ms to 190ms");

    // Downloaded chat image fetches /artifacts/3 and opens ImageViewer lightbox on click.
    await replyImage(pending(artifactImagePath(3)).at(-1));
    const imgBtn = section!.querySelector<HTMLButtonElement>(`button[aria-label="${t("recording.artifact_open_image", { n: 3 })}"]`);
    expect(imgBtn).not.toBeNull();
    expect(imgBtn!.disabled).toBe(false);
    expect(imgBtn!.querySelector("img")?.src).toBe("blob:artifact-1");
    act(() => imgBtn!.click());
    expect(document.body.querySelector('img[src="blob:artifact-1"]')).not.toBeNull();

    // Minutes show inline artifact citations and Referenced material section with links.
    const minutesEl = host.querySelector<HTMLElement>("[data-recording-minutes]");
    expect(minutesEl).not.toBeNull();
    expect(minutesEl!.querySelector('[data-minutes-artifact="1"]')?.textContent).toContain("Q3 Performance Report");
    expect(minutesEl!.querySelector('[data-minutes-artifact="3"]')?.textContent).toContain("CPU Chart");
    const refsEl = minutesEl!.querySelector<HTMLElement>("[data-minutes-references]");
    expect(refsEl).not.toBeNull();
    expect(refsEl!.textContent).toContain(t("recording.minutes_references"));
    expect(refsEl!.querySelector('a[href="https://docs.example.com/docx/perf"]')?.textContent).toContain("Q3 Performance Report");
    expect(refsEl!.querySelector('a[href="https://docs.example.com/sheets/budget"]')?.textContent).toContain("Restricted Budget");
    expect(refsEl!.textContent).toContain("sheets:spreadsheet:readonly");

    // Live meeting_live event with changed: ["artifacts"] triggers a refresh.
    const before = pending(artifactsPath).length;
    fire({ type: "meeting_live", recording_id: id, manager: "assistant", changed: ["artifacts"] });
    expect(pending(artifactsPath).length).toBe(before + 1);
  });

  it("drops stale out-of-order artifact list responses and aborts superseded fetches", async () => {
    act(() => {
      root.render(<EntryDetail kind="recordings" id={id} reloadKey={0} onToggleSidebar={() => {}} onBack={() => {}} onOpen={() => {}} onSaved={() => {}} />);
    });

    await reply(pending(detailPath).at(-1), detailFixture());
    const firstArtifactsReq = pending(artifactsPath)[0];
    expect(firstArtifactsReq).toBeDefined();

    // A live update starts a newer artifacts list fetch before the initial fetch settles.
    fire({ type: "meeting_live", recording_id: id, manager: "assistant", changed: ["artifacts"] });
    const secondArtifactsReq = pending(artifactsPath)[1];
    expect(secondArtifactsReq).toBeDefined();
    expect(firstArtifactsReq.init.signal?.aborted).toBe(true);

    // The newer fetch resolves first with 2 artifacts.
    await reply(secondArtifactsReq, { artifacts: sampleArtifacts().slice(0, 2) });
    expect(host.querySelectorAll("[data-recording-artifacts] li[data-artifact]")).toHaveLength(2);

    // The older fetch settles late with only 1 artifact: must NOT overwrite the newer 2-artifact list.
    await reply(firstArtifactsReq, { artifacts: sampleArtifacts().slice(0, 1) });
    expect(host.querySelectorAll("[data-recording-artifacts] li[data-artifact]")).toHaveLength(2);
  });

  it("aborts removed item image fetches and prevents a stale attempt error from clobbering a newer loaded image", async () => {
    const auth = { token: "synthetic-owner-a", tokenOwner: "owner-a", headers: {} };
    let apiImages!: PhotoImages;
    function ImageHarness({ listed }: { listed: number[] }) {
      const imgs = useRecordingImages(id, "artifacts", listed, auth, () => true);
      apiImages = imgs;
      return <span data-u1={String(imgs.url(1))} />;
    }

    act(() => root.render(<ImageHarness listed={[1]} />));
    act(() => apiImages.want(1));
    const req1 = pending(artifactImagePath(1))[0];
    expect(req1).toBeDefined();

    // Item 1 leaves the list while req1 is still in flight -> req1 must be aborted.
    act(() => root.render(<ImageHarness listed={[]} />));
    expect(req1.init.signal?.aborted).toBe(true);

    // Item 1 reappears in a subsequent list and starts attempt #2.
    act(() => root.render(<ImageHarness listed={[1]} />));
    act(() => apiImages.want(1));
    const req2 = pending(artifactImagePath(1))[1];
    expect(req2).toBeDefined();

    // Attempt #2 succeeds first with a valid image URL.
    await replyImage(req2);
    expect(apiImages.url(1)).toBe("blob:artifact-1");

    // Stale attempt #1 fails late (e.g. 404/503): must NOT overwrite the loaded URL with false.
    await reply(req1, { error: "gone" }, 404);
    expect(apiImages.url(1)).toBe("blob:artifact-1");
  });

  it("preserves artifact list ordering and per-item image attempt invariants across seeded interleavings", async () => {
    type Deferred<T> = { promise: Promise<T>; resolve: (v: T) => void; reject: (e: unknown) => void };
    const defer = <T,>(): Deferred<T> => {
      let resolve!: (v: T) => void;
      let reject!: (e: unknown) => void;
      const promise = new Promise<T>((res, rej) => {
        resolve = res;
        reject = rej;
      });
      return { promise, resolve, reject };
    };

    type PendingList = {
      id: number;
      seq: number;
      signal?: AbortSignal;
      deferred: Deferred<Response>;
      settled: boolean;
    };

    type PendingBlob = {
      id: number;
      n: number;
      attempt: number;
      signal?: AbortSignal;
      deferred: Deferred<Response>;
      settled: boolean;
    };

    type RefState = {
      mounted: boolean;
      listSeq: number;
      hasList: boolean;
      listed: number[];
      itemAttempt: Map<number, number>;
      itemStatus: Map<number, "loading" | "ready" | "failed">;
      started: Set<number>;
      queued: number[];
      failed: Set<number>;
      running: number;
      pendingLists: PendingList[];
      pendingBlobs: PendingBlob[];
      nextReqId: number;
      hostEl: HTMLDivElement;
      rootEl: Root;
      imgs: PhotoImages | null;
    };

    type Action =
      | { kind: "live-artifacts" }
      | { kind: "settle-list"; reqId: number; ok: boolean; nums: number[] }
      | { kind: "want"; n: number }
      | { kind: "settle-blob"; reqId: number; ok: boolean };

    type Observed = {
      renderedCount: number;
      expectedCount: number;
      blobStatesOk: boolean;
      actualStates: Record<number, string>;
      expectedStates: Record<number, string>;
      runningWithinParallel: boolean;
    };

    const cov = {
      staleListDropped: 0,
      staleListErrorDropped: 0,
      blobAbortedOnRemoval: 0,
      staleBlobErrorAfterReload: 0,
      staleBlobSuccessAfterReload: 0,
      retryAfterFailure: 0,
      parallelBoundHit: 0,
    };

    const ALL_NUMS = [1, 2, 3, 4] as const;
    const makeArtifact = (n: number): RecordingArtifact => ({
      n,
      id: `doc:${n}`,
      kind: "doc",
      source: "magic_share",
      at: n * 10,
      sharer: "Carol",
      title: `Doc ${n}`,
      has_image: false,
      cited: false,
      added_at: "2026-11-10T06:00:35Z",
    });

    const settle = async () => {
      for (let i = 0; i < 6; i++) await act(async () => { await Promise.resolve(); });
    };

    let activeState: RefState | null = null;
    const auth = { token: "synthetic-owner-a", tokenOwner: credentialOwner(), headers: {} };

    function ImageProbe({ listed, capture }: { listed: number[]; capture: (imgs: PhotoImages) => void }) {
      const imgs = useRecordingImages(id, "artifacts", listed, auth, () => true);
      capture(imgs);
      return <span data-probe={listed.join(",")} />;
    }

    const model: AsyncMbtModel<RefState, Action, Observed> = {
      name: "recording-artifacts-and-images-fencing",
      initial: async () => {
        hub.listeners.clear();
        urls = 0;
        created.mockClear();
        revoked.mockClear();

        const hostEl = document.createElement("div");
        document.body.append(hostEl);
        const rootEl = createRoot(hostEl);
        const imgHost = document.createElement("div");
        document.body.append(imgHost);
        const imgRoot = createRoot(imgHost);

        const s: RefState & { _imgHost: HTMLDivElement; _imgRoot: Root } = {
          mounted: true,
          listSeq: 0,
          hasList: false,
          listed: [],
          itemAttempt: new Map(),
          itemStatus: new Map(),
          started: new Set(),
          queued: [],
          failed: new Set(),
          running: 0,
          pendingLists: [],
          pendingBlobs: [],
          nextReqId: 0,
          hostEl,
          rootEl,
          imgs: null,
          _imgHost: imgHost,
          _imgRoot: imgRoot,
        };
        activeState = s;

        vi.stubGlobal("fetch", vi.fn((url: string, init?: RequestInit) => {
          if (url === detailPath) {
            return Promise.resolve(new Response(JSON.stringify(detailFixture()), { status: 200, headers: { "Content-Type": "application/json" } }));
          }
          if (url === livePath) {
            return Promise.resolve(new Response(JSON.stringify({ next: 2, fed: 2, revs: { artifacts: 1 } }), { status: 200, headers: { "Content-Type": "application/json" } }));
          }
          if (url === photosPath) {
            return Promise.resolve(new Response(JSON.stringify({ photos: [] }), { status: 200, headers: { "Content-Type": "application/json" } }));
          }
          if (url === artifactsPath) {
            const d = defer<Response>();
            const seq = ++s.listSeq;
            s.pendingLists.push({ id: ++s.nextReqId, seq, signal: init?.signal ?? undefined, deferred: d, settled: false });
            return d.promise;
          }
          if (url.startsWith(`${artifactsPath}/`)) {
            const n = Number(url.slice(`${artifactsPath}/`.length));
            const d = defer<Response>();
            const attempt = (s.itemAttempt.get(n) ?? 0) + 1;
            s.itemAttempt.set(n, attempt);
            s.pendingBlobs.push({ id: ++s.nextReqId, n, attempt, signal: init?.signal ?? undefined, deferred: d, settled: false });
            return d.promise;
          }
          return Promise.resolve(new Response(JSON.stringify({}), { status: 200, headers: { "Content-Type": "application/json" } }));
        }));

        act(() => {
          rootEl.render(<EntryDetail kind="recordings" id={id} reloadKey={0} onToggleSidebar={() => {}} onBack={() => {}} onOpen={() => {}} onSaved={() => {}} />);
          imgRoot.render(<ImageProbe listed={s.listed} capture={(imgs) => { s.imgs = imgs; }} />);
        });
        await settle();
        return s;
      },
      actions: (s, rng) => {
        const list: Action[] = [];
        const openLists = s.pendingLists.filter((r) => !r.settled);
        const openBlobs = s.pendingBlobs.filter((r) => !r.settled);

        if (openLists.length < 2) {
          list.push({ kind: "live-artifacts" }, { kind: "live-artifacts" });
        }
        if (openLists.length > 0) {
          for (let i = 0; i < 6; i++) {
            const req = rng.pick(openLists);
            const nums = ALL_NUMS.filter(() => rng.bool(0.55));
            list.push({ kind: "settle-list", reqId: req.id, ok: rng.bool(0.8), nums });
          }
        }
        const unstarted = s.listed.filter((n) => !s.started.has(n));
        if (unstarted.length > 0 && openBlobs.length < 8) {
          for (let i = 0; i < 6; i++) {
            list.push({ kind: "want", n: rng.pick(unstarted) });
          }
        }
        if (s.listed.length > 0 && openBlobs.length < 8) {
          list.push({ kind: "want", n: rng.pick(s.listed) });
        }
        if (openBlobs.length > 0) {
          for (let i = 0; i < 4; i++) {
            const req = rng.pick(openBlobs);
            list.push({ kind: "settle-blob", reqId: req.id, ok: rng.bool(0.5) });
          }
        }
        return list;
      },
      step: async (s, action) => {
        const st = s as RefState & { _imgRoot: Root };
        const pumpRef = () => {
          while (s.running < 3 && s.queued.length > 0) {
            s.queued.shift();
            s.running++;
            if (s.running === 3) cov.parallelBoundHit++;
          }
        };

        if (action.kind === "live-artifacts") {
          fire({ type: "meeting_live", recording_id: id, manager: "assistant", changed: ["artifacts"] });
          await settle();
        } else if (action.kind === "settle-list") {
          const req = s.pendingLists.find((r) => r.id === action.reqId)!;
          req.settled = true;
          const isFresh = req.seq === s.listSeq && !req.signal?.aborted;

          if (action.ok) {
            if (isFresh) {
              s.hasList = true;
              s.listed = action.nums;
              // Sync standalone useRecordingImages probe with the new list.
              const listedSet = new Set(action.nums);
              for (const n of [...s.itemStatus.keys()]) {
                if (!listedSet.has(n)) s.itemStatus.delete(n);
              }
              const retry = [...s.failed].filter((n) => listedSet.has(n));
              if (retry.length > 0) cov.retryAfterFailure++;
              s.failed.clear();
              for (const n of retry) s.itemStatus.delete(n);
              for (const n of [...s.started]) {
                if (!listedSet.has(n)) {
                  s.started.delete(n);
                  s.itemAttempt.set(n, (s.itemAttempt.get(n) ?? 0) + 1);
                  if (s.pendingBlobs.some((b) => !b.settled && b.n === n)) cov.blobAbortedOnRemoval++;
                }
              }
              s.queued = [...s.queued.filter((n) => listedSet.has(n)), ...retry];
              pumpRef();
            } else {
              cov.staleListDropped++;
            }
            await act(async () => {
              req.deferred.resolve(new Response(JSON.stringify({ artifacts: action.nums.map(makeArtifact) }), {
                status: 200,
                headers: { "Content-Type": "application/json" },
              }));
            });
            if (isFresh) {
              act(() => {
                st._imgRoot.render(<ImageProbe listed={[...s.listed]} capture={(imgs) => { s.imgs = imgs; }} />);
              });
            }
          } else {
            if (!isFresh) cov.staleListErrorDropped++;
            else if (!s.hasList) {
              s.hasList = true;
              s.listed = [];
            }
            await act(async () => {
              req.deferred.resolve(new Response(JSON.stringify({ error: "busy" }), {
                status: 503,
                headers: { "Content-Type": "application/json" },
              }));
            });
          }
          await settle();
        } else if (action.kind === "want") {
          if (!s.started.has(action.n)) {
            s.started.add(action.n);
            s.queued.push(action.n);
            pumpRef();
          }
          act(() => s.imgs!.want(action.n));
          await settle();
        } else if (action.kind === "settle-blob") {
          const req = s.pendingBlobs.find((b) => b.id === action.reqId)!;
          req.settled = true;
          const isFresh = !req.signal?.aborted && s.itemAttempt.get(req.n) === req.attempt && s.started.has(req.n) && s.itemStatus.get(req.n) !== "ready";
          if (!isFresh && s.started.has(req.n)) {
            if (action.ok) cov.staleBlobSuccessAfterReload++;
            else cov.staleBlobErrorAfterReload++;
          }
          if (isFresh) {
            if (action.ok) {
              s.itemStatus.set(req.n, "ready");
            } else {
              s.failed.add(req.n);
              s.itemStatus.set(req.n, "failed");
            }
          }
          s.running = Math.max(0, s.running - 1);
          pumpRef();
          await act(async () => {
            if (action.ok) {
              req.deferred.resolve(new Response(new Uint8Array([0x89, 0x50, 0x4e, 0x47]), {
                status: 200,
                headers: { "Content-Type": "image/png" },
              }));
            } else {
              req.deferred.resolve(new Response(JSON.stringify({ error: "gone" }), {
                status: 404,
                headers: { "Content-Type": "application/json" },
              }));
            }
          });
          await settle();
        }

        const renderedCount = s.hostEl.querySelectorAll("[data-recording-artifacts] li[data-artifact]").length;
        let blobStatesOk = true;
        const actualStates: Record<number, string> = {};
        const expectedStates: Record<number, string> = {};
        for (const n of ALL_NUMS) {
          const actualUrl = s.imgs!.url(n);
          const actualState = typeof actualUrl === "string" ? "ready" : actualUrl === false ? "failed" : "loading";
          const expectedState = s.itemStatus.get(n) ?? "loading";
          actualStates[n] = actualState;
          expectedStates[n] = expectedState;
          if (actualState !== expectedState) blobStatesOk = false;
        }

        return {
          state: s,
          observed: {
            renderedCount,
            expectedCount: s.listed.length,
            blobStatesOk,
            actualStates,
            expectedStates,
            runningWithinParallel: s.running <= 3,
          },
        };
      },
      invariants: ({ observed }) => {
        const errs: string[] = [];
        if (observed.renderedCount !== observed.expectedCount) {
          errs.push(`rendered artifact count mismatch: actual=${observed.renderedCount} expected=${observed.expectedCount}`);
        }
        if (!observed.blobStatesOk) {
          errs.push(`useRecordingImages state mismatch: actual=${JSON.stringify(observed.actualStates)} expected=${JSON.stringify(observed.expectedStates)}`);
        }
        if (!observed.runningWithinParallel) {
          errs.push("concurrent blob downloads exceeded PARALLEL limit");
        }
        return errs;
      },
    };

    for (let seed = 1; seed <= 40; seed++) {
      try {
        const res = await runMbtAsync(model, seed, { steps: 50 });
        if (!res.ok) {
          throw new Error(`seed=${seed} step=${res.violation?.stepIndex} action=${JSON.stringify(res.violation?.action)}: ${res.violation?.message}`);
        }
      } finally {
        if (activeState) {
          const st = activeState as RefState & { _imgHost: HTMLDivElement; _imgRoot: Root };
          await act(async () => {
            for (const r of st.pendingLists) if (!r.settled) { r.settled = true; r.deferred.resolve(new Response(JSON.stringify({ artifacts: [] }), { status: 200 })); }
            for (const b of st.pendingBlobs) if (!b.settled) { b.settled = true; b.deferred.resolve(new Response(new Uint8Array([1]), { status: 200 })); }
          });
          await settle();
          await act(async () => {
            st.rootEl.unmount();
            st._imgRoot.unmount();
          });
          st.hostEl.remove();
          st._imgHost.remove();
          activeState = null;
        }
      }
    }

    expect(cov.staleListDropped).toBeGreaterThan(0);
    expect(cov.staleListErrorDropped).toBeGreaterThan(0);
    expect(cov.blobAbortedOnRemoval).toBeGreaterThan(0);
    expect(cov.staleBlobErrorAfterReload).toBeGreaterThan(0);
    expect(cov.staleBlobSuccessAfterReload).toBeGreaterThan(0);
    expect(cov.retryAfterFailure).toBeGreaterThan(0);
    expect(cov.parallelBoundHit).toBeGreaterThan(0);
  });
});
