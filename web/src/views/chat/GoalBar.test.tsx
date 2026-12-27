// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { t } from "../../i18n";
import { GOAL_CONDITION_MAX } from "./goal-actions";
import type { GoalInfo } from "../../lib/types";

vi.hoisted(() => {
  const g = globalThis as Record<string, unknown>;
  g.matchMedia = () => ({ matches: false, addEventListener() {}, removeEventListener() {} });
});

const { GoalBar } = await import("./GoalBar");
(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

const ACTIVE_GOAL: GoalInfo = {
  objective: "All tests pass\nand build succeeds",
  status: "active",
  reason: "One unit test is still failing",
  tokens_used: 12000,
  seconds: 180,
};

function setTextareaValue(el: HTMLTextAreaElement, value: string) {
  const setter = Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")?.set;
  setter?.call(el, value);
  el.dispatchEvent(new Event("input", { bubbles: true }));
}

async function openDialog() {
  const bar = host.querySelector<HTMLButtonElement>("[data-goal-bar]")!;
  expect(bar).not.toBeNull();
  await act(async () => {
    bar.click();
  });
  const dialog = document.querySelector<HTMLElement>("[data-goal-dialog]");
  expect(dialog).not.toBeNull();
  return dialog!;
}

beforeEach(() => {
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

describe("GoalBar", () => {
  it("renders read-only details with no action buttons and no composer command hint when onSendGoalCommand is omitted", async () => {
    act(() => root.render(<GoalBar goal={ACTIVE_GOAL} />));
    const dialog = await openDialog();

    expect(dialog.textContent).toContain("All tests pass");
    expect(dialog.textContent).toContain("One unit test is still failing");
    expect(dialog.textContent).not.toContain("/goal");
    expect(document.querySelector("[data-dialog-footer]")).toBeNull();
    expect(document.querySelector("[data-goal-edit]")).toBeNull();
    expect(document.querySelector("[data-goal-clear]")).toBeNull();
    expect(document.querySelector("[data-goal-pause]")).toBeNull();
    expect(document.querySelector("[data-goal-resume]")).toBeNull();
  });

  it("updates a goal with multiline whitespace collapsed to a single line and closes on success", async () => {
    const onSend = vi.fn().mockResolvedValue(true);
    act(() => root.render(<GoalBar goal={ACTIVE_GOAL} onSendGoalCommand={onSend} />));
    await openDialog();

    // Claude Code (canPauseResume=false) must not expose pause/resume buttons.
    expect(document.querySelector("[data-goal-pause]")).toBeNull();
    expect(document.querySelector("[data-goal-resume]")).toBeNull();

    const editBtn = document.querySelector<HTMLButtonElement>("[data-goal-edit]")!;
    await act(async () => editBtn.click());

    const input = document.querySelector<HTMLTextAreaElement>("[data-goal-input]")!;
    expect(input.value).toBe(ACTIVE_GOAL.objective);

    act(() => setTextareaValue(input, "  Ship PR\n  with\tall checks   green  "));
    const saveBtn = document.querySelector<HTMLButtonElement>("[data-goal-save]")!;
    expect(saveBtn.disabled).toBe(false);

    await act(async () => saveBtn.click());
    expect(onSend).toHaveBeenCalledTimes(1);
    expect(onSend).toHaveBeenCalledWith("/goal Ship PR with all checks green");
    expect(document.querySelector("[data-goal-dialog]")).toBeNull();
  });

  it("supports Cmd/Ctrl+Enter submission and rejects empty, reserved subcommands, and over-limit conditions", async () => {
    const onSend = vi.fn().mockResolvedValue(true);
    act(() => root.render(<GoalBar goal={ACTIVE_GOAL} onSendGoalCommand={onSend} />));
    await openDialog();
    await act(async () => document.querySelector<HTMLButtonElement>("[data-goal-edit]")!.click());

    const input = document.querySelector<HTMLTextAreaElement>("[data-goal-input]")!;
    const saveBtn = () => document.querySelector<HTMLButtonElement>("[data-goal-save]")!;

    act(() => setTextareaValue(input, "   \n\t  "));
    expect(saveBtn().disabled).toBe(true);

    for (const reserved of ["clear", "PAUSE", " resume "]) {
      act(() => setTextareaValue(input, reserved));
      expect(saveBtn().disabled).toBe(true);
      expect(document.querySelector("[data-goal-validation]")?.textContent).toBe(t("agent-goal.input_reserved"));
    }

    act(() => setTextareaValue(input, "🎯".repeat(GOAL_CONDITION_MAX)));
    expect(saveBtn().disabled).toBe(false);
    expect(document.querySelector("[data-goal-validation]")).toBeNull();

    act(() => setTextareaValue(input, "🎯".repeat(GOAL_CONDITION_MAX + 1)));
    expect(saveBtn().disabled).toBe(true);
    expect(document.querySelector("[data-goal-validation]")?.textContent).toBe(
      t("agent-goal.input_too_long", { max: GOAL_CONDITION_MAX }),
    );

    act(() => setTextareaValue(input, "Merge when CI passes"));
    expect(saveBtn().disabled).toBe(false);
    await act(async () => {
      input.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", ctrlKey: true, bubbles: true }));
    });
    expect(onSend).toHaveBeenCalledWith("/goal Merge when CI passes");
    expect(document.querySelector("[data-goal-dialog]")).toBeNull();
  });

  it("requires inline confirmation before clearing the goal and supports canceling back to actions", async () => {
    const onSend = vi.fn().mockResolvedValue(true);
    act(() => root.render(<GoalBar goal={ACTIVE_GOAL} onSendGoalCommand={onSend} />));
    await openDialog();

    await act(async () => document.querySelector<HTMLButtonElement>("[data-goal-clear]")!.click());
    expect(onSend).not.toHaveBeenCalled();
    expect(document.querySelector("[data-goal-clear-confirm]")?.textContent).toBe(t("agent-goal.clear_confirm_hint"));
    expect(document.querySelector("[data-goal-confirm-clear]")).not.toBeNull();

    // Cancel returns to the main action bar without clearing.
    await act(async () => document.querySelector<HTMLButtonElement>("[data-goal-cancel-clear]")!.click());
    expect(onSend).not.toHaveBeenCalled();
    expect(document.querySelector("[data-goal-clear-confirm]")).toBeNull();
    expect(document.querySelector("[data-goal-clear]")).not.toBeNull();

    // Confirming sends /goal clear and closes on success.
    await act(async () => document.querySelector<HTMLButtonElement>("[data-goal-clear]")!.click());
    await act(async () => document.querySelector<HTMLButtonElement>("[data-goal-confirm-clear]")!.click());
    expect(onSend).toHaveBeenCalledTimes(1);
    expect(onSend).toHaveBeenCalledWith("/goal clear");
    expect(document.querySelector("[data-goal-dialog]")).toBeNull();
  });

  it("shows pause for active Codex goals and resume for paused Codex goals", async () => {
    const onSend = vi.fn().mockResolvedValue(true);
    act(() => root.render(<GoalBar goal={ACTIVE_GOAL} onSendGoalCommand={onSend} canPauseResume />));
    await openDialog();

    expect(document.querySelector("[data-goal-pause]")).not.toBeNull();
    expect(document.querySelector("[data-goal-resume]")).toBeNull();
    await act(async () => document.querySelector<HTMLButtonElement>("[data-goal-pause]")!.click());
    expect(onSend).toHaveBeenCalledWith("/goal pause");
    expect(document.querySelector("[data-goal-dialog]")).toBeNull();

    const pausedGoal: GoalInfo = { objective: "Finish migration", status: "paused" };
    act(() => root.render(<GoalBar goal={pausedGoal} onSendGoalCommand={onSend} canPauseResume />));
    await openDialog();

    expect(document.querySelector("[data-goal-pause]")).toBeNull();
    expect(document.querySelector("[data-goal-resume]")).not.toBeNull();
    await act(async () => document.querySelector<HTMLButtonElement>("[data-goal-resume]")!.click());
    expect(onSend).toHaveBeenCalledWith("/goal resume");
    expect(document.querySelector("[data-goal-dialog]")).toBeNull();
  });

  it("prevents duplicate submissions while busy and keeps the dialog open on false or thrown errors", async () => {
    let resolveSend!: (ok: boolean) => void;
    const onSend = vi.fn(
      () => new Promise<boolean>((resolve) => {
        resolveSend = resolve;
      }),
    );
    act(() => root.render(<GoalBar goal={ACTIVE_GOAL} onSendGoalCommand={onSend} canPauseResume />));
    await openDialog();

    const clearBtn = document.querySelector<HTMLButtonElement>("[data-goal-clear]")!;
    const pauseBtn = document.querySelector<HTMLButtonElement>("[data-goal-pause]")!;
    const editBtn = document.querySelector<HTMLButtonElement>("[data-goal-edit]")!;

    act(() => pauseBtn.click());
    expect(onSend).toHaveBeenCalledTimes(1);
    expect(clearBtn.disabled).toBe(true);
    expect(pauseBtn.disabled).toBe(true);
    expect(editBtn.disabled).toBe(true);

    // Clicking again while in flight must not re-enter.
    act(() => pauseBtn.click());
    act(() => clearBtn.click());
    expect(onSend).toHaveBeenCalledTimes(1);

    await act(async () => resolveSend(false));
    expect(document.querySelector("[data-goal-dialog]")).not.toBeNull();
    expect(document.querySelector("[data-goal-error]")?.textContent).toBe(t("agent-goal.action_failed"));
    expect(pauseBtn.disabled).toBe(false);

    // Rejected promise preserves user's draft in edit mode and keeps the dialog open.
    onSend.mockRejectedValueOnce(new Error("network down"));
    await act(async () => editBtn.click());
    const input = document.querySelector<HTMLTextAreaElement>("[data-goal-input]")!;
    act(() => setTextareaValue(input, "Keep my edited draft"));
    await act(async () => document.querySelector<HTMLButtonElement>("[data-goal-save]")!.click());

    expect(document.querySelector("[data-goal-dialog]")).not.toBeNull();
    expect(document.querySelector<HTMLTextAreaElement>("[data-goal-input]")?.value).toBe("Keep my edited draft");
    expect(document.querySelector("[data-goal-error]")?.textContent).toBe(t("agent-goal.action_failed"));
  });

  it("ignores Ctrl/Cmd+Enter during active IME composition and Safari/WKWebView post-compositionend tail", async () => {
    const onSend = vi.fn().mockResolvedValue(true);
    act(() => root.render(<GoalBar goal={ACTIVE_GOAL} onSendGoalCommand={onSend} />));
    await openDialog();
    await act(async () => document.querySelector<HTMLButtonElement>("[data-goal-edit]")!.click());
    const input = document.querySelector<HTMLTextAreaElement>("[data-goal-input]")!;
    act(() => setTextareaValue(input, "确保测试全部通过"));

    await act(async () => {
      input.dispatchEvent(new CompositionEvent("compositionstart", { bubbles: true }));
      input.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", ctrlKey: true, bubbles: true }));
      input.dispatchEvent(new CompositionEvent("compositionend", { bubbles: true, data: "确保测试全部通过" }));
      input.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", ctrlKey: true, bubbles: true }));
    });
    expect(onSend).not.toHaveBeenCalled();
    expect(document.querySelector("[data-goal-dialog]")).not.toBeNull();
  });
});
