// @vitest-environment jsdom
import { describe, expect, it, vi } from "vitest";
import { copyMarkdown } from "./copyMarkdown";
import { clipboardHtml } from "./richClipboard";

describe("clipboard HTML", () => {
  it("keeps document structure and drops chrome, temporary URL credentials and active markup", () => {
    const html = clipboardHtml(`
      <section class="chat" data-layout="card">
        <button>Copy</button><span aria-hidden="true">decoration</span>
        <div data-code-bar>sh</div><p hidden>not shown</p>
        <div data-reply-bar><button>Copy</button><time>1m ago</time></div>
        <div data-side-bar="beside"><span>14:05</span></div>
        <div data-reply-model=""><span>Model</span></div>
        <span data-latest-time>14:05</span>
        <div data-reaction-badge="single"><span>ok</span></div>
        <span data-table-copy><button>Copy table</button></span>
        <ol start="4"><li><strong>Run</strong> <code role="button">check</code></li></ol>
        <a href="./guide?lang=en&amp;TOKEN=sample&amp;sig=sample#intro" data-viewer="local">Read the guide</a>
        <img alt="Diagram" src="https://example.com/img?width=200&amp;sig=sample" srcset="https://example.com/img?token=sample 2x">
        <iframe src="https://example.com/"></iframe>
        <a href="javascript:void(0)">Bad link</a>
      </section>
    `);
    const root = document.createElement("template");
    root.innerHTML = html;
    expect(root.content.querySelector("ol")?.outerHTML).toBe('<ol start="4"><li><strong>Run</strong> <code>check</code></li></ol>');
    const [guide, badLink] = root.content.querySelectorAll("a");
    expect(guide.getAttribute("href")).toBe("./guide?lang=en#intro");
    expect(badLink.hasAttribute("href")).toBe(false);
    expect(root.content.querySelector("img")?.getAttribute("src")).toBe("https://example.com/img?width=200");
    expect(html).not.toMatch(/button|aria-hidden|data-code-bar|data-reply-bar|data-side-bar|data-reply-model|data-latest-time|data-reaction-badge|data-table-copy|1m ago|14:05|decoration|not shown|sample|srcset|iframe/);
  });
});

describe("copyMarkdown", () => {
  it("strips trailing blank lines while keeping internal line breaks and code indentation", async () => {
    const previous = Object.getOwnPropertyDescriptor(navigator, "clipboard");
    const writeText = vi.fn(async () => {});
    Object.defineProperty(navigator, "clipboard", {
      configurable: true,
      value: { writeText },
    });
    try {
      const ok = await copyMarkdown("First line\n\n  indented\n\n\n  \n", true);
      expect(ok).toBe(true);
      expect(writeText).toHaveBeenCalledWith("First line\n\n  indented");
    } finally {
      if (previous) Object.defineProperty(navigator, "clipboard", previous);
      else Object.defineProperty(navigator, "clipboard", { configurable: true, value: undefined });
    }
  });
});
