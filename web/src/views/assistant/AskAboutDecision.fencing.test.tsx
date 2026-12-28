// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../i18n";
import type { Todo, TodoAsk } from "../../lib/todos";
import { createPrng } from "../../test/mbt-engine";

interface DeferredAssistant {
  todoId: string;
  epoch: number;
  signal?: AbortSignal;
  resolve: (value: unknown) => void;
  reject: (reason?: unknown) => void;
}

let currentOwner = "owner-a";
const requests: DeferredAssistant[] = [];
const quotes: { key: string; taskId: string }[] = [];
const navigations: unknown[] = [];
const adoptions: unknown[] = [];
const routes: unknown[] = [];
const toasts: { text: string; tone?: string }[] = [];
let tagEpoch = 1;
let tagTodoId = "todo-1";

vi.mock("../../lib/api", async (orig) => ({
  ...(await orig<typeof import("../../lib/api")>()),
  credentialOwner: () => currentOwner,
  api: (_path: string, init?: { signal?: AbortSignal }) =>
    new Promise((resolve, reject) => {
      requests.push({ todoId: tagTodoId, epoch: tagEpoch, signal: init?.signal, resolve, reject });
    }),
}));

vi.mock("../../lib/drafts", () => ({
  addQuote: (key: string, payload: { task: { id: string } }) => quotes.push({ key, taskId: payload.task.id }),
}));
vi.mock("../../lib/router", () => ({
  navigate: (dest: unknown) => navigations.push(dest),
}));
vi.mock("../../lib/outbox-ask", () => ({
  adoptConversation: (...args: unknown[]) => adoptions.push(args),
}));
vi.mock("../../lib/feed", () => ({
  setRoute: (...args: unknown[]) => routes.push(args),
}));
vi.mock("../../lib/link-more", () => ({
  whenComposer: () => {},
}));
vi.mock("../../ui/atoms", async (orig) => ({
  ...(await orig<typeof import("../../ui/atoms")>()),
  toast: (text: string, tone?: string) => toasts.push({ text, tone }),
}));

const { useAskAboutDecision, useAskAboutDirection } = await import("./AskAboutDecision");

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

function makeTodo(id: string, manager = "assistant"): Todo {
  return {
    id,
    title: `Task ${id}`,
    manager,
    status: "waiting",
  } as unknown as Todo;
}

function makeAsk(directionTarget?: string): TodoAsk {
  return {
    question: "Which approach?",
    options: [
      { label: "Option A", leads_to: "Fast" },
      { label: "Option B", leads_to: "Safe" },
    ],
    recommend: "Option A",
    ...(directionTarget
      ? {
          card: {
            actions: [{ key: "ask_in_direction", target: directionTarget }],
          },
        }
      : {}),
  } as unknown as TodoAsk;
}

function Harness({
  todo,
  ask,
  onOpenChat,
}: {
  todo: Todo;
  ask: TodoAsk;
  onOpenChat: () => void;
}) {
  const main = useAskAboutDecision({ todo, ask, disabled: false, onOpenChat });
  const dir = useAskAboutDirection({ todo, ask, disabled: false, onOpenChat });
  return (
    <div>
      <button type="button" data-testid="ask-main" disabled={main.busy} onClick={main.run}>
        Main
      </button>
      <button type="button" data-testid="ask-dir" disabled={dir.busy} onClick={dir.run}>
        Dir
      </button>
    </div>
  );
}

let host: HTMLDivElement;
let root: Root;

const flush = async () => {
  await act(async () => {
    await Promise.resolve();
    await Promise.resolve();
  });
};

const mainBtn = () => host.querySelector<HTMLButtonElement>('[data-testid="ask-main"]');
const dirBtn = () => host.querySelector<HTMLButtonElement>('[data-testid="ask-dir"]');

const assistantReply = (sid = "main-sid", dirSid = "dir-sid") => ({
  main: sid,
  machine_id: "box-1",
  conversations: [
    { session_id: sid, machine_id: "box-1" },
    { session_id: dirSid, machine_id: "box-1" },
  ],
});

beforeEach(async () => {
  await initI18n("en");
  currentOwner = "owner-a";
  requests.length = 0;
  quotes.length = 0;
  navigations.length = 0;
  adoptions.length = 0;
  routes.length = 0;
  toasts.length = 0;
  tagEpoch = 1;
  tagTodoId = "todo-1";
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

describe("AskAboutDecision concurrency and lifecycle fencing", () => {
  it("suppresses navigation hijack, quote insertion, onOpenChat, and error toasts after unmount", async () => {
    const onOpenChat = vi.fn();
    act(() => root.render(<Harness todo={makeTodo("todo-1")} ask={makeAsk("dir-1")} onOpenChat={onOpenChat} />));

    act(() => {
      mainBtn()!.click();
      dirBtn()!.click();
    });
    expect(requests).toHaveLength(2);
    const [mainReq, dirReq] = requests;

    // User leaves the Needs-you card before GET /assistant settles.
    act(() => root.unmount());
    expect(mainReq!.signal?.aborted).toBe(true);
    expect(dirReq!.signal?.aborted).toBe(true);

    mainReq!.resolve(assistantReply("main-1", "dir-1"));
    dirReq!.reject(new Error("network down"));
    await flush();

    expect(quotes).toHaveLength(0);
    expect(navigations).toHaveLength(0);
    expect(adoptions).toHaveLength(0);
    expect(routes).toHaveLength(0);
    expect(onOpenChat).not.toHaveBeenCalled();
    expect(toasts).toHaveLength(0);
  });

  it("drops stale completions and resets busy state across todo switches including ABA", async () => {
    const onOpenChat = vi.fn();
    const ask1 = makeAsk("dir-1");
    const ask2 = makeAsk("dir-2");

    act(() => root.render(<Harness todo={makeTodo("todo-1")} ask={ask1} onOpenChat={onOpenChat} />));
    act(() => {
      mainBtn()!.click();
      dirBtn()!.click();
    });
    const [staleMain, staleDir] = requests;
    expect(mainBtn()!.disabled).toBe(true);
    expect(dirBtn()!.disabled).toBe(true);

    // Switch to todo-2 in place: controls immediately unlock for todo-2.
    act(() => root.render(<Harness todo={makeTodo("todo-2")} ask={ask2} onOpenChat={onOpenChat} />));
    expect(mainBtn()!.disabled).toBe(false);
    expect(dirBtn()!.disabled).toBe(false);

    // Switch back to todo-1 (ABA) and resolve stale epoch's requests -> must be dropped!
    act(() => root.render(<Harness todo={makeTodo("todo-1")} ask={ask1} onOpenChat={onOpenChat} />));
    staleMain!.resolve(assistantReply("main-1", "dir-1"));
    staleDir!.resolve(assistantReply("main-1", "dir-1"));
    await flush();

    expect(quotes).toHaveLength(0);
    expect(navigations).toHaveLength(0);
    expect(onOpenChat).not.toHaveBeenCalled();
  });

  it("blocks duplicate submissions and isolates scopes across seeded random interleavings (MBT)", async () => {
    const hits = {
      mainDupBlocked: 0,
      dirDupBlocked: 0,
      staleMainDropped: 0,
      staleDirDropped: 0,
      abaSwitch: 0,
      unmountDropped: 0,
      liveNavigated: 0,
    };

    const todos = [
      { todo: makeTodo("t1", "assistant"), ask: makeAsk("d1") },
      { todo: makeTodo("t2", "work"), ask: makeAsk("d2") },
      { todo: makeTodo("t3", "assistant"), ask: makeAsk("d3") },
    ];

    for (let seed = 1; seed <= 16; seed++) {
      const rng = createPrng(seed * 6701);
      requests.length = 0;
      quotes.length = 0;
      navigations.length = 0;
      adoptions.length = 0;
      routes.length = 0;
      toasts.length = 0;
      currentOwner = "owner-a";
      let mounted = true;
      let activeIdx = 0;
      let prevIdx = -1;
      tagEpoch = 1;
      tagTodoId = todos[0]!.todo.id;
      const opened: number[] = [];

      const renderCur = () => {
        const snapEpoch = tagEpoch;
        const item = todos[activeIdx]!;
        act(() => root.render(<Harness todo={item.todo} ask={item.ask} onOpenChat={() => opened.push(snapEpoch)} />));
      };

      renderCur();
      await flush();

      for (let step = 0; step < 28; step++) {
        const roll = rng.int(100);
        if (!mounted) {
          if (requests.length > 0 && rng.bool(0.7)) {
            const [op] = requests.splice(rng.int(requests.length), 1);
            const navBefore = navigations.length;
            const toastBefore = toasts.length;
            if (rng.bool(0.4)) op!.reject(new Error("unmounted-err"));
            else op!.resolve(assistantReply(`m-${op!.todoId}`, `d${op!.todoId.slice(1)}`));
            await flush();
            expect(navigations.length).toBe(navBefore);
            expect(toasts.length).toBe(toastBefore);
            hits.unmountDropped += 1;
          } else {
            host = document.createElement("div");
            document.body.append(host);
            root = createRoot(host);
            mounted = true;
            activeIdx = rng.int(todos.length);
            tagTodoId = todos[activeIdx]!.todo.id;
            tagEpoch += 1;
            renderCur();
            await flush();
          }
          continue;
        }

        if (roll < 20) {
          const others = [0, 1, 2].filter((i) => i !== activeIdx);
          const nextIdx = prevIdx >= 0 && prevIdx !== activeIdx && rng.bool(0.5) ? prevIdx : rng.pick(others);
          if (nextIdx === prevIdx) hits.abaSwitch += 1;
          prevIdx = activeIdx;
          activeIdx = nextIdx;
          tagTodoId = todos[activeIdx]!.todo.id;
          tagEpoch += 1;
          renderCur();
          await flush();
        } else if (roll < 28) {
          act(() => root.unmount());
          host.remove();
          mounted = false;
          tagEpoch += 1;
        } else if (roll < 50) {
          const btn = mainBtn();
          if (btn && !btn.disabled) {
            const before = requests.length;
            act(() => {
              btn.click();
              btn.click();
            });
            expect(requests.length - before).toBeLessThanOrEqual(1);
            if (requests.length - before === 1) hits.mainDupBlocked += 1;
            await flush();
          }
        } else if (roll < 72) {
          const btn = dirBtn();
          if (btn && !btn.disabled) {
            const before = requests.length;
            act(() => {
              btn.click();
              btn.click();
            });
            expect(requests.length - before).toBeLessThanOrEqual(1);
            if (requests.length - before === 1) hits.dirDupBlocked += 1;
            await flush();
          }
        } else if (requests.length > 0) {
          const staleIdx = requests.findIndex((r) => r.epoch !== tagEpoch);
          const idx = staleIdx >= 0 && rng.bool(0.6) ? staleIdx : rng.int(requests.length);
          const [op] = requests.splice(idx, 1);
          const isStale = op!.epoch !== tagEpoch;
          const fail = rng.bool(0.35);
          const navBefore = navigations.length;
          const quotesBefore = quotes.length;
          const toastBefore = toasts.length;

          if (fail) op!.reject(new Error("boom"));
          else op!.resolve(assistantReply(`m-${op!.todoId}`, `d${op!.todoId.slice(1)}`));
          await flush();

          if (isStale) {
            expect(navigations.length).toBe(navBefore);
            expect(quotes.length).toBe(quotesBefore);
            expect(toasts.length).toBe(toastBefore);
            if (rng.bool(0.5)) hits.staleMainDropped += 1;
            else hits.staleDirDropped += 1;
          } else if (!fail) {
            expect(navigations.length).toBe(navBefore + 1);
            expect(quotes[quotes.length - 1]!.taskId).toBe(todos[activeIdx]!.todo.id);
            hits.liveNavigated += 1;
          }
        }
      }

      if (mounted) {
        act(() => root.unmount());
        host.remove();
      }
      host = document.createElement("div");
      document.body.append(host);
      root = createRoot(host);
    }

    expect(hits.mainDupBlocked).toBeGreaterThanOrEqual(8);
    expect(hits.dirDupBlocked).toBeGreaterThanOrEqual(8);
    expect(hits.staleMainDropped + hits.staleDirDropped).toBeGreaterThanOrEqual(6);
    expect(hits.abaSwitch).toBeGreaterThanOrEqual(3);
    expect(hits.unmountDropped).toBeGreaterThanOrEqual(3);
    expect(hits.liveNavigated).toBeGreaterThanOrEqual(4);
  });
});
