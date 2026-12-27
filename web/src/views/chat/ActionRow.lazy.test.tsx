// @vitest-environment jsdom
// An edit's numbered diff and an output's colours are drawn only in an opened row, so their files are not part of a
// first screen. The row asks for the one it has when the pointer or focus reaches it. Until the file is in, and when it
// cannot be had, the opened row shows the same lines as plain text.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Item } from "../../lib/types";
import type { ToolStep } from "../../lib/work-groups";

const files = vi.hoisted(() => {
  const file = () => {
    const f = { asked: 0, gate: Promise.resolve(), open: () => {}, fail: () => {}, shut: () => {} };
    f.shut = () => {
      f.asked = 0;
      f.gate = new Promise<void>((resolve, reject) => { f.open = resolve; f.fail = () => reject(new Error("offline")); });
      f.gate.catch(() => {});
    };
    return f;
  };
  return { diff: file(), ansi: file() };
});
vi.mock("../../lib/lazy-page", async (original) => {
  const real = await original<typeof import("../../lib/lazy-page")>();
  // the two files behind a gate each, told apart by what they load
  const gated: typeof real.lazyPage = (load, opts) => {
    const file = String(load).includes("DiffBlocks") ? files.diff : String(load).includes("AnsiOutput") ? files.ansi : null;
    return real.lazyPage(file ? async () => { file.asked++; await file.gate; return load(); } : load, opts);
  };
  return { ...real, lazyPage: gated };
});
import { t } from "../../i18n";
import { ActionRow, DIFF_FOLD_LINES } from "./ActionRow";
import { forgetExpanded } from "./expanded";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
globalThis.ResizeObserver ??= class {
  observe() {}
  unobserve() {}
  disconnect() {}
} as unknown as typeof ResizeObserver;

let host: HTMLDivElement;
let root: Root;
const until = async (done: () => boolean) => {
  for (let i = 0; i < 200 && !done(); i++) await act(async () => { await new Promise((r) => setTimeout(r, 10)); });
};
const step = (name: string, input: Record<string, unknown>, text: string): ToolStep => {
  const use: Item = { id: "t1#0", seq: 1, role: "assistant", kind: "tool_use", tool_name: name, tool_use_id: "c1", tool_input: input };
  return { kind: "tool", id: use.id, use, result: { id: "t1-r#0", seq: 2, role: "user", kind: "tool_result", tool_use_id: "c1", text }, images: [] };
};
const edit = step("Edit", { file_path: "/w/a.ts", old_string: "keep\nold", new_string: "keep\nnew" }, "ok");
const long = step("Write", { file_path: "/w/a.ts", content: Array.from({ length: DIFF_FOLD_LINES + 9 }, (_, i) => `line ${i + 1}`).join("\n") }, "ok");
const plain = step("Bash", { command: "ls" }, "a.ts");
const coloured = step("Bash", { command: "ls" }, "\u001b]0;a title\u0007\u001b[32mgreen\u001b[0m rest\u001b[1;3");
const row = () => host.querySelector<HTMLButtonElement>("[data-action-row] > button")!;
const reach = () => act(() => { row().dispatchEvent(new PointerEvent("pointerover", { bubbles: true })); });
const draw = (s: ToolStep) => act(() => root.render(<ActionRow step={s} mid="m" sid="s" />));

beforeEach(() => {
  forgetExpanded();
  files.diff.shut();
  files.ansi.shut();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

// A file that is in stays in, so the cases that hold one back or fail it come before the ones that open it.
describe("what only an opened tool row draws", () => {
  const diff = () => host.querySelector("[data-edit-diff]")!;
  const output = () => host.querySelector("[data-inline-detail]")!;
  const press = () => act(() => row().click());
  const failed = async (file: typeof files.diff, open: () => void) => {
    const quiet = vi.spyOn(console, "error").mockImplementation(() => {});
    open();
    file.fail();
    await until(() => quiet.mock.calls.length > 0);
    expect(quiet).toHaveBeenCalled();
    quiet.mockRestore();
  };

  it("asks for nothing for a row without it, and draws its output at once", () => {
    draw(plain);
    reach();
    act(() => row().focus());
    press();
    expect(output().textContent).toContain("a.ts");
    expect([files.diff.asked, files.ansi.asked]).toEqual([0, 0]);
  });

  it.each([["the pointer", reach], ["the focus", () => act(() => row().focus())]])("asks for the one file a row has as %s reaches it", (_, reached) => {
    draw(edit);
    expect([files.diff.asked, files.ansi.asked]).toEqual([0, 0]);
    reached();
    expect([files.diff.asked, files.ansi.asked]).toEqual([1, 0]);
    draw(coloured);
    act(() => row().blur());
    reach();
    act(() => row().focus());
    expect(files.ansi.asked).toBeGreaterThan(0);
    expect(files.diff.asked).toBe(1);
    files.diff.fail();
    files.ansi.fail();
  });

  it("keeps an edit's lines, and how many are left out, when the file that draws them cannot be had", async () => {
    draw(long);
    await failed(files.diff, press);
    expect(diff().querySelector("[data-diff-line]")).toBeNull();
    expect(diff().textContent).toMatch(/^\+line 1\n\+line 2\n/);
    expect(diff().textContent!.endsWith(`+line ${DIFF_FOLD_LINES}\n${t("chat-actionrow.diff_skipped", { count: 9 })}`)).toBe(true);
  });

  it("keeps an output, without its terminal codes, when the file that colours it cannot be had", async () => {
    draw(coloured);
    await failed(files.ansi, press);
    expect(output().querySelector("pre:last-of-type")!.textContent).toBe("green rest");
  });

  it("shows an edit's lines as text until the file is in, then draws them", async () => {
    draw(edit);
    press();
    expect(diff().textContent).toBe(" keep\n-old\n+new");
    files.diff.open();
    await until(() => diff().querySelector("[data-diff-line]") !== null);
    expect([...diff().querySelectorAll("[data-diff-line]")].map((l) => l.getAttribute("data-diff-line"))).toEqual(["same", "del", "add"]);
    expect(files.diff.asked).toBe(1);
  });

  it("shows an output without its colours until the file is in, then colours it", async () => {
    draw(coloured);
    press();
    expect(output().textContent).toContain("green rest");
    expect(output().querySelector(".text-green")).toBeNull();
    files.ansi.open();
    await until(() => output().querySelector(".text-green") !== null);
    expect(output().querySelector(".text-green")!.textContent).toBe("green");
    expect(output().textContent).toContain("green rest");
  });
});
