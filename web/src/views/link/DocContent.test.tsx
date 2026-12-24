// @vitest-environment jsdom
import { renderToStaticMarkup } from "react-dom/server";
import { describe, expect, it } from "vitest";
import { DocMarkdown } from "./DocContent";
import { mergeBoldRuns } from "./doc-markdown";
import { prepareMarkdown } from "./feishu-doc";

function preview(markdown: string) {
  const host = document.createElement("div");
  host.innerHTML = renderToStaticMarkup(<DocMarkdown markdown={prepareMarkdown(markdown)} />);
  return host;
}

describe("document Markdown preview", () => {
  it.each([
    ["前**（强调）**后", "（强调）"],
    ["**AlphaBeta****Gamma**", "AlphaBetaGamma"],
    ["**中文前段****中文后段**", "中文前段中文后段"],
    ["**甲****乙****丙**", "甲乙丙"],
    ["**138****1234**", "138****1234"],
    [String.raw`**138\*\*\*\*1234**`, "138****1234"],
  ])("renders bold in %s", (source, expected) => {
    expect(preview(source).querySelector("strong")?.textContent).toBe(expected);
  });

  it("joins runs next to punctuation and preserves trailing spaces", () => {
    const source = "**段落前段****后段**<strong>（括号补充</strong><strong>，第二段</strong><strong>） </strong>";
    expect(prepareMarkdown(source)).toBe(source);
    const host = preview(source);
    expect(host.textContent).toBe("段落前段后段（括号补充，第二段） ");
    expect(Array.from(host.querySelectorAll("strong"), node => node.textContent)).toEqual([
      "段落前段后段", "（括号补充", "，第二段", "） ",
    ]);
  });

  it("keeps nested formatting, links, code and breaks inside a single run", () => {
    const host = preview("<B  ><em><u>甲</u></em><br>[link](https://example.com) `sample`<i>乙</i><s>A</s><del>B</del></b>");
    expect(host.querySelector("strong > em > u")?.textContent).toBe("甲");
    expect(host.querySelector("strong > br + a")?.getAttribute("href")).toContain("https://example.com");
    expect(host.querySelector("strong > code")?.textContent).toBe("sample");
    expect(host.querySelector("strong > em:last-of-type")?.textContent).toBe("乙");
    expect(host.querySelectorAll("strong > del")).toHaveLength(2);
  });

  it("handles a standalone opening line and breaks in table cells", () => {
    const host = preview("<strong>\nalpha<br>beta\n</strong>\n\n| title |\n| --- |\n| <b>甲<br/>乙</b> |");
    expect(host.querySelector("p strong br")).not.toBeNull();
    expect(host.querySelector("td strong br")).not.toBeNull();
  });

  it.each(["138****1234", "token: ****", "**A** 138****1234 **B**", "**A****B", "**A****B\nC**"])(
    "keeps literal stars in %s", source => {
      expect(preview(source).textContent).toContain("****");
    },
  );

  it.each([
    "**A ****B**", "**A**** B**", "***A****B*** **C**", "*A****B* **C**", "`**` A****B **C**",
    String.raw`\*\*A****B **C**`, "**A*****B**", "**A****B `**`", "**A****B***", "**A****B\\**",
  ])("leaves unrelated delimiters to the parser: %s", source => {
    expect(mergeBoldRuns(source)).toBe(source);
  });

  it.each(["****", "* * * *"])("keeps the thematic break %s", source => {
    expect(preview(source).querySelector("hr")).not.toBeNull();
  });

  it.each(["`", "``", "```", "~~~"])("leaves code delimited by %s alone", delimiter => {
    const sample = "**a****b** <strong>x</strong>" + (delimiter === "``" ? " ` text" : "");
    const separator = delimiter.length === 3 ? "\n" : "";
    expect(preview([delimiter, sample, delimiter].join(separator)).querySelector("code")?.textContent?.trim()).toBe(sample);
  });

  it.each(["<strong>open", "extra</em>", "<strong>text</b>", "<b><i>text</b></i>"])("keeps malformed input: %s", source => {
    const host = preview(`${source}<strong>ok</strong>`);
    expect(host.textContent).toBe(`${source}ok`);
    expect(host.querySelector("strong")?.textContent).toBe("ok");
  });

  it.each([
    '<strong onclick="alert(1)">text</strong>', '<b style="color:red">text</b>', "<strong/>text</strong>",
    "<script>alert(1)</script>", "<img src=x onerror=alert(1)>", '<a href="javascript:alert(1)">text</a>',
    "<iframe>text</iframe>", "<span>text</span>",
  ])("keeps raw markup inert: %s", source => {
    const host = preview(`before ${source} after`);
    expect(host.textContent).toBe(`before ${source} after`);
    expect(host.querySelector("strong,b,script,img,a,iframe,span,[onclick],[onerror]")).toBeNull();
  });

  it("still filters Markdown link destinations inside formatting", () => {
    const host = preview("<strong>[link](javascript:alert(1))</strong>");
    expect(host.querySelector("strong")?.textContent).toBe("link");
    expect(host.querySelector('a[href^="javascript:"]')).toBeNull();
  });
});
