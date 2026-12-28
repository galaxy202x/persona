// @vitest-environment jsdom
import { beforeEach, expect, it, vi } from "vitest";
import { initI18n } from "../i18n";
import { askConfirm } from "../ui/confirm";
import { api, credentialOwner } from "./api";
import { MANAGER_HEADER } from "./manager-choice";
import { cancelFollowUp } from "./owner-cancel";

vi.mock("../ui/confirm", () => ({ askConfirm: vi.fn() }));
vi.mock("./api", async orig => ({ ...await orig<typeof import("./api")>(), api: vi.fn(), credentialOwner: vi.fn() }));

const task = { id: "follow-up", manager: "assistant", title: "Check logs", state_revision: 4 };
const card = { id: "answer", todo_id: task.id, source: "card", question: "Stop investigating?", choice: "Stop",
  source_machine: "", source_session: "", ask_id: "round", source_message: "round" };

beforeEach(async () => {
  await initI18n("en");
  vi.resetAllMocks();
  vi.mocked(askConfirm).mockResolvedValue(true);
});

it.each(["POST", "PATCH", "DELETE"] as const)("confirms the latest owner card before %s", async method => {
  vi.mocked(api).mockResolvedValueOnce({ decisions: [card, { ...card, source: "outcome", id: "result" }] });
  expect(await cancelFollowUp(task, method)).toBe(true);
  const headers = { [MANAGER_HEADER]: task.manager };
  expect(api).toHaveBeenNthCalledWith(1, "/tasks/follow-up/decisions?all=1", { headers });
  expect(askConfirm).toHaveBeenCalledWith(expect.objectContaining({ message: expect.stringContaining(card.question + "\n" + card.choice) }));
  expect(api).toHaveBeenNthCalledWith(2, method === "POST" ? "/tasks/follow-up/cancel" : "/tasks/follow-up", {
    headers, method, json: { ...(method === "PATCH" ? { done: true } : {}), owner_cancel_decision_id: "answer", expected_version: 4 },
  });
});

it.each([{ source: "manual" }, { source: "thread" }, { superseded_by: "new" }, { ask_id: "" }, { todo_id: "other" }, { choice: "" }])(
  "never falls back to an older answer for %o", async change => {
    vi.mocked(api).mockResolvedValueOnce({ decisions: [card, { ...card, ...change }] });
    await expect(cancelFollowUp(task, "POST")).rejects.toThrow();
    expect(askConfirm).not.toHaveBeenCalled();
    expect(api).toHaveBeenCalledTimes(1);
  });

it("does not write after dismissal or a change of account", async () => {
  vi.mocked(api).mockResolvedValue({ decisions: [card] });
  vi.mocked(askConfirm).mockResolvedValueOnce(false);
  expect(await cancelFollowUp(task, "DELETE")).toBe(false);
  vi.mocked(credentialOwner).mockReturnValueOnce("first").mockReturnValueOnce("first").mockReturnValue("next");
  expect(await cancelFollowUp(task, "PATCH")).toBe(false);
  expect(api).toHaveBeenCalledTimes(2);
});
