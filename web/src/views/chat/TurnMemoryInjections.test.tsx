// @vitest-environment jsdom
import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it } from "vitest";
import { initI18n, t } from "../../i18n";
import { getState, patchAssistant, reset } from "../../lib/store";
import { segments } from "../../lib/turns";
import type { Item, TurnMemoryInjection } from "../../lib/types";
import { SegmentView } from "./SegmentView";
import { TurnMemoryInjections } from "./TurnMemoryInjections";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

async function flush(times = 6) {
  for (let i = 0; i < times; i++) {
    await act(async () => {
      await new Promise((r) => setTimeout(r, 0));
    });
  }
}

let host: HTMLDivElement;
let root: Root;

beforeEach(async () => {
  reset();
  await initI18n("zh-Hans");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  reset();
});

const SAMPLE_MEMORIES: TurnMemoryInjection[] = [
  { summary: "前端构建使用 pnpm --dir web run build，不跑全量测试", source: "local_kb" },
  { summary: "发布窗口固定在周二上午 10:00，需先过增量门禁", source: "project_shared" },
  { summary: "偏好先给结论再附证据路径，输出保持简洁", source: "extension" },
  // Records persisted before the neutral label keep the old plugin-specific value.
  { summary: "旧版 hindsight 记录仍正常显示", source: "hindsight" },
];

describe("TurnMemoryInjections", () => {
  it("renders collapsed by default and expands to show summaries with distinct source badges", async () => {
    await act(async () => {
      root.render(<TurnMemoryInjections memories={SAMPLE_MEMORIES} />);
    });
    const capsule = host.querySelector<HTMLButtonElement>('[data-testid="turn-memory-capsule"]');
    expect(capsule).not.toBeNull();
    expect(capsule!.getAttribute("aria-expanded")).toBe("false");
    expect(capsule!.textContent).toContain("已参考 4 条记忆");
    // Lazy DisclosureBody does not mount list items while collapsed.
    expect(host.querySelector('[data-testid="turn-memory-list"]')).toBeNull();

    // Expand capsule.
    await act(async () => capsule!.click());
    await flush();
    expect(capsule!.getAttribute("aria-expanded")).toBe("true");
    const rows = [...host.querySelectorAll<HTMLLIElement>('[data-testid="turn-memory-list"] li')];
    expect(rows).toHaveLength(4);
    expect(rows[0].dataset.memorySource).toBe("local_kb");
    expect(rows[0].textContent).toContain("本地知识库");
    expect(rows[0].textContent).toContain(SAMPLE_MEMORIES[0].summary);
    expect(rows[1].dataset.memorySource).toBe("project_shared");
    expect(rows[1].textContent).toContain("项目共享");
    expect(rows[1].textContent).toContain(SAMPLE_MEMORIES[1].summary);
    // Current extension source and legacy hindsight records share the generic label.
    expect(rows[2].dataset.memorySource).toBe("memory");
    expect(rows[2].textContent).toContain("记忆");
    expect(rows[2].textContent).toContain(SAMPLE_MEMORIES[2].summary);
    expect(rows[3].dataset.memorySource).toBe("memory");
    expect(rows[3].textContent).toContain("记忆");
    expect(rows[3].textContent).toContain(SAMPLE_MEMORIES[3].summary);

    // Collapse again.
    await act(async () => capsule!.click());
    await flush();
    expect(capsule!.getAttribute("aria-expanded")).toBe("false");
  });

  it("renders nothing when items is empty and falls back cleanly on unknown source labels", async () => {
    await act(async () => {
      root.render(<TurnMemoryInjections memories={[]} />);
    });
    expect(host.innerHTML).toBe("");

    await act(async () => {
      root.render(<TurnMemoryInjections memories={[{ summary: "Future engine note", source: "future_source" }]} />);
    });
    const capsule = host.querySelector<HTMLButtonElement>('[data-testid="turn-memory-capsule"]')!;
    await act(async () => capsule.click());
    await flush();
    const row = host.querySelector<HTMLLIElement>('[data-testid="turn-memory-list"] li')!;
    expect(row.dataset.memorySource).toBe("memory");
    expect(row.textContent).toContain(t("chat-turnmemory.source_memory"));
    expect(row.textContent).toContain("Future engine note");
  });

  it("hides the capsule by default when memory_turn_display is unset or false, and shows it only when explicitly true", async () => {
    const items: Item[] = [
      {
        id: "u1#0",
        seq: 1,
        role: "user",
        kind: "text",
        text: "帮我确认一下发布窗口和构建命令",
        memory_injections: SAMPLE_MEMORIES,
      },
      {
        id: "a1#0",
        seq: 2,
        role: "assistant",
        kind: "text",
        text: "周二上午 10:00 发布，前端用 pnpm 构建。",
      },
    ];
    const seg = segments(items)[0];
    expect(seg.memoryInjections).toHaveLength(4);

    await import("./TurnSources");

    // 1. Unset (assistant missing or memory_turn_display omitted): capsule stays hidden.
    Object.assign(getState(), { assistant: { machine_id: "m1", conversations: [] } });
    await act(async () => {
      root.render(<SegmentView seg={seg} live={false} mid="m1" sid="s1" expandFold={async () => {}} />);
    });
    await flush();
    expect(host.querySelector('[data-testid="turn-memory-capsule"]')).toBeNull();
    expect(host.querySelector<HTMLElement>("[data-latest-text]")).not.toBeNull();

    // 2. Explicit false: stays hidden.
    await act(async () => {
      patchAssistant({ memory_turn_display: false });
    });
    await flush();
    expect(host.querySelector('[data-testid="turn-memory-capsule"]')).toBeNull();

    // 3. Explicit true: places the registered capsule between user bubble and assistant answer immediately.
    await act(async () => {
      patchAssistant({ memory_turn_display: true });
    });
    await flush();

    const capsule = host.querySelector<HTMLButtonElement>('[data-testid="turn-memory-capsule"]');
    const region = host.querySelector<HTMLElement>('[data-testid="turn-memory-injections"]');
    const answer = host.querySelector<HTMLElement>("[data-latest-text]");
    expect(capsule).not.toBeNull();
    expect(region?.dataset.turnMemory).toBe("4");
    expect(answer).not.toBeNull();
    // Capsule sits strictly before the assistant answer in DOM order.
    expect(Boolean(capsule!.compareDocumentPosition(answer!) & Node.DOCUMENT_POSITION_FOLLOWING)).toBe(true);

    // 4. Turning off the switch hides the capsule immediately without remounting or refetching.
    await act(async () => {
      patchAssistant({ memory_turn_display: false });
    });
    await flush();
    expect(host.querySelector('[data-testid="turn-memory-capsule"]')).toBeNull();
  });

  it("renders zero memory capsule when a turn has no memory_injections and keeps chat-turnmemory out of startup-namespaces.json", async () => {
    const startup = JSON.parse(
      readFileSync(resolve(__dirname, "../../i18n/startup-namespaces.json"), "utf8"),
    ) as string[];
    expect(startup.some((entry) => entry.includes("chat-turnmemory"))).toBe(false);

    const items: Item[] = [
      { id: "u2#0", seq: 1, role: "user", kind: "text", text: "你好" },
      { id: "a2#0", seq: 2, role: "assistant", kind: "text", text: "你好！" },
    ];
    await import("./TurnSources");
    Object.assign(getState(), { assistant: { machine_id: "m1", conversations: [], memory_turn_display: true } });
    await act(async () => {
      root.render(<SegmentView seg={segments(items)[0]} live={false} mid="m1" sid="s1" expandFold={async () => {}} />);
    });
    await flush();
    expect(host.querySelector('[data-testid="turn-memory-injections"]')).toBeNull();
  });
});
