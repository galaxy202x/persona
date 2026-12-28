// @vitest-environment jsdom
import { describe, expect, it } from "vitest";
import {
  applyQuoteHighlights,
  clearQuoteHighlights,
  computeQuoteAnchor,
  computeQuoteFromRange,
  extractSelectionQuote,
  renderReviewMarkdown,
  sanitizeLinkHref,
  sanitizeSvgToElement,
} from "./markdown";

const blocked = (alt: string) => `blocked:${alt || "unnamed"}`;

describe("public-review markdown & SVG sanitizer", () => {
  it("blocks dangerous link schemes while allowing https/http/anchors", () => {
    expect(sanitizeLinkHref("javascript:alert(1)")).toBeNull();
    expect(sanitizeLinkHref("JAVASCRIPT:alert(1)")).toBeNull();
    expect(sanitizeLinkHref("vbscript:msgbox(1)")).toBeNull();
    expect(sanitizeLinkHref("data:text/html,<script>alert(1)</script>")).toBeNull();
    expect(sanitizeLinkHref("https://example.com/doc")).toBe("https://example.com/doc");
    expect(sanitizeLinkHref("http://example.com/doc")).toBe("http://example.com/doc");
    expect(sanitizeLinkHref("#section-1")).toBe("#section-1");
  });

  it("neutralizes XSS vectors in markdown text and links", () => {
    const md = [
      "# Title",
      "",
      "<script>alert(1)</script>",
      "",
      "<img src=x onerror=alert(1)>",
      "",
      "[bad js](javascript:alert%281%29) and [bad data](data:text/html,%3Cscript%3Ealert(1)%3C/script%3E)",
      "",
      "![tracker](https://evil.example/pixel.png)",
      "",
      "![data pixel](data:image/svg+xml;base64,PHN2ZyBvbmxvYWQ9YWxlcnQoMSk+)",
    ].join("\n");

    const sections = renderReviewMarkdown(md, { token: "tok123", assets: [], blockedImageText: blocked });
    const container = document.createElement("div");
    for (const s of sections) container.appendChild(s.element);

    expect(container.querySelector("script")).toBeNull();
    expect(container.querySelector("img")).toBeNull();
    expect(container.querySelectorAll("a").length).toBe(0);
    expect(container.textContent).toContain("<script>alert(1)</script>");
    expect(container.textContent).toContain("<img src=x onerror=alert(1)>");
    expect(container.textContent).toContain("bad js");
    expect(container.textContent).toContain("blocked:tracker");
    expect(container.textContent).toContain("blocked:data pixel");
  });

  it("sanitizes inline SVG by stripping script, foreignObject, event handlers, style, and external hrefs", () => {
    const dirty = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 100 40" onload="alert(1)" style="background:url(https://evil.example/a)"><script>alert(2)</script><foreignObject width="50" height="20"><div xmlns="http://www.w3.org/1999/xhtml"><img src="x" onerror="alert(3)"/></div></foreignObject><a href="javascript:alert(4)"><rect width="10" height="10" onclick="alert(5)"/></a><circle cx="20" cy="20" r="10" fill="#0285ff"/><use href="https://evil.example/x.svg#y"/></svg>`;
    const svg = sanitizeSvgToElement(dirty);
    expect(svg).not.toBeNull();
    expect(svg!.querySelector("script")).toBeNull();
    expect(svg!.querySelector("foreignObject")).toBeNull();
    expect(svg!.querySelector("a")).toBeNull();
    expect(svg!.hasAttribute("onload")).toBe(false);
    expect(svg!.hasAttribute("style")).toBe(false);
    const circle = svg!.querySelector("circle");
    expect(circle?.getAttribute("fill")).toBe("#0285ff");
    const use = svg!.querySelector("use");
    expect(use?.hasAttribute("href")).toBe(false);
  });

  it("blocks external url() smuggling alongside url(#id) and control-obfuscated schemes in SVG", () => {
    const dirty = [
      '<svg xmlns="http://www.w3.org/2000/svg" xmlns:xlink="http://www.w3.org/1999/xlink" viewBox="0 0 100 40">',
      '<rect id="r1" width="10" height="10" fill="url(#safe) url(https://evil.example/pixel)" clip-path="url(#a) url(\'https://evil.example/c.svg#x\')" mask="url(#ok"/>',
      '<rect id="r2" width="10" height="10" fill="url(#safe) #000" stroke="url(\'#stroke-grad\')"/>',
      '<rect id="r3" width="10" height="10" fill="url( https://evil.example/a )" stroke="url (https://evil.example/b)"/>',
      '<use id="u1" xlink:href="java&#9;script:alert(1)"/>',
      '<use id="u2" href="https://evil.example/icon.svg#x"/>',
      '<use id="u3" xlink:href="#valid-icon"/>',
      "</svg>",
    ].join("");

    const svg = sanitizeSvgToElement(dirty);
    expect(svg).not.toBeNull();

    const r1 = svg!.querySelector("#r1");
    expect(r1?.hasAttribute("fill")).toBe(false);
    expect(r1?.hasAttribute("clip-path")).toBe(false);
    expect(r1?.hasAttribute("mask")).toBe(false);

    const r2 = svg!.querySelector("#r2");
    expect(r2?.getAttribute("fill")).toBe("url(#safe) #000");
    expect(r2?.getAttribute("stroke")).toBe("url('#stroke-grad')");

    const r3 = svg!.querySelector("#r3");
    expect(r3?.hasAttribute("fill")).toBe(false);
    expect(r3?.hasAttribute("stroke")).toBe(false);

    const u1 = svg!.querySelector("#u1");
    expect(u1?.hasAttributeNS("http://www.w3.org/1999/xlink", "href")).toBe(false);
    expect(u1?.hasAttribute("xlink:href")).toBe(false);

    const u2 = svg!.querySelector("#u2");
    expect(u2?.hasAttribute("href")).toBe(false);

    const u3 = svg!.querySelector("#u3");
    expect(u3?.getAttributeNS("http://www.w3.org/1999/xlink", "href")).toBe("#valid-icon");
  });

  it("preserves canonical camelCase SVG tag names and attributes for gradients and clip paths", () => {
    const raw = [
      '<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 100 40" preserveAspectRatio="xMidYMid meet">',
      "<defs>",
      '<linearGradient id="lg" gradientUnits="userSpaceOnUse"><stop offset="0%" stop-color="#fff"/></linearGradient>',
      '<radialGradient id="rg"><stop offset="100%" stop-color="#000"/></radialGradient>',
      '<clipPath id="cp"><rect width="50" height="40"/></clipPath>',
      "</defs>",
      '<rect width="100" height="40" fill="url(#lg)" clip-path="url(#cp)"/>',
      "</svg>",
    ].join("");

    const svg = sanitizeSvgToElement(raw);
    expect(svg).not.toBeNull();
    expect(svg!.querySelector("linearGradient")?.localName).toBe("linearGradient");
    expect(svg!.querySelector("radialGradient")?.localName).toBe("radialGradient");
    expect(svg!.querySelector("clipPath")?.localName).toBe("clipPath");
    expect(svg!.getAttribute("viewBox")).toBe("0 0 100 40");
    expect(svg!.getAttribute("preserveAspectRatio")).toBe("xMidYMid meet");
    expect(svg!.querySelector("linearGradient")?.getAttribute("gradientUnits")).toBe("userSpaceOnUse");
  });

  it("resolves frozen snapshot assets and renders structured markdown with deterministic section keys", () => {
    const md = [
      "# Architecture",
      "",
      "Intro paragraph with **bold**, *italic*, ~~old~~, and `code`.",
      "",
      "![diagram](./arch.svg)",
      "",
      "| Col A | Col B |",
      "| --- | --- |",
      "| 1 | 2 |",
      "",
      "- item one",
      "- item two",
      "",
      "> quoted note",
      "",
      "```ts",
      "const x = 1;",
      "```",
    ].join("\n");

    const sections = renderReviewMarkdown(md, {
      token: "tokXYZ",
      assets: [{ id: "asset-99", original_ref: "./arch.svg", filename: "arch.svg", mime_type: "image/svg+xml", size_bytes: 120 }],
      blockedImageText: blocked,
    });

    expect(sections.map((s) => s.sectionKey)).toEqual(["sec-1", "sec-2", "sec-3", "sec-4", "sec-5", "sec-6", "sec-7"]);
    expect(sections[0].element.tagName).toBe("H1");
    expect(sections[1].element.querySelector("strong")?.textContent).toBe("bold");
    expect(sections[1].element.querySelector("code")?.textContent).toBe("code");
    const img = sections[2].element.querySelector("img");
    expect(img).not.toBeNull();
    expect(img!.getAttribute("src")).toBe("/api/public/reviews/tokXYZ/assets/asset-99");
    expect(sections[3].element.tagName).toBe("TABLE");
    expect(sections[4].element.tagName).toBe("UL");
    expect(sections[5].element.tagName).toBe("BLOCKQUOTE");
    expect(sections[6].element.tagName).toBe("PRE");
  });

  it("extracts character offsets and context across inline formatting and section boundaries", () => {
    const sections = renderReviewMarkdown("Review **alpha** and `beta` tokens carefully.", {
      token: "tokXYZ",
      assets: [],
      blockedImageText: blocked,
    });
    const doc = document.createElement("div");
    const row = document.createElement("div");
    row.className = "review-block";
    row.dataset.sectionKey = sections[0].sectionKey;
    const body = document.createElement("div");
    body.className = "review-block-body";
    body.appendChild(sections[0].element);
    row.appendChild(body);
    doc.appendChild(row);

    const p = body.querySelector("p")!;
    const strongText = p.querySelector("strong")!.firstChild!;
    const codeText = p.querySelector("code")!.firstChild!;

    const range = document.createRange();
    range.setStart(strongText, 2); // "pha"
    range.setEnd(codeText, 2); // "be"
    const anchor = computeQuoteFromRange(body, range);
    expect(anchor).not.toBeNull();
    expect(anchor!.text).toBe("pha and be");
    expect(anchor!.prefix).toBe("Review al");
    expect(anchor!.suffix).toBe("ta tokens carefully.");
    expect(body.textContent!.slice(anchor!.start, anchor!.end)).toBe("pha and be");

    const fakeSelection = {
      rangeCount: 1,
      isCollapsed: false,
      getRangeAt: () => range,
    } as unknown as Selection;
    const selQuote = extractSelectionQuote(doc, fakeSelection);
    expect(selQuote).toEqual({ sectionKey: "sec-1", ...anchor! });

    // Selections exceeding maxLen (500) are rejected cleanly.
    const longBody = document.createElement("div");
    longBody.textContent = "a".repeat(600);
    const longRange = document.createRange();
    longRange.setStart(longBody.firstChild!, 0);
    longRange.setEnd(longBody.firstChild!, 501);
    expect(computeQuoteFromRange(longBody, longRange)).toBeNull();

    // Cross-section selection is rejected.
    const row2 = document.createElement("div");
    row2.dataset.sectionKey = "sec-2";
    const body2 = document.createElement("div");
    body2.className = "review-block-body";
    body2.textContent = "Second section";
    row2.appendChild(body2);
    doc.appendChild(row2);
    const crossRange = document.createRange();
    crossRange.setStart(strongText, 0);
    crossRange.setEnd(body2.firstChild!, 5);
    expect(extractSelectionQuote(doc, { rangeCount: 1, isCollapsed: false, getRangeAt: () => crossRange } as unknown as Selection)).toBeNull();
  });

  it("highlights exact offsets, falls back to substring, splits inline nodes, and handles clicks safely", () => {
    const sections = renderReviewMarkdown("First token then **bold `inline` end** and second token.", {
      token: "tokXYZ",
      assets: [],
      blockedImageText: blocked,
    });
    const body = document.createElement("div");
    body.className = "review-block-body";
    body.appendChild(sections[0].element);

    const text = body.textContent!;
    const secondIdx = text.indexOf("token", text.indexOf("token") + 1);
    const spanAnchor = computeQuoteAnchor(body, "bold inline");
    expect(spanAnchor).not.toBeNull();

    const clicked: string[] = [];
    const count = applyQuoteHighlights(
      body,
      [
        { commentId: "c-second", quoteText: "token", quoteStart: secondIdx, quoteEnd: secondIdx + 5, active: true },
        { commentId: "c-inline", quoteText: "bold inline", quoteStart: null, quoteEnd: null },
        { commentId: "c-missing", quoteText: "not present" },
      ],
      (id) => clicked.push(id),
    );
    expect(count).toBeGreaterThanOrEqual(3);

    // Exact offset match highlighted the second "token", not the first.
    const secondMarks = Array.from(body.querySelectorAll<HTMLElement>('mark[data-comment-id="c-second"]'));
    expect(secondMarks).toHaveLength(1);
    expect(secondMarks[0].classList.contains("review-quote-mark-active")).toBe(true);
    expect(secondMarks[0].textContent).toBe("token");

    // Cross-element quote kept <strong> and <code> intact while wrapping text slices.
    const inlineMarks = Array.from(body.querySelectorAll<HTMLElement>('mark[data-comment-id="c-inline"]'));
    expect(inlineMarks.map((m) => m.textContent).join("")).toBe("bold inline");
    expect(body.querySelector("strong")).not.toBeNull();
    expect(body.querySelector("code")).not.toBeNull();

    // Clicking mark triggers callback with commentId.
    secondMarks[0].click();
    expect(clicked).toEqual(["c-second"]);

    // Re-applying highlights is idempotent and clears previous marks cleanly.
    applyQuoteHighlights(body, [{ commentId: "c-inline", quoteText: "bold inline" }]);
    expect(body.querySelectorAll('mark[data-comment-id="c-second"]')).toHaveLength(0);
    expect(body.textContent).toBe(text);

    clearQuoteHighlights(body);
    expect(body.querySelectorAll("mark")).toHaveLength(0);
    expect(body.textContent).toBe(text);
  });

  it("never breaks SVG nodes or injects HTML when highlighting quote text", () => {
    const svgMd = '<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 100 30"><text x="10" y="20">SVG label</text></svg>';
    const sections = renderReviewMarkdown(svgMd, { token: "tokXYZ", assets: [], blockedImageText: blocked });
    const body = document.createElement("div");
    body.appendChild(sections[0].element);

    const highlighted = applyQuoteHighlights(body, [{ commentId: "c-svg", quoteText: "SVG label" }]);
    expect(highlighted).toBe(0);
    expect(body.querySelector("svg mark")).toBeNull();

    const xssBody = document.createElement("div");
    xssBody.textContent = "Text with <script>alert(1)</script> literal";
    applyQuoteHighlights(xssBody, [{ commentId: "c-xss", quoteText: "<script>alert(1)</script>" }]);
    expect(xssBody.querySelector("script")).toBeNull();
    expect(xssBody.querySelector("mark")?.textContent).toBe("<script>alert(1)</script>");
  });

  it("extracts plain-text section labels without raw markdown syntax and preserves nested indentation", () => {
    const md = [
      "### Only **Core ETF** & `Fund` rules with a very long title exceeding seventy two characters to verify clean ellipsis truncation",
      "",
      "- Outer bullet",
      "  - Nested child bullet",
      "",
      "    | ColA | ColB |",
      "    | --- | --- |",
      "    | x | y |",
    ].join("\n");

    const sections = renderReviewMarkdown(md, { token: "tokXYZ", assets: [], blockedImageText: blocked });
    expect(sections.map((s) => s.sectionKey)).toEqual(["sec-1", "sec-2", "sec-3"]);
    expect(sections[0].label).not.toContain("**");
    expect(sections[0].label).not.toContain("`");
    expect(sections[0].label.endsWith("…")).toBe(true);
    expect(Array.from(sections[0].label).length).toBeLessThanOrEqual(72);

    // Nested list stays inside the single sec-2 block with a nested <ul> inside the outer <li>.
    const nestedUl = sections[1].element.querySelector("li > ul > li");
    expect(nestedUl?.textContent).toBe("Nested child bullet");
    expect(sections[2].element.tagName).toBe("TABLE");
    expect(sections[2].indentLevel).toBe(2);
  });
});
