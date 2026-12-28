// @vitest-environment jsdom
// The scheduled task editor's words: a new task says what is missing only once the user has changed something, its
// time hints name the time zone the hub reads them in (as the list's footer does), and its hints use everyday words
// and the permission option's real name.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { t } from "../../i18n";
import { blankTask, withRepeat, type Task } from "../../lib/routines";
import { getState } from "../../lib/store";
import { Toasts } from "../../ui/atoms";
import { TaskEditor } from "./TaskEditor";

vi.hoisted(() => {
  const g = globalThis as Record<string, unknown>;
  g.matchMedia = () => ({ matches: false, addEventListener() {}, removeEventListener() {} });
});

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });
let host: HTMLDivElement;
let root: Root;
const assistantBefore = getState().assistant;

beforeEach(() => {
  vi.stubGlobal("fetch", vi.fn(() => Promise.resolve(json({ error: "not found" }, 404))));
  Object.assign(getState(), { assistant: { machine_id: "server", timezone: "Europe/Paris", conversations: [] } });
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  Object.assign(getState(), { assistant: assistantBefore });
  vi.unstubAllGlobals();
});

const open = (task: Task) => act(async () => root.render(<><TaskEditor task={task} onClose={() => {}} onSaved={() => {}} onDeleted={() => {}} /><Toasts /></>));
const dialog = () => document.querySelector<HTMLElement>('[role="dialog"]')!;
const button = (text: string) => [...dialog().parentElement!.querySelectorAll("button")].find((b) => b.textContent === text)!;
const add = () => button("添加");
const title = () => dialog().querySelector<HTMLInputElement>("input:not([type])")!;
/** The state note is under the run continuity fold, mounted when it opens: this opens it first. */
const stateNote = () => {
  const header = dialog().querySelector<HTMLButtonElement>("[data-task-continuity] > button[aria-expanded]")!;
  if (header.getAttribute("aria-expanded") === "false") act(() => header.click());
  return dialog().querySelector<HTMLTextAreaElement>("[data-task-continuity] textarea")!;
};
const type = (el: HTMLInputElement | HTMLTextAreaElement, value: string) => act(() => {
  const proto = el instanceof HTMLTextAreaElement ? HTMLTextAreaElement.prototype : HTMLInputElement.prototype;
  Object.getOwnPropertyDescriptor(proto, "value")!.set!.call(el, value);
  el.dispatchEvent(new Event("input", { bubbles: true }));
});

describe("the scheduled task editor", () => {
  it("opens a blank task with a grey Add and no error, and says what is missing once something changed", async () => {
    await open(blankTask());
    expect(add().disabled).toBe(true);
    expect(document.body.textContent).not.toContain("请填写标题");

    type(dialog().querySelector("textarea")!, "看看今天的日程");
    expect(document.body.textContent).toContain("请填写标题");
    expect(add().disabled).toBe(true);

    type(dialog().querySelector<HTMLInputElement>("input:not([type])")!, "早报");
    expect(document.body.textContent).not.toContain("请填写标题");
    expect(add().disabled).toBe(false);
  });

  it("names the hub's time zone for a daily time and a cron expression, not 'your time zone'", async () => {
    await open(blankTask());
    expect(dialog().textContent).toContain("按 Europe/Paris 时区");
    expect(dialog().textContent).not.toContain("你所在的时区");

    act(() => root.unmount());
    root = createRoot(host);
    await open(withRepeat(blankTask(), "cron", new Date()));
    expect(dialog().textContent).toContain("按 Europe/Paris 时区计算");
    expect(dialog().textContent).not.toContain("你的时区");
  });

  it("says 'your time zone' only when the hub doesn't name one", async () => {
    Object.assign(getState(), { assistant: { machine_id: "server", conversations: [] } });
    await open(blankTask());
    expect(dialog().textContent).toContain("按你所在的时区");
  });

  it("hints in everyday words, naming the permission option as the menu above it does", async () => {
    await open(blankTask());
    const text = dialog().textContent ?? "";
    expect(text).not.toContain("schedule_followup");
    const options = [...dialog().querySelectorAll("option")].map((o) => o.textContent);
    expect(options).toContain("自动审批");
    expect(text).toContain("可选择「自动审批」");
    expect(text).not.toContain("「自动」");
  });

  const taskWithNote = (): Task => ({
    ...blankTask(), id: "scheduled", title: "早报", prompt: "看看今天的日程",
    state_note: { text: "older note", revision: 1, updated_at: "2026-11-14T12:00:00Z" },
  });

  it("keeps a run's newer note when saving other fields after a failed Run now", async () => {
    const task = taskWithNote();
    const newerNote = { text: "newer note", revision: 2, updated_at: "2026-11-14T13:00:00Z" };
    const puts: Record<string, unknown>[] = [];
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const path = new URL(String(input), "http://localhost").pathname;
      if (path.endsWith("/tasks/scheduled") && init?.method === "PUT") {
        const body = JSON.parse(String(init.body));
        puts.push(body);
        return json({ task: { ...task, title: body.title, state_note: newerNote } });
      }
      if (path.endsWith("/tasks/scheduled/run")) return json({ error: "Already running" }, 409);
      return json({ error: "not found" }, 404);
    }));

    await open(task);
    type(title(), "新早报");
    await act(async () => button("立即运行").click());
    expect(stateNote().value).toBe("newer note");
    type(title(), "工作日早报");
    await act(async () => button("保存").click());

    expect(puts.map((body) => body.title)).toEqual(["新早报", "工作日早报"]);
    for (const body of puts) {
      expect(body).not.toHaveProperty("state_text");
      expect(body).not.toHaveProperty("state_revision");
    }
  });

  it("keeps edits made during a pending save and takes the returned state note", async () => {
    const task = { ...taskWithNote(), model_revision: 1 };
    const newerNote = { text: "newer note", revision: 2, updated_at: "2026-11-14T13:00:00Z" };
    const puts: Record<string, unknown>[] = [];
    let answer!: (response: Response) => void;
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const path = new URL(String(input), "http://localhost").pathname;
      if (path.endsWith("/tasks/scheduled") && init?.method === "PUT") {
        const body = JSON.parse(String(init.body));
        puts.push(body);
        if (puts.length === 1) return new Promise<Response>((resolve) => { answer = resolve; });
        return json({ task: { ...task, title: body.title, model_revision: 2, state_note: newerNote } });
      }
      if (path.endsWith("/tasks/scheduled/run")) return json({ error: "Already running" }, 409);
      return json({ error: "not found" }, 404);
    }));

    await open(task);
    type(title(), "Submitted title");
    act(() => button("立即运行").click());
    expect(puts).toHaveLength(1);
    type(title(), "Still editing");
    await act(async () => answer(json({ task: { ...task, title: "Submitted title", model_revision: 2, state_note: newerNote } })));
    expect(title().value).toBe("Still editing");
    expect(stateNote().value).toBe("newer note");
    await act(async () => button("保存").click());
    expect(puts[1]).toMatchObject({ title: "Still editing" });
    expect(puts[1]).not.toHaveProperty("state_text");
    expect(puts[1]).not.toHaveProperty("state_revision");
  });

  it("saves a changed note with its original revision and keeps the draft if the hub rejects it", async () => {
    const puts: Record<string, unknown>[] = [];
    vi.stubGlobal("fetch", vi.fn(async (_input: RequestInfo | URL, init?: RequestInit) => {
      if (init?.method === "PUT") {
        puts.push(JSON.parse(String(init.body)));
        return json({ error: "任务状态笔记已更新。请重新打开编辑器后再试。", code: "task_state_changed" }, 409);
      }
      return json({ error: "not found" }, 404);
    }));

    await open(taskWithNote());
    type(stateNote(), "manual note");
    await act(async () => button("保存").click());

    expect(puts).toHaveLength(1);
    expect(puts[0]).toMatchObject({ state_text: "manual note", state_revision: 1 });
    expect(puts[0]).not.toHaveProperty("state_note");
    expect(stateNote().value).toBe("manual note");
    expect(document.body.textContent).toContain("任务状态笔记已更新。请重新打开编辑器后再试。");
  });
});

// A scheduled task's own start grant (#8045): the editor lists the kinds its runs start without asking, each removable
// (DELETE …/start-grant with that kind, the task as the hub then has it), and shows nothing while there are none.
describe("the scheduled task editor's start grant", () => {
  const machinesBefore = getState().machines;
  const granted = (kinds: string[]): Task => ({
    ...withRepeat(blankTask(), "daily", new Date(2026, 0, 2, 8)),
    id: "t1",
    title: "每周周报",
    prompt: "整理这周的笔记",
    time: "09:00",
    start_grant: { kinds, granted_at: "2026-11-01T09:00:00Z" },
  });
  const rows = () => [...dialog().querySelectorAll<HTMLElement>("[data-start-grant-kind]")];
  afterEach(() => Object.assign(getState(), { machines: machinesBefore }));

  it("shows nothing for a task without one", async () => {
    await open(granted([]));
    expect(dialog().querySelector("[data-start-grant]")).toBeNull();
    expect(dialog().textContent).not.toContain("无需确认即可开始");
  });

  it("lists each kind by computer, folder and access, and Remove takes out only that one", async () => {
    Object.assign(getState(), { machines: [{ id: "m1", name: "工作机" }] });
    const deletes: { url: string; body: unknown }[] = [];
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      if (init?.method === "DELETE") {
        deletes.push({ url, body: JSON.parse(String(init.body)) });
        return json({ task: granted(["m1|/home/me/notes|read"]) });
      }
      return json({ error: "not found" }, 404);
    }));

    await open(granted(["m1|/home/me/notes|edit", "m1|/home/me/notes|read"]));
    expect(dialog().textContent).toContain("无需确认即可开始");
    expect(dialog().textContent).toContain("修改任务指令或运行位置将清空此列表");
    expect(rows().map((r) => r.textContent)).toEqual(["工作机 · /home/me/notes可编辑文件移除", "工作机 · /home/me/notes只读移除"]);

    const remove = rows()[0].querySelector("button")!;
    expect(remove.getAttribute("aria-label")).toBe("移除 工作机 · /home/me/notes");
    await act(async () => remove.click());
    for (let i = 0; i < 4; i++) await act(async () => { await Promise.resolve(); });

    expect(deletes).toHaveLength(1);
    expect(deletes[0].url).toContain("/assistant/tasks/t1/start-grant");
    expect(deletes[0].body).toEqual({ kind: "m1|/home/me/notes|edit" });
    expect(rows().map((r) => r.textContent)).toEqual(["工作机 · /home/me/notes只读移除"]);
  });

  it("names a kind whose computer and folder can't be told apart by the whole place", async () => {
    await open(granted(["old|id|/srv/app|edit"]));
    expect(rows().map((r) => r.textContent)).toEqual(["old|id|/srv/app可编辑文件移除"]);
  });
});


describe("task tags", () => {
  it.each([false, true])("saves tags when creating or editing (existing=%s)", async (existing) => {
    const initial: Task = { ...blankTask(), id: existing ? "tagged-task" : "", title: "Daily summary", prompt: "Summarize", repeat: "daily", time: "09:00", ...(existing ? { tags: ["old"] } : {}) };
    let sent: Record<string, unknown> | undefined;
    vi.stubGlobal("fetch", vi.fn((_input: RequestInfo | URL, init?: RequestInit) => {
      if (init?.method === "POST" || init?.method === "PUT") {
        sent = JSON.parse(String(init.body));
        return Promise.resolve(json({ task: { ...initial, id: "tagged-task", ...sent } }));
      }
      return Promise.resolve(json({ runs: [] }));
    }));
    await open(initial);
    const field = [...dialog().querySelectorAll("label")].find((label) => label.textContent?.includes("每行一个标签"))!.querySelector("textarea")!;
    expect(field.value).toBe(existing ? "old" : "");
    type(field, "work\ndaily");
    await act(async () => button(existing ? "保存" : "添加").click());
    expect(sent?.tags).toEqual(["work", "daily"]);
  });
});

describe("TaskEditor mutation and scope fencing", () => {
  const flush = async () => {
    for (let i = 0; i < 8; i++) {
      await act(async () => {
        await Promise.resolve();
      });
    }
  };

  const deferred = <T,>() => {
    let resolve!: (v: T) => void;
    let reject!: (e: unknown) => void;
    const promise = new Promise<T>((res, rej) => {
      resolve = res;
      reject = rej;
    });
    return { promise, resolve, reject };
  };

  const clickSync = (el: HTMLElement) => {
    el.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true }));
  };

  it("blocks duplicate Add/grant-remove submits and suppresses late callbacks, toasts, and navigation after unmount or stale scope", async () => {
    const prevURL = location.pathname + location.search + location.hash;
    try {
      const postGate = deferred<Response>();
      const grantGate = deferred<Response>();
      const runSaveGate = deferred<Response>();
      const runGate = deferred<Response>();
      let postCount = 0;
      let grantDeleteCount = 0;
      let runPostCount = 0;

      vi.stubGlobal(
        "fetch",
        vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
          const path = new URL(String(input), "http://localhost").pathname;
          const method = (init?.method ?? "GET").toUpperCase();
          if (path.endsWith("/assistant/tasks") && method === "POST") {
            postCount++;
            return postGate.promise;
          }
          if (path.endsWith("/start-grant") && method === "DELETE") {
            grantDeleteCount++;
            return grantGate.promise;
          }
          if (path.endsWith("/assistant/tasks/t-run") && method === "PUT") {
            return runSaveGate.promise;
          }
          if (path.endsWith("/assistant/tasks/t-run/run") && method === "POST") {
            runPostCount++;
            return runGate.promise;
          }
          return Promise.resolve(json({ runs: [] }));
        }),
      );

      // 1. Synchronous double-click on Add must send only one POST /assistant/tasks.
      const onSaved = vi.fn();
      const onClose = vi.fn();
      const onDeleted = vi.fn();
      await act(async () =>
        root.render(<><TaskEditor task={blankTask()} onClose={onClose} onSaved={onSaved} onDeleted={onDeleted} /><Toasts /></>),
      );
      type(title(), "Morning briefing");
      type(dialog().querySelector("textarea")!, "Summarize today");
      const addBtn = add();
      await act(async () => {
        clickSync(addBtn);
        clickSync(addBtn);
      });
      expect(postCount).toBe(1);

      // Unmount while Add POST is still pending, then reject it: must not toast or call callbacks.
      act(() => root.unmount());
      await act(async () => postGate.reject(new Error("late create failure")));
      await flush();
      expect(onSaved).not.toHaveBeenCalled();
      expect(onClose).not.toHaveBeenCalled();
      expect(document.body.textContent).not.toContain("late create failure");

      // 2. Synchronous double-click on start-grant Remove must send only one DELETE, and late failure after isCurrent=false must not toast.
      root = createRoot(host);
      let current = true;
      const taskWithGrant: Task = {
        ...withRepeat(blankTask(), "daily", new Date(2026, 0, 2, 8)),
        id: "t-grant",
        title: "Granted task",
        prompt: "Check repo",
        time: "09:00",
        start_grant: { kinds: ["m1|/srv/app|edit"], granted_at: "2026-11-01T09:00:00Z" },
      };
      await act(async () =>
        root.render(
          <>
            <TaskEditor task={taskWithGrant} isCurrent={() => current} onClose={onClose} onSaved={onSaved} onDeleted={onDeleted} />
            <Toasts />
          </>,
        ),
      );
      const grantRemoveBtn = dialog().querySelector<HTMLButtonElement>("[data-start-grant-kind] button")!;
      await act(async () => {
        clickSync(grantRemoveBtn);
        clickSync(grantRemoveBtn);
      });
      expect(grantDeleteCount).toBe(1);
      current = false;
      await act(async () => grantGate.reject(new Error("late grant failure")));
      await flush();
      expect(document.body.textContent).not.toContain("late grant failure");

      // 3. Unmounting during Run now must prevent /run navigation, toast, and onClose on late settlement.
      act(() => root.unmount());
      root = createRoot(host);
      const runTask: Task = {
        ...withRepeat(blankTask(), "daily", new Date(2026, 0, 2, 8)),
        id: "t-run",
        title: "Run target",
        prompt: "Run checks",
        time: "09:00",
      };
      await act(async () =>
        root.render(
          <>
            <TaskEditor task={runTask} onClose={onClose} onSaved={onSaved} onDeleted={onDeleted} />
            <Toasts />
          </>,
        ),
      );
      type(title(), "Run target edited");
      const runBtn = button("立即运行");
      await act(async () => {
        clickSync(runBtn);
        clickSync(runBtn);
      });
      // Unmount before PUT settles.
      act(() => root.unmount());
      await act(async () => runSaveGate.resolve(json({ task: { ...runTask, title: "Run target edited" } })));
      await flush();
      expect(runPostCount).toBe(0);
      expect(onSaved).not.toHaveBeenCalled();
      expect(onClose).not.toHaveBeenCalled();
      expect(location.pathname + location.search + location.hash).toBe(prevURL);
    } finally {
      window.history.replaceState(null, "", prevURL);
    }
  });

  it("preserves mutation exclusivity and scope/unmount fencing across seeded interleavings", async () => {
    const prevURL = location.pathname + location.search + location.hash;
    const mulberry32 = (seed: number) => {
      let state = seed >>> 0;
      return () => {
        state = (state + 0x6d2b79f5) >>> 0;
        let value = state;
        value = Math.imul(value ^ (value >>> 15), value | 1);
        value ^= value + Math.imul(value ^ (value >>> 7), value | 61);
        return ((value ^ (value >>> 14)) >>> 0) / 4294967296;
      };
    };

    const makeTask = (id: string): Task => ({
      ...withRepeat(blankTask(), "daily", new Date(2026, 0, 2, 8)),
      id,
      title: `Task ${id}`,
      prompt: `Prompt for ${id}`,
      time: "09:00",
      run_session_id: `sess_${id}`,
      run_machine_id: "m1",
      start_grant: { kinds: [`m1|/work/${id}|edit`], granted_at: "2026-11-01T09:00:00Z" },
    });

    const taskIds = ["t1", "t2", "t3"] as const;
    const hits = {
      duplicateSaveBlocked: 0,
      duplicateRunBlocked: 0,
      duplicateFreshBlocked: 0,
      duplicateDeleteBlocked: 0,
      duplicateGrantBlocked: 0,
      switchDuringPending: 0,
      abaSwitch: 0,
      staleCallbackBlocked: 0,
      staleErrorToastBlocked: 0,
      currentMutationSucceeded: 0,
      unmountSettledSafely: 0,
    };

    try {
      for (let seed = 1; seed <= 16; seed++) {
        const rng = mulberry32(seed * 6151);

        type OpKind = "save" | "run" | "fresh" | "delete" | "grant";
        interface PendingOp {
          kind: OpKind;
          taskId: string;
          epoch: number;
          token: string;
          resolve: (r: Response) => void;
          reject: (e: unknown) => void;
        }

        const pending: PendingOp[] = [];
        let activeId: string = taskIds[seed % taskIds.length]!;
        let prevId = "";
        let epoch = 1;
        let scopeCurrent = true;
        let mounted = true;
        let opCounter = 0;

        let savedCalls = 0;
        let deletedCalls = 0;
        let closedCalls = 0;
        let reqsInEpoch = 0;
        let grantReqsInEpoch = 0;
        let deletedInEpoch = false;

        vi.stubGlobal(
          "fetch",
          vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
            const path = new URL(String(input), "http://localhost").pathname;
            const method = (init?.method ?? "GET").toUpperCase();
            if (path.includes("/assistant/runs")) return Promise.resolve(json({ runs: [] }));
            const m = path.match(/\/assistant\/tasks\/([^/]+)(\/.*)?$/);
            if (!m) return Promise.resolve(json({}));
            const taskId = decodeURIComponent(m[1]!);
            const suffix = m[2] ?? "";
            let kind: OpKind = "save";
            if (suffix === "/run" && method === "POST") kind = "run";
            else if (suffix === "/fresh" && method === "POST") kind = "fresh";
            else if (suffix === "/start-grant" && method === "DELETE") kind = "grant";
            else if (suffix === "" && method === "DELETE") kind = "delete";
            else if (suffix === "" && method === "PUT") kind = "save";

            if (kind === "grant") grantReqsInEpoch++;
            else reqsInEpoch++;

            const token = `err-${seed}-${++opCounter}`;
            return new Promise<Response>((resolve, reject) => {
              pending.push({ kind, taskId, epoch, token, resolve, reject });
            });
          }),
        );

        const renderEditor = async () => {
          await act(async () =>
            root.render(
              <>
                <TaskEditor
                  task={makeTask(activeId)}
                  isCurrent={() => scopeCurrent}
                  onClose={() => { closedCalls++; }}
                  onSaved={() => { savedCalls++; }}
                  onDeleted={() => { deletedCalls++; }}
                />
                <Toasts />
              </>,
            ),
          );
        };

        const settle = async (idx: number) => {
          const [op] = pending.splice(idx, 1);
          if (!op) return;
          const isStale = !mounted || !scopeCurrent || op.epoch !== epoch;
          const fail = rng() < 0.35;
          const savedBefore = savedCalls;
          const deletedBefore = deletedCalls;
          const closedBefore = closedCalls;
          const urlBefore = location.pathname + location.search + location.hash;

          await act(async () => {
            if (fail) {
              op.reject(new Error(op.token));
            } else if (op.kind === "save") {
              op.resolve(json({ task: { ...makeTask(op.taskId), title: `Saved ${op.taskId}` } }));
            } else if (op.kind === "run") {
              op.resolve(json({ session_id: `run_${op.taskId}`, machine_id: "m1" }));
            } else if (op.kind === "fresh") {
              op.resolve(json({ task: { ...makeTask(op.taskId), run_session_id: "" } }));
            } else if (op.kind === "grant") {
              op.resolve(json({ task: { ...makeTask(op.taskId), start_grant: null } }));
            } else {
              op.resolve(json({ ok: true }));
            }
          });
          await flush();

          if (isStale) {
            expect(savedCalls, `seed=${seed}: stale ${op.kind} called onSaved`).toBe(savedBefore);
            expect(deletedCalls, `seed=${seed}: stale ${op.kind} called onDeleted`).toBe(deletedBefore);
            expect(closedCalls, `seed=${seed}: stale ${op.kind} called onClose`).toBe(closedBefore);
            expect(location.pathname + location.search + location.hash).toBe(urlBefore);
            if (fail) {
              expect(document.body.textContent).not.toContain(op.token);
              hits.staleErrorToastBlocked++;
            }
            if (!mounted) hits.unmountSettledSafely++;
            else hits.staleCallbackBlocked++;
          } else {
            if (!fail) {
              if (op.kind === "save" || op.kind === "fresh" || op.kind === "grant") {
                expect(savedCalls).toBe(savedBefore + 1);
              } else if (op.kind === "delete") {
                expect(deletedCalls).toBe(deletedBefore + 1);
                expect(closedCalls).toBe(closedBefore + 1);
                deletedInEpoch = true;
              } else if (op.kind === "run") {
                expect(closedCalls).toBe(closedBefore + 1);
                window.history.replaceState(null, "", prevURL);
              }
              hits.currentMutationSucceeded++;
            }
          }
        };

        await renderEditor();
        await flush();

        for (let step = 0; step < 12; step++) {
          const roll = rng();
          const hasMainPending = pending.some((p) => p.epoch === epoch && p.kind !== "grant");
          const hasGrantPending = pending.some((p) => p.epoch === epoch && p.kind === "grant");

          if (roll < 0.45 && scopeCurrent) {
            const action = Math.floor(rng() * 5);
            if (action === 0 && !hasMainPending && !deletedInEpoch) {
              const titleEl = dialog().querySelector<HTMLInputElement>("input:not([type])");
              if (titleEl) {
                type(titleEl, `Edited ${activeId} ${step}`);
                const saveBtn = button(t("common.save"));
                if (saveBtn && !saveBtn.disabled) {
                  const before = reqsInEpoch;
                  await act(async () => {
                    clickSync(saveBtn);
                    clickSync(saveBtn);
                  });
                  expect(reqsInEpoch).toBe(before + 1);
                  hits.duplicateSaveBlocked++;
                }
              }
            } else if (action === 1 && !hasMainPending && !deletedInEpoch) {
              const runBtn = button(t("assistant-taskeditor.run_now"));
              if (runBtn && !runBtn.disabled) {
                const before = reqsInEpoch;
                await act(async () => {
                  clickSync(runBtn);
                  clickSync(runBtn);
                });
                expect(reqsInEpoch).toBe(before + 1);
                hits.duplicateRunBlocked++;
              }
            } else if (action === 2 && !hasMainPending && !deletedInEpoch) {
              const freshBtn = button(t("assistant-taskeditor.fresh_chat"));
              if (freshBtn && !freshBtn.disabled) {
                const before = reqsInEpoch;
                await act(async () => {
                  clickSync(freshBtn);
                  clickSync(freshBtn);
                });
                expect(reqsInEpoch).toBe(before + 1);
                hits.duplicateFreshBlocked++;
              }
            } else if (action === 3 && !hasMainPending && !deletedInEpoch) {
              const delOpenBtn = button(t("assistant-taskeditor.delete"));
              if (delOpenBtn && !delOpenBtn.disabled) {
                await act(async () => { clickSync(delOpenBtn); });
                const confirmBtn = button(t("assistant-taskeditor.delete"));
                if (confirmBtn && !confirmBtn.disabled) {
                  const before = reqsInEpoch;
                  await act(async () => {
                    clickSync(confirmBtn);
                    clickSync(confirmBtn);
                  });
                  expect(reqsInEpoch).toBe(before + 1);
                  hits.duplicateDeleteBlocked++;
                }
              }
            } else if (!hasGrantPending && !deletedInEpoch) {
              const grantBtn = dialog().querySelector<HTMLButtonElement>("[data-start-grant-kind] button");
              if (grantBtn && !grantBtn.disabled) {
                const before = grantReqsInEpoch;
                await act(async () => {
                  clickSync(grantBtn);
                  clickSync(grantBtn);
                });
                expect(grantReqsInEpoch).toBe(before + 1);
                hits.duplicateGrantBlocked++;
              }
            }
          } else if (roll < 0.72) {
            if (pending.some((p) => p.epoch === epoch)) hits.switchDuringPending++;
            if (rng() < 0.25 && scopeCurrent) {
              scopeCurrent = false;
            } else {
              scopeCurrent = true;
              const others = taskIds.filter((id) => id !== activeId);
              const nextId = prevId && prevId !== activeId && rng() < 0.5 ? prevId : others[Math.floor(rng() * others.length)]!;
              if (nextId === prevId) hits.abaSwitch++;
              prevId = activeId;
              activeId = nextId;
              epoch++;
              reqsInEpoch = 0;
              grantReqsInEpoch = 0;
              deletedInEpoch = false;
              await renderEditor();
              await flush();
            }
          } else if (pending.length > 0) {
            const staleIdx = pending.findIndex((p) => p.epoch !== epoch || !scopeCurrent);
            const idx = staleIdx >= 0 && rng() < 0.65 ? staleIdx : Math.floor(rng() * pending.length);
            await settle(idx);
          }
        }

        if (seed % 3 === 0 && pending.length > 0) {
          mounted = false;
          act(() => root.unmount());
          while (pending.length > 0) await settle(0);
        } else {
          while (pending.length > 0) await settle(0);
          mounted = false;
          act(() => root.unmount());
        }
        root = createRoot(host);
      }

      expect(hits.duplicateSaveBlocked).toBeGreaterThanOrEqual(4);
      expect(hits.duplicateRunBlocked).toBeGreaterThanOrEqual(4);
      expect(hits.duplicateFreshBlocked).toBeGreaterThanOrEqual(3);
      expect(hits.duplicateDeleteBlocked).toBeGreaterThanOrEqual(3);
      expect(hits.duplicateGrantBlocked).toBeGreaterThanOrEqual(3);
      expect(hits.switchDuringPending).toBeGreaterThanOrEqual(4);
      expect(hits.abaSwitch).toBeGreaterThanOrEqual(3);
      expect(hits.staleCallbackBlocked).toBeGreaterThanOrEqual(4);
      expect(hits.staleErrorToastBlocked).toBeGreaterThanOrEqual(2);
      expect(hits.currentMutationSucceeded).toBeGreaterThanOrEqual(4);
      expect(hits.unmountSettledSafely).toBeGreaterThanOrEqual(3);
    } finally {
      window.history.replaceState(null, "", prevURL);
    }
  });
});
