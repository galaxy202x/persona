// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../i18n";
import { parseOutlineAnswer, type OutlineClient, type OutlinePromptConfig } from "../../lib/overview-outline";

const navigateMock = vi.hoisted(() => vi.fn());
const storeState = vi.hoisted(() => ({ current: { assistant: { main: "main-1", leaders: ["dir-1"] } } as Record<string, unknown> }));
vi.mock("../../lib/router", async (original) => ({ ...await original<typeof import("../../lib/router")>(), navigate: navigateMock }));
vi.mock("../../lib/store", () => ({ useStore: (pick: (s: unknown) => unknown) => pick(storeState.current) }));

import { AddToOutlineForm, draftOutlineTitle, MessageOutlineAction, resetOutlineAnchorsForTest } from "./AddToOutline";
import { OutlineRules } from "./OutlineRules";
import { openOutlineDirection, openOutlineRow, outlineDirectionRoute, outlineRowRoute } from "./outline-routes";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let root: Root;
let host: HTMLDivElement;
beforeAll(async () => {
  await initI18n("en");
});
beforeEach(() => {
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  localStorage.clear();
  resetOutlineAnchorsForTest();
  navigateMock.mockReset();
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

const render = async (node: React.ReactNode) => act(async () => { root.render(node); });
const button = (text: string) => [...host.querySelectorAll("button")].find((b) => b.textContent?.includes(text))!;
const press = async (el: Element | null | undefined) => act(async () => { (el as HTMLElement).click(); });
async function type(el: HTMLInputElement | HTMLTextAreaElement, value: string) {
  await act(async () => {
    const proto = el instanceof HTMLTextAreaElement ? HTMLTextAreaElement.prototype : HTMLInputElement.prototype;
    Object.getOwnPropertyDescriptor(proto, "value")!.set!.call(el, value);
    el.dispatchEvent(new Event("input", { bubbles: true }));
  });
}

function config(extra: Partial<OutlinePromptConfig> = {}): OutlinePromptConfig {
  return { scope: "global", customInstructions: "", requireExplicitSubject: true, inherited: true, inheritedFrom: "default", updatedAt: null, effectivePrompt: "FULL PROMPT", ...extra };
}

function client(over: Partial<OutlineClient> = {}): OutlineClient {
  return {
    list: vi.fn(async () => parseOutlineAnswer({ sections: [] })),
    add: vi.fn(async () => ({}) as never),
    prompt: vi.fn(async (scope: string) => config({ scope })),
    putPrompt: vi.fn(async (scope: string, text: string, subject: boolean) => config({ scope, customInstructions: text, requireExplicitSubject: subject, inherited: false })),
    resetPrompt: vi.fn(async (scope: string) => config({ scope })),
    ...over,
  } as unknown as OutlineClient;
}

describe("OutlineRules", () => {
  it("edits, saves and resets the global and a direction's rules", async () => {
    const c = client();
    await render(<OutlineRules client={c} direction="dir-1" onDone={() => {}} />);
    expect(c.prompt).toHaveBeenCalledWith("dir-1", undefined);
    expect(host.textContent).toContain("Items you added or edited by hand are never changed");
    expect(host.textContent).toContain("Uses the built-in rules");
    await type(host.querySelector("textarea")!, "Group by experiment");
    await press(button("Save"));
    expect(c.putPrompt).toHaveBeenCalledWith("dir-1", "Group by experiment", true, undefined);
    expect(host.textContent).toContain("Saved");
    await press(button("Restore default"));
    expect(c.resetPrompt).toHaveBeenCalledWith("dir-1", undefined);
    const select = host.querySelector("select")!;
    await act(async () => {
      select.value = "global";
      select.dispatchEvent(new Event("change", { bubbles: true }));
    });
    expect(c.prompt).toHaveBeenLastCalledWith("global", undefined);
  });

  it("holds the scope while a write is out, and drops a slow answer for another scope", async () => {
    let done!: () => void;
    const c = client({
      putPrompt: vi.fn((scope: string, text: string) => new Promise<OutlinePromptConfig>((resolve) => {
        done = () => resolve(config({ scope, customInstructions: text, inherited: false }));
      })),
      prompt: vi.fn(async (scope: string) => config({ scope, customInstructions: `rules of ${scope}` })),
    });
    await render(<OutlineRules client={c} manager="m2" direction="dir-1" directions={[{ id: "dir-2", label: "Direction two" }]} onDone={() => {}} />);
    expect(c.prompt).toHaveBeenCalledWith("dir-1", "m2");
    await type(host.querySelector("textarea")!, "A's rules");
    await press(button("Save"));
    expect(c.putPrompt).toHaveBeenCalledWith("dir-1", "A's rules", true, "m2");
    const select = host.querySelector("select")!;
    expect(select.disabled).toBe(true);
    // a change of scope that still gets through (the select re-enabled by another path) must not take A's answer
    await act(async () => {
      select.disabled = false;
      select.value = "dir-2";
      select.dispatchEvent(new Event("change", { bubbles: true }));
    });
    expect(host.querySelector("textarea")!.value).toBe("rules of dir-2");
    await act(async () => { done(); });
    expect(host.querySelector("textarea")!.value).toBe("rules of dir-2");
    expect(host.textContent).not.toContain("Saved");
    expect(host.querySelector("select")!.disabled).toBe(false);
  });

  it("goes back to the global rules when the manager changes, never reading or saving the old manager's direction", async () => {
    const c = client({ prompt: vi.fn(async (scope: string) => config({ scope, customInstructions: `rules of ${scope}` })) });
    const dirs = [{ id: "dir-2", label: "Direction two" }];
    await render(<OutlineRules client={c} manager="m1" directions={dirs} onDone={() => {}} />);
    await act(async () => {
      const select = host.querySelector("select")!;
      select.value = "dir-2";
      select.dispatchEvent(new Event("change", { bubbles: true }));
    });
    expect(c.prompt).toHaveBeenLastCalledWith("dir-2", "m1");
    // the new manager's directions are not read yet, then they are and hold an id like the old one's
    await render(<OutlineRules client={c} manager="m2" directions={[]} onDone={() => {}} />);
    await render(<OutlineRules client={c} manager="m2" directions={dirs} onDone={() => {}} />);
    expect(host.querySelector("select")!.value).toBe("global");
    await press(button("Save"));
    expect(c.putPrompt).toHaveBeenLastCalledWith("global", "rules of global", true, "m2");
    expect((c.prompt as ReturnType<typeof vi.fn>).mock.calls.filter(([, m]) => m === "m2").map(([scope]) => scope)).toEqual(["global"]);
  });

  it("goes back to the global rules when the directions offered no longer hold the scope picked", async () => {
    const c = client();
    await render(<OutlineRules client={c} manager="m1" directions={[{ id: "dir-2", label: "Direction two" }]} onDone={() => {}} />);
    await act(async () => {
      const select = host.querySelector("select")!;
      select.value = "dir-2";
      select.dispatchEvent(new Event("change", { bubbles: true }));
    });
    await render(<OutlineRules client={c} manager="m1" directions={[{ id: "dir-3", label: "Direction three" }]} onDone={() => {}} />);
    expect(host.querySelector("select")!.value).toBe("global");
    expect(c.prompt).toHaveBeenLastCalledWith("global", "m1");
  });

  it("says when saving fails", async () => {
    const c = client({ putPrompt: vi.fn(async () => { throw new Error("no"); }) });
    await render(<OutlineRules client={c} onDone={() => {}} />);
    await press(button("Save"));
    expect(host.textContent).toContain("Couldn't save");
  });
});

describe("Add to outline", () => {
  it("drafts a title from the message's first line", () => {
    expect(draftOutlineTitle("\n## Loss went up\nmore")).toBe("Loss went up");
    expect(draftOutlineTitle("x".repeat(100))).toHaveLength(80);
  });

  it("adds the message with its anchor, title and group, then says it is in the outline", async () => {
    const c = client();
    await render(<MessageOutlineAction conversation="dir-1" anchor="item-7" text="Why did the job stop" client={c} />);
    expect(host.querySelector('[data-outline-message="out"]')).not.toBeNull();
    await press(button("Add to outline"));
    await type(host.querySelectorAll("input")[1] as HTMLInputElement, "Job checks");
    await press(button("Add"));
    expect(c.add).toHaveBeenCalledWith(expect.objectContaining({ directionId: "dir-1", title: "Why did the job stop", groupTitle: "Job checks", sourceConversationId: "dir-1", sourceMessageAnchor: "item-7" }));
    expect(host.querySelector('[data-outline-message="in"]')?.textContent).toContain("In outline");
    await press(button("In outline"));
    expect(navigateMock).toHaveBeenCalledWith({ name: "tasks", direction: "dir-1" });
  });

  it("opens the Overview for a main conversation's message already in the outline", async () => {
    const c = client({ list: vi.fn(async () => parseOutlineAnswer({ sections: [{ key: "", nodes: [{ id: "n", kind: "question", source_message_anchor: "item-1" }] }] })) });
    await render(<MessageOutlineAction conversation="main-1" anchor="item-1" text="hello" client={c} />);
    await press(button("In outline"));
    expect(navigateMock).toHaveBeenCalledWith({ name: "home" });
  });

  it("knows a message already in the outline, files the main conversation under \"\", and skips other chats", async () => {
    const c = client({ list: vi.fn(async () => parseOutlineAnswer({ sections: [{ key: "", nodes: [{ id: "n", kind: "question", source_message_anchor: "item-1" }] }] })) });
    await render(<MessageOutlineAction conversation="main-1" anchor="item-1" text="hello" client={c} />);
    expect(c.list).toHaveBeenCalledWith(expect.objectContaining({ direction: "" }));
    expect(host.querySelector('[data-outline-message="in"]')).not.toBeNull();
    await render(<MessageOutlineAction conversation="other" anchor="item-1" text="hello" client={c} />);
    expect(host.querySelector("[data-outline-message]")).toBeNull();
  });

  it("keeps the form open with an error when adding fails, and Cancel closes it", async () => {
    const done = vi.fn();
    const c = client({ add: vi.fn(async () => { throw new Error("no"); }) });
    await render(<AddToOutlineForm direction="dir-1" conversation="dir-1" anchor="a" text="T" onDone={done} client={c} />);
    await press(button("Add"));
    expect(host.textContent).toContain("Couldn't add");
    expect(done).not.toHaveBeenCalled();
    await press(button("Cancel"));
    expect(done).toHaveBeenCalled();
  });
});

describe("outline routes", () => {
  it("opens the source conversation at its anchor, or the main conversation", () => {
    expect(outlineRowRoute({ conversation: "c1", at: "item-2" })).toMatchObject({ name: "persona", sid: "c1", at: "item-2" });
    expect(outlineRowRoute({ conversation: "", at: "" }, "main-1")).toMatchObject({ name: "persona", sid: "main-1" });
    expect(outlineRowRoute({ conversation: "", at: "" })).toBeNull();
    openOutlineRow({ conversation: "c1", at: "item-2", node: {} as never });
    expect(navigateMock).toHaveBeenCalledWith(expect.objectContaining({ sid: "c1" }));
  });

  it("opens a direction's detail page, and the main conversation for its own header", () => {
    expect(outlineDirectionRoute("dir-1")).toEqual({ name: "tasks", direction: "dir-1" });
    openOutlineDirection("dir-1");
    expect(navigateMock).toHaveBeenLastCalledWith({ name: "tasks", direction: "dir-1" });
    openOutlineDirection("", "main-1");
    expect(navigateMock).toHaveBeenLastCalledWith(expect.objectContaining({ sid: "main-1" }));
  });
});

describe("AddToOutline and OutlineRules concurrency fencing", () => {
  it("preserves added anchors when an earlier loadAnchors list resolves late and deduplicates Add submits", async () => {
    let resolveList!: (a: ReturnType<typeof parseOutlineAnswer>) => void;
    let resolveAdd!: () => void;
    const c = client({
      list: vi.fn(() => new Promise<ReturnType<typeof parseOutlineAnswer>>((resolve) => { resolveList = resolve; })),
      add: vi.fn(() => new Promise<never>((resolve) => { resolveAdd = () => resolve({} as never); })),
    });

    await render(<MessageOutlineAction conversation="dir-1" anchor="item-9" text="Investigate latency" client={c} />);
    expect(c.list).toHaveBeenCalledTimes(1);
    await press(button("Add to outline"));

    // Rapid synchronous double-submit before React disables the Add button.
    const addBtn = button("Add");
    await act(async () => {
      addBtn.click();
      addBtn.click();
    });
    expect(c.add).toHaveBeenCalledTimes(1);

    await act(async () => { resolveAdd(); });
    expect(host.querySelector('[data-outline-message="in"]')).not.toBeNull();

    // Earlier list (from before the add) now resolves empty; must not wipe item-9 from the cache.
    await act(async () => { resolveList(parseOutlineAnswer({ sections: [] })); });
    expect(host.querySelector('[data-outline-message="in"]')).not.toBeNull();
  });

  it("does not invoke onDone when AddToOutlineForm unmounts before add settles", async () => {
    let resolveAdd!: () => void;
    const done = vi.fn();
    const c = client({
      add: vi.fn(() => new Promise<never>((resolve) => { resolveAdd = () => resolve({} as never); })),
    });
    await render(<AddToOutlineForm direction="dir-1" conversation="dir-1" anchor="item-1" text="T" onDone={done} client={c} />);
    await press(button("Add"));
    act(() => root.unmount());
    await act(async () => { resolveAdd(); });
    expect(done).not.toHaveBeenCalled();
  });

  it("deduplicates rapid OutlineRules Save/Reset clicks while keeping scope switches unblocked", async () => {
    let resolvePut!: () => void;
    const c = client({
      prompt: vi.fn(async (scope: string) => config({ scope, customInstructions: `rules-${scope}`, inherited: false })),
      putPrompt: vi.fn((scope: string, text: string) => new Promise<OutlinePromptConfig>((resolve) => {
        resolvePut = () => resolve(config({ scope, customInstructions: text, inherited: false }));
      })),
    });
    await render(<OutlineRules client={c} direction="dir-1" directions={[{ id: "dir-2", label: "Dir 2" }]} onDone={() => {}} />);

    const saveBtn = button("Save");
    const resetBtn = button("Restore default");
    await act(async () => {
      saveBtn.click();
      saveBtn.click();
      resetBtn.click();
    });
    expect(c.putPrompt).toHaveBeenCalledTimes(1);
    expect(c.resetPrompt).not.toHaveBeenCalled();

    await act(async () => { resolvePut(); });
    expect(host.textContent).toContain("Saved");
  });

  it("preserves monotonic anchor cache and rules-write fencing across bounded seeded interleavings", async () => {
    const { runMbtAsync } = await import("../../test/mbt-engine");

    type Deferred<T = unknown> = { promise: Promise<T>; resolve: (v: T) => void; reject: (e: unknown) => void };
    const mkDeferred = <T = unknown>(): Deferred<T> => {
      let resolve!: (v: T) => void;
      let reject!: (e: unknown) => void;
      const promise = new Promise<T>((res, rej) => { resolve = res; reject = rej; });
      return { promise, resolve, reject };
    };

    type PendingOp =
      | { id: number; kind: "list"; dir: string; deferred: Deferred<ReturnType<typeof parseOutlineAnswer>> }
      | { id: number; kind: "add"; anchor: string; mountedAtStart: boolean; deferred: Deferred<never> }
      | { id: number; kind: "prompt"; seq: number; scope: string; deferred: Deferred<OutlinePromptConfig> }
      | { id: number; kind: "put"; seq: number; scope: string; text: string; deferred: Deferred<OutlinePromptConfig> };

    type Action =
      | { kind: "open_add" }
      | { kind: "click_add" }
      | { kind: "switch_rules_scope"; scope: "global" | "dir-1" }
      | { kind: "click_rules_save"; text: string }
      | { kind: "settle"; id: number; outcome: "ok" | "error" | "not_found" };

    interface ModelState {
      anchorInOutline: boolean;
      formOpen: boolean;
      addInFlight: boolean;
      rulesScope: "global" | "dir-1";
      rulesSeq: number;
      rulesConfigReady: boolean;
      rulesSaving: boolean;
      rulesDraft: string;
      nextId: number;
      pending: PendingOp[];
    }

    const cov = {
      staleListAfterAddKeptAnchor: 0,
      duplicateAddSuppressed: 0,
      duplicateRulesSaveSuppressed: 0,
      staleRulesReadDropped: 0,
      staleRulesWriteDropped: 0,
      staleError404Dropped: 0,
      addFailedRetryable: 0,
    };

    const runSeed = async (seed: number, steps: number) => {
      const rawLists: Array<{ dir: string; deferred: Deferred<ReturnType<typeof parseOutlineAnswer>> }> = [];
      const rawAdds: Array<{ anchor: string; deferred: Deferred<never> }> = [];
      const rawPrompts: Array<{ scope: string; deferred: Deferred<OutlinePromptConfig> }> = [];
      const rawPuts: Array<{ scope: string; text: string; deferred: Deferred<OutlinePromptConfig> }> = [];

      const c = client({
        list: vi.fn((q: { direction?: string }) => {
          const d = mkDeferred<ReturnType<typeof parseOutlineAnswer>>();
          rawLists.push({ dir: q.direction ?? "", deferred: d });
          return d.promise;
        }),
        add: vi.fn((req: { sourceMessageAnchor?: string }) => {
          const d = mkDeferred<never>();
          rawAdds.push({ anchor: req.sourceMessageAnchor ?? "", deferred: d });
          return d.promise;
        }),
        prompt: vi.fn((scope: string) => {
          const d = mkDeferred<OutlinePromptConfig>();
          rawPrompts.push({ scope, deferred: d });
          return d.promise;
        }),
        putPrompt: vi.fn((scope: string, text: string) => {
          const d = mkDeferred<OutlinePromptConfig>();
          rawPuts.push({ scope, text, deferred: d });
          return d.promise;
        }),
      });

      const model: import("../../test/mbt-engine").AsyncMbtModel<ModelState, Action, {
        inOutline: boolean;
        extraAdds: number;
        extraPuts: number;
        rulesTextarea: string;
      }> = {
        name: "outline-add-rules-fencing",
        async initial() {
          act(() => root.unmount());
          resetOutlineAnchorsForTest();
          rawLists.length = 0;
          rawAdds.length = 0;
          rawPrompts.length = 0;
          rawPuts.length = 0;
          root = createRoot(host);
          await render(
            <div>
              <MessageOutlineAction conversation="dir-1" anchor="anchor-1" text="Check memory" client={c} />
              <OutlineRules client={c} direction="dir-1" onDone={() => {}} />
            </div>,
          );
          const firstList = rawLists.shift()!;
          const firstPrompt = rawPrompts.shift()!;
          return {
            anchorInOutline: false,
            formOpen: false,
            addInFlight: false,
            rulesScope: "dir-1",
            rulesSeq: 1,
            rulesConfigReady: false,
            rulesSaving: false,
            rulesDraft: "",
            nextId: 3,
            pending: [
              { id: 1, kind: "list", dir: firstList.dir, deferred: firstList.deferred },
              { id: 2, kind: "prompt", seq: 1, scope: firstPrompt.scope, deferred: firstPrompt.deferred },
            ],
          };
        },
        actions(s, rng) {
          const list: Action[] = [];
          if (!s.anchorInOutline && !s.formOpen) list.push({ kind: "open_add" }, { kind: "open_add" });
          if (s.formOpen) {
            list.push({ kind: "click_add" });
            if (s.addInFlight) list.push({ kind: "click_add" });
          }
          list.push({ kind: "switch_rules_scope", scope: s.rulesScope === "dir-1" ? "global" : "dir-1" });
          if (s.rulesConfigReady) {
            list.push({ kind: "click_rules_save", text: `rule-${s.nextId}` });
            if (s.rulesSaving) list.push({ kind: "click_rules_save", text: `dup-${s.nextId}` });
          }
          for (const op of s.pending) {
            list.push({ kind: "settle", id: op.id, outcome: rng.pick(["ok", "ok", "error", "not_found"] as const) });
          }
          return list;
        },
        async step(prev, action) {
          const s: ModelState = {
            ...prev,
            pending: [...prev.pending],
          };

          if (action.kind === "open_add" && !s.anchorInOutline && !s.formOpen) {
            await press(button("Add to outline"));
            s.formOpen = true;
          } else if (action.kind === "click_add" && s.formOpen) {
            const addBtn = button("Add");
            if (s.addInFlight) {
              cov.duplicateAddSuppressed++;
              await act(async () => {
                // Simulate rapid double-submit even before disabled attribute propagates.
                addBtn.disabled = false;
                addBtn.click();
              });
            } else {
              s.addInFlight = true;
              await act(async () => { addBtn.click(); });
              const raw = rawAdds.shift();
              if (!raw) throw new Error("expected client.add call");
              s.pending.push({ id: s.nextId++, kind: "add", anchor: raw.anchor, mountedAtStart: true, deferred: raw.deferred });
            }
          } else if (action.kind === "switch_rules_scope") {
            const select = host.querySelector<HTMLSelectElement>("[data-outline-rules] select")!;
            s.rulesScope = action.scope;
            s.rulesSeq++;
            s.rulesConfigReady = false;
            s.rulesSaving = false;
            await act(async () => {
              select.disabled = false;
              select.value = action.scope;
              select.dispatchEvent(new Event("change", { bubbles: true }));
            });
            const raw = rawPrompts.shift();
            if (!raw || raw.scope !== action.scope) throw new Error(`expected prompt read for ${action.scope}`);
            s.pending.push({ id: s.nextId++, kind: "prompt", seq: s.rulesSeq, scope: action.scope, deferred: raw.deferred });
          } else if (action.kind === "click_rules_save" && s.rulesConfigReady) {
            const ta = host.querySelector<HTMLTextAreaElement>("[data-outline-rules] textarea")!;
            const saveBtn = button("Save");
            if (s.rulesSaving) {
              cov.duplicateRulesSaveSuppressed++;
              await act(async () => {
                saveBtn.disabled = false;
                saveBtn.click();
              });
            } else {
              await type(ta, action.text);
              s.rulesDraft = action.text;
              s.rulesSeq++;
              s.rulesSaving = true;
              await act(async () => { saveBtn.click(); });
              const raw = rawPuts.shift();
              if (!raw) throw new Error("expected putPrompt call");
              s.pending.push({ id: s.nextId++, kind: "put", seq: s.rulesSeq, scope: s.rulesScope, text: action.text, deferred: raw.deferred });
            }
          } else if (action.kind === "settle") {
            const idx = s.pending.findIndex((p) => p.id === action.id);
            const op = s.pending.splice(idx, 1)[0]!;
            if (op.kind === "list") {
              if (action.outcome === "ok") {
                if (s.anchorInOutline) cov.staleListAfterAddKeptAnchor++;
                await act(async () => { op.deferred.resolve(parseOutlineAnswer({ sections: [] })); });
              } else {
                await act(async () => { op.deferred.reject(new Error(action.outcome)); });
              }
            } else if (op.kind === "add") {
              s.addInFlight = false;
              if (action.outcome === "ok") {
                await act(async () => { op.deferred.resolve({} as never); });
                s.anchorInOutline = true;
                s.formOpen = false;
              } else {
                cov.addFailedRetryable++;
                await act(async () => { op.deferred.reject(new Error(action.outcome)); });
              }
            } else if (op.kind === "prompt") {
              const live = op.seq === s.rulesSeq;
              if (!live) {
                cov.staleRulesReadDropped++;
                if (action.outcome === "not_found") cov.staleError404Dropped++;
              }
              if (action.outcome === "ok") {
                const text = `loaded-${op.scope}-${op.id}`;
                await act(async () => { op.deferred.resolve(config({ scope: op.scope, customInstructions: text, inherited: false })); });
                if (live) {
                  s.rulesConfigReady = true;
                  s.rulesDraft = text;
                }
              } else {
                await act(async () => { op.deferred.reject(new Error(action.outcome)); });
              }
            } else if (op.kind === "put") {
              const live = op.seq === s.rulesSeq;
              if (!live) {
                cov.staleRulesWriteDropped++;
                if (action.outcome === "not_found") cov.staleError404Dropped++;
              }
              if (action.outcome === "ok") {
                await act(async () => { op.deferred.resolve(config({ scope: op.scope, customInstructions: op.text, inherited: false })); });
                if (live) {
                  s.rulesSaving = false;
                  s.rulesDraft = op.text;
                }
              } else {
                await act(async () => { op.deferred.reject(new Error(action.outcome)); });
                if (live) s.rulesSaving = false;
              }
            }
          }

          const inOutline = host.querySelector('[data-outline-message="in"]') !== null;
          const ta = host.querySelector<HTMLTextAreaElement>("[data-outline-rules] textarea");
          return {
            state: s,
            observed: {
              inOutline,
              extraAdds: rawAdds.length,
              extraPuts: rawPuts.length,
              rulesTextarea: ta?.value ?? "",
            },
          };
        },
        invariants({ stateAfter, observed }) {
          const errs: string[] = [];
          if (observed.extraAdds !== 0) errs.push(`duplicate client.add calls: ${observed.extraAdds}`);
          if (observed.extraPuts !== 0) errs.push(`duplicate client.putPrompt calls: ${observed.extraPuts}`);
          if (observed.inOutline !== stateAfter.anchorInOutline) {
            errs.push(`inOutline ${observed.inOutline} != expected ${stateAfter.anchorInOutline}`);
          }
          if (stateAfter.rulesConfigReady && observed.rulesTextarea !== stateAfter.rulesDraft) {
            errs.push(`rulesTextarea ${JSON.stringify(observed.rulesTextarea)} != expected ${JSON.stringify(stateAfter.rulesDraft)}`);
          }
          return errs;
        },
      };

      return runMbtAsync(model, seed, { steps });
    };

    for (let seed = 7001; seed <= 7050; seed++) {
      const res = await runSeed(seed, 35);
      if (!res.ok) {
        const trace = res.steps.map((st) => `${st.index}: ${JSON.stringify(st.action)}`).join("\n");
        expect.fail(`seed ${seed} failed at step ${res.violation?.stepIndex}: ${res.violation?.message}\n${trace}`);
      }
    }

    expect(cov.staleListAfterAddKeptAnchor).toBeGreaterThan(0);
    expect(cov.duplicateAddSuppressed).toBeGreaterThan(0);
    expect(cov.duplicateRulesSaveSuppressed).toBeGreaterThan(0);
    expect(cov.staleRulesReadDropped).toBeGreaterThan(0);
    expect(cov.staleRulesWriteDropped).toBeGreaterThan(0);
    expect(cov.staleError404Dropped).toBeGreaterThan(0);
    expect(cov.addFailedRetryable).toBeGreaterThan(0);
  });
});
