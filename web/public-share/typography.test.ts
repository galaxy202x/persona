// @vitest-environment jsdom
import { readFileSync } from "node:fs";
import { parse } from "postcss";
import { expect, it } from "vitest";

const css = parse(readFileSync("public-share/style.css", "utf8"));

function properties(selector: string) {
  const values: Record<string, string> = {};
  css.walkRules(rule => {
    if (rule.selectors.includes(selector)) rule.walkDecls(decl => { values[decl.prop] = decl.value; });
  });
  return values;
}

it("balances share headings and keeps them close to the following text", () => {
  expect(properties(".share-prose :is(h1, h2, h3, h4, h5, h6)")["text-wrap"]).toBe("balance");
  expect(properties(".share-prose :is(p, li, blockquote)")["text-wrap"]).toBe("pretty");
  expect(properties(".share-prose > :first-child")["margin-top"]).toBe("0");
  const steps = ["h1", "h2", "h3", "h4", "h5", "h6"].map(tag => {
    const rule = properties(".share-prose " + tag);
    return [rule.margin, rule["line-height"]];
  });
  expect(steps).toEqual([
    ["1.5em 0 .45em", "1.2"], ["1.4em 0 .4em", "1.25"], ["1.2em 0 .35em", "1.3"],
    ["1.15em 0 .25em", "1.35"], ["1.15em 0 .25em", "1.35"], ["1.15em 0 .25em", "1.35"],
  ]);
});

it("keeps nested code and tables at the share column width", () => {
  const host = document.createElement("div");
  host.innerHTML = `<div class="share-prose"><h2></h2><p></p><ul><li></li>
    <li><blockquote><div class="md-code-block"><pre></pre></div></blockquote></li>
    <li><ol><li><div class="md-table-wrap"><table class="md-table"></table></div></li></ol></li>
    </ul><blockquote></blockquote></div>`;
  const measured: string[] = [];
  css.walkDecls("max-width", decl => {
    if (decl.value !== "65ch" || decl.parent?.type !== "rule") return;
    measured.push(...Array.from(host.querySelectorAll(decl.parent.selector), el => el.tagName));
  });
  expect(measured).toEqual(["H2", "P", "LI", "BLOCKQUOTE"]);
  expect(properties(".share-prose .md-table-wrap")["overflow-x"]).toBe("auto");
  expect(properties(".share-prose .md-table").width).toBe("100%");
  expect(properties(".share-prose .md-code-block")["max-width"]).toBe("100%");
  expect(properties(".share-prose .md-inline-code")["font-size"]).toBe("0.875em");
  expect(properties(".share-prose .md-code")["font-size"]).toBe("inherit");
});

it("keeps strict CJK prose breaks off code and presents verse in the literary face", () => {
  expect(properties("body")).toMatchObject({ "font-synthesis": "style", "line-break": "strict" });
  for (const selector of ["code", "pre", "kbd", "samp"]) {
    expect(properties(selector)["line-break"]).toBe("auto");
  }
  expect(properties(":root")["--font-literary"]).toContain('"LXGW WenKai"');
  const code = ".share-prose pre code:is(.language-poetry, .language-poem)";
  expect(properties(code)).toMatchObject({
    "font-family": "var(--font-literary)",
    "font-weight": "400",
    "font-size": "1em",
    "letter-spacing": "0.1em",
    "line-height": "2.1",
    "line-break": "strict",
    "hanging-punctuation": "allow-end",
    "font-feature-settings": '"halt" 1',
    "white-space": "pre-wrap",
  });
});
