// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../i18n";
import { setToken } from "../../lib/api";
import { resetManagerChoice } from "../../lib/manager-choice";
import { resetRoster, setRoster } from "../../lib/managers";
import { runMbtAsync } from "../../test/mbt-engine";
import type { ExternalBinding, ExternalPolicy, ExternalRef } from "./api";
import { ChannelDefaultsDialog } from "./ChannelDefaultsDialog";
import { ExternalSourceConnections } from "./ExternalSourceConnections";
import { useExternalWrite } from "./useExternalWrite";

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

async function flush(): Promise<void> {
  await act(async () => {
    for (let i = 0; i < 6; i++) await Promise.resolve();
    await new Promise((r) => setTimeout(r, 0));
  });
}

function buttonByText(label: string, scope: ParentNode = document): HTMLButtonElement | undefined {
  return [...scope.querySelectorAll<HTMLButtonElement>("button")].find(
    (b) => b.textContent?.trim() === label,
  );
}

const CHANNEL_A: ExternalRef = { provider: "lark", channel: "ch-a" };
const CHANNEL_B: ExternalRef = { provider: "lark", channel: "ch-b" };

const BINDING_A1: ExternalBinding = {
  id: "bind-a1",
  external_ref: { provider: "lark", channel: "1", container: { kind: "chat", id: "chat/Alpha-1" } },
  target_kind: "todo",
  target_id: "todo-a",
  policy: {},
};

const BINDING_A2: ExternalBinding = {
  id: "bind-a2",
  external_ref: { provider: "lark", channel: "1", container: { kind: "chat", id: "chat/Alpha-2" } },
  target_kind: "todo",
  target_id: "todo-a",
  policy: {},
};

const BINDING_B1: ExternalBinding = {
  id: "bind-b1",
  external_ref: { provider: "lark", channel: "2", container: { kind: "chat", id: "chat/Beta-1" } },
  target_kind: "todo",
  target_id: "todo-b",
  policy: {},
};

let host: HTMLDivElement;
let root: Root;

function applyRoster() {
  setRoster({
    default: "mgr-a",
    managers: [
      { id: "mgr-a", name: "Alpha Manager", online: true },
      { id: "mgr-b", name: "Beta Manager", online: true },
    ],
  });
}

beforeEach(async () => {
  await initI18n("en");
  localStorage.clear();
  resetManagerChoice();
  vi.stubGlobal("matchMedia", (query: string) => ({
    matches: false,
    media: query,
    addListener() {},
    removeListener() {},
    addEventListener() {},
    removeEventListener() {},
  }));
  setToken("ext-owner-1");
  applyRoster();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.unstubAllGlobals();
  resetRoster();
  resetManagerChoice();
});

describe("useExternalWrite credential-owner and scope fencing", () => {
  it("clears busy immediately on credential owner switch and isolates late settlement from subsequent writes", async () => {
    let latest!: ReturnType<typeof useExternalWrite>;
    function Probe() {
      latest = useExternalWrite();
      return null;
    }

    await act(async () => {
      root.render(<Probe />);
    });

    const first = deferred<string>();
    const firstDone = vi.fn();
    await act(async () => {
      void latest.write(() => first.promise, firstDone);
    });
    expect(latest.busy).toBe(true);

    // Switch credential owner while first write is still in flight.
    await act(async () => {
      setToken("ext-owner-2");
    });
    await flush();

    // busy must NOT remain permanently locked after credential owner changes.
    expect(latest.busy).toBe(false);

    // Start a second write under owner 2 while owner 1's write is still pending.
    const second = deferred<string>();
    const secondDone = vi.fn();
    await act(async () => {
      void latest.write(() => second.promise, secondDone);
    });
    expect(latest.busy).toBe(true);

    // First (superseded) write settles late: must NOT call firstDone and must NOT clear second's busy state.
    await act(async () => {
      first.resolve("stale-result");
    });
    await flush();
    expect(firstDone).not.toHaveBeenCalled();
    expect(latest.busy).toBe(true);

    // Second write settles cleanly.
    await act(async () => {
      second.resolve("fresh-result");
    });
    await flush();
    expect(secondDone).toHaveBeenCalledWith("fresh-result");
    expect(latest.busy).toBe(false);
  });
});

describe("ExternalSourceConnections target and dialog fencing", () => {
  it("closes open disconnect dialog on target switch, isolates late deletes, and clears stale disconnect errors across bindings", async () => {
    interface PendingDelete {
      id: string;
      manager: string;
      d: Deferred<Response>;
    }
    const deletes: PendingDelete[] = [];
    let failFirstDelete = true;

    vi.stubGlobal("fetch", vi.fn((rawUrl: string, init: RequestInit = {}) => {
      const url = new URL(rawUrl, "https://app.example.test");
      const path = url.pathname.replace(/^\/api\/v1/, "");
      const method = init.method ?? "GET";
      const manager = new Headers(init.headers).get("X-Persona-Manager") ?? "";
      if (path === "/assistant/external-source-bindings" && method === "GET") {
        const targetId = url.searchParams.get("target_id");
        const bindings = targetId === "todo-a" ? [BINDING_A1, BINDING_A2] : [BINDING_B1];
        return Promise.resolve(Response.json({ bindings }));
      }
      if (path.startsWith("/assistant/external-source-bindings/") && method === "DELETE") {
        const id = path.split("/").at(-1)!;
        if (failFirstDelete) {
          failFirstDelete = false;
          return Promise.resolve(Response.json({ error: "first delete refused" }, { status: 500 }));
        }
        const d = deferred<Response>();
        deletes.push({ id, manager, d });
        return d.promise;
      }
      return Promise.resolve(Response.json({}));
    }));

    await act(async () => {
      root.render(<ExternalSourceConnections manager="mgr-a" kind="todo" id="todo-a" title="Alpha" />);
    });
    await flush();

    // Open Disconnect on Binding A1 and trigger a failed delete.
    const disconnectBtns = [...host.querySelectorAll<HTMLButtonElement>("button")].filter(
      (b) => b.textContent?.trim() === "Disconnect",
    );
    expect(disconnectBtns).toHaveLength(2);
    await act(async () => {
      disconnectBtns[0].click();
    });
    const dialog1 = document.querySelector<HTMLElement>('[role="dialog"]')!;
    await act(async () => {
      buttonByText("Disconnect", dialog1)!.click();
    });
    await flush();
    expect(dialog1.querySelector('[role="alert"]')?.textContent).toContain("first delete refused");

    // Cancel and open Disconnect on Binding A2 — stale error from A1 must NOT linger.
    await act(async () => {
      buttonByText("Cancel", dialog1)!.click();
    });
    await act(async () => {
      disconnectBtns[1].click();
    });
    const dialog2 = document.querySelector<HTMLElement>('[role="dialog"]')!;
    expect(dialog2.querySelector('[role="alert"]')).toBeNull();

    // Start Disconnect on Binding A2 (kept in flight), then switch target to todo-b on mgr-b.
    await act(async () => {
      buttonByText("Disconnect", dialog2)!.click();
    });
    expect(deletes).toHaveLength(1);
    expect(deletes[0].id).toBe("bind-a2");
    expect(deletes[0].manager).toBe("mgr-a");

    await act(async () => {
      root.render(<ExternalSourceConnections manager="mgr-b" kind="todo" id="todo-b" title="Beta" />);
    });
    await flush();

    // Target A's Disconnect dialog must be closed immediately on target switch.
    expect(document.querySelector('[role="dialog"]')).toBeNull();
    expect(host.textContent).toContain("Beta-1");

    // Late rejection of Target A's delete must not poison Target B's subsequent Disconnect dialog.
    await act(async () => {
      deletes[0].d.resolve(Response.json({ error: "stale A2 failure" }, { status: 500 }));
    });
    await flush();

    await act(async () => {
      buttonByText("Disconnect", host)!.click();
    });
    const dialogB = document.querySelector<HTMLElement>('[role="dialog"]')!;
    expect(dialogB.querySelector('[role="alert"]')).toBeNull();
    expect(buttonByText("Cancel", dialogB)!.disabled).toBe(false);
  });
});

describe("ChannelDefaultsDialog channel-switch and owner-switch fencing", () => {
  it("clears stale save error when switching channels and unblocks Cancel when credential owner changes mid-save", async () => {
    const saves: Array<{ ref: ExternalRef; d: Deferred<Response> }> = [];
    let failFirstSave = true;

    vi.stubGlobal("fetch", vi.fn((rawUrl: string, init: RequestInit = {}) => {
      const url = new URL(rawUrl, "https://app.example.test");
      const path = url.pathname.replace(/^\/api\/v1/, "");
      const method = init.method ?? "GET";
      if (path === "/assistant/external-source-policies") {
        const ref = JSON.parse(url.searchParams.get("external_ref") ?? "null") as ExternalRef;
        if (method === "GET") {
          const policy: ExternalPolicy = { mode: "realtime" };
          return Promise.resolve(Response.json({ external_ref: ref, policy }));
        }
        if (method === "PUT") {
          if (failFirstSave) {
            failFirstSave = false;
            return Promise.resolve(Response.json({ error: "channel A rejected" }, { status: 500 }));
          }
          const d = deferred<Response>();
          saves.push({ ref, d });
          return d.promise;
        }
      }
      return Promise.resolve(Response.json({}));
    }));

    const onClose = vi.fn();
    const onSaved = vi.fn();
    const choices = [
      { ref: CHANNEL_A, label: "Channel A" },
      { ref: CHANNEL_B, label: "Channel B" },
    ];

    await act(async () => {
      root.render(<ChannelDefaultsDialog manager="mgr-a" channels={choices} onClose={onClose} onSaved={onSaved} />);
    });
    await flush();

    const dlg = document.querySelector<HTMLElement>('[role="dialog"]')!;
    // Modify policy (Restore defaults clears mode -> dirty) and save -> fails.
    await act(async () => {
      buttonByText("Restore defaults", dlg)!.click();
    });
    await act(async () => {
      buttonByText("Save", dlg)!.click();
    });
    await flush();
    expect(dlg.querySelector('[role="alert"]')?.textContent).toContain("channel A rejected");

    // Switch to Channel B via the channel selector -> stale error from Channel A must disappear.
    const channelSelect = dlg.querySelector<HTMLSelectElement>("select")!;
    const chBVal = [...channelSelect.options].find((o) => o.textContent === "Channel B")!.value;
    await act(async () => {
      Object.getOwnPropertyDescriptor(HTMLSelectElement.prototype, "value")!.set!.call(channelSelect, chBVal);
      channelSelect.dispatchEvent(new Event("change", { bubbles: true }));
    });
    await flush();
    expect(dlg.querySelector('[role="alert"]')).toBeNull();

    // Start a save on Channel B, then switch credential owner mid-save.
    await act(async () => {
      buttonByText("Restore defaults", dlg)!.click();
    });
    await act(async () => {
      buttonByText("Save", dlg)!.click();
    });
    expect(saves).toHaveLength(1);
    expect(buttonByText("Cancel", dlg)!.disabled).toBe(true);

    await act(async () => {
      setToken("ext-owner-2");
    });
    await flush();

    // Cancel must immediately unblock after owner change, and late save settlement must not call onSaved/onClose.
    expect(buttonByText("Cancel", dlg)!.disabled).toBe(false);
    await act(async () => {
      saves[0].d.resolve(Response.json({ external_ref: CHANNEL_B, policy: {} }));
    });
    await flush();
    expect(onSaved).not.toHaveBeenCalled();
    expect(onClose).not.toHaveBeenCalled();
  });
});

describe("MBT: ExternalSourceConnections fencing", () => {
  it("preserves dialog liveness, error isolation, and manager-binding match across seeded target/owner switches", async () => {
    const cov = {
      targetSwitchDuringDelete: 0,
      ownerSwitchDuringDelete: 0,
      staleDeleteSettled: 0,
      freshDeleteSucceeded: 0,
      errorClearedOnReopen: 0,
    };

    const seeds = Array.from({ length: 20 }, (_, i) => i + 1);
    for (const seed of seeds) {
      let target: "A" | "B" = "A";
      let ownerSeq = 1;
      setToken(`mbt-ext-owner-${seed}-${ownerSeq}`);
      applyRoster();
      let wrongManagerDeletes = 0;

      interface PendingDel {
        id: string;
        manager: string;
        ownerAtStart: number;
        targetAtStart: "A" | "B";
        d: Deferred<Response>;
        settled: boolean;
      }
      const pendingDeletes: PendingDel[] = [];
      let deleteCounter = 0;

      vi.stubGlobal("fetch", vi.fn((rawUrl: string, init: RequestInit = {}) => {
        const url = new URL(rawUrl, "https://app.example.test");
        const path = url.pathname.replace(/^\/api\/v1/, "");
        const method = init.method ?? "GET";
        const manager = new Headers(init.headers).get("X-Persona-Manager") ?? "";
        if (path === "/managers" && method === "GET") {
          return Promise.resolve(Response.json({
            default: "mgr-a",
            managers: [
              { id: "mgr-a", name: "Alpha Manager", online: true },
              { id: "mgr-b", name: "Beta Manager", online: true },
            ],
          }));
        }
        if (path === "/assistant/external-source-bindings" && method === "GET") {
          const targetId = url.searchParams.get("target_id");
          const bindings = targetId === "todo-a" ? [BINDING_A1, BINDING_A2] : [BINDING_B1];
          return Promise.resolve(Response.json({ bindings }));
        }
        if (path.startsWith("/assistant/external-source-bindings/") && method === "DELETE") {
          const id = path.split("/").at(-1)!;
          if ((manager === "mgr-a" && !id.startsWith("bind-a")) || (manager === "mgr-b" && !id.startsWith("bind-b"))) {
            wrongManagerDeletes += 1;
          }
          const d = deferred<Response>();
          deleteCounter += 1;
          pendingDeletes.push({
            id,
            manager,
            ownerAtStart: ownerSeq,
            targetAtStart: target,
            d,
            settled: false,
          });
          return d.promise;
        }
        return Promise.resolve(Response.json({}));
      }));

      const renderCurrent = async () => {
        const mgr = target === "A" ? "mgr-a" : "mgr-b";
        const id = target === "A" ? "todo-a" : "todo-b";
        const title = target === "A" ? "Alpha" : "Beta";
        await act(async () => {
          root.render(<ExternalSourceConnections manager={mgr} kind="todo" id={id} title={title} />);
        });
        await vi.waitFor(async () => {
          await act(async () => {
            await Promise.resolve();
          });
          const btns = [...host.querySelectorAll<HTMLButtonElement>("button")].filter(
            (b) => b.textContent?.trim() === "Disconnect",
          );
          expect(btns.length).toBeGreaterThan(0);
        });
      };

      await renderCurrent();

      type Action =
        | { type: "openDisconnect"; idx: number }
        | { type: "confirmDelete" }
        | { type: "cancelDialog" }
        | { type: "switchTarget" }
        | { type: "switchOwner" }
        | { type: "settleDelete"; idx: number; ok: boolean };

      const result = await runMbtAsync<Record<string, never>, Action, Record<string, never>>(
        {
          name: "ExternalSourceConnections.fencing",
          initial: () => ({}),
          actions: (_state, rng) => {
            const dlg = document.querySelector<HTMLElement>('[role="dialog"]');
            const openPending = pendingDeletes.filter((p) => !p.settled);
            const hasActiveCurrentDelete = openPending.some(
              (p) => p.ownerAtStart === ownerSeq && p.targetAtStart === target,
            );
            const choices: Action[] = [
              { type: "switchTarget" },
              { type: "switchOwner" },
            ];
            if (!dlg) {
              const btns = [...host.querySelectorAll<HTMLButtonElement>("button")].filter(
                (b) => b.textContent?.trim() === "Disconnect",
              );
              if (btns.length > 0) {
                const idx = rng.int(btns.length);
                choices.push({ type: "openDisconnect", idx }, { type: "openDisconnect", idx }, { type: "openDisconnect", idx });
              }
            } else if (!hasActiveCurrentDelete) {
              choices.push({ type: "confirmDelete" }, { type: "confirmDelete" }, { type: "confirmDelete" }, { type: "cancelDialog" });
            } else {
              choices.push({ type: "switchTarget" }, { type: "switchOwner" });
            }
            if (openPending.length > 0) {
              const idx = rng.int(openPending.length);
              choices.push(
                { type: "settleDelete", idx, ok: true },
                { type: "settleDelete", idx, ok: false },
              );
            }
            return choices;
          },
          step: async (state, action) => {
            const openPending = pendingDeletes.filter((p) => !p.settled);
            if (action.type === "openDisconnect") {
              const btns = [...host.querySelectorAll<HTMLButtonElement>("button")].filter(
                (b) => b.textContent?.trim() === "Disconnect",
              );
              if (btns.length > 0) {
                const btn = btns[action.idx % btns.length];
                await act(async () => {
                  btn.click();
                });
                const dlg = document.querySelector<HTMLElement>('[role="dialog"]');
                if (dlg && !dlg.querySelector('[role="alert"]') && deleteCounter > 0) {
                  cov.errorClearedOnReopen += 1;
                }
              }
            } else if (action.type === "confirmDelete") {
              const dlg = document.querySelector<HTMLElement>('[role="dialog"]');
              const delBtn = dlg ? buttonByText("Disconnect", dlg) : undefined;
              if (delBtn && !delBtn.disabled) {
                await act(async () => {
                  delBtn.click();
                });
                await flush();
              }
            } else if (action.type === "cancelDialog") {
              const dlg = document.querySelector<HTMLElement>('[role="dialog"]');
              const cancelBtn = dlg ? buttonByText("Cancel", dlg) : undefined;
              if (cancelBtn && !cancelBtn.disabled) {
                await act(async () => {
                  cancelBtn.click();
                });
              }
            } else if (action.type === "switchTarget") {
              if (openPending.some((p) => p.targetAtStart === target && p.ownerAtStart === ownerSeq)) {
                cov.targetSwitchDuringDelete += 1;
              }
              target = target === "A" ? "B" : "A";
              await renderCurrent();
            } else if (action.type === "switchOwner") {
              if (openPending.some((p) => p.targetAtStart === target && p.ownerAtStart === ownerSeq)) {
                cov.ownerSwitchDuringDelete += 1;
              }
              ownerSeq += 1;
              await act(async () => {
                setToken(`mbt-ext-owner-${seed}-${ownerSeq}`);
                applyRoster();
              });
              await flush();
            } else if (action.type === "settleDelete" && openPending.length > 0) {
              const pick = openPending[action.idx % openPending.length];
              const isStale = pick.ownerAtStart !== ownerSeq || pick.targetAtStart !== target;
              pick.settled = true;
              await act(async () => {
                if (action.ok) {
                  pick.d.resolve(new Response(null, { status: 204 }));
                } else {
                  pick.d.resolve(Response.json({ error: `err-${pick.id}` }, { status: 500 }));
                }
              });
              await flush();
              if (isStale) cov.staleDeleteSettled += 1;
              else if (action.ok) cov.freshDeleteSucceeded += 1;
            }
            return { state, observed: {} };
          },
          invariants: () => {
            const violations: string[] = [];
            if (wrongManagerDeletes > 0) {
              violations.push(`deleted binding under mismatched manager (${wrongManagerDeletes} times)`);
            }
            const dlg = document.querySelector<HTMLElement>('[role="dialog"]');
            if (dlg) {
              const hasActiveCurrentDelete = pendingDeletes.some(
                (p) => !p.settled && p.ownerAtStart === ownerSeq && p.targetAtStart === target,
              );
              const cancelBtn = buttonByText("Cancel", dlg);
              if (!hasActiveCurrentDelete && cancelBtn?.disabled) {
                violations.push("Cancel button stuck disabled with no active delete for current owner/target");
              }
              const foreignChat = target === "A" ? "Beta-1" : "Alpha-";
              if (dlg.textContent?.includes(foreignChat)) {
                violations.push(`foreign binding ${foreignChat} shown in Disconnect dialog for target ${target}`);
              }
            }
            return violations;
          },
        },
        seed,
        { steps: 25 },
      );

      expect(result.ok, result.violation ? result.violation.message : undefined).toBe(true);
      act(() => root.unmount());
      root = createRoot(host);
    }

    expect(cov.targetSwitchDuringDelete).toBeGreaterThan(0);
    expect(cov.ownerSwitchDuringDelete).toBeGreaterThan(0);
    expect(cov.staleDeleteSettled).toBeGreaterThan(0);
    expect(cov.freshDeleteSucceeded).toBeGreaterThan(0);
    expect(cov.errorClearedOnReopen).toBeGreaterThan(0);
  });
});
