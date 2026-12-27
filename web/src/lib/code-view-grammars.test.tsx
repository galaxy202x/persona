// @vitest-environment jsdom
// The code views load highlight.js's common grammars only (#5322): `import("lowlight")` used as `m.createLowlight(m.common)`
// kept the entry's `all` re-export, a 783 kB chunk of every grammar, in the bundle; destructuring lets Rollup drop it.
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { act } from "react";
import { createRoot } from "react-dom/client";
import { describe, expect, it, vi } from "vitest";
import { highlightLines, useHighlighter } from "./code-view";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

function Probe() {
  useHighlighter(true);
  return null;
}

describe("code view highlighter", () => {
  it("highlights with the common grammars once loaded, and has no others", async () => {
    const host = document.createElement("div");
    const root = createRoot(host);
    act(() => root.render(<Probe />));
    await vi.waitFor(() => expect(highlightLines("x", "typescript")).not.toBeNull(), { timeout: 10_000 });
    expect(highlightLines("const a = 1", "typescript")?.[0].some((t) => t.cls)).toBe(true);
    expect(highlightLines("+++++[>+<-]", "brainfuck")).toBeNull(); // in `all`, not in `common`
    act(() => root.unmount());
  });

  it("imports lowlight destructured, so the build leaves out every-grammar `all`", () => {
    const src = readFileSync(join(__dirname, "lowlight.ts"), "utf8"); // the loader code-view.ts shares with the chat
    expect(src).toMatch(/import\("lowlight"\)\.then\(\(\{ createLowlight, common \}\)/);
  });

  it("retries loading lowlight after a transient chunk failure", async () => {
    const fakeLowlight = {
      registered: (lang: string) => lang === "go",
      highlight: (_lang: string, text: string) => ({
        type: "root",
        children: [{ type: "element", properties: { className: ["hljs-keyword"] }, children: [{ type: "text", value: text }] }],
      }),
    };
    const commonLowlight = vi.fn<() => Promise<typeof fakeLowlight>>()
      .mockRejectedValueOnce(new Error("chunk load failed"))
      .mockResolvedValueOnce(fakeLowlight);

    vi.resetModules();
    vi.doMock("./lowlight", () => ({ commonLowlight }));
    try {
      const mod = await import("./code-view");
      function RetryProbe({ onReady }: { onReady: (ready: boolean) => void }) {
        const ready = mod.useHighlighter(true);
        onReady(ready);
        return null;
      }

      const states: boolean[] = [];
      const host = document.createElement("div");
      const root = createRoot(host);
      await act(async () => {
        root.render(<RetryProbe onReady={(r) => states.push(r)} />);
        await Promise.resolve();
      });
      expect(commonLowlight).toHaveBeenCalledTimes(1);
      expect(mod.highlightLines("package", "go")).toBeNull();
      act(() => root.unmount());

      // A subsequent mount after the transient failure must retry commonLowlight() and recover.
      const host2 = document.createElement("div");
      const root2 = createRoot(host2);
      await act(async () => {
        root2.render(<RetryProbe onReady={(r) => states.push(r)} />);
        await Promise.resolve();
      });
      expect(commonLowlight).toHaveBeenCalledTimes(2);
      await vi.waitFor(() => expect(mod.highlightLines("package", "go")).not.toBeNull(), { timeout: 2_000 });
      expect(states.at(-1)).toBe(true);
      expect(mod.highlightLines("package", "go")).toEqual([[{ text: "package", cls: "hljs-keyword" }]]);
      act(() => root2.unmount());
    } finally {
      vi.doUnmock("./lowlight");
      vi.resetModules();
    }
  });
});
