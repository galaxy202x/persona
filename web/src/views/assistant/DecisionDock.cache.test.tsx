// @vitest-environment jsdom
// A decision card that already popped up in this conversation stays folded on the next visit, while a new request,
// an explicit entry/focus/reveal and the call surface still open it (#40102).
import { act, useState } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { DecisionDock } from "./DecisionPager";
import { decisionKey } from "../../lib/decision-pager";
import { DECISION_SHOWN_STORAGE_KEY, shownDecisionKeys } from "../../lib/decision-pager-cards";
import { reset, upsertSession } from "../../lib/store";
import type { Interaction, Session } from "../../lib/types";
import { loadPages } from "../../lib/lazy-page";

await loadPages();
(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const ask = (id: string): Interaction => ({
  id, machine_id: "box", session_id: "agent", kind: "question", tool_name: "AskUserQuestion",
  created_at: "2026-12-24T00:00:00Z",
  questions: [{ header: "Deploy", question: `Ship ${id} first?`, multi_select: false,
    options: [{ label: "Staging first" }, { label: "Production" }] }],
}) as unknown as Interaction;

type RevealRef = { current: ((id: string) => boolean) | null };
type DockProps = {
  cards: readonly Interaction[];
  revealRef: RevealRef;
  conversation?: string;
  focusDecision?: string;
  inCall?: boolean;
  sourceOpen?: boolean;
  trayOpen?: boolean;
};

function Dock({ cards, revealRef, conversation = "agent", focusDecision, inCall = false, sourceOpen = false, trayOpen = false }: DockProps) {
  const [entrySlot, setEntrySlot] = useState<HTMLSpanElement | null>(null);
  return (
    <>
      <span ref={setEntrySlot} />
      <DecisionDock turnAsks={cards} taskDecisions={[]} focusDecision={focusDecision} clearTray={noop} decisionId="decision-test"
        conversation={conversation} openDecisionSource={noop} inCall={inCall} sourceOpen={sourceOpen} trayOpen={trayOpen}
        capsule="" revealRef={revealRef} entrySlot={entrySlot} />
    </>
  );
}

const noop = () => {};
let host: HTMLDivElement;
let root: Root;
let revealRef: RevealRef;

beforeEach(() => {
  localStorage.clear();
  upsertSession({ machine_id: "box", session_id: "agent", title: "Agent", status: "idle", state: "needs_you",
    capabilities: { read: true, send: true, approve: true } } as Session);
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  revealRef = { current: null };
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  reset();
  vi.restoreAllMocks();
});

const panel = () => host.querySelector("[data-decision-pager]");
const entry = () => host.querySelector<HTMLButtonElement>("[data-decision-entry]");

function renderDock(cards: readonly Interaction[], options: Partial<Omit<DockProps, "cards" | "revealRef">> = {}) {
  act(() => root.render(<Dock cards={cards} revealRef={revealRef} {...options} />));
}

function remount(cards: readonly Interaction[], options: Partial<Omit<DockProps, "cards" | "revealRef">> = {}) {
  act(() => root.render(null));
  renderDock(cards, options);
}

it("opens a first visit, records the card, and starts folded when only that card remains", () => {
  const card = ask("first");
  renderDock([card]);
  expect(panel()).not.toBeNull();
  expect(shownDecisionKeys("agent").has(decisionKey(card))).toBe(true);

  remount([card]);
  expect(panel()).toBeNull();
  expect(entry()?.getAttribute("aria-expanded")).toBe("false");
  expect(entry()?.textContent).not.toContain("+");
});

it("opens at an unseen card when a re-entered conversation has old and new decisions", () => {
  const oldCard = ask("old");
  const newCard = ask("new");
  renderDock([oldCard]);
  remount([oldCard, newCard]);
  expect(panel()).not.toBeNull();
  expect(panel()?.textContent).toContain("Ship new first?");
  expect(shownDecisionKeys("agent").has(decisionKey(newCard))).toBe(true);
});

it("auto-opens when a new card arrives after the cache fold, without treating it as a repeat", () => {
  const oldCard = ask("old");
  const newCard = ask("new");
  renderDock([oldCard]);
  remount([oldCard]);
  expect(panel()).toBeNull();

  renderDock([oldCard, newCard]);
  expect(panel()).not.toBeNull();
  expect(panel()?.textContent).toContain("Ship new first?");
});

it("opens from the capsule, explicit focus and reveal despite the cache", () => {
  const card = ask("choice");
  renderDock([card]);
  remount([card]);
  expect(panel()).toBeNull();

  act(() => entry()!.click());
  expect(panel()).not.toBeNull();

  remount([card]);
  renderDock([card], { focusDecision: card.id });
  expect(panel()).not.toBeNull();

  remount([card]);
  act(() => { expect(revealRef.current?.(card.id)).toBe(true); });
  expect(panel()).not.toBeNull();
});

it("keeps the in-call surface open and leaves it open after the call ends", () => {
  const card = ask("call");
  renderDock([card]);
  remount([card], { inCall: true });
  expect(panel()).not.toBeNull();

  renderDock([card], { inCall: false });
  expect(panel()).not.toBeNull();
});

it("re-evaluates the cache when the conversation changes without a remount", () => {
  const card = ask("shared");
  renderDock([card], { conversation: "one" });
  remount([card], { conversation: "one" });
  expect(panel()).toBeNull();

  renderDock([card], { conversation: "two" });
  expect(panel()).not.toBeNull();

  renderDock([card], { conversation: "one" });
  expect(panel()).toBeNull();
});

it("opens normally when cache storage throws", () => {
  const getItem = Storage.prototype.getItem;
  const setItem = Storage.prototype.setItem;
  vi.spyOn(Storage.prototype, "getItem").mockImplementation((key) => {
    if (key === DECISION_SHOWN_STORAGE_KEY) throw new DOMException("blocked", "SecurityError");
    return getItem.call(localStorage, key);
  });
  vi.spyOn(Storage.prototype, "setItem").mockImplementation((key, value) => {
    if (key === DECISION_SHOWN_STORAGE_KEY) throw new DOMException("full", "QuotaExceededError");
    setItem.call(localStorage, key, value);
  });
  expect(() => renderDock([ask("storage")])).not.toThrow();
  expect(panel()).not.toBeNull();
});
