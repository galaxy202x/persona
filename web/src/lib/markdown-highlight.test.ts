import { describe, expect, it } from "vitest";
import { highlightText, highlightTree, splitHighlightIr, wantsLanguage, type HighlightIr, type Lowlight } from "./markdown-highlight";

const stubLowlight: Lowlight = {
  highlight: (lang, text) => {
    if (lang === "nosuchlang") throw new Error("Unknown language: nosuchlang");
    return { type: "root", children: [{ type: "text", value: `${lang}:${text}` }] };
  },
};

function hasLoneSurrogate(text: string): boolean {
  for (let i = 0; i < text.length; i++) {
    const code = text.charCodeAt(i);
    if (code >= 0xd800 && code <= 0xdbff) {
      const next = i + 1 < text.length ? text.charCodeAt(i + 1) : 0;
      if (next < 0xdc00 || next > 0xdfff) return true;
      i++;
    } else if (code >= 0xdc00 && code <= 0xdfff) {
      return true;
    }
  }
  return false;
}

describe("markdown-highlight", () => {
  it("normalizes arbitrary whitespace in className for wantsLanguage and highlightTree", () => {
    expect(wantsLanguage("  language-ts\n")).toBe(true);
    expect(wantsLanguage("no-highlight\tlanguage-ts")).toBe(false);
    expect(wantsLanguage("\tlanguage-js  nohighlight\n")).toBe(false);

    expect(highlightTree(stubLowlight, "no-highlight\tlanguage-ts", "x")).toBeNull();
    expect(highlightTree(stubLowlight, "  language-ts\t custom \n", "x")).toEqual({
      className: "hljs language-ts custom",
      children: ["ts:x"],
    });
  });

  it("never splits UTF-16 surrogate pairs across chunks in splitHighlightIr", () => {
    // 3 ASCII chars + 2-unit emoji => index 4 lands right inside the surrogate pair.
    const text = "abc😀def😀ghi";
    const ir: HighlightIr = {
      className: "hljs language-ts",
      children: [{ tag: "span", className: "hljs-string", children: [text] }],
    };
    const chunks = splitHighlightIr(ir, 4);
    expect(chunks.length).toBeGreaterThan(1);
    for (const chunk of chunks) {
      const piece = highlightText(chunk.children);
      expect(piece.length).toBeGreaterThan(0);
      expect(hasLoneSurrogate(piece), `lone surrogate in chunk: ${JSON.stringify(piece)}`).toBe(false);
    }
    expect(chunks.map((c) => highlightText(c.children)).join("")).toBe(text);

    // maxChars = 1 on a leading surrogate pair must still make forward progress without splitting it.
    const single = splitHighlightIr({ className: "hljs", children: ["😀a"] }, 1);
    expect(single.map((c) => highlightText(c.children))).toEqual(["😀", "a"]);
  });

  it("returns the original IR unchanged for non-positive or non-finite maxChars", () => {
    const empty: HighlightIr = { className: "hljs language-ts", children: [] };
    const sample: HighlightIr = { className: "hljs language-ts", children: ["const x = 1;"] };
    expect(splitHighlightIr(empty, Number.NaN)).toEqual([empty]);
    expect(splitHighlightIr(sample, 0)).toEqual([sample]);
    expect(splitHighlightIr(sample, -10)).toEqual([sample]);
    expect(splitHighlightIr(sample, 0.5)).toEqual([sample]);
    expect(splitHighlightIr(sample, Number.NaN)).toEqual([sample]);
    expect(splitHighlightIr(sample, Number.POSITIVE_INFINITY)).toEqual([sample]);
  });
});
