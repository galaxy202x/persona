// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n, t } from "../../i18n";
import { setToken } from "../../lib/api";
import { resetInboxForTests } from "../../lib/inbox";
import { resetManagerChoice } from "../../lib/manager-choice";
import { resetRoster, setRoster } from "../../lib/managers";
import { getState } from "../../lib/store";
import { runMbtAsync, type AsyncMbtModel, type Prng } from "../../test/mbt-engine";
import type { ExternalBinding, ExternalPolicy, ExternalRef } from "./api";
import { ExternalSourceBindingEditor } from "./ExternalSourceBindingEditor";
import { ExternalSourceSettings } from "./ExternalSourceSettings";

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

function switchCredentialFromAnotherTab(nextToken: string): void {
  const prev = localStorage.getItem("persona.token");
  localStorage.setItem("persona.token", nextToken);
  localStorage.setItem("jarvis.token", nextToken);
  window.dispatchEvent(new StorageEvent("storage", {
    key: "persona.token",
    oldValue: prev,
    newValue: nextToken,
    storageArea: localStorage,
  }));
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

const BINDING_A: ExternalBinding = {
  id: "bind-a",
  external_ref: { provider: "lark", channel: "1", container: { kind: "chat", id: "chat/Alpha" } },
  target_kind: "direction",
  target_id: "dir-a",
  policy: { mode: "realtime" },
};

const BINDING_B: ExternalBinding = {
  id: "bind-b",
  external_ref: { provider: "lark", channel: "2", container: { kind: "chat", id: "chat/Beta" } },
  target_kind: "direction",
  target_id: "dir-b",
  policy: { mode: "digest", digest_interval_minutes: 30 },
};

const inherited = {
  policy: { mode: "digest", digest_interval_minutes: 60 } as ExternalPolicy,
  provenance: { mode: { source: "channel" }, digest_interval_minutes: { source: "channel" } },
};

interface PendingSave {
  id: number;
  bindingId: string;
  manager: string;
  body: unknown;
  d: Deferred<Response>;
}

let host: HTMLDivElement;
let root: Root;
let seq = 0;

function applyRoster() {
  setRoster({
    default: "mgr-a",
    managers: [
      { id: "mgr-a", name: "Alpha Manager", online: true },
      { id: "mgr-b", name: "Beta Manager", online: true },
    ],
  });
}

function installFetchMock(pendingSaves: PendingSave[], opts?: { failFirstSave?: boolean }) {
  let nextSaveId = 1;
  let failNext = opts?.failFirstSave ?? false;
  vi.stubGlobal("fetch", vi.fn((rawUrl: string, init: RequestInit = {}) => {
    const url = new URL(rawUrl, "https://app.example.test");
    const path = url.pathname.replace(/^\/api\/v1/, "");
    const method = init.method ?? "GET";
    const manager = new Headers(init.headers).get("X-Persona-Manager") ?? "";
    const externalRef = JSON.parse(url.searchParams.get("external_ref") ?? "null") as ExternalRef | null;

    if (path === "/managers" && method === "GET") {
      return Promise.resolve(Response.json({
        default: "mgr-a",
        managers: [
          { id: "mgr-a", name: "Alpha Manager", online: true },
          { id: "mgr-b", name: "Beta Manager", online: true },
        ],
      }));
    }
    if (path === "/inbox") {
      return Promise.resolve(Response.json({ items: [], cursor: "full" }));
    }
    if (path === "/assistant/leaders") {
      const leaders = manager === "mgr-b"
        ? [{ id: "dir-b", name: "Beta Direction" }]
        : [{ id: "dir-a", name: "Alpha Direction" }];
      return Promise.resolve(Response.json({ leaders }));
    }
    if (path === "/assistant/external-source-policies/effective") {
      return Promise.resolve(Response.json({ external_ref: externalRef, ...inherited }));
    }
    if (path === "/assistant/external-source-policies" && method === "GET") {
      return Promise.resolve(Response.json({ external_ref: externalRef, policy: { mode: "realtime" } }));
    }
    if (path === "/assistant/external-source-bindings/lookup") {
      return Promise.resolve(Response.json({ path: [externalRef], matches: [] }));
    }
    if (path === "/assistant/external-source-bindings/summary") {
      const binding = manager === "mgr-b" ? BINDING_B : BINDING_A;
      return Promise.resolve(Response.json({
        bindings: [{ ...binding, source: "explicit", binding_id: binding.id }],
      }));
    }
    if (path.startsWith("/assistant/external-source-bindings/") && method === "PUT") {
      const bindingId = path.split("/").at(-1)!;
      if (failNext) {
        failNext = false;
        return Promise.resolve(Response.json({ error: "save rejected for bind-a" }, { status: 500 }));
      }
      const d = deferred<Response>();
      pendingSaves.push({
        id: nextSaveId++,
        bindingId,
        manager,
        body: typeof init.body === "string" ? JSON.parse(init.body) : null,
        d,
      });
      return d.promise;
    }
    return Promise.resolve(Response.json({}));
  }));
}

beforeEach(async () => {
  resetInboxForTests();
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
  setToken(`ext-editor-owner-a-${++seq}`);
  applyRoster();
  Object.assign(getState(), {
    todos: [],
    todosLoaded: true,
    todosSupported: true,
    features: [],
    sessions: {},
    machines: [],
    assistant: { manager: "mgr-a", todos_v2: false },
  });
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.unstubAllGlobals();
  resetInboxForTests();
  resetRoster();
  resetManagerChoice();
});

describe("ExternalSourceBindingEditor scope and credential fencing", () => {
  it("resets form fields and fences in-flight saves/errors when binding or manager changes in place", async () => {
    const saves: PendingSave[] = [];
    installFetchMock(saves, { failFirstSave: true });
    const onClose = vi.fn();
    const onSaved = vi.fn();

    await act(async () => {
      root.render(
        <ExternalSourceBindingEditor
          manager="mgr-a"
          binding={BINDING_A}
          onClose={onClose}
          onSaved={onSaved}
        />,
      );
    });
    await flush();

    // 1. Trigger a failed save on BINDING_A so an error alert is displayed.
    const dlgA = document.querySelector<HTMLElement>('[role="dialog"]')!;
    await vi.waitFor(() => expect(buttonByText("Save", dlgA)!.disabled).toBe(false));
    await act(async () => {
      buttonByText("Save", dlgA)!.click();
    });
    await flush();
    expect(dlgA.querySelector('[role="alert"]')?.textContent).toContain("save rejected for bind-a");

    // 2. Start a second save on BINDING_A (kept in flight), then switch props to BINDING_B on mgr-b.
    await act(async () => {
      buttonByText("Save", dlgA)!.click();
    });
    expect(saves).toHaveLength(1);
    expect(saves[0]!.bindingId).toBe("bind-a");
    expect(buttonByText("Cancel", dlgA)!.disabled).toBe(true);

    await act(async () => {
      root.render(
        <ExternalSourceBindingEditor
          manager="mgr-b"
          binding={BINDING_B}
          onClose={onClose}
          onSaved={onSaved}
        />,
      );
    });
    await flush();

    // Form must reflect BINDING_B (channel "2", target dir-b), clear BINDING_A's error, and unlock Cancel immediately.
    const dlgB = document.querySelector<HTMLElement>('[role="dialog"]')!;
    const inputs = [...dlgB.querySelectorAll<HTMLInputElement>("input")].map((i) => i.value);
    const selects = [...dlgB.querySelectorAll<HTMLSelectElement>("select")].map((s) => s.value);
    expect(inputs).toContain("2");
    expect(inputs).not.toContain("1");
    expect(selects).toContain("dir-b");
    expect(selects).not.toContain("dir-a");
    expect(dlgB.querySelector('[role="alert"]')).toBeNull();
    expect(buttonByText("Cancel", dlgB)!.disabled).toBe(false);

    // 3. Late resolution of BINDING_A's in-flight save must NOT call onSaved or onClose for BINDING_B.
    await act(async () => {
      saves[0]!.d.resolve(Response.json(BINDING_A));
    });
    await flush();
    expect(onSaved).not.toHaveBeenCalled();
    expect(onClose).not.toHaveBeenCalled();
  });

  it("retires an open ExternalSourceBindingEditor on cross-tab credential switch and blocks pre-event stale saves", async () => {
    const saves: PendingSave[] = [];
    installFetchMock(saves);
    const onClose = vi.fn();
    const onSaved = vi.fn();

    await act(async () => {
      root.render(
        <ExternalSourceBindingEditor
          manager="mgr-a"
          binding={BINDING_A}
          onClose={onClose}
          onSaved={onSaved}
        />,
      );
    });
    await flush();

    const dlg = document.querySelector<HTMLElement>('[role="dialog"]')!;
    await vi.waitFor(() => expect(buttonByText("Save", dlg)!.disabled).toBe(false));

    // Start a save under Owner A, then switch credentials from another tab.
    await act(async () => {
      buttonByText("Save", dlg)!.click();
    });
    expect(saves).toHaveLength(1);

    await act(async () => {
      switchCredentialFromAnotherTab(`ext-editor-owner-b-${++seq}`);
    });
    await flush();

    // Dialog must immediately retire (return null) and notify onClose once so Account A's binding is never shown or editable.
    expect(document.querySelector('[role="dialog"]')).toBeNull();
    expect(onClose).toHaveBeenCalledTimes(1);

    // Late resolution of Owner A's save must NOT call onSaved or a second onClose.
    await act(async () => {
      saves[0]!.d.resolve(Response.json(BINDING_A));
    });
    await flush();
    expect(onSaved).not.toHaveBeenCalled();
    expect(onClose).toHaveBeenCalledTimes(1);

    // Fresh open under Owner B, then another tab overwrites localStorage BEFORE storage event arrives.
    act(() => root.render(null));
    onClose.mockClear();
    await act(async () => {
      root.render(
        <ExternalSourceBindingEditor
          manager="mgr-a"
          binding={BINDING_A}
          onClose={onClose}
          onSaved={onSaved}
        />,
      );
    });
    await flush();
    const dlg2 = document.querySelector<HTMLElement>('[role="dialog"]')!;
    await vi.waitFor(() => expect(buttonByText("Save", dlg2)!.disabled).toBe(false));

    const nextToken = `ext-editor-owner-c-${++seq}`;
    localStorage.setItem("persona.token", nextToken);
    localStorage.setItem("jarvis.token", nextToken);
    await act(async () => {
      buttonByText("Save", dlg2)!.click();
    });
    await flush();
    expect(saves).toHaveLength(1);
    expect(document.querySelector('[role="dialog"]')).toBeNull();
    expect(onClose).toHaveBeenCalledTimes(1);
  });
});

describe("ExternalSourceSettings credential fencing", () => {
  it("closes open ChannelDefaultsDialog and prevents hidden-dialog resurrection across cross-tab credential switches", async () => {
    installFetchMock([]);

    const renderSettings = async (manager: string) => {
      await act(async () => {
        root.render(<ExternalSourceSettings manager={manager} provider="lark" />);
      });
      await flush();
    };

    // 1. Open ChannelDefaultsDialog under Owner A on mgr-a.
    await renderSettings("mgr-a");
    const editBtnA = buttonByText("Edit defaults", host)!;
    expect(editBtnA).toBeDefined();
    await act(async () => editBtnA.click());
    await flush();
    expect(document.querySelector('[role="dialog"]')).not.toBeNull();

    // Cross-tab credential switch must immediately close ChannelDefaultsDialog.
    await act(async () => {
      switchCredentialFromAnotherTab(`ext-settings-owner-b-${++seq}`);
    });
    await flush();
    expect(document.querySelector('[role="dialog"]')).toBeNull();

    // 2. Hidden-dialog resurrection path: open under Owner B on mgr-a, switch to mgr-b (hiding dialog),
    // switch credentials via cross-tab StorageEvent to Owner C, then switch back to mgr-a.
    await renderSettings("mgr-a");
    await act(async () => buttonByText("Edit defaults", host)!.click());
    await flush();
    expect(document.querySelector('[role="dialog"]')).not.toBeNull();

    await renderSettings("mgr-b");
    expect(document.querySelector('[role="dialog"]')).toBeNull();

    await act(async () => {
      switchCredentialFromAnotherTab(`ext-settings-owner-c-${++seq}`);
    });
    await flush();

    await renderSettings("mgr-a");
    expect(document.querySelector('[role="dialog"]')).toBeNull();
  });
});

describe("MBT: ExternalSourceBindingEditor & ExternalSourceSettings fencing", () => {
  it("enforces zero cross-owner/cross-binding saves and zero dialog resurrections across bounded seeded interleavings", async () => {
    type BindingKey = "A" | "B";
    type Action =
      | { kind: "openEditor"; binding: BindingKey }
      | { kind: "switchBinding"; binding: BindingKey }
      | { kind: "saveEditor" }
      | { kind: "settleSave"; saveId: number; ok: boolean }
      | { kind: "openSettingsDefaults" }
      | { kind: "switchSettingsManager"; manager: "mgr-a" | "mgr-b" }
      | { kind: "switchOwner"; crossTab: boolean };

    interface TrackedSave {
      id: number;
      ownerSeq: number;
      bindingKey: BindingKey;
      d: Deferred<Response>;
    }

    interface ModelState {
      ownerSeq: number;
      editorOpen: boolean;
      editorBinding: BindingKey;
      editorBusySaveId: number | null;
      settingsManager: "mgr-a" | "mgr-b";
      settingsDialogOpen: boolean;
      pendingSaves: TrackedSave[];
      expectedSavedCalls: number;
      expectedCloseCalls: number;
    }

    const cov = {
      bindingSwitchDuringSave: 0,
      ownerSwitchDuringSave: 0,
      crossTabOwnerSwitchRetiredEditor: 0,
      crossTabOwnerSwitchClosedSettingsDialog: 0,
      staleSaveDropped: 0,
      freshSaveSucceeded: 0,
      freshSaveFailed: 0,
    };

    const runSeed = async (seed: number, steps: number) => {
      const rawSaves: PendingSave[] = [];
      const seenSaveIds = new Set<number>();
      installFetchMock(rawSaves);

      let ownerCounter = 1;
      let editorOpen = false;
      let editorBinding: BindingKey = "A";
      let settingsManager: "mgr-a" | "mgr-b" = "mgr-a";
      let savedCalls = 0;
      let closeCalls = 0;

      const renderTree = async () => {
        const b = editorBinding === "A" ? BINDING_A : BINDING_B;
        const mgr = editorBinding === "A" ? "mgr-a" : "mgr-b";
        await act(async () => {
          root.render(
            <div>
              <ExternalSourceSettings manager={settingsManager} provider="lark" />
              {editorOpen && (
                <ExternalSourceBindingEditor
                  manager={mgr}
                  binding={b}
                  onClose={() => {
                    closeCalls += 1;
                    editorOpen = false;
                  }}
                  onSaved={() => {
                    savedCalls += 1;
                  }}
                />
              )}
            </div>,
          );
        });
        await flush();
      };

      const model: AsyncMbtModel<
        ModelState,
        Action,
        {
          editorDialogVisible: boolean;
          settingsDialogVisible: boolean;
          editorShowsWrongChat: boolean;
          savedCalls: number;
          closeCalls: number;
        }
      > = {
        name: "external-source-binding-and-settings-fencing",
        async initial() {
          await act(async () => root.unmount());
          root = createRoot(host);
          ownerCounter = 1;
          editorOpen = false;
          editorBinding = "A";
          settingsManager = "mgr-a";
          savedCalls = 0;
          closeCalls = 0;
          setToken(`mbt-ext-ed-owner-${seed}-${ownerCounter}`);
          applyRoster();
          await renderTree();
          return {
            ownerSeq: ownerCounter,
            editorOpen: false,
            editorBinding: "A",
            editorBusySaveId: null,
            settingsManager: "mgr-a",
            settingsDialogOpen: false,
            pendingSaves: [],
            expectedSavedCalls: 0,
            expectedCloseCalls: 0,
          };
        },
        actions(s: ModelState, rng: Prng): readonly Action[] {
          const list: Action[] = [];
          if (!s.editorOpen) {
            list.push({ kind: "openEditor", binding: rng.pick(["A", "B"] as const) });
          } else {
            const other: BindingKey = s.editorBinding === "A" ? "B" : "A";
            list.push({ kind: "switchBinding", binding: other });
            if (s.editorBusySaveId === null) {
              list.push({ kind: "saveEditor" });
              list.push({ kind: "saveEditor" });
            }
          }
          if (!s.settingsDialogOpen && !s.editorOpen) {
            list.push({ kind: "openSettingsDefaults" });
          }
          const otherMgr = s.settingsManager === "mgr-a" ? "mgr-b" : "mgr-a";
          list.push({ kind: "switchSettingsManager", manager: otherMgr });
          list.push({ kind: "switchOwner", crossTab: rng.bool() });
          if (s.pendingSaves.length > 0) {
            const p = rng.pick(s.pendingSaves);
            list.push({ kind: "settleSave", saveId: p.id, ok: rng.bool() });
          }
          return list;
        },
        async step(s: ModelState, action: Action) {
          const next: ModelState = { ...s, pendingSaves: [...s.pendingSaves] };
          switch (action.kind) {
            case "openEditor": {
              editorOpen = true;
              editorBinding = action.binding;
              await renderTree();
              next.editorOpen = true;
              next.editorBinding = action.binding;
              next.editorBusySaveId = null;
              break;
            }
            case "switchBinding": {
              if (s.editorBusySaveId !== null) cov.bindingSwitchDuringSave += 1;
              editorBinding = action.binding;
              await renderTree();
              next.editorBinding = action.binding;
              next.editorBusySaveId = null;
              break;
            }
            case "saveEditor": {
              const dlgs = [...document.querySelectorAll<HTMLElement>('[role="dialog"]')];
              const editorTitle = t("external-sources.edit_binding");
              const editorDlg = dlgs.find((d) => d.textContent?.includes(editorTitle));
              const saveBtn = editorDlg ? buttonByText("Save", editorDlg) : undefined;
              if (saveBtn && !saveBtn.disabled) {
                await act(async () => saveBtn.click());
                const created = rawSaves.find((x) => !seenSaveIds.has(x.id));
                if (created) {
                  seenSaveIds.add(created.id);
                  next.pendingSaves.push({
                    id: created.id,
                    ownerSeq: s.ownerSeq,
                    bindingKey: s.editorBinding,
                    d: created.d,
                  });
                  next.editorBusySaveId = created.id;
                }
              }
              break;
            }
            case "settleSave": {
              const target = next.pendingSaves.find((x) => x.id === action.saveId)!;
              next.pendingSaves = next.pendingSaves.filter((x) => x.id !== action.saveId);
              const isCurrent =
                next.editorOpen &&
                next.editorBusySaveId === target.id &&
                target.ownerSeq === next.ownerSeq &&
                target.bindingKey === next.editorBinding;
              await act(async () => {
                if (action.ok) {
                  target.d.resolve(Response.json(target.bindingKey === "A" ? BINDING_A : BINDING_B));
                } else {
                  target.d.resolve(Response.json({ error: "Synthetic save failure" }, { status: 500 }));
                }
              });
              await flush();
              if (!isCurrent) {
                cov.staleSaveDropped += 1;
              } else if (action.ok) {
                cov.freshSaveSucceeded += 1;
                next.expectedSavedCalls += 1;
                next.expectedCloseCalls += 1;
                next.editorOpen = false;
                next.editorBusySaveId = null;
                await renderTree();
              } else {
                cov.freshSaveFailed += 1;
                next.editorBusySaveId = null;
              }
              break;
            }
            case "openSettingsDefaults": {
              const editBtn = buttonByText("Edit defaults", host);
              if (editBtn) {
                await act(async () => editBtn.click());
                await flush();
                next.settingsDialogOpen = true;
              }
              break;
            }
            case "switchSettingsManager": {
              settingsManager = action.manager;
              await renderTree();
              next.settingsManager = action.manager;
              next.settingsDialogOpen = false;
              break;
            }
            case "switchOwner": {
              if (s.editorBusySaveId !== null) cov.ownerSwitchDuringSave += 1;
              if (action.crossTab && s.editorOpen) cov.crossTabOwnerSwitchRetiredEditor += 1;
              if (action.crossTab && s.settingsDialogOpen) cov.crossTabOwnerSwitchClosedSettingsDialog += 1;
              ownerCounter += 1;
              const nextToken = `mbt-ext-ed-owner-${seed}-${ownerCounter}`;
              await act(async () => {
                if (action.crossTab) switchCredentialFromAnotherTab(nextToken);
                else setToken(nextToken);
                applyRoster();
              });
              await flush();
              next.ownerSeq = ownerCounter;
              if (s.editorOpen) {
                next.expectedCloseCalls += 1;
                next.editorOpen = false;
                next.editorBusySaveId = null;
                await renderTree();
              }
              next.settingsDialogOpen = false;
              break;
            }
          }

          const dlgs = [...document.querySelectorAll<HTMLElement>('[role="dialog"]')];
          const editorTitle = t("external-sources.edit_binding");
          const editorDlg = dlgs.find((d) => d.textContent?.includes(editorTitle));
          const settingsDlg = dlgs.find((d) => d !== editorDlg);
          const wrongChat = editorDlg
            ? [...editorDlg.querySelectorAll<HTMLSelectElement>("select")]
                .map((s) => s.value)
                .includes(next.editorBinding === "A" ? "dir-b" : "dir-a")
            : false;

          return {
            state: next,
            observed: {
              editorDialogVisible: Boolean(editorDlg),
              settingsDialogVisible: Boolean(settingsDlg),
              editorShowsWrongChat: wrongChat,
              savedCalls,
              closeCalls,
            },
          };
        },
        invariants({ stateAfter, observed }) {
          const errs: string[] = [];
          if (observed.editorDialogVisible !== stateAfter.editorOpen) {
            errs.push(`editorDialogVisible=${String(observed.editorDialogVisible)} expected=${String(stateAfter.editorOpen)}`);
          }
          if (observed.settingsDialogVisible !== stateAfter.settingsDialogOpen) {
            errs.push(`settingsDialogVisible=${String(observed.settingsDialogVisible)} expected=${String(stateAfter.settingsDialogOpen)}`);
          }
          if (observed.editorShowsWrongChat) {
            errs.push(`editor showed wrong chat for binding ${stateAfter.editorBinding}`);
          }
          if (observed.savedCalls !== stateAfter.expectedSavedCalls) {
            errs.push(`savedCalls=${observed.savedCalls} expected=${stateAfter.expectedSavedCalls}`);
          }
          if (observed.closeCalls !== stateAfter.expectedCloseCalls) {
            errs.push(`closeCalls=${observed.closeCalls} expected=${stateAfter.expectedCloseCalls}`);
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

    expect(cov.bindingSwitchDuringSave).toBeGreaterThan(0);
    expect(cov.ownerSwitchDuringSave).toBeGreaterThan(0);
    expect(cov.crossTabOwnerSwitchRetiredEditor).toBeGreaterThan(0);
    expect(cov.crossTabOwnerSwitchClosedSettingsDialog).toBeGreaterThan(0);
    expect(cov.staleSaveDropped).toBeGreaterThan(0);
    expect(cov.freshSaveSucceeded).toBeGreaterThan(0);
    expect(cov.freshSaveFailed).toBeGreaterThan(0);
  });
});
