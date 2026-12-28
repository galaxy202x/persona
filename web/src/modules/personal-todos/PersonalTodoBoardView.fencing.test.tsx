// @vitest-environment jsdom
// Regression tests for cross-manager rename fencing and inline quick-add double-submit/scope guards.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { addCatalogs, initI18n } from "../../i18n";
import { personalTodos } from "./module";
import { PersonalTodoBoardView, type PersonalTodoBoardViewProps } from "./PersonalTodoBoardView";
import type { PersonalTodoSectionColumn } from "./sections";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

type Deferred<T> = {
  promise: Promise<T>;
  resolve: (value: T) => void;
};

function defer<T>(): Deferred<T> {
  let resolve!: (value: T) => void;
  const promise = new Promise<T>((res) => {
    resolve = res;
  });
  return { promise, resolve };
}

function setInputValue(el: HTMLInputElement, value: string) {
  const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")?.set;
  setter?.call(el, value);
  el.dispatchEvent(new Event("input", { bubbles: true }));
  el.dispatchEvent(new Event("change", { bubbles: true }));
}

const settle = async (turns = 6) => {
  for (let i = 0; i < turns; i++) {
    await act(async () => {
      await Promise.resolve();
    });
  }
};

function makeColumns(section: string): PersonalTodoSectionColumn[] {
  return [
    { key: "default", section: "", label: "Inbox", isDefault: true, items: [], totalCount: 0 },
    { key: `section:${section}`, section, label: section, isDefault: false, items: [], totalCount: 0 },
  ];
}

function makeProps(over: Partial<PersonalTodoBoardViewProps> = {}): PersonalTodoBoardViewProps {
  return {
    columns: makeColumns("Work"),
    allSections: ["Work"],
    now: Date.parse("2026-12-01T12:00:00Z"),
    manager: "alpha",
    selectedId: null,
    confirmDeleteId: null,
    deletingId: null,
    onOpenDetails: vi.fn(),
    onToggleDone: vi.fn(),
    onSomedayToggle: vi.fn(),
    onRestore: vi.fn(),
    onRequestDelete: vi.fn(),
    onCancelDelete: vi.fn(),
    onConfirmDelete: vi.fn(),
    onMoveSection: vi.fn().mockResolvedValue(undefined),
    onCreateTodo: vi.fn().mockResolvedValue(true),
    onCreateSection: vi.fn().mockReturnValue(true),
    onRenameSection: vi.fn().mockResolvedValue(true),
    onDeleteEmptySection: vi.fn(),
    ...over,
  };
}

let host: HTMLDivElement;
let root: Root;

beforeEach(async () => {
  await initI18n("en");
  await addCatalogs(personalTodos.locales!);
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  if (root) act(() => root.unmount());
  host?.remove();
  vi.restoreAllMocks();
});

describe("PersonalTodoBoardView and InlineTodoQuickAdd fencing", () => {
  it("prevents an in-flight rename from Manager A from wiping Manager B's active rename editor", async () => {
    const renameAlpha = defer<boolean>();
    const onRenameSection = vi.fn().mockImplementation((oldName: string) => {
      if (oldName === "Work") return renameAlpha.promise;
      return Promise.resolve(true);
    });

    const alphaProps = makeProps({
      manager: "alpha",
      columns: makeColumns("Work"),
      allSections: ["Work"],
      onRenameSection,
    });

    await act(async () => root.render(<PersonalTodoBoardView {...alphaProps} />));
    await settle();

    // Start and commit rename on Manager A (stays in-flight).
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="board-section-title-btn"][data-section="Work"]')!.click());
    await settle(2);
    const alphaInput = host.querySelector<HTMLInputElement>('[data-testid="board-section-rename-input"]')!;
    act(() => {
      setInputValue(alphaInput, "Projects");
      alphaInput.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true }));
    });
    await settle(2);
    expect(onRenameSection).toHaveBeenCalledWith("Work", "Projects");

    // Switch to Manager B and start renaming section "Home".
    const betaProps = makeProps({
      manager: "beta",
      columns: makeColumns("Home"),
      allSections: ["Home"],
      onRenameSection,
    });
    await act(async () => root.render(<PersonalTodoBoardView {...betaProps} />));
    await settle();

    act(() => host.querySelector<HTMLButtonElement>('[data-testid="board-section-title-btn"][data-section="Home"]')!.click());
    await settle(2);
    const betaInput = host.querySelector<HTMLInputElement>('[data-testid="board-section-rename-input"]')!;
    act(() => setInputValue(betaInput, "Personal"));
    await settle(2);

    // Manager A's stale rename now settles — must NOT close or clear Manager B's rename editor.
    act(() => renameAlpha.resolve(true));
    await settle();

    const activeInput = host.querySelector<HTMLInputElement>('[data-testid="board-section-rename-input"]');
    expect(activeInput).not.toBeNull();
    expect(activeInput?.value).toBe("Personal");
  });

  it("blocks synchronous double-Enter in InlineTodoQuickAdd before React commits submitting state", async () => {
    const createDeferred = defer<boolean>();
    const onCreateTodo = vi.fn().mockReturnValue(createDeferred.promise);

    await act(async () => root.render(<PersonalTodoBoardView {...makeProps({ onCreateTodo })} />));
    await settle();

    act(() => host.querySelector<HTMLButtonElement>('[data-testid="board-col-add-btn"][data-section="Work"]')!.click());
    await settle(2);

    const input = host.querySelector<HTMLInputElement>('[data-testid="board-col-add-input"][data-section="Work"]')!;
    act(() => setInputValue(input, "Send status update"));
    await settle(2);

    act(() => {
      input.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true }));
      input.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true }));
    });
    await settle(2);

    expect(onCreateTodo).toHaveBeenCalledTimes(1);

    act(() => createDeferred.resolve(true));
    await settle();
    expect(host.querySelector<HTMLInputElement>('[data-testid="board-col-add-input"][data-section="Work"]')?.value).toBe("");
  });

  it("resets InlineTodoQuickAdd on manager switch and ignores late completion from the previous manager", async () => {
    const createAlpha = defer<boolean>();
    const onCreateTodo = vi.fn().mockImplementation((title: string) => {
      if (title === "Alpha note") return createAlpha.promise;
      return Promise.resolve(true);
    });

    await act(async () => root.render(<PersonalTodoBoardView {...makeProps({ manager: "alpha", onCreateTodo })} />));
    await settle();

    // Open and submit in Default column ("") on Manager A (stays in-flight).
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="board-col-add-btn"][data-section=""]')!.click());
    await settle(2);
    const alphaInput = host.querySelector<HTMLInputElement>('[data-testid="board-col-add-input"][data-section=""]')!;
    act(() => setInputValue(alphaInput, "Alpha note"));
    await settle(2);
    act(() => alphaInput.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true })));
    await settle(2);

    // Switch to Manager B: Default column stays mounted, must NOT retain Manager A's draft or busy lock.
    await act(async () => root.render(<PersonalTodoBoardView {...makeProps({ manager: "beta", onCreateTodo })} />));
    await settle();

    expect(host.querySelector('[data-testid="board-col-add-input"][data-section=""]')).toBeNull();
    const betaAddBtn = host.querySelector<HTMLButtonElement>('[data-testid="board-col-add-btn"][data-section=""]')!;
    act(() => betaAddBtn.click());
    await settle(2);

    const betaInput = host.querySelector<HTMLInputElement>('[data-testid="board-col-add-input"][data-section=""]')!;
    expect(betaInput.disabled).toBe(false);
    act(() => setInputValue(betaInput, "Beta note"));
    await settle(2);

    // Late resolution from Manager A must NOT wipe Manager B's active draft.
    act(() => createAlpha.resolve(true));
    await settle();
    expect(host.querySelector<HTMLInputElement>('[data-testid="board-col-add-input"][data-section=""]')?.value).toBe("Beta note");
  });
});
