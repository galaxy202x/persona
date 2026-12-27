// @vitest-environment jsdom
// #43954 review (P2): a generic screen card that carries neither a warning nor a valid deadline must not even start
// loading the CommandScreenCard chunk. ScreenDeadlineNotice is a lazyPage, so merely mounting it requests the whole
// chunk. This file gets its own module registry and the mocked chunk factory counts every time it is asked for.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";

const commandChunk = vi.hoisted(() => ({ evaluations: 0 }));
vi.mock("./CommandScreenCard", () => {
  commandChunk.evaluations += 1;
  return {
    CommandScreenCard: () => <div data-command-screen-card />,
    ScreenDeadlineNotice: () => <div data-screen-deadline-notice />,
  };
});

const calls = vi.hoisted(() => [] as { path: string; body: Record<string, unknown> }[]);
vi.mock("../../lib/ops", () => ({
  apiOp: vi.fn(async (path: string, init: { json: Record<string, unknown> }) => {
    calls.push({ path, body: init.json });
    return {};
  }),
}));

import { InteractionCard } from "./Interactions";
import { getState } from "../../lib/store";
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
  id: "scr_generic_lazy_gate",
  machine_id: "m",
  session_id: "s",
  kind: "screen",
  screen: "Do you want to proceed?\n1. Yes\n2. No",
  dialog: {
    question: "Do you want to proceed?",
    rev: "generic-rev-lazy",
    detail: "Some terminal rows the hub read as a generic screen.",
    options: [{ key: "1", label: "Yes" }, { key: "2", label: "No" }],
    ...dialog,
  },
});

const mount = async (dialog: Partial<ScreenDialog> = {}) => {
  await act(async () => root.render(<InteractionCard ix={genericCard(dialog)} />));
  await flush();
};

beforeAll(async () => {
  await approvalRules.load();
}, 60_000);

beforeEach(() => {
  calls.length = 0;
  commandChunk.evaluations = 0;
  Object.assign(getState(), { sessions: { m: [{ machine_id: "m", session_id: "s" } as Session] }, interactions: [], answered: {} });
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

describe("generic screen card lazy notice gate (#43954 P2)", () => {
  it("does not load the CommandScreenCard chunk for a plain card with no warning or deadline", async () => {
    await mount();
    // the card itself drew its own options, so the render really happened
    expect(host.querySelectorAll("[data-tap-answer]")).toHaveLength(2);
    expect(commandChunk.evaluations).toBe(0);
    expect(host.querySelector("[data-screen-deadline-notice]")).toBeNull();
  });

  it("does not load the chunk for a whitespace-only warning", async () => {
    await mount({ warning: "   \n\t" });
    expect(host.querySelectorAll("[data-tap-answer]")).toHaveLength(2);
    expect(commandChunk.evaluations).toBe(0);
    expect(host.querySelector("[data-screen-deadline-notice]")).toBeNull();
  });

  it("does not load the chunk for an unparseable deadline_at", async () => {
    await mount({ deadline_at: "not an RFC 3339 time" });
    expect(host.querySelectorAll("[data-tap-answer]")).toHaveLength(2);
    expect(commandChunk.evaluations).toBe(0);
    expect(host.querySelector("[data-screen-deadline-notice]")).toBeNull();
  });

  it("does not load the chunk for an empty deadline_at", async () => {
    await mount({ deadline_at: "" });
    expect(commandChunk.evaluations).toBe(0);
    expect(host.querySelector("[data-screen-deadline-notice]")).toBeNull();
  });
});
