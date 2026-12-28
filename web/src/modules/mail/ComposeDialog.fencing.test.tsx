// @vitest-environment jsdom
import "./test-register";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

vi.hoisted(() => {
  window.matchMedia ??= ((query: string) => ({
    matches: false,
    media: query,
    onchange: null,
    addEventListener() {},
    removeEventListener() {},
    addListener() {},
    removeListener() {},
    dispatchEvent: () => false,
  })) as typeof window.matchMedia;
});

const transport = vi.hoisted(() => vi.fn<(path: string, init?: unknown) => Promise<unknown>>());
const toast = vi.hoisted(() => vi.fn());
vi.mock("../../lib/api", async (orig) => ({
  ...(await orig<typeof import("../../lib/api")>()),
  api: (path: string, init?: unknown) => transport(path, init),
}));
vi.mock("../../lib/translate", async (orig) => ({
  ...(await orig<typeof import("../../lib/translate")>()),
  useTranslatePrefs: () => ({ enabled: false, target: "zh-Hans" }),
}));
vi.mock("../../ui/atoms", async (orig) => ({
  ...(await orig<typeof import("../../ui/atoms")>()),
  toast,
}));

import { initI18n, t } from "../../i18n";
import { setToken } from "../../lib/api";
import type { InboxItem } from "../../lib/inbox";
import { resetMailForTests } from "../../lib/mail";
import { ItemManager, MANAGER_HEADER, resetManagerChoice, setRosterDefault } from "../../lib/manager-choice";
import { runMbtAsync, type AsyncMbtModel, type Prng } from "../../test/mbt-engine";
import { ComposeDialog } from "./ComposeDialog";
import { FullMailBody } from "./FullMailBody";
import { newDraft, replyDraft, type ComposeDraft, type MailMessage } from "./mail";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

interface Deferred {
  promise: Promise<void>;
  resolve: () => void;
  reject: (err: Error) => void;
}

function deferred(): Deferred {
  let resolve!: () => void;
  let reject!: (err: Error) => void;
  const promise = new Promise<void>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

const accounts = [
  { id: "acc-1", name: "Primary", email: "sender@example.com" },
  { id: "acc-a", name: "Owner A", email: "owner-a@example.com" },
  { id: "acc-b", name: "Owner B", email: "owner-b@example.com" },
];

const makeInitial = (body = "", accountID = "acc-1"): ComposeDraft => ({
  ...newDraft(accountID),
  to: "recipient@example.com",
  subject: "Initial subject",
  body,
});

const makeMailMessage = (tag: string): MailMessage => ({
  uid: 1,
  from: { name: `Sender ${tag}`, email: `sender-${tag}@example.com` },
  to: [{ email: `owner-${tag}@example.com` }],
  subject: `Confidential ${tag}`,
  text: `Private body ${tag}`,
  message_id: `<msg-${tag}@example.com>`,
  references: [`<root-${tag}@example.com>`],
  seen: true,
});

async function flush(): Promise<void> {
  for (let i = 0; i < 4; i++) {
    await act(async () => {
      await Promise.resolve();
    });
  }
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

let host: HTMLDivElement;
let root: Root;
let seq = 0;

const dialog = () => document.querySelector<HTMLElement>('[role="dialog"]');
const bodyField = () => dialog()!.querySelector<HTMLTextAreaElement>("textarea")!;
const field = (name: "from" | "to" | "cc" | "bcc" | "subject" | "body") =>
  dialog()!.querySelector<HTMLInputElement | HTMLTextAreaElement | HTMLSelectElement>(
    `[aria-label="${t(`inbox-composedialog.${name}`)}"]`,
  )!;
const button = (label: string) => [...dialog()!.querySelectorAll("button")].find((b) => b.textContent === label)!;
const sendButton = () => button(t("inbox-composedialog.send"));
const cancelButton = () => button(t("common.cancel"));

function typeBody(value: string): void {
  act(() => {
    const el = bodyField();
    Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!.call(el, value);
    el.dispatchEvent(new Event("input", { bubbles: true }));
  });
}

beforeEach(async () => {
  await initI18n("en");
  localStorage.clear();
  resetManagerChoice();
  setRosterDefault("mgr-default");
  resetMailForTests();
  setToken(`compose-owner-a-${++seq}`);
  transport.mockReset();
  toast.mockClear();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  resetMailForTests();
  resetManagerChoice();
});

describe("ComposeDialog credential owner fencing", () => {
  it("closes FullMailBody reply composer and clears hidden reply state on cross-tab credential switch", async () => {
    const itemId = `mail:shared:cross-tab-${++seq}`;
    const msgA = makeMailMessage("owner-a");
    const msgB = makeMailMessage("owner-b");
    transport.mockImplementation((path, init) => {
      if (path === "/mail/accounts") return Promise.resolve({ accounts });
      if (path.startsWith("/mail/messages/")) {
        const hdrs = new Headers((init as { headers?: HeadersInit } | undefined)?.headers);
        const mgr = hdrs.get(MANAGER_HEADER) ?? "mgr-a";
        return Promise.resolve({ message: mgr === "mgr-a" ? msgA : msgB });
      }
      if (path === "/mail/send") return Promise.resolve({});
      throw new Error(`unexpected path: ${path}`);
    });

    const showMail = async (manager: string, accountId: string) => {
      await act(async () => {
        root.render(
          <ItemManager.Provider value={manager}>
            <FullMailBody
              item={{
                id: itemId,
                manager,
                source: "mail",
                read: true,
                mail: { account_id: accountId, uids: [1] },
              } as InboxItem}
            />
          </ItemManager.Provider>,
        );
      });
      await flush();
    };

    // 1. Open Reply under Owner A and verify Owner A's recipients, quoted body, and account are populated.
    await showMail("mgr-a", "acc-a");
    const replyBtn = [...document.querySelectorAll("button")].find(
      (b) => b.textContent?.trim() === t("inbox-inboxbodies.reply"),
    )!;
    expect(replyBtn).toBeDefined();
    act(() => replyBtn.click());
    expect(dialog()).not.toBeNull();
    expect(field("from").value).toBe("acc-a");
    expect(field("to").value).toContain("sender-owner-a@example.com");
    expect(field("subject").value).toBe("Re: Confidential owner-a");
    expect(bodyField().value).toContain("Private body owner-a");
    typeBody("Owner A private reply draft");

    // 2. Another tab replaces the credential via localStorage + storage event.
    // FullMailBody must immediately close and clear replying so none of Owner A's recipients, quoted body,
    // reply headers, or sendable accountID survive into the new session.
    await act(async () => {
      switchCredentialFromAnotherTab(`cross-tab-owner-b-${++seq}`);
    });
    await flush();
    expect(dialog()).toBeNull();
    expect(transport.mock.calls.filter(([p]) => p === "/mail/send")).toHaveLength(0);

    // 3. Hidden reply path: Owner B opens Reply on mgr-a, switches to mgr-b (hiding ComposeDialog),
    // then another tab switches credentials to Owner C, and Owner C returns to mgr-a.
    // Owner B's hidden replying state must NOT resurrect under Owner C.
    await showMail("mgr-a", "acc-b");
    const replyBtnB = [...document.querySelectorAll("button")].find(
      (b) => b.textContent?.trim() === t("inbox-inboxbodies.reply"),
    )!;
    act(() => replyBtnB.click());
    expect(dialog()).not.toBeNull();
    typeBody("Owner B hidden reply draft");

    await showMail("mgr-b", "acc-b");
    expect(dialog()).toBeNull();

    await act(async () => {
      switchCredentialFromAnotherTab(`cross-tab-owner-c-${++seq}`);
    });
    await flush();

    await showMail("mgr-a", "acc-b");
    expect(dialog()).toBeNull();
    expect(transport.mock.calls.filter(([p]) => p === "/mail/send")).toHaveLength(0);
  });

  it("purges retained drafts and retires an open ComposeDialog without exposing stale initial across credential switches", async () => {
    const draftKey = `cred-leak-${++seq}`;
    const onClose = vi.fn();
    const staleReplyInitial = replyDraft("acc-a", makeMailMessage("owner-a"));
    const render = (initial = makeInitial()) =>
      act(() => {
        root.render(
          <ItemManager.Provider value="mgr-default">
            <ComposeDialog draftKey={draftKey} initial={initial} accounts={accounts} onClose={onClose} />
          </ItemManager.Provider>,
        );
      });

    render();
    typeBody("Owner A confidential draft");
    // Dismiss via Escape so Owner A's draft is retained in memory.
    act(() => {
      document.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
    });
    act(() => root.render(null));

    // Switch credential owner; Owner B opening the same draftKey must never see Owner A's draft.
    await act(async () => {
      setToken(`compose-owner-b-${++seq}`);
    });
    onClose.mockClear();
    render(staleReplyInitial);
    expect(field("to").value).toContain("sender-owner-a@example.com");
    typeBody("Owner B unsent draft");

    // Cross-tab credential switch while ComposeDialog remains mounted: it must retire (render null) and
    // call onClose once instead of remounting with the prior owner's stale `initial` recipients/body/accountID.
    await act(async () => {
      switchCredentialFromAnotherTab(`compose-owner-c-${++seq}`);
    });
    await flush();
    expect(dialog()).toBeNull();
    expect(onClose).toHaveBeenCalledTimes(1);

    // Unmount and open fresh under Owner C: no leaked draft from Owner B.
    act(() => root.render(null));
    onClose.mockClear();
    render(makeInitial("", "acc-1"));
    expect(dialog()).not.toBeNull();
    expect(bodyField().value).toBe("");

    // Even before a storage event arrives, clicking Send after another tab wrote a new token must not send.
    const nextToken = `compose-owner-d-${++seq}`;
    localStorage.setItem("persona.token", nextToken);
    localStorage.setItem("jarvis.token", nextToken);
    await act(async () => {
      sendButton().click();
    });
    await flush();
    expect(transport).not.toHaveBeenCalled();
    expect(dialog()).toBeNull();
    expect(onClose).toHaveBeenCalledTimes(1);
  });

  it("suppresses toast, onClose, error display, and failed draft restore from an in-flight send after credential switch", async () => {
    const draftKey = `cred-inflight-${++seq}`;
    const onClose = vi.fn();
    const sendA = deferred();
    const sendFailB = deferred();
    transport.mockReturnValueOnce(sendA.promise).mockReturnValueOnce(sendFailB.promise);

    const render = (initial = makeInitial()) =>
      act(() => {
        root.render(
          <ItemManager.Provider value="mgr-default">
            <ComposeDialog draftKey={draftKey} initial={initial} accounts={accounts} onClose={onClose} />
          </ItemManager.Provider>,
        );
      });

    // Scenario 1: Owner A sends, another tab switches to Owner B while in flight, Owner A's send succeeds.
    render();
    typeBody("Owner A message 1");
    act(() => sendButton().click());
    expect(transport).toHaveBeenCalledTimes(1);

    await act(async () => {
      switchCredentialFromAnotherTab(`compose-owner-b-${++seq}`);
    });
    await flush();
    expect(dialog()).toBeNull();
    expect(onClose).toHaveBeenCalledTimes(1);

    // Owner B opens a fresh composer.
    act(() => root.render(null));
    onClose.mockClear();
    render(makeInitial("", "acc-b"));
    typeBody("Owner B draft in progress");

    await act(async () => sendA.resolve());
    await flush();
    expect(toast).not.toHaveBeenCalled();
    expect(onClose).not.toHaveBeenCalled();
    expect(bodyField().value).toBe("Owner B draft in progress");

    // Scenario 2: Owner B sends, switches to Owner C while in flight, Owner B's send fails.
    act(() => sendButton().click());
    expect(transport).toHaveBeenCalledTimes(2);
    await act(async () => {
      setToken(`compose-owner-c-${++seq}`);
    });
    await flush();
    expect(dialog()).toBeNull();
    expect(onClose).toHaveBeenCalledTimes(1);

    act(() => root.render(null));
    onClose.mockClear();
    render(makeInitial("", "acc-1"));
    expect(bodyField().value).toBe("");

    await act(async () => sendFailB.reject(new Error("Owner B transport failure")));
    await flush();
    expect(dialog()!.querySelector('[role="alert"]')).toBeNull();
    expect(onClose).not.toHaveBeenCalled();
    // Unmount and reopen under Owner C: Owner B's failed draft must NOT have been restored into Owner C.
    act(() => root.render(null));
    render(makeInitial("", "acc-1"));
    expect(bodyField().value).toBe("");
  });

  it("isolates drafts, retirement, and in-flight send settlements across bounded seeded owner/manager interleavings", async () => {
    interface PendingSend {
      id: number;
      ownerSeq: number;
      manager: "m1" | "m2";
      body: string;
      d: Deferred;
    }

    type Action =
      | { kind: "open"; manager: "m1" | "m2" }
      | { kind: "edit"; body: string }
      | { kind: "dismiss" }
      | { kind: "cancel" }
      | { kind: "send" }
      | { kind: "switchOwner"; crossTab: boolean }
      | { kind: "settle"; sendId: number; ok: boolean };

    interface ModelState {
      ownerSeq: number;
      open: boolean;
      manager: "m1" | "m2";
      liveBody: string;
      sendingId: number | null;
      errorVisible: boolean;
      keptByManager: Record<"m1" | "m2", string | null>;
      pendingRestoreByManager: Record<"m1" | "m2", number | null>;
      pendingSends: PendingSend[];
      sentToasts: number;
      closeCalls: number;
    }

    const cov = {
      ownerSwitchesWithKeptDraft: 0,
      ownerSwitchesWithOpenDirtyDraft: 0,
      crossTabOwnerSwitches: 0,
      ownerSwitchesDuringInFlightSend: 0,
      staleSendOkDropped: 0,
      staleSendFailDropped: 0,
      sameOwnerFailRestoredOffscreen: 0,
      sameOwnerSendSucceeded: 0,
      managerIsolationChecked: 0,
    };

    const runSeed = async (seed: number, steps: number) => {
      const draftKey = `mbt-compose-${++seq}`;
      let nextSendId = 1;
      let ownerCounter = 1;
      let currentManager: "m1" | "m2" = "m1";
      let currentOpen = false;
      let closeCalls = 0;
      const pendingById = new Map<number, PendingSend>();

      transport.mockReset();
      toast.mockClear();

      transport.mockImplementation((path, init) => {
        if (path !== "/mail/send") throw new Error(`unexpected path: ${path}`);
        const payload = (init as { json?: { text?: string } } | undefined)?.json;
        const d = deferred();
        const entry: PendingSend = {
          id: nextSendId++,
          ownerSeq: ownerCounter,
          manager: currentManager,
          body: payload?.text ?? "",
          d,
        };
        pendingById.set(entry.id, entry);
        return d.promise;
      });

      const renderDialog = (open: boolean, manager: "m1" | "m2") => {
        currentOpen = open;
        currentManager = manager;
        act(() => {
          root.render(
            open ? (
              <ItemManager.Provider value={manager}>
                <ComposeDialog
                  draftKey={draftKey}
                  initial={makeInitial("")}
                  accounts={accounts}
                  onClose={() => {
                    closeCalls += 1;
                    currentOpen = false;
                    root.render(null);
                  }}
                />
              </ItemManager.Provider>
            ) : null,
          );
        });
      };

      const model: AsyncMbtModel<
        ModelState,
        Action,
        { open: boolean; body: string | null; hasError: boolean; toasts: number; closes: number }
      > = {
        name: "compose-dialog-credential-fencing",
        async initial() {
          pendingById.clear();
          nextSendId = 1;
          ownerCounter = 1;
          closeCalls = 0;
          toast.mockClear();
          await act(async () => root.unmount());
          root = createRoot(host);
          await act(async () => {
            setToken(`mbt-owner-${seed}-${ownerCounter}`);
          });
          renderDialog(true, "m1");
          return {
            ownerSeq: ownerCounter,
            open: true,
            manager: "m1",
            liveBody: "",
            sendingId: null,
            errorVisible: false,
            keptByManager: { m1: null, m2: null },
            pendingRestoreByManager: { m1: null, m2: null },
            pendingSends: [],
            sentToasts: 0,
            closeCalls: 0,
          };
        },
        actions(s: ModelState, rng: Prng): readonly Action[] {
          const list: Action[] = [];
          if (!s.open) {
            list.push({ kind: "open", manager: rng.pick(["m1", "m2"] as const) });
          } else {
            if (s.sendingId === null) {
              list.push({ kind: "edit", body: rng.pick(["alpha", "beta", "gamma", ""]) });
              list.push({ kind: "send" });
            }
            list.push({ kind: "dismiss" });
            list.push({ kind: "cancel" });
            const otherMgr = s.manager === "m1" ? "m2" : "m1";
            list.push({ kind: "open", manager: otherMgr });
          }
          list.push({ kind: "switchOwner", crossTab: rng.bool() });
          if (s.pendingSends.length > 0) {
            const p = rng.pick(s.pendingSends);
            list.push({ kind: "settle", sendId: p.id, ok: rng.bool() });
          }
          return list;
        },
        async step(s: ModelState, action: Action) {
          const next: ModelState = {
            ...s,
            keptByManager: { ...s.keptByManager },
            pendingRestoreByManager: { ...s.pendingRestoreByManager },
            pendingSends: [...s.pendingSends],
          };

          switch (action.kind) {
            case "open": {
              if (s.open && s.manager !== action.manager) {
                cov.managerIsolationChecked += 1;
                if (s.sendingId === null) {
                  next.keptByManager[s.manager] = s.liveBody !== "" ? s.liveBody : null;
                }
              }
              renderDialog(true, action.manager);
              next.open = true;
              next.manager = action.manager;
              next.liveBody = next.keptByManager[action.manager] ?? "";
              next.pendingRestoreByManager[action.manager] = null;
              next.sendingId = null;
              next.errorVisible = false;
              break;
            }
            case "edit": {
              typeBody(action.body);
              next.liveBody = action.body;
              next.errorVisible = false;
              break;
            }
            case "dismiss": {
              act(() => {
                document.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
              });
              if (s.sendingId === null) {
                next.keptByManager[s.manager] = s.liveBody !== "" ? s.liveBody : null;
              }
              next.open = false;
              next.liveBody = "";
              next.sendingId = null;
              next.errorVisible = false;
              next.closeCalls += 1;
              break;
            }
            case "cancel": {
              act(() => cancelButton().click());
              next.keptByManager[s.manager] = null;
              next.pendingRestoreByManager[s.manager] = null;
              next.open = false;
              next.liveBody = "";
              next.sendingId = null;
              next.errorVisible = false;
              next.closeCalls += 1;
              break;
            }
            case "send": {
              const before = new Set(pendingById.keys());
              act(() => sendButton().click());
              let created: PendingSend | undefined;
              for (const [id, entry] of pendingById) {
                if (!before.has(id)) created = entry;
              }
              expect(created).toBeDefined();
              next.pendingSends.push(created!);
              next.sendingId = created!.id;
              next.keptByManager[s.manager] = null;
              next.pendingRestoreByManager[s.manager] = created!.id;
              break;
            }
            case "switchOwner": {
              if (s.keptByManager.m1 !== null || s.keptByManager.m2 !== null) cov.ownerSwitchesWithKeptDraft += 1;
              if (s.open && s.liveBody !== "") cov.ownerSwitchesWithOpenDirtyDraft += 1;
              if (s.pendingSends.some((p) => p.ownerSeq === s.ownerSeq)) cov.ownerSwitchesDuringInFlightSend += 1;
              if (action.crossTab) cov.crossTabOwnerSwitches += 1;
              ownerCounter += 1;
              const nextToken = `mbt-owner-${seed}-${ownerCounter}`;
              await act(async () => {
                if (action.crossTab) switchCredentialFromAnotherTab(nextToken);
                else setToken(nextToken);
              });
              await flush();
              next.ownerSeq = ownerCounter;
              next.keptByManager = { m1: null, m2: null };
              next.pendingRestoreByManager = { m1: null, m2: null };
              next.sendingId = null;
              next.errorVisible = false;
              if (s.open) {
                next.open = false;
                next.liveBody = "";
                next.closeCalls += 1;
              }
              break;
            }
            case "settle": {
              const target = next.pendingSends.find((p) => p.id === action.sendId)!;
              next.pendingSends = next.pendingSends.filter((p) => p.id !== action.sendId);
              pendingById.delete(action.sendId);
              await act(async () => {
                if (action.ok) target.d.resolve();
                else target.d.reject(new Error("Synthetic send error"));
              });
              await flush();

              const sameOwner = target.ownerSeq === next.ownerSeq;
              if (!sameOwner) {
                if (action.ok) cov.staleSendOkDropped += 1;
                else cov.staleSendFailDropped += 1;
              } else if (action.ok) {
                cov.sameOwnerSendSucceeded += 1;
                next.sentToasts += 1;
                if (next.pendingRestoreByManager[target.manager] === target.id) {
                  next.pendingRestoreByManager[target.manager] = null;
                }
                if (next.open && next.sendingId === target.id) {
                  next.open = false;
                  next.liveBody = "";
                  next.sendingId = null;
                  next.errorVisible = false;
                  next.closeCalls += 1;
                }
              } else {
                if (next.open && next.sendingId === target.id) {
                  next.sendingId = null;
                  next.errorVisible = true;
                } else if (next.pendingRestoreByManager[target.manager] === target.id) {
                  cov.sameOwnerFailRestoredOffscreen += 1;
                  next.keptByManager[target.manager] = target.body;
                }
                if (next.pendingRestoreByManager[target.manager] === target.id) {
                  next.pendingRestoreByManager[target.manager] = null;
                }
              }
              break;
            }
          }

          const dlg = dialog();
          return {
            state: next,
            observed: {
              open: currentOpen && dlg !== null,
              body: dlg ? bodyField().value : null,
              hasError: dlg ? dlg.querySelector('[role="alert"]') !== null : false,
              toasts: toast.mock.calls.length,
              closes: closeCalls,
            },
          };
        },
        invariants({ stateAfter, observed }) {
          const errs: string[] = [];
          if (observed.open !== stateAfter.open) errs.push(`open=${String(observed.open)} expected=${String(stateAfter.open)}`);
          const expectedBody = stateAfter.open ? stateAfter.liveBody : null;
          if (observed.body !== expectedBody) errs.push(`body=${JSON.stringify(observed.body)} expected=${JSON.stringify(expectedBody)}`);
          if (observed.hasError !== stateAfter.errorVisible) {
            errs.push(`hasError=${String(observed.hasError)} expected=${String(stateAfter.errorVisible)}`);
          }
          if (observed.toasts !== stateAfter.sentToasts) {
            errs.push(`toasts=${observed.toasts} expected=${stateAfter.sentToasts}`);
          }
          if (observed.closes !== stateAfter.closeCalls) {
            errs.push(`closes=${observed.closes} expected=${stateAfter.closeCalls}`);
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

    expect(cov.ownerSwitchesWithKeptDraft).toBeGreaterThan(0);
    expect(cov.ownerSwitchesWithOpenDirtyDraft).toBeGreaterThan(0);
    expect(cov.crossTabOwnerSwitches).toBeGreaterThan(0);
    expect(cov.ownerSwitchesDuringInFlightSend).toBeGreaterThan(0);
    expect(cov.staleSendOkDropped).toBeGreaterThan(0);
    expect(cov.staleSendFailDropped).toBeGreaterThan(0);
    expect(cov.sameOwnerFailRestoredOffscreen).toBeGreaterThan(0);
    expect(cov.sameOwnerSendSucceeded).toBeGreaterThan(0);
    expect(cov.managerIsolationChecked).toBeGreaterThan(0);
  });

  it("retires open and hidden FullMailBody reply composers across bounded seeded cross-tab credential switches", async () => {
    type Mgr = "mgr-a" | "mgr-b";
    type Action =
      | { kind: "openReply" }
      | { kind: "switchManager"; manager: Mgr }
      | { kind: "switchOwner"; crossTab: boolean }
      | { kind: "dismiss" };

    interface ModelState {
      ownerSeq: number;
      manager: Mgr;
      replyOwnerSeq: number | null;
      replyManager: Mgr | null;
      replyAccountId: string | null;
    }

    const cov = {
      openReplyCrossTabRetired: 0,
      hiddenReplyCrossTabCleared: 0,
      returnedToPriorManagerAfterSwitch: 0,
      sameOwnerHiddenReplyRestored: 0,
    };

    const runSeed = async (seed: number, steps: number) => {
      const itemId = `mbt-full-mail-${++seq}`;
      let ownerCounter = 1;
      let activeMgr: Mgr = "mgr-a";

      transport.mockReset();
      toast.mockClear();
      resetMailForTests();

      transport.mockImplementation((path, init) => {
        if (path === "/mail/accounts") return Promise.resolve({ accounts });
        if (path.startsWith("/mail/messages/")) {
          const hdrs = new Headers((init as { headers?: HeadersInit } | undefined)?.headers);
          const mgr = hdrs.get(MANAGER_HEADER) ?? "mgr-a";
          return Promise.resolve({ message: makeMailMessage(`${mgr}-o${ownerCounter}`) });
        }
        throw new Error(`unexpected path: ${path}`);
      });

      const renderMail = async (manager: Mgr) => {
        activeMgr = manager;
        const accountId = manager === "mgr-a" ? "acc-a" : "acc-b";
        await act(async () => {
          root.render(
            <ItemManager.Provider value={manager}>
              <FullMailBody
                item={{
                  id: itemId,
                  manager,
                  source: "mail",
                  read: true,
                  mail: { account_id: accountId, uids: [1] },
                } as InboxItem}
              />
            </ItemManager.Provider>,
          );
        });
        await flush();
      };

      const model: AsyncMbtModel<
        ModelState,
        Action,
        { dialogOpen: boolean; dialogAccount: string | null }
      > = {
        name: "full-mail-body-reply-credential-fencing",
        async initial() {
          ownerCounter = 1;
          await act(async () => root.unmount());
          root = createRoot(host);
          resetMailForTests();
          await act(async () => {
            setToken(`mbt-fullmail-owner-${seed}-${ownerCounter}`);
          });
          await renderMail("mgr-a");
          return {
            ownerSeq: ownerCounter,
            manager: "mgr-a",
            replyOwnerSeq: null,
            replyManager: null,
            replyAccountId: null,
          };
        },
        actions(s: ModelState, rng: Prng): readonly Action[] {
          const list: Action[] = [];
          const visible = s.replyOwnerSeq === s.ownerSeq && s.replyManager === s.manager;
          if (!visible) {
            list.push({ kind: "openReply" });
          } else {
            list.push({ kind: "dismiss" });
          }
          const otherMgr: Mgr = s.manager === "mgr-a" ? "mgr-b" : "mgr-a";
          list.push({ kind: "switchManager", manager: otherMgr });
          list.push({ kind: "switchOwner", crossTab: rng.bool() });
          return list;
        },
        async step(s: ModelState, action: Action) {
          const next: ModelState = { ...s };
          switch (action.kind) {
            case "openReply": {
              const btn = [...document.querySelectorAll("button")].find(
                (b) => b.textContent?.trim() === t("inbox-inboxbodies.reply"),
              )!;
              expect(btn).toBeDefined();
              act(() => btn.click());
              next.replyOwnerSeq = s.ownerSeq;
              next.replyManager = s.manager;
              next.replyAccountId = s.manager === "mgr-a" ? "acc-a" : "acc-b";
              break;
            }
            case "switchManager": {
              const wasClearedFromEarlierOwner = s.replyOwnerSeq === null && s.replyManager === null;
              await renderMail(action.manager);
              next.manager = action.manager;
              if (s.replyOwnerSeq === s.ownerSeq && s.replyManager === action.manager) {
                cov.sameOwnerHiddenReplyRestored += 1;
              } else if (wasClearedFromEarlierOwner && activeMgr === action.manager) {
                cov.returnedToPriorManagerAfterSwitch += 1;
              }
              break;
            }
            case "switchOwner": {
              if (s.replyOwnerSeq === s.ownerSeq) {
                if (s.replyManager === s.manager) {
                  if (action.crossTab) cov.openReplyCrossTabRetired += 1;
                } else if (action.crossTab) {
                  cov.hiddenReplyCrossTabCleared += 1;
                }
              }
              ownerCounter += 1;
              const nextToken = `mbt-fullmail-owner-${seed}-${ownerCounter}`;
              await act(async () => {
                if (action.crossTab) switchCredentialFromAnotherTab(nextToken);
                else setToken(nextToken);
              });
              await flush();
              next.ownerSeq = ownerCounter;
              next.replyOwnerSeq = null;
              next.replyManager = null;
              next.replyAccountId = null;
              break;
            }
            case "dismiss": {
              act(() => {
                document.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
              });
              next.replyOwnerSeq = null;
              next.replyManager = null;
              next.replyAccountId = null;
              break;
            }
          }

          const dlg = dialog();
          return {
            state: next,
            observed: {
              dialogOpen: dlg !== null,
              dialogAccount: dlg ? field("from").value : null,
            },
          };
        },
        invariants({ stateAfter, observed }) {
          const errs: string[] = [];
          const expectedOpen =
            stateAfter.replyOwnerSeq === stateAfter.ownerSeq &&
            stateAfter.replyManager === stateAfter.manager;
          if (observed.dialogOpen !== expectedOpen) {
            errs.push(`dialogOpen=${String(observed.dialogOpen)} expected=${String(expectedOpen)}`);
          }
          if (expectedOpen && observed.dialogAccount !== stateAfter.replyAccountId) {
            errs.push(`dialogAccount=${String(observed.dialogAccount)} expected=${String(stateAfter.replyAccountId)}`);
          }
          return errs;
        },
      };

      const res = await runMbtAsync(model, seed, { steps });
      expect(res.ok, res.violation ? JSON.stringify(res.violation) : undefined).toBe(true);
    };

    for (let seed = 1; seed <= 30; seed++) {
      await runSeed(seed, 20);
    }

    expect(cov.openReplyCrossTabRetired).toBeGreaterThan(0);
    expect(cov.hiddenReplyCrossTabCleared).toBeGreaterThan(0);
    expect(cov.returnedToPriorManagerAfterSwitch).toBeGreaterThan(0);
    expect(cov.sameOwnerHiddenReplyRestored).toBeGreaterThan(0);
  });
});
