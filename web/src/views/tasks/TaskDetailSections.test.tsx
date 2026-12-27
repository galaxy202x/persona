// @vitest-environment jsdom
import { act, type ComponentProps } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../i18n";
import { TaskDetailSections } from "./TaskDetailSections";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
let host: HTMLDivElement;
let root: Root;

beforeEach(async () => {
  await initI18n("en");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

function props(over: Partial<ComponentProps<typeof TaskDetailSections>> = {}): ComponentProps<typeof TaskDetailSections> {
  return {
    onTab: vi.fn(),
    progressCount: 1,
    parent: false,
    decisionCount: 1,
    decisionFormOpen: false,
    header: null,
    glance: <div data-testid="story-current">Current</div>,
    storyDiagram: <div data-testid="story-diagram">Flow</div>,
    attention: <div data-testid="story-pending">Pending decision</div>,
    stage: null,
    progress: <div data-testid="raw-progress">Raw conversation rounds</div>,
    storyHistory: <div data-testid="material-history">Material Journey</div>,
    wait: null,
    blockers: null,
    blocks: null,
    communication: null,
    sources: null,
    brief: <div data-testid="story-criteria">Criteria with evidence</div>,
    agents: null,
    externalRun: null,
    decisions: <div data-testid="prior-decisions">Prior decisions</div>,
    notes: null,
    images: null,
    quickAdd: null,
    relations: null,
    history: null,
    events: null,
    dates: null,
    ...over,
  };
}

describe("Core Task Story section composition", () => {
  it.each([undefined, "overview" as const])("puts decisions before the flow and raw rounds after the Story (tab: %s)", (tab) => {
    act(() => root.render(<TaskDetailSections {...props({ tab })} />));
    const current = host.querySelector<HTMLElement>("[data-testid=story-current]")!;
    const pending = host.querySelector<HTMLElement>("[data-testid=story-pending]")!;
    const diagram = host.querySelector<HTMLElement>("[data-testid=story-diagram]")!;
    const criteria = host.querySelector<HTMLElement>("[data-testid=story-criteria]")!;
    const decisionsToggle = host.querySelector<HTMLButtonElement>("[data-testid=task-story-decisions-toggle]")!;
    const history = host.querySelector<HTMLElement>("[data-testid=material-history]")!;
    const raw = host.querySelector<HTMLElement>("[data-testid=raw-progress]")!;
    for (const [before, after] of [[current, pending], [pending, diagram], [diagram, criteria], [criteria, decisionsToggle], [decisionsToggle, history], [history, raw]]) {
      expect(before.compareDocumentPosition(after) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    }
    expect(decisionsToggle.getAttribute("aria-expanded")).toBe("false");
    expect(decisionsToggle.textContent).toBe("Prior decisions · 1");
    expect(decisionsToggle.textContent).not.toContain("Origin");
    const prior = host.querySelector<HTMLElement>("[data-testid=prior-decisions]")!;
    expect(prior.closest("[inert]")).not.toBeNull();
    act(() => decisionsToggle.click());
    expect(decisionsToggle.getAttribute("aria-expanded")).toBe("true");
    expect(prior.closest("[inert]")).toBeNull();
    expect(host.querySelector("[data-task-story-scene]")?.contains(raw)).toBe(false);
  });

  it("opens the folded decision section when an existing record-decision form is opened", () => {
    act(() => root.render(<TaskDetailSections {...props({ decisionFormOpen: true })} />));
    expect(host.querySelector("[data-testid=task-story-decisions-toggle]")?.getAttribute("aria-expanded")).toBe("true");
    expect(host.querySelector("[data-testid=prior-decisions]")?.closest("[inert]")).toBeNull();
  });
});
