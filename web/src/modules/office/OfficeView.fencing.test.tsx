// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n, t } from "../../i18n";
import { setToken } from "../../lib/api";
import { runMbtAsync, type AsyncMbtModel, type Prng } from "../../test/mbt-engine";
import { OfficeView } from "./OfficeView";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

interface Deferred<T> {
  promise: Promise<T>;
  resolve: (value: T) => void;
  reject: (err: unknown) => void;
}

function deferred<T>(): Deferred<T> {
  let resolve!: (value: T) => void;
  let reject!: (err: unknown) => void;
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

interface PendingConvert {
  id: number;
  url: string;
  ownerTag: string;
  epoch: number;
  filePath: string;
  signal?: AbortSignal;
  d: Deferred<Response>;
}

const signState = vi.hoisted(() => ({
  pending: [] as Array<{ id: number; url: string; ownerTag: string; epoch: number; signal?: AbortSignal; d: Deferred<string> }>,
  nextId: 1,
  immediate: true,
}));

vi.mock("../../lib/url-sign", async (orig) => ({
  ...(await orig<typeof import("../../lib/url-sign")>()),
  signURL: vi.fn((url: string, init?: { signal?: AbortSignal }) => {
    if (signState.immediate) return Promise.resolve(`${url}&signed=1`);
    const d = deferred<string>();
    signState.pending.push({
      id: signState.nextId++,
      url,
      ownerTag: currentOwnerTag,
      epoch: currentEpoch,
      signal: init?.signal,
      d,
    });
    return d.promise;
  }),
}));

const jsonResp = (value: unknown, status = 200) =>
  new Response(JSON.stringify(value), { status, headers: { "Content-Type": "application/json" } });

async function flush(): Promise<void> {
  for (let i = 0; i < 6; i++) {
    await act(async () => {
      await Promise.resolve();
    });
  }
}

let host: HTMLDivElement;
let root: Root;
let converts: PendingConvert[];
let nextConvertId: number;
let currentOwnerTag: string;
let currentEpoch: number;
let tokenSeq = 0;

function switchOwner(tag: string) {
  currentOwnerTag = tag;
  setToken(`office-${tag}-${++tokenSeq}`);
}

const docFile = (name: string, path: string) => ({
  name,
  path,
  size: 2048,
  stream: true,
  is_dir: false,
  truncated: false,
});

beforeEach(async () => {
  await initI18n("en");
  localStorage.clear();
  converts = [];
  nextConvertId = 1;
  currentEpoch = 1;
  signState.pending = [];
  signState.nextId = 1;
  signState.immediate = true;
  switchOwner("owner-a");
  vi.stubGlobal(
    "fetch",
    vi.fn((input: string | URL | Request, init?: RequestInit) => {
      const url = typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url;
      const parsed = new URL(url, "http://localhost");
      const filePath = parsed.searchParams.get("path") ?? "";
      const d = deferred<Response>();
      converts.push({
        id: nextConvertId++,
        url,
        ownerTag: currentOwnerTag,
        epoch: currentEpoch,
        filePath,
        signal: init?.signal ?? undefined,
        d,
      });
      return d.promise;
    }),
  );
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(async () => {
  await act(async () => root.unmount());
  host.remove();
  vi.unstubAllGlobals();
  vi.clearAllMocks();
});

describe("OfficeView credential and file scope fencing", () => {
  it("clears loaded PDF iframe, aborts in-flight conversion, and re-fetches on credential owner switch", async () => {
    const file = docFile("Report.doc", "/Report.doc");
    await act(async () => {
      root.render(<OfficeView mid="m1" file={file} onDownload={() => {}} />);
    });
    expect(converts).toHaveLength(1);

    // Owner A loads its converted PDF.
    await act(async () => {
      converts[0]!.d.resolve(jsonResp({ path: "/tmp/owner-a-secret.pdf" }));
    });
    await flush();
    const iframeA = host.querySelector("iframe");
    expect(iframeA?.getAttribute("src")).toContain("owner-a-secret.pdf");

    // Switch to Owner B: Owner A's iframe must vanish immediately and Owner B starts its own conversion.
    await act(async () => switchOwner("owner-b"));
    await flush();
    expect(host.querySelector("iframe")).toBeNull();
    expect(host.textContent).toContain(t("office.converting"));
    expect(converts).toHaveLength(2);
    const reqB = converts[1]!;

    // Switch to Owner C while Owner B's conversion is still in flight: Owner B must be aborted and ignored on resolve.
    await act(async () => switchOwner("owner-c"));
    await flush();
    expect(reqB.signal?.aborted).toBe(true);
    await act(async () => {
      reqB.d.resolve(jsonResp({ path: "/tmp/owner-b-stale.pdf" }));
    });
    await flush();
    expect(host.querySelector("iframe")).toBeNull();

    // Owner C resolves cleanly.
    const reqC = converts[2]!;
    await act(async () => {
      reqC.d.resolve(jsonResp({ path: "/tmp/owner-c-fresh.pdf" }));
    });
    await flush();
    expect(host.querySelector("iframe")?.getAttribute("src")).toContain("owner-c-fresh.pdf");
  });

  it("drops stale signURL resolution after credential switch and clears previous file synchronously on switch", async () => {
    signState.immediate = false;
    const fileA = docFile("Alpha.doc", "/Alpha.doc");
    const fileB = docFile("Beta.doc", "/Beta.doc");

    await act(async () => {
      root.render(<OfficeView mid="m1" file={fileA} onDownload={() => {}} />);
    });
    await act(async () => {
      converts[0]!.d.resolve(jsonResp({ path: "/tmp/alpha-owner-a.pdf" }));
    });
    await flush();
    expect(signState.pending).toHaveLength(1);
    const signA = signState.pending[0]!;

    // Switch owner while signURL is still pending.
    await act(async () => switchOwner("owner-b"));
    await flush();
    expect(signA.signal?.aborted).toBe(true);

    // Late signURL resolution from Owner A must not render Owner A's signed PDF URL.
    await act(async () => {
      signA.d.resolve("/api/v1/download?path=%2Ftmp%2Falpha-owner-a.pdf&token=owner-a");
    });
    await flush();
    expect(host.querySelector("iframe")).toBeNull();

    // Owner B resolves both convert and signURL cleanly.
    const reqB = converts[1]!;
    await act(async () => {
      reqB.d.resolve(jsonResp({ path: "/tmp/alpha-owner-b.pdf" }));
    });
    await flush();
    const signB = signState.pending[1]!;
    await act(async () => {
      signB.d.resolve("/api/v1/download?path=%2Ftmp%2Falpha-owner-b.pdf&token=owner-b");
    });
    await flush();
    expect(host.querySelector("iframe")?.getAttribute("src")).toContain("alpha-owner-b.pdf");

    // Switching to fileB must drop fileA's iframe immediately while fileB converts.
    await act(async () => {
      root.render(<OfficeView mid="m1" file={fileB} onDownload={() => {}} />);
    });
    expect(host.querySelector("iframe")).toBeNull();
    expect(host.textContent).toContain(t("office.converting"));
  });

  it("maintains strict owner and file isolation across bounded seeded convert/sign/switch interleavings", async () => {
    signState.immediate = false;
    const FILES = [docFile("One.doc", "/One.doc"), docFile("Two.doc", "/Two.doc")] as const;

    type Action =
      | { kind: "switchFile"; index: 0 | 1 }
      | { kind: "switchOwner" }
      | { kind: "settleConvert"; id: number; ok: boolean }
      | { kind: "settleSign"; id: number; ok: boolean };

    interface ModelState {
      owner: string;
      fileIndex: 0 | 1;
      epoch: number;
      shownPdfTag: string | null;
      hasError: boolean;
      pendingConverts: Array<{ id: number; epoch: number; tag: string }>;
      pendingSigns: Array<{ id: number; epoch: number; tag: string }>;
    }

    const cov = {
      ownerSwitchWhileLoaded: 0,
      ownerSwitchWhileConvertPending: 0,
      ownerSwitchWhileSignPending: 0,
      fileSwitchWhileLoaded: 0,
      staleConvertDropped: 0,
      staleSignDropped: 0,
      freshPdfShown: 0,
      freshErrorShown: 0,
    };

    const runSeed = async (seed: number, steps: number) => {
      let epochCounter = 1;
      const convertById = new Map<number, PendingConvert>();
      const signById = new Map<number, { id: number; d: Deferred<string> }>();
      const seenConvertIds = new Set<number>();
      const seenSignIds = new Set<number>();

      const captureConverts = () => {
        const added: Array<{ id: number; epoch: number; tag: string }> = [];
        for (const c of converts) {
          if (!seenConvertIds.has(c.id)) {
            seenConvertIds.add(c.id);
            convertById.set(c.id, c);
            added.push({ id: c.id, epoch: c.epoch, tag: `${c.ownerTag}-${c.filePath.replace("/", "")}-${c.id}` });
          }
        }
        return added;
      };

      const captureSigns = (epoch: number, tag: string) => {
        const added: Array<{ id: number; epoch: number; tag: string }> = [];
        for (const s of signState.pending) {
          if (!seenSignIds.has(s.id)) {
            seenSignIds.add(s.id);
            signById.set(s.id, { id: s.id, d: s.d });
            added.push({ id: s.id, epoch, tag });
          }
        }
        return added;
      };

      const model: AsyncMbtModel<
        ModelState,
        Action,
        { shownPdfTag: string | null; hasError: boolean }
      > = {
        name: "office-view-scope-fencing",
        async initial() {
          converts = [];
          nextConvertId = 1;
          signState.pending = [];
          signState.nextId = 1;
          convertById.clear();
          signById.clear();
          seenConvertIds.clear();
          seenSignIds.clear();
          epochCounter = 1;
          currentEpoch = 1;
          await act(async () => root.unmount());
          root = createRoot(host);
          const owner = `mbt-s${seed}-o1`;
          switchOwner(owner);
          await act(async () => {
            root.render(<OfficeView mid="m1" file={FILES[0]} onDownload={() => {}} />);
          });
          await flush();
          const added = captureConverts();
          return {
            owner,
            fileIndex: 0,
            epoch: epochCounter,
            shownPdfTag: null,
            hasError: false,
            pendingConverts: added,
            pendingSigns: [],
          };
        },
        actions(s: ModelState, rng: Prng): readonly Action[] {
          const list: Action[] = [
            { kind: "switchFile", index: s.fileIndex === 0 ? 1 : 0 },
            { kind: "switchOwner" },
          ];
          const activeConvert = s.pendingConverts.find((c) => c.epoch === s.epoch);
          const staleConverts = s.pendingConverts.filter((c) => c.epoch !== s.epoch);
          if (activeConvert) {
            list.push({ kind: "settleConvert", id: activeConvert.id, ok: rng.bool(0.8) });
            list.push({ kind: "settleConvert", id: activeConvert.id, ok: true });
          }
          if (staleConverts.length > 0) {
            const c = rng.pick(staleConverts);
            list.push({ kind: "settleConvert", id: c.id, ok: rng.bool(0.7) });
          }
          const activeSign = s.pendingSigns.find((p) => p.epoch === s.epoch);
          const staleSigns = s.pendingSigns.filter((p) => p.epoch !== s.epoch);
          if (activeSign) {
            list.push({ kind: "settleSign", id: activeSign.id, ok: rng.bool(0.8) });
            list.push({ kind: "settleSign", id: activeSign.id, ok: true });
          }
          if (staleSigns.length > 0) {
            const p = rng.pick(staleSigns);
            list.push({ kind: "settleSign", id: p.id, ok: rng.bool(0.7) });
          }
          return list;
        },
        async step(s: ModelState, action: Action) {
          const next: ModelState = {
            ...s,
            pendingConverts: [...s.pendingConverts],
            pendingSigns: [...s.pendingSigns],
          };

          switch (action.kind) {
            case "switchFile": {
              if (s.shownPdfTag !== null) cov.fileSwitchWhileLoaded += 1;
              epochCounter += 1;
              currentEpoch = epochCounter;
              await act(async () => {
                root.render(<OfficeView mid="m1" file={FILES[action.index]} onDownload={() => {}} />);
              });
              await flush();
              const added = captureConverts();
              next.fileIndex = action.index;
              next.epoch = epochCounter;
              next.shownPdfTag = null;
              next.hasError = false;
              next.pendingConverts.push(...added);
              break;
            }
            case "switchOwner": {
              if (s.shownPdfTag !== null) cov.ownerSwitchWhileLoaded += 1;
              if (s.pendingConverts.some((c) => c.epoch === s.epoch)) cov.ownerSwitchWhileConvertPending += 1;
              if (s.pendingSigns.some((p) => p.epoch === s.epoch)) cov.ownerSwitchWhileSignPending += 1;
              epochCounter += 1;
              currentEpoch = epochCounter;
              const owner = `mbt-s${seed}-o${epochCounter}`;
              await act(async () => switchOwner(owner));
              await flush();
              const added = captureConverts();
              next.owner = owner;
              next.epoch = epochCounter;
              next.shownPdfTag = null;
              next.hasError = false;
              next.pendingConverts.push(...added);
              break;
            }
            case "settleConvert": {
              const entry = next.pendingConverts.find((c) => c.id === action.id)!;
              next.pendingConverts = next.pendingConverts.filter((c) => c.id !== action.id);
              const req = convertById.get(action.id)!;
              convertById.delete(action.id);
              await act(async () => {
                if (action.ok) req.d.resolve(jsonResp({ path: `/tmp/${entry.tag}.pdf` }));
                else req.d.resolve(jsonResp({ error: "convert_failed" }, 400));
              });
              await flush();
              const addedSigns = captureSigns(entry.epoch, entry.tag);
              if (entry.epoch !== next.epoch) {
                cov.staleConvertDropped += 1;
                next.pendingSigns.push(...addedSigns);
              } else if (action.ok) {
                next.pendingSigns.push(...addedSigns);
              } else {
                cov.freshErrorShown += 1;
                next.hasError = true;
              }
              break;
            }
            case "settleSign": {
              const entry = next.pendingSigns.find((p) => p.id === action.id)!;
              next.pendingSigns = next.pendingSigns.filter((p) => p.id !== action.id);
              const req = signById.get(action.id)!;
              signById.delete(action.id);
              await act(async () => {
                if (action.ok) req.d.resolve(`/signed/${entry.tag}.pdf`);
                else req.d.resolve("");
              });
              await flush();
              if (entry.epoch !== next.epoch) {
                cov.staleSignDropped += 1;
              } else if (action.ok) {
                cov.freshPdfShown += 1;
                next.shownPdfTag = entry.tag;
                next.hasError = false;
              } else {
                cov.freshErrorShown += 1;
                next.hasError = true;
              }
              break;
            }
          }

          const src = host.querySelector("iframe")?.getAttribute("src") ?? "";
          const match = /\/signed\/(.+)\.pdf$/.exec(src);
          return {
            state: next,
            observed: {
              shownPdfTag: match ? match[1]! : null,
              hasError: host.textContent?.includes(t("office.convert_failed")) ?? false,
            },
          };
        },
        invariants({ stateAfter, observed }) {
          const errs: string[] = [];
          if (observed.shownPdfTag !== stateAfter.shownPdfTag) {
            errs.push(`shownPdfTag=${String(observed.shownPdfTag)} expected=${String(stateAfter.shownPdfTag)}`);
          }
          if (observed.hasError !== stateAfter.hasError) {
            errs.push(`hasError=${String(observed.hasError)} expected=${String(stateAfter.hasError)}`);
          }
          return errs;
        },
      };

      const res = await runMbtAsync(model, seed, { steps });
      expect(res.ok, res.violation ? JSON.stringify(res.violation) : undefined).toBe(true);
    };

    for (let seed = 1; seed <= 30; seed++) {
      await runSeed(seed, 25);
    }

    expect(cov.ownerSwitchWhileLoaded).toBeGreaterThan(0);
    expect(cov.ownerSwitchWhileConvertPending).toBeGreaterThan(0);
    expect(cov.ownerSwitchWhileSignPending).toBeGreaterThan(0);
    expect(cov.fileSwitchWhileLoaded).toBeGreaterThan(0);
    expect(cov.staleConvertDropped).toBeGreaterThan(0);
    expect(cov.staleSignDropped).toBeGreaterThan(0);
    expect(cov.freshPdfShown).toBeGreaterThan(0);
    expect(cov.freshErrorShown).toBeGreaterThan(0);
  });
});
