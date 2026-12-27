// @vitest-environment jsdom
import { existsSync, readFileSync } from "node:fs";
import { parse } from "postcss";
import { describe, expect, it } from "vitest";
import { FONT_FALLBACKS } from "./font-preference";

const initial = readFileSync("src/styles.css", "utf8");
const deferred = readFileSync("src/ui/font-assets/faces.css", "utf8");
const streamInitial = readFileSync("src/ui/stream/stream.css", "utf8");
const css = parse(initial);
const streamCss = parse(streamInitial);
const mono = [".font-mono", "code", "pre", "kbd", "samp", ".state-tally > span"];
const latin = "U+0000-00FF,U+0131,U+0152-0153,U+02BB-02BC,U+02C6,U+02DA,U+02DC,U+0304,U+0308,U+0329,U+2000-206F,U+20AC,U+2122,U+2191,U+2193,U+2212,U+2215,U+FEFF,U+FFFD";

function faces(source: string) {
  const result: Record<string, string>[] = [];
  parse(source).walkAtRules("font-face", (rule) => {
    const face: Record<string, string> = {};
    rule.walkDecls(({ prop, value }) => { face[prop] = value; });
    result.push(face);
  });
  return result;
}

function propertiesIn(root: ReturnType<typeof parse>, selector: string) {
  const values: Record<string, string> = {};
  root.walkRules(rule => {
    if (rule.selectors.includes(selector)) rule.walkDecls(decl => { values[decl.prop] = decl.value; });
  });
  return values;
}

function properties(selector: string) {
  return propertiesIn(css, selector);
}

it("keeps Inter variants out of code and preserves tabular digits", () => {
  expect(properties("body")).toMatchObject({
    "font-optical-sizing": "auto",
    "font-kerning": "normal",
    "font-synthesis": "style",
    "line-break": "strict",
    "font-feature-settings": '"cv02", "cv03", "cv04", "cv05", "cv11"',
  });
  expect(properties("body")["text-rendering"]).toBeUndefined();
  for (const selector of mono) {
    expect(properties(selector)["font-feature-settings"]).toBe('"liga" 0, "calt" 0');
  }
  for (const selector of ["code", "pre", "kbd", "samp"]) {
    expect(properties(selector)["line-break"]).toBe("auto");
  }
  expect(properties(".state-tally > span")["font-variant-numeric"]).toBe("tabular-nums");
});

it("lets tracking utilities override the default monospace spacing", () => {
  for (const selector of mono) {
    expect(properties(selector)["letter-spacing"]).toBe("normal");
    css.walkRules(rule => {
      if (!rule.selectors.includes(selector)) return;
      rule.walkDecls("letter-spacing", () => {
        expect(rule.parent).toMatchObject({ type: "atrule", name: "layer", params: "components" });
      });
    });
  }
});

it("relaxes tracking and leading from the largest prose heading to body copy", () => {
  const steps = [" h1", " h2", " h3", " h4", ""].map(suffix => {
    const rule = properties(".prose-j" + suffix);
    return [rule["letter-spacing"], rule["line-height"]];
  });
  expect(steps).toEqual([["-.025em", "1.2"], ["-.02em", "1.25"], ["-.015em", "1.3"], ["-.01em", "1.35"], ["-.01em", "1.7"]]);
});

it("measures prose without constraining the ancestors of wide blocks", () => {
  const host = document.createElement("div");
  const blocks = [
    '<div class="code-block"></div>', "<pre></pre>", '<div class="md-table"></div>', '<div class="md-table-wrap"></div>',
    "<table></table>", '<div class="katex-display"></div>', "<img>", '<div class="card-ui"></div>',
  ];
  host.innerHTML = `<div class="prose-j"><h1></h1><blockquote><p></p></blockquote><ul><li></li>
    ${blocks.map(block => `<li><ol><li><blockquote>${block}</blockquote></li></ol></li>`).join("")}
    </ul><div class="card-ui"><p></p></div></div>
    <div class="prose-j prose-compact"><p></p></div>
    <div data-export-sheet><div class="prose-j"><p></p></div></div>
    <div data-work-detail><div class="prose-j"><p></p></div></div>`;
  const measured: string[] = [];
  css.walkDecls("max-width", decl => {
    const rule = decl.parent;
    if (decl.value !== "65ch" || rule?.type !== "rule" || rule.parent?.type !== "rule") return;
    const selector = rule.selector.replace("&", rule.parent.selector);
    measured.push(...Array.from(host.querySelectorAll(selector), el => el.tagName));
  });
  expect(measured).toEqual(["H1", "BLOCKQUOTE", "P", "LI"]);
  expect(properties("&:is(h1, h2, h3, h4)")["text-wrap"]).toBe("balance");
  expect(properties("&:is(p, li, blockquote)")["text-wrap"]).toBe("pretty");
  expect(properties(".prose-j")["max-width"]).toBe("100%");
  expect(properties(".prose-j table")["overflow-x"]).toBe("auto");
});

it("lifts the prose measure in conversations only at the Wide chat width", () => {
  const measure = css.nodes.find(node => node.type === "rule" && node.selector.startsWith(".prose-j :is(p, li, blockquote, h1"));
  const caps: { selector: string; value: string }[] = [];
  if (measure?.type === "rule") measure.walkDecls("max-width", decl => {
    if (decl.parent?.type === "rule") caps.push({ selector: decl.parent.selector, value: decl.value });
  });
  const root = document.documentElement;
  const host = document.createElement("div");
  host.innerHTML = '<div data-chat-scroll><div data-answer><div class="prose-j"><p></p></div></div></div><div class="prose-j"><p></p></div>';
  document.body.append(host);
  // Every nested override is one :where(), so they tie on specificity and the last match wins.
  const cap = (el: Element) => caps.filter(({ selector }) => selector.startsWith("&:not(") || el.matches(selector.replace("&", ""))).at(-1)?.value;
  const [reply, outside] = host.querySelectorAll("p");
  const lang = root.lang;
  try {
    for (const [language, normal] of [["en", "65ch"], ["zh-Hans", "42ic"]]) {
      root.lang = language;
      for (const [width, expected] of [[undefined, normal], ["focus", normal], ["wide", "none"]]) {
        if (width) root.dataset.chatWidth = width; else delete root.dataset.chatWidth;
        expect(cap(reply)).toBe(expected);
        expect(cap(outside)).toBe("65ch");
      }
    }
  } finally {
    delete root.dataset.chatWidth;
    root.lang = lang;
    host.remove();
  }
});

it("keeps the more specific first-child reset and later compact overrides", () => {
  const margins = ["1.5em 0 .45em", "1.4em 0 .4em", "1.2em 0 .35em", "1.15em 0 .25em"];
  const compact = ".prose-compact :is(p, ul, ol, blockquote, pre, table, h1, h2, h3, h4, h5, h6)";
  const order: string[] = [];
  css.walkRules(rule => { order.push(rule.selector); });
  margins.forEach((margin, i) => {
    const heading = `.prose-j h${i + 1}`;
    expect(properties(heading).margin).toBe(margin);
    expect(order.indexOf(heading)).toBeLessThan(order.indexOf(compact));
  });
  expect(properties(".prose-j > :first-child")["margin-top"]).toBe("0");
  expect(properties(compact).margin).toBe(".2em 0");
  expect(properties(".prose-compact :is(h1, h2, h3, h4, h5, h6)")["line-height"]).toBe("inherit");
});

it("sizes only inline code optically", () => {
  expect(properties(".prose-j code")["font-size"]).toBe(".88em");
  expect(properties(".prose-j pre code")["font-size"]).toBe("inherit");
});

it("sets fenced poetry and poem blocks in the literary face without touching default code", () => {
  expect(properties(":root")["--font-literary"]).toBe('"LXGW WenKai", "Kaiti SC", "STKaiti", "Noto Serif CJK SC", "Source Han Serif SC", Georgia, serif');
  const host = document.createElement("div");
  host.innerHTML = '<div class="prose-j"><div class="code-block"><pre><code class="language-poetry"></code></pre></div>' +
    '<pre><code class="language-poetry"></code></pre>' +
    '<div class="md-code-block"><pre><code class="language-poem"></code></pre></div></div>';
  const blockCode = host.querySelector(".code-block code")!;
  const barePoetry = host.querySelector(".prose-j > pre code")!;
  const wrappedBarePoem = host.querySelector(".md-code-block code")!;
  for (const lang of ["language-poetry", "language-poem"]) {
    const code = `.prose-j pre code.${lang}`;
    expect(properties(code)).toMatchObject({
      "font-family": "var(--font-literary)",
      "font-size": "1em",
      "font-weight": "400",
      "letter-spacing": "0.1em",
      "line-height": "2.1",
      "line-break": "strict",
      "hanging-punctuation": "allow-end",
      "font-feature-settings": '"halt" 1',
    });
    // Neither the normal nor the .prose-j.prose-j verse rule may force wrapping on a CodeBlock: its Wrap button owns
    // data-wrap, and an always-on pre-wrap/anywhere declaration would make that button lie.
    for (const selector of [code, `.prose-j.prose-j pre code.${lang}`]) {
      expect(propertiesIn(css, selector)["white-space"]).toBeUndefined();
      expect(propertiesIn(css, selector)["overflow-wrap"]).toBeUndefined();
    }
    for (const bare of [
      `.prose-j:not(.code-block) > pre code.${lang}`,
      `.prose-j :not(.code-block) > pre code.${lang}`,
    ]) {
      expect(properties(bare)).toMatchObject({ "white-space": "pre-wrap", "overflow-wrap": "anywhere" });
    }
    expect(properties(`${code} :is(strong, b, .hljs-strong)`)["font-weight"]).toBe("400");
  }
  expect(blockCode.matches(".prose-j:not(.code-block) > pre code.language-poetry")).toBe(false);
  expect(blockCode.matches(".prose-j :not(.code-block) > pre code.language-poetry")).toBe(false);
  expect(barePoetry.matches(".prose-j:not(.code-block) > pre code.language-poetry")).toBe(true);
  expect(wrappedBarePoem.matches(".prose-j :not(.code-block) > pre code.language-poem")).toBe(true);
  // stream.css supplies the two states the button switches between: unwrapped pre by default, pre-wrap/anywhere under
  // data-wrap="true", with the code inheriting both from its pre.
  expect(propertiesIn(streamCss, ".prose-j.prose-j pre")).toMatchObject({ "white-space": "pre", "overflow-x": "auto" });
  expect(propertiesIn(streamCss, ".prose-j.prose-j pre code")).toMatchObject({ "white-space": "inherit", "overflow-wrap": "inherit" });
  expect(propertiesIn(streamCss, '.prose-j.prose-j :is([data-wrap="true"] pre, pre[data-wrap="true"])'))
    .toMatchObject({ "white-space": "pre-wrap", "overflow-wrap": "anywhere", "overflow-x": "hidden" });
  expect(properties(".prose-j pre:has(> code:is(.language-poetry, .language-poem))")).toMatchObject({
    "font-size": "1em",
    "line-height": "2.1",
  });
  expect(properties(".prose-j .code-block:has(> pre > code:is(.language-poetry, .language-poem))")["border-left"]).toContain("var(--accent)");
  expect(properties(".prose-j pre code")["font-family"]).toBe("var(--font-mono)");
  expect(properties("code")["font-feature-settings"]).toBe('"liga" 0, "calt" 0');
});

describe("font loading", () => {
  it("matches local Latin metrics to the shipped fonts at first paint", () => {
    const local = faces(initial);
    expect(local).toHaveLength(7);
    expect(local.map((f) => f["font-family"])).toEqual(expect.arrayContaining(['"Inter Fallback"', '"Inter Fallback DejaVu"', '"JetBrains Mono Fallback"']));
    for (const face of local) {
      const isMono = face["font-family"] === '"JetBrains Mono Fallback"';
      const isBold = face["font-weight"] === "600 900";
      const dejavu = face["font-family"] === '"Inter Fallback DejaVu"';
      expect(face.src).toMatch(/^local\("[^"]+"\)(, local\("[^"]+"\))*$/);
      expect(face["unicode-range"]).toBe(latin);
      expect(face["font-weight"]).toBe(isMono ? "100 800" : face["font-style"] === "italic" ? "100 900" : isBold ? "600 900" : "100 500");
      expect(face["line-gap-override"]).toBe("0%");
      const expectedAdjust = isMono ? "99.7%" : dejavu ? (isBold ? "89%" : "94%") : (isBold ? "101%" : "107%");
      expect(face["size-adjust"]).toBe(expectedAdjust);
      const scale = parseFloat(face["size-adjust"]) / 100;
      expect(parseFloat(face["ascent-override"]) * scale).toBeCloseTo(isMono ? 102 : 96.88, 1);
      expect(parseFloat(face["descent-override"]) * scale).toBeCloseTo(isMono ? 30 : 24.12, 1);
    }
  });

  it("keeps the default and inline code stacks stable through deferred registration", () => {
    for (const kind of ["sans", "mono"] as const) {
      expect(initial).toContain(`--font-${kind}: ${FONT_FALLBACKS[kind]};`);
    }
    const inline = deferred.match(/--font-inline-code: ([^;]+);/)![1];
    expect(inline).toMatch(/^"JetBrains Mono", "JetBrains Mono Fallback", /);
    expect(initial).toContain(`var(--font-inline-code, ${inline})`);
  });

  it("keeps the native language name utility independent of the webfont stack", () => {
    expect(initial).toMatch(/\.font-system\s*\{\s*font-family:\s*system-ui, sans-serif;\s*\}/);
  });

  it("defers the Latin variable faces including real Inter italic", () => {
    const shipped = faces(deferred);
    expect(shipped).toHaveLength(3);
    for (const style of ["normal", "italic"]) {
      expect(shipped).toContainEqual(expect.objectContaining({
        "font-family": "Inter", "font-style": style, "font-weight": "100 900",
        src: `url("./inter-latin-wght-${style}.woff2") format("woff2")`,
      }));
      expect(existsSync(`src/ui/font-assets/inter-latin-wght-${style}.woff2`)).toBe(true);
    }
    for (const face of shipped) {
      expect(face["font-display"]).toBe("swap");
      expect(face["unicode-range"]).toBe(latin);
    }
  });
});
