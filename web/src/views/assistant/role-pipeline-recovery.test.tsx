// @vitest-environment jsdom
// The pipeline recovery surface: server-recommended actions with revision/idempotency keys, second confirmation for
// skip_review, friendly conflict handling, attention/handler wording and folded technical details.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { ApiError } from "../../lib/api";
import { collaborationRoleSlug, rolePipelineStageID, type RolePipelineSummary } from "../../lib/task-core-wire";

const api = vi.hoisted(() => vi.fn());
const refreshTodos = vi.hoisted(() => vi.fn(async () => {}));
const askConfirm = vi.hoisted(() => vi.fn(async () => true));
const toast = vi.hoisted(() => vi.fn());
vi.mock("../../lib/api", async (orig) => ({ ...(await orig<typeof import("../../lib/api")>()), api }));
vi.mock("../../lib/store", async (orig) => ({ ...(await orig<typeof import("../../lib/store")>()), refreshTodos }));
vi.mock("../../ui/confirm", () => ({ askConfirm }));
vi.mock("../../ui/atoms", async (orig) => ({ ...(await orig<typeof import("../../ui/atoms")>()), toast }));

import {
  PipelineAttentionSummary, PipelineRecoveryActions, PipelineTechnicalDetails, rolePipelineRecoveryError,
} from "./role-pipeline-recovery";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

const summary = (over: Partial<RolePipelineSummary> = {}): RolePipelineSummary => ({
  state: "needs_user",
  effective_state: "blocked",
  revision: 7,
  current: 1,
  total: 3,
  rework_rounds: 0,
  max_rework_rounds: 2,
  stages: [
    { id: rolePipelineStageID("investigate"), kind: "investigate", role: collaborationRoleSlug("@codeinsight"), done: true },
    { id: rolePipelineStageID("implement"), kind: "implement", role: collaborationRoleSlug("@dev"), current: true },
    { id: rolePipelineStageID("review"), kind: "review", role: collaborationRoleSlug("@review") },
  ],
  updated_at: "2026-12-23T08:00:00Z",
  visible_in_dock: true,
  attention_state: "owner_action_required",
  owner_action_required: true,
  handler: { kind: "owner" },
  human_reason: "Stage 2 (@dev) is blocked and needs your decision before the pipeline can continue.",
  suggested_actions: ["retry_stage", "unblock", "handoff_supervisor", "archive"],
  technical_detail: "state=needs_user stage=2/3 effective=blocked; last_receipt=blocked: /usr/local/bin/check",
  ...over,
});

beforeEach(() => {
  api.mockReset();
  refreshTodos.mockClear();
  askConfirm.mockClear();
  toast.mockClear();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

describe("PipelineAttentionSummary", () => {
  it("names auto-processing with its handler and progress", () => {
    act(() => root.render(
      <PipelineAttentionSummary summary={summary({
        state: "running", effective_state: "receipt_missing",
        attention_state: "auto_processing", owner_action_required: false,
        handler: { kind: "stage_agent", role: collaborationRoleSlug("@dev"), retry_count: 1, max_retries: 2 },
      })} />,
    ));
    const line = host.querySelector("[data-pipeline-attention]");
    expect(line?.getAttribute("data-pipeline-attention")).toBe("auto_processing");
    expect(line?.getAttribute("data-pipeline-handler")).toBe("stage_agent");
    expect(line?.textContent).toContain("自动处理中");
    expect(host.querySelector("[data-pipeline-handler-label]")?.textContent).toContain("@dev");
    expect(host.querySelector("[data-pipeline-handler-label]")?.textContent).toContain("1/2");
    expect(host.querySelector("[data-pipeline-progress]")?.textContent).toBe("2/3");
  });

  it("names owner action required and hides terminal pipelines", () => {
    act(() => root.render(<PipelineAttentionSummary summary={summary()} />));
    expect(host.querySelector("[data-pipeline-attention]")?.getAttribute("data-pipeline-attention")).toBe("owner_action_required");
    expect(host.textContent).toContain("需你手动处理");
    act(() => root.render(<PipelineAttentionSummary summary={summary({
      state: "completed", effective_state: "completed", attention_state: "terminal", owner_action_required: false, suggested_actions: [],
    })} />));
    expect(host.querySelector("[data-pipeline-attention]")).toBeNull();
  });
});

describe("PipelineRecoveryActions", () => {
  it("renders only the server's suggested actions and sends the revision and idempotency key", async () => {
    api.mockResolvedValue({ pipeline: { todo_id: "todo_1" } });
    act(() => root.render(
      <PipelineRecoveryActions todoId="todo_1" manager="assistant" summary={summary({ suggested_actions: ["retry_stage", "archive"] as never })} />,
    ));
    const buttons = [...host.querySelectorAll<HTMLButtonElement>("[data-recovery-action]")];
    expect(buttons.map((b) => b.dataset.recoveryAction)).toEqual(["retry_stage", "archive"]);
    await act(async () => { buttons[0].click(); });
    expect(api).toHaveBeenCalledWith("/tasks/todo_1/pipeline/recover", expect.objectContaining({
      method: "POST",
      json: {
        action: "retry_stage",
        expected_revision: 7,
        idempotency_key: expect.any(String),
      },
    }));
    expect(refreshTodos).toHaveBeenCalled();
    expect(toast).toHaveBeenCalledWith("已执行", "ok");
  });

  it("asks for a second confirmation before skip_review and cancels cleanly", async () => {
    askConfirm.mockResolvedValueOnce(false);
    api.mockResolvedValue({ pipeline: { todo_id: "todo_1" } });
    act(() => root.render(
      <PipelineRecoveryActions todoId="todo_1" manager="assistant" summary={summary({ suggested_actions: ["skip_review"] })} />,
    ));
    const skip = host.querySelector<HTMLButtonElement>('[data-recovery-action="skip_review"]')!;
    await act(async () => { skip.click(); });
    expect(askConfirm).toHaveBeenCalledWith(expect.objectContaining({ destructive: true, confirmLabel: "确认跳过评审" }));
    expect(api).not.toHaveBeenCalled();

    askConfirm.mockResolvedValueOnce(true);
    await act(async () => { skip.click(); });
    expect(api).toHaveBeenCalledWith("/tasks/todo_1/pipeline/recover", expect.objectContaining({
      json: expect.objectContaining({ action: "skip_review", expected_revision: 7 }),
    }));
  });

  it("refreshes on a 409 conflict and shows plain-language copy, never the raw error", async () => {
    api.mockRejectedValueOnce(new ApiError(409, "go stack trace /secret/internal/path", { code: "pipeline_revision_conflict" }));
    expect(rolePipelineRecoveryError(new ApiError(409, "raw", { code: "pipeline_revision_conflict" }))).toEqual({
      text: "流水线状态已更新，已为你刷新，请再试一次。", refresh: true,
    });
    act(() => root.render(
      <PipelineRecoveryActions todoId="todo_1" manager="assistant" summary={summary({ suggested_actions: ["unblock"] })} />,
    ));
    await act(async () => { host.querySelector<HTMLButtonElement>('[data-recovery-action="unblock"]')!.click(); });
    expect(refreshTodos).toHaveBeenCalled();
    expect(toast).toHaveBeenCalledWith("流水线状态已更新，已为你刷新，请再试一次。", "error");
    expect(toast.mock.calls.map((call) => String(call[0])).join(" ")).not.toContain("stack trace");
  });

  it("says why a stage could not start again, in the server's words, and refreshes", async () => {
    const why = "阶段 2 没有开始：@core 选中的 Agent 在这台电脑上不能强制只读。原因没变的话，再试还会一样。";
    api.mockRejectedValueOnce(new ApiError(409, why, { code: "pipeline_stage_not_started", error: why }));
    act(() => root.render(
      <PipelineRecoveryActions todoId="todo_1" manager="assistant" summary={summary({ suggested_actions: ["retry_stage"] })} />,
    ));
    await act(async () => { host.querySelector<HTMLButtonElement>('[data-recovery-action="retry_stage"]')!.click(); });
    expect(refreshTodos).toHaveBeenCalled();
    expect(toast).toHaveBeenCalledWith(why, "error");
    // No other failure shows the server's words: an older server has no such code, and a 5xx may carry internal ones.
    expect(rolePipelineRecoveryError(new ApiError(503, why, { code: "internal" })).text).toBe("操作没有成功，请稍后再试。");
    expect(rolePipelineRecoveryError(new ApiError(409, "", { code: "pipeline_stage_not_started" })).text).toBe("流水线状态已更新，已为你刷新，请再试一次。");
  });

  it("renders nothing when the server did not suggest any actions", () => {
    act(() => root.render(
      <PipelineRecoveryActions todoId="todo_1" manager="assistant" summary={summary({ suggested_actions: [] })} />,
    ));
    expect(host.querySelector("[data-pipeline-recovery]")).toBeNull();
  });
});

describe("PipelineTechnicalDetails", () => {
  it("is folded by default and reveals raw diagnostics only after opening", () => {
    act(() => root.render(<PipelineTechnicalDetails summary={summary()} />));
    expect(host.querySelector("[data-pipeline-technical-detail]")).toBeNull();
    const toggle = host.querySelector<HTMLButtonElement>("[data-pipeline-technical-details] button")!;
    expect(toggle.textContent).toContain("技术详情");
    expect(toggle.getAttribute("aria-expanded")).toBe("false");
    act(() => toggle.click());
    expect(toggle.getAttribute("aria-expanded")).toBe("true");
    expect(host.querySelector("[data-pipeline-technical-detail]")?.textContent).toContain("/usr/local/bin/check");
  });
});
