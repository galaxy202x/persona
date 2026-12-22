// @vitest-environment jsdom
// Optionless decision and acceptance rows render DecisionVisualEvidence when ask.visual_evidence.screenshots is present (#38512).
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
vi.hoisted(() => {
  globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver;
  window.matchMedia ??= ((query: string) => ({ matches: false, media: query, onchange: null, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false })) as typeof window.matchMedia;
});

const blobMock = vi.fn();

vi.mock("../../lib/api", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../lib/api")>();
  return {
    ...actual,
    apiBlob: (...args: unknown[]) => blobMock(...args),
    credentialOwner: () => "owner-1",
  };
});

import { initI18n } from "../../i18n";
import { askRow } from "../../lib/brief-rows";
import { MANAGER_HEADER } from "../../lib/manager-choice";
import { reset } from "../../lib/store";
import type { Todo, TodoAsk } from "../../lib/todos";
import { AcceptRow } from "./Brief";
import { TaskDecision } from "./TaskDecision";
import { VerifyDrawer } from "./VerifyDrawer";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const at = "2026-12-22T08:00:00Z";

function makeTodo(ask: TodoAsk): Todo {
  return {
    id: "todo-optless",
    title: "Verify updated settings layout",
    manager: "m1",
    created_at: at,
    updated_at: at,
    supervision: { supervisor: "c1", state: "needs_user", reviews: [{ at, verdict: "needs_user" }] },
    decision_review: { review_at: at },
    ask,
  } as Todo;
}

let host: HTMLDivElement;
let root: Root;

async function render(el: React.ReactNode) {
  await act(async () => root.render(el));
  await act(async () => {
    await new Promise((resolve) => setTimeout(resolve, 0));
  });
}

describe("TaskDecision optionless AcceptRow visual evidence (#38512)", () => {
  beforeEach(async () => {
    await initI18n("en");
    blobMock.mockReset();
    URL.createObjectURL = vi.fn(() => "blob:mock-url");
    URL.revokeObjectURL = vi.fn();
    vi.stubGlobal("fetch", vi.fn(async () => new Response("{}", { headers: { "Content-Type": "application/json" } })));
    host = document.createElement("div");
    document.body.append(host);
    root = createRoot(host);
  });

  afterEach(async () => {
    act(() => root.unmount());
    host.remove();
    reset();
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
    await initI18n("zh-Hans");
  });

  it("renders DecisionVisualEvidence when an optionless ask carries screenshots", async () => {
    blobMock.mockResolvedValue(new Blob(["png"], { type: "image/png" }));
    const ask: TodoAsk = {
      outcome: "decide",
      verdict: "Take the updated layout?",
      recommend: "Ship the updated layout",
      asked_at: at,
      visual_evidence: {
        screenshots: [
          {
            label: "Updated layout",
            image_url: "/api/v1/todos/todo-optless/images/decision-2026-12-22T08:00:00Z-0",
          },
        ],
      },
    };

    await render(<TaskDecision todo={makeTodo(ask)} />);

    expect(host.querySelector('[data-brief-row="accept"]')).not.toBeNull();
    expect(host.querySelector("[data-decision-visual-evidence]")).not.toBeNull();
    expect(host.querySelector("img")).not.toBeNull();
    expect(host.textContent).toContain("Updated layout");
    expect(blobMock).toHaveBeenCalledTimes(1);
  });

  it("does not render DecisionVisualEvidence when an optionless ask has no visual evidence", async () => {
    const ask: TodoAsk = {
      outcome: "decide",
      verdict: "Continue with the current plan?",
      recommend: "Continue",
      asked_at: at,
    };

    await render(<TaskDecision todo={makeTodo(ask)} />);

    expect(host.querySelector('[data-brief-row="accept"]')).not.toBeNull();
    expect(host.querySelector("[data-decision-visual-evidence]")).toBeNull();
    expect(blobMock).not.toHaveBeenCalled();
  });

  it("renders DecisionVisualEvidence for metrics-only optionless ask", async () => {
    const ask: TodoAsk = {
      outcome: "decide",
      verdict: "Accept latency improvement?",
      recommend: "Accept",
      asked_at: at,
      visual_evidence: {
        metrics: [
          { metric: "P95 latency", before: "180ms", after: "95ms", delta: "-47%", status: "improved" },
        ],
      },
    };

    await render(<TaskDecision todo={makeTodo(ask)} />);

    expect(host.querySelectorAll("[data-decision-visual-evidence]")).toHaveLength(1);
    expect(host.querySelector("[data-decision-visual-metrics]")?.textContent).toContain("P95 latency");
    expect(blobMock).not.toHaveBeenCalled();
  });

  it("renders visual evidence exactly once in AcceptRow verify drawer and forwards path and manager", async () => {
    blobMock.mockResolvedValue(new Blob(["png"], { type: "image/png" }));
    const ask: TodoAsk = {
      verdict: "Ready for verification",
      asked_at: "2026-12-22T08:00:00.000Z",
      visual_evidence: {
        screenshots: [
          {
            label: "Drawer shot",
            image_url: "/api/v1/todos/todo-optless/images/decision-2026-12-22T08:00:00Z-0",
          },
        ],
      },
    };
    const todo = makeTodo(ask);
    const row = { ...askRow(todo, ask), asked_at: at };

    await render(
      <AcceptRow
        row={row}
        manager={todo.manager}
        verification={todo}
        verifyDrawerContent={<div data-drawer-body>Verification body</div>}
      />,
    );

    expect(host.querySelector("[data-drawer-body]")).not.toBeNull();
    expect(host.querySelectorAll("[data-decision-visual-evidence]")).toHaveLength(1);
    expect(host.querySelectorAll("img")).toHaveLength(1);
    expect(blobMock).toHaveBeenCalledTimes(1);
    expect(blobMock.mock.calls[0]?.[0]).toBe("/todos/todo-optless/images/decision-2026-12-22T08:00:00Z-0");
    expect(blobMock.mock.calls[0]?.[1]?.headers).toEqual({ [MANAGER_HEADER]: "m1" });
  });

  it("renders visual evidence exactly once through real VerifyDrawer entry and fetches image once", async () => {
    blobMock.mockResolvedValue(new Blob(["png"], { type: "image/png" }));
    const ask: TodoAsk = {
      verdict: "Ready for verification",
      asked_at: at,
      visual_evidence: {
        screenshots: [
          {
            label: "Verified layout",
            image_url: "/api/v1/todos/todo-optless/images/decision-2026-12-22T08:00:00Z-0",
          },
        ],
      },
    };
    const todo: Todo = {
      ...makeTodo(ask),
      supervision: { supervisor: "c1", state: "user_check", reviews: [{ at, verdict: "accepted", note: "Checked build" }] },
    };
    vi.stubGlobal(
      "fetch",
      vi.fn(async () => new Response(JSON.stringify(todo), { headers: { "Content-Type": "application/json" } })),
    );

    await render(<VerifyDrawer todo={todo} conversation="conv-1" />);

    expect(host.querySelector("[data-verify-drawer-head]")).not.toBeNull();
    expect(host.querySelectorAll("[data-decision-visual-evidence]")).toHaveLength(1);
    expect(host.querySelectorAll("img")).toHaveLength(1);
    expect(blobMock).toHaveBeenCalledTimes(1);
    expect(blobMock.mock.calls[0]?.[0]).toBe("/todos/todo-optless/images/decision-2026-12-22T08:00:00Z-0");
    expect(blobMock.mock.calls[0]?.[1]?.headers).toEqual({ [MANAGER_HEADER]: "m1" });
  });

  it("does not attach verification visual evidence when a legacy brief row has empty asked_at", async () => {
    blobMock.mockResolvedValue(new Blob(["png"], { type: "image/png" }));
    const ask: TodoAsk = {
      verdict: "Newer round",
      asked_at: at,
      visual_evidence: {
        screenshots: [
          {
            label: "Newer shot",
            image_url: "/api/v1/todos/todo-optless/images/decision-2026-12-22T08:00:00Z-0",
          },
        ],
      },
    };
    const todo = makeTodo(ask);
    const legacyRow = { ...askRow(todo, ask), asked_at: "" };

    await render(<AcceptRow row={legacyRow} manager={todo.manager} verification={todo} />);

    expect(host.querySelector("[data-decision-visual-evidence]")).toBeNull();
    expect(blobMock).not.toHaveBeenCalled();
  });
});
