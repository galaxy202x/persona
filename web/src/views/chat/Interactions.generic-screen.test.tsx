// @vitest-environment jsdom
// #23311 Web slice: the generic screen card (a dialog the hub did not read as a shell command) shows the same live
// countdown with its blocked / let-through result and the same plain-words warning with the original under "Original"
// as CommandScreenCard. The hub is faked (apiOp); nothing here mocks the countdown or the disclosure.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
vi.hoisted(() => {
  window.matchMedia ??= ((query: string) => ({ matches: false, media: query, onchange: null, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false })) as typeof window.matchMedia;
});
const calls = vi.hoisted(() => [] as { path: string; body: Record<string, unknown> }[]);
vi.mock("../../lib/ops", () => ({
  apiOp: vi.fn(async (path: string, init: { json: Record<string, unknown> }) => {
    calls.push({ path, body: init.json });
    return {};
  }),
}));
import { InteractionCard, preloadInteractionCards } from "./Interactions";
import { getState } from "../../lib/store";
import { t } from "../../i18n";
import type { Interaction, ScreenDialog, Session } from "../../lib/types";
import { approvalRules } from "../../lib/approval-impact-load";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;
const flush = async () => {
  for (let i = 0; i < 6; i++) await act(async () => { await Promise.resolve(); });
};

/** A generic dialog: no `command`, and detail that does not start with the command heading, so it stays on PlainScreenCard. */
const genericCard = (dialog: Partial<ScreenDialog> = {}): Interaction => ({
  id: "scr_generic_23311",
  machine_id: "m",
  session_id: "s",
  kind: "screen",
  screen: "Do you want to proceed?\n1. Yes\n2. No",
  dialog: {
    question: "Do you want to proceed?",
    rev: "generic-rev-1",
    detail: "Some terminal rows the hub read as a generic screen.",
    options: [{ key: "1", label: "Yes" }, { key: "2", label: "No" }],
    ...dialog,
  },
});

const button = (label: string) =>
  [...host.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent?.trim() === label);

const countdown = () => host.querySelector("[data-screen-countdown]")?.textContent ?? null;
const risk = () => host.querySelector("[data-screen-risk]")?.textContent ?? null;

/** The lazy warning/countdown chunk is in and drawn. */
const noticeShown = () =>
  vi.waitFor(async () => {
    await act(async () => {});
    expect(host.querySelector("[data-screen-risk], [data-screen-countdown]")).not.toBeNull();
  }, { timeout: 3000 });

beforeAll(async () => {
  await approvalRules.load();
  await preloadInteractionCards(); // the generic card's lazy warning/countdown chunk, before fake timers run
}, 60_000);

beforeEach(() => {
  calls.length = 0;
  Object.assign(getState(), { sessions: { m: [{ machine_id: "m", session_id: "s" } as Session] }, interactions: [], answered: {} });
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.useRealTimers();
});

describe("generic screen card deadline countdown (#23311)", () => {
  it("counts down live and says it is blocked when the action is deny", async () => {
    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout", "Date"] });
    const ix = genericCard({
      deadline_action: "deny",
      deadline_at: new Date(Date.now() + 120_000).toISOString(),
    });
    await act(async () => root.render(<InteractionCard ix={ix} />));
    await flush();
    expect(countdown()).toBe(t("chat-commandask.countdown_deny", { time: "2:00" }));

    for (let i = 0; i < 2; i++) await act(async () => { vi.advanceTimersByTime(1000); });
    expect(countdown()).toBe(t("chat-commandask.countdown_deny", { time: "1:58" }));

    for (let i = 0; i < 118; i++) await act(async () => { vi.advanceTimersByTime(1000); });
    expect(countdown()).toBe(t("chat-commandask.countdown_over_deny"));
  });

  it("counts down live and says the request is let through when the action is allow", async () => {
    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout", "Date"] });
    const ix = genericCard({
      deadline_action: "allow",
      deadline_at: new Date(Date.now() + 60_000).toISOString(),
    });
    await act(async () => root.render(<InteractionCard ix={ix} />));
    await flush();
    expect(countdown()).toBe(t("chat-commandask.countdown_allow", { time: "1:00" }));

    for (let i = 0; i < 60; i++) await act(async () => { vi.advanceTimersByTime(1000); });
    expect(countdown()).toBe(t("chat-commandask.countdown_over_allow"));
  });

  it("never shows a frozen clock without a deadline", async () => {
    await act(async () => root.render(<InteractionCard ix={genericCard()} />));
    await flush();
    // options are the card's own content, so the card rendered
    expect(host.querySelectorAll("[data-tap-answer]")).toHaveLength(2);
    expect(countdown()).toBeNull();
  });
});

describe("generic screen card warning (#23311)", () => {
  it("shows the known risk in plain words and the original warning under Original", async () => {
    const ix = genericCard({
      warning: "Claude Code can't rule out a dangerous removal.",
      risk: "delete",
    });
    await act(async () => root.render(<InteractionCard ix={ix} />));
    await noticeShown();

    expect(risk()).toBe(t("chat-commandask.risk_delete"));
    expect(host.textContent).not.toContain("dangerous removal");
    act(() => button(t("ui-disclosure.raw"))!.click());
    await flush();
    expect(host.textContent).toContain("Claude Code can't rule out a dangerous removal.");
    // a warning-only card has no countdown
    expect(countdown()).toBeNull();
  });

  it("shows the generic warning line and the original when risk is unknown or absent", async () => {
    const ix = genericCard({ warning: "The shell may read this command differently." });
    await act(async () => root.render(<InteractionCard ix={ix} />));
    await noticeShown();

    expect(risk()).toBe(t("chat-commandask.risk_other"));
    act(() => button(t("ui-disclosure.raw"))!.click());
    await flush();
    expect(host.textContent).toContain("The shell may read this command differently.");
  });

  it("keeps a warning's raw deadline sentence under Original but runs the live clock separately", async () => {
    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout", "Date"] });
    const ix = genericCard({
      warning: "Boxed warning text.",
      risk: "delete",
      deadline: "Claude Code will automatically block this request in 1:58",
      deadline_action: "deny",
      deadline_at: new Date(Date.now() + 118_000).toISOString(),
    });
    await act(async () => root.render(<InteractionCard ix={ix} />));
    await flush();
    expect(risk()).toBe(t("chat-commandask.risk_delete"));
    expect(countdown()).toBe(t("chat-commandask.countdown_deny", { time: "1:58" }));

    act(() => button(t("ui-disclosure.raw"))!.click());
    await flush();
    expect(host.textContent).toContain("Boxed warning text.");
    expect(host.textContent).toContain("automatically block this request in 1:58");
  });
});

describe("generic screen card without deadline or warning (#23311 non-regression)", () => {
  it("shows neither block and still answers the prompt's option", async () => {
    const ix = genericCard();
    await act(async () => root.render(<InteractionCard ix={ix} />));
    await flush();
    expect(risk()).toBeNull();
    expect(countdown()).toBeNull();

    const yes = [...host.querySelectorAll<HTMLButtonElement>("[data-tap-answer]")].find((b) => b.textContent?.includes("Yes"))!;
    act(() => yes.click());
    await flush();
    expect(calls.map((c) => c.body)).toEqual([{ option: "1" }]);
  });
});
