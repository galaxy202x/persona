// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../i18n";
import { MANAGER_HEADER } from "../../lib/manager-choice";
import {
  projectGroupID,
  projectGroupWorkspaceID,
  workspaceProjectID,
  type ProjectGroupsResult,
} from "../../lib/project-groups-wire";
import { runMbtAsync } from "../../test/mbt-engine";
import { ProjectGroups } from "./ProjectGroups";
import type { ProjectGroupTarget } from "./project-groups";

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

interface PendingFetch {
  id: number;
  url: string;
  manager: string;
  body: Record<string, unknown>;
  signal: AbortSignal | undefined;
  d: Deferred<Response>;
  settled: boolean;
}

function makeCatalog(tag: "A" | "B", revision: string): ProjectGroupsResult {
  const prefix = tag === "A" ? "alpha" : "beta";
  return {
    revision,
    groups: [
      {
        id: projectGroupID(`${prefix}-root`),
        name: `${tag} Root`,
        path: `${tag} Root`,
        can_delete: false,
        project_count: 0,
      },
      {
        id: projectGroupID(`${prefix}-notes`),
        name: `${tag} Notes`,
        path: `${tag} Root / ${tag} Notes`,
        parent_id: projectGroupID(`${prefix}-root`),
        can_delete: true,
        project_count: 1,
      },
    ],
    projects: [
      {
        id: workspaceProjectID(`${prefix}-proj`),
        name: `${tag} Project`,
        path: `/${prefix}/proj`,
        group_id: projectGroupID(`${prefix}-notes`),
      },
    ],
  };
}

const TARGET_A: ProjectGroupTarget = {
  manager: "mgr-a",
  machineId: "machine-a",
  workspaceId: projectGroupWorkspaceID("ws-a"),
};

const TARGET_B: ProjectGroupTarget = {
  manager: "mgr-b",
  machineId: "machine-b",
  workspaceId: projectGroupWorkspaceID("ws-b"),
};

let host: HTMLDivElement;
let root: Root;
let fetches: PendingFetch[];
let nextFetchId: number;

function buttonByText(label: string): HTMLButtonElement | undefined {
  return [...document.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent === label);
}

function changeEl(el: HTMLInputElement | HTMLSelectElement, value: string): Promise<void> {
  return act(async () => {
    Object.getOwnPropertyDescriptor(Object.getPrototypeOf(el), "value")!.set!.call(el, value);
    el.dispatchEvent(new Event(el instanceof HTMLInputElement ? "input" : "change", { bubbles: true }));
  });
}

async function flush(): Promise<void> {
  await act(async () => {
    await Promise.resolve();
    await Promise.resolve();
    await Promise.resolve();
  });
}

beforeEach(async () => {
  await initI18n("en");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  fetches = [];
  nextFetchId = 1;
  vi.stubGlobal("fetch", (url: string, init: RequestInit = {}) => {
    const d = deferred<Response>();
    const headers = new Headers(init.headers);
    const body = JSON.parse(String(init.body ?? "{}"));
    const entry: PendingFetch = {
      id: nextFetchId++,
      url,
      manager: headers.get(MANAGER_HEADER) ?? "",
      body,
      signal: init.signal ?? undefined,
      d,
      settled: false,
    };
    fetches.push(entry);
    return d.promise;
  });
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.unstubAllGlobals();
});

describe("ProjectGroups invalidation and target fencing", () => {
  it("unblocks Close and aborts in-flight write when enabled flips false mid-save", async () => {
    const onClose = vi.fn();
    const onChanged = vi.fn();
    let current = true;

    await act(async () => {
      root.render(
        <ProjectGroups
          target={TARGET_A}
          enabled={true}
          projectId={workspaceProjectID("alpha-proj")}
          isCurrent={() => current}
          onChanged={onChanged}
          onClose={onClose}
        />,
      );
    });

    expect(fetches).toHaveLength(1);
    await act(async () => {
      fetches[0].settled = true;
      fetches[0].d.resolve(Response.json(makeCatalog("A", "r1")));
    });
    await flush();

    // Change destination to alpha-root and submit Save.
    const destSelect = document.querySelectorAll<HTMLSelectElement>("select")[1]!;
    await changeEl(destSelect, "alpha-root");
    await act(async () => {
      buttonByText("Save")!.click();
    });
    expect(fetches).toHaveLength(2);
    const writeReq = fetches[1];
    expect(writeReq.body.op).toBe("move");
    expect(buttonByText("Close")!.disabled).toBe(true);

    // Target becomes invalidated while write is still in flight.
    await act(async () => {
      root.render(
        <ProjectGroups
          target={TARGET_A}
          enabled={false}
          projectId={workspaceProjectID("alpha-proj")}
          isCurrent={() => current}
          onChanged={onChanged}
          onClose={onClose}
        />,
      );
    });

    expect(writeReq.signal?.aborted).toBe(true);
    expect(document.querySelector('[role="alert"]')?.textContent).toBeTruthy();

    // Close must be immediately enabled even before the aborted promise settles.
    const closeBtn = buttonByText("Close");
    expect(closeBtn).toBeDefined();
    expect(closeBtn!.disabled).toBe(false);

    // Late resolution of the aborted write must not re-lock Close or invoke onChanged.
    await act(async () => {
      writeReq.settled = true;
      writeReq.d.resolve(Response.json(makeCatalog("A", "r2")));
    });
    await flush();

    expect(onChanged).not.toHaveBeenCalled();
    expect(buttonByText("Close")!.disabled).toBe(false);
    await act(async () => {
      buttonByText("Close")!.click();
    });
    expect(onClose).toHaveBeenCalledTimes(1);
  });

  it("clears delete confirmation and avoids stuck loading when invalidated or stale on mount", async () => {
    const onClose = vi.fn();
    const onChanged = vi.fn();

    // Mounting with enabled=false must not show loading or block Close.
    await act(async () => {
      root.render(
        <ProjectGroups
          target={TARGET_A}
          enabled={false}
          projectId={workspaceProjectID("alpha-proj")}
          isCurrent={() => true}
          onChanged={onChanged}
          onClose={onClose}
        />,
      );
    });
    expect(fetches).toHaveLength(0);
    expect(buttonByText("Close")!.disabled).toBe(false);

    // Enable, load catalog, enter delete confirmation.
    await act(async () => {
      root.render(
        <ProjectGroups
          target={TARGET_A}
          enabled={true}
          projectId={workspaceProjectID("alpha-proj")}
          isCurrent={() => true}
          onChanged={onChanged}
          onClose={onClose}
        />,
      );
    });
    expect(fetches).toHaveLength(1);
    await act(async () => {
      fetches[0].settled = true;
      fetches[0].d.resolve(Response.json(makeCatalog("A", "r1")));
    });
    await flush();

    await act(async () => {
      buttonByText("Delete")!.click();
    });
    await act(async () => {
      buttonByText("Delete group")!.click();
    });
    expect(buttonByText("Cancel")).toBeDefined();

    // Invalidate while confirmation dialog is open: button must become Close and close immediately.
    await act(async () => {
      root.render(
        <ProjectGroups
          target={TARGET_A}
          enabled={false}
          projectId={workspaceProjectID("alpha-proj")}
          isCurrent={() => true}
          onChanged={onChanged}
          onClose={onClose}
        />,
      );
    });
    expect(buttonByText("Cancel")).toBeUndefined();
    const closeBtn = buttonByText("Close")!;
    expect(closeBtn.disabled).toBe(false);
    await act(async () => {
      closeBtn.click();
    });
    expect(onClose).toHaveBeenCalledTimes(1);

    // Re-enabling must not resurrect the stale delete confirmation.
    await act(async () => {
      root.render(
        <ProjectGroups
          target={TARGET_A}
          enabled={true}
          projectId={workspaceProjectID("alpha-proj")}
          isCurrent={() => true}
          onChanged={onChanged}
          onClose={onClose}
        />,
      );
    });
    expect(buttonByText("Cancel")).toBeUndefined();
    expect(fetches).toHaveLength(2);
  });

  it("aborts old target requests and resets catalog/state when target changes while mounted", async () => {
    const onClose = vi.fn();
    const onChanged = vi.fn();

    await act(async () => {
      root.render(
        <ProjectGroups
          target={TARGET_A}
          enabled={true}
          projectId={workspaceProjectID("alpha-proj")}
          isCurrent={() => true}
          onChanged={onChanged}
          onClose={onClose}
        />,
      );
    });
    expect(fetches).toHaveLength(1);
    const reqA = fetches[0];
    expect(reqA.url).toContain("/machines/machine-a/");
    expect(reqA.manager).toBe("mgr-a");

    // Switch target to B while A's initial list is still in flight.
    await act(async () => {
      root.render(
        <ProjectGroups
          target={TARGET_B}
          enabled={true}
          projectId={workspaceProjectID("beta-proj")}
          isCurrent={() => true}
          onChanged={onChanged}
          onClose={onClose}
        />,
      );
    });
    expect(reqA.signal?.aborted).toBe(true);
    expect(fetches).toHaveLength(2);
    const reqB = fetches[1];
    expect(reqB.url).toContain("/machines/machine-b/");
    expect(reqB.manager).toBe("mgr-b");

    // Resolve B first, then resolve stale A late.
    await act(async () => {
      reqB.settled = true;
      reqB.d.resolve(Response.json(makeCatalog("B", "b-r1")));
    });
    await flush();
    expect(document.body.textContent).toContain("B Project");

    await act(async () => {
      reqA.settled = true;
      reqA.d.resolve(Response.json(makeCatalog("A", "a-r9")));
    });
    await flush();

    // Target B catalog must remain intact and stale A must never call onChanged.
    expect(document.body.textContent).toContain("B Project");
    expect(document.body.textContent).not.toContain("A Project");
    expect(onChanged).not.toHaveBeenCalled();

    // Switching back to A clears B's catalog while loading A cleanly.
    await act(async () => {
      root.render(
        <ProjectGroups
          target={TARGET_A}
          enabled={true}
          projectId={workspaceProjectID("alpha-proj")}
          isCurrent={() => true}
          onChanged={onChanged}
          onClose={onClose}
        />,
      );
    });
    expect(document.body.textContent).not.toContain("B Project");
    expect(fetches).toHaveLength(3);
    expect(fetches[2].url).toContain("/machines/machine-a/");
  });

  it("MBT: preserves Close liveness and target isolation across seeded invalidations, target switches, and out-of-order responses", async () => {
    const cov = {
      invalidatedDuringWrite: 0,
      closedWhileInvalidated: 0,
      staleResponseDropped: 0,
      targetSwitchDuringFlight: 0,
      reEnabledAfterInvalidation: 0,
      committedWrite: 0,
    };

    const seeds = Array.from({ length: 20 }, (_, i) => i + 1);
    for (const seed of seeds) {
      fetches = [];
      nextFetchId = 1;
      let targetTag: "A" | "B" = "A";
      let enabled = true;
      let current = true;
      let closeCount = 0;
      let revCounter = 1;
      let activeScopeId = 1;
      const onClose = () => {
        closeCount += 1;
      };
      const reqMeta = new Map<number, { tag: "A" | "B"; scopeId: number; op: string }>();
      let unauthorizedOnChanged = 0;
      const onChanged = () => {
        if (!enabled || !current) {
          unauthorizedOnChanged += 1;
        }
      };

      const renderCurrent = async () => {
        const tgt = targetTag === "A" ? TARGET_A : TARGET_B;
        const pid = workspaceProjectID(targetTag === "A" ? "alpha-proj" : "beta-proj");
        await act(async () => {
          root.render(
            <ProjectGroups
              target={tgt}
              enabled={enabled}
              projectId={pid}
              isCurrent={() => current}
              onChanged={onChanged}
              onClose={onClose}
            />,
          );
        });
        for (const f of fetches) {
          if (!reqMeta.has(f.id)) {
            reqMeta.set(f.id, {
              tag: f.url.includes("machine-a") ? "A" : "B",
              scopeId: activeScopeId,
              op: String(f.body.op ?? ""),
            });
          }
        }
      };

      await renderCurrent();

      type Action =
        | { type: "toggleEnabled" }
        | { type: "switchTarget" }
        | { type: "toggleCurrent" }
        | { type: "submitMove" }
        | { type: "clickRefresh" }
        | { type: "resolve"; index: number }
        | { type: "reject"; index: number }
        | { type: "clickClose" };

      const result = await runMbtAsync<Record<string, never>, Action, { closeWorked: boolean }>(
        {
          name: "ProjectGroups.fencing",
          initial: () => ({}),
          actions: (_state, rng) => {
            const pendingUnsettled = fetches.filter((f) => !f.settled);
            const hasActiveWrite =
              enabled &&
              pendingUnsettled.some((f) => {
                const m = reqMeta.get(f.id);
                return m && m.scopeId === activeScopeId && m.op !== "list";
              });
            const choices: Action[] = [
              { type: "toggleEnabled" },
              { type: "switchTarget" },
            ];
            if (!current || rng.int(4) === 0) choices.push({ type: "toggleCurrent" });
            if (hasActiveWrite) choices.push({ type: "toggleEnabled" }, { type: "toggleEnabled" });
            const selects = document.querySelectorAll<HTMLSelectElement>("select");
            if (enabled && current && buttonByText("Save") && selects.length >= 2 && !selects[1].disabled) {
              choices.push({ type: "submitMove" }, { type: "submitMove" }, { type: "submitMove" });
            }
            if (buttonByText("Refresh") && !buttonByText("Refresh")!.disabled) {
              choices.push({ type: "clickRefresh" });
            }
            if (!enabled) {
              choices.push({ type: "clickClose" });
            }
            if (pendingUnsettled.length > 0) {
              const idx = rng.int(pendingUnsettled.length);
              choices.push({ type: "resolve", index: idx }, { type: "resolve", index: idx }, { type: "reject", index: idx });
            }
            return choices;
          },
          step: async (state, action) => {
            let closeWorked = true;
            const pendingUnsettled = fetches.filter((f) => !f.settled);
            if (action.type === "toggleEnabled") {
              const hadActiveWrite =
                enabled &&
                pendingUnsettled.some((f) => {
                  const m = reqMeta.get(f.id);
                  return m && m.scopeId === activeScopeId && m.op !== "list";
                });
              enabled = !enabled;
              activeScopeId += 1;
              if (!enabled && hadActiveWrite) cov.invalidatedDuringWrite += 1;
              if (enabled) cov.reEnabledAfterInvalidation += 1;
              await renderCurrent();
            } else if (action.type === "switchTarget") {
              const hadActive = pendingUnsettled.some((f) => reqMeta.get(f.id)?.scopeId === activeScopeId);
              targetTag = targetTag === "A" ? "B" : "A";
              activeScopeId += 1;
              if (hadActive) cov.targetSwitchDuringFlight += 1;
              await renderCurrent();
            } else if (action.type === "toggleCurrent") {
              current = !current;
            } else if (action.type === "submitMove") {
              const saveBtn = buttonByText("Save");
              const selects = document.querySelectorAll<HTMLSelectElement>("select");
              if (enabled && saveBtn && selects.length >= 2 && !selects[1].disabled) {
                const desiredDest = targetTag === "A" ? "alpha-root" : "beta-root";
                const altDest = targetTag === "A" ? "alpha-notes" : "beta-notes";
                const nextDest = selects[1].value === desiredDest ? altDest : desiredDest;
                await changeEl(selects[1], nextDest);
                const freshSave = buttonByText("Save");
                if (freshSave && !freshSave.disabled) {
                  await act(async () => {
                    freshSave.click();
                  });
                  for (const f of fetches) {
                    if (!reqMeta.has(f.id)) {
                      reqMeta.set(f.id, {
                        tag: f.url.includes("machine-a") ? "A" : "B",
                        scopeId: activeScopeId,
                        op: String(f.body.op ?? ""),
                      });
                    }
                  }
                }
              }
            } else if (action.type === "clickRefresh") {
              const refreshBtn = buttonByText("Refresh");
              if (refreshBtn && !refreshBtn.disabled) {
                await act(async () => {
                  refreshBtn.click();
                });
                for (const f of fetches) {
                  if (!reqMeta.has(f.id)) {
                    reqMeta.set(f.id, {
                      tag: f.url.includes("machine-a") ? "A" : "B",
                      scopeId: activeScopeId,
                      op: String(f.body.op ?? ""),
                    });
                  }
                }
              }
            } else if (action.type === "resolve" && pendingUnsettled.length > 0) {
              const pick = pendingUnsettled[action.index % pendingUnsettled.length];
              const meta = reqMeta.get(pick.id)!;
              const isStale = meta.scopeId !== activeScopeId || !enabled || !current || Boolean(pick.signal?.aborted);
              pick.settled = true;
              revCounter += 1;
              await act(async () => {
                pick.d.resolve(Response.json(makeCatalog(meta.tag, `r${revCounter}`)));
              });
              await flush();
              if (isStale) cov.staleResponseDropped += 1;
              else if (meta.op !== "list") cov.committedWrite += 1;
            } else if (action.type === "reject" && pendingUnsettled.length > 0) {
              const pick = pendingUnsettled[action.index % pendingUnsettled.length];
              const meta = reqMeta.get(pick.id)!;
              const isStale = meta.scopeId !== activeScopeId || !enabled || !current || Boolean(pick.signal?.aborted);
              pick.settled = true;
              await act(async () => {
                pick.d.resolve(Response.json({ error: "conflict" }, { status: 409 }));
              });
              await flush();
              if (isStale) cov.staleResponseDropped += 1;
            } else if (action.type === "clickClose") {
              const closeBtn = buttonByText("Close");
              if (!enabled) {
                if (!closeBtn || closeBtn.disabled) {
                  closeWorked = false;
                } else {
                  const before = closeCount;
                  await act(async () => {
                    closeBtn.click();
                  });
                  closeWorked = closeCount === before + 1;
                  if (closeWorked) cov.closedWhileInvalidated += 1;
                }
              }
            }
            return { state, observed: { closeWorked } };
          },
          invariants: ({ observed }) => {
            const violations: string[] = [];
            if (!observed.closeWorked) violations.push("Close button did not close invalidated dialog");
            if (unauthorizedOnChanged > 0) violations.push(`unauthorized onChanged calls: ${unauthorizedOnChanged}`);
            if (!enabled) {
              const closeBtn = buttonByText("Close");
              if (!closeBtn) violations.push("Close button missing while invalidated");
              else if (closeBtn.disabled) violations.push("Close button disabled while invalidated");
              if (buttonByText("Cancel")) violations.push("Delete Cancel button lingered while invalidated");
            } else {
              const otherLabel = targetTag === "A" ? "B Project" : "A Project";
              if (document.body.textContent?.includes(otherLabel)) {
                violations.push(`foreign target catalog (${otherLabel}) visible for target ${targetTag}`);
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

    expect(cov.invalidatedDuringWrite).toBeGreaterThan(0);
    expect(cov.closedWhileInvalidated).toBeGreaterThan(0);
    expect(cov.staleResponseDropped).toBeGreaterThan(0);
    expect(cov.targetSwitchDuringFlight).toBeGreaterThan(0);
    expect(cov.reEnabledAfterInvalidation).toBeGreaterThan(0);
    expect(cov.committedWrite).toBeGreaterThan(0);
  });
});
