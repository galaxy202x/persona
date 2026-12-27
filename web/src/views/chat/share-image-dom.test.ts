// @vitest-environment jsdom
import { describe, expect, it } from "vitest";
import { processShareCardDom } from "./share-image-dom";

const BASE_OPTS = {
  mode: "off" as const,
  categories: { secrets: true, pii: true, networkPaths: true },
  customTerms: [],
  manualTerms: [],
  exemptIds: new Set<string>(),
  tooltips: { exempt: "", redact: "", solid: "", mosaic: "", highlight: "" },
  highlights: [],
};

describe("share-image-dom dedupeSvgIds", () => {
  it("renames root SVG IDs, quoted url() refs, aria IDREFs, and embedded <style> selectors without touching hex colors", () => {
    const root = document.createElement("div");
    root.innerHTML = `
      <div data-export-block>
        <svg id="mermaid-1" aria-labelledby="title-1 desc-1" aria-describedby="desc-1 external-id">
          <title id="title-1">Flow</title>
          <desc id="desc-1">Diagram</desc>
          <style>
            /* keep #mermaid-1 comment intact */
            #mermaid-1 .node rect { fill: #abc; stroke: url("#grad-1"); content: "#mermaid-1"; }
            #abc { fill: #abc; filter: url( '#flt-1' ); }
            @media (prefers-color-scheme: dark) {
              #mermaid-1 .edge { marker-end: url('#arrow-1'); }
            }
          </style>
          <defs>
            <linearGradient id="grad-1"></linearGradient>
            <filter id="flt-1"></filter>
            <marker id="arrow-1"></marker>
            <clipPath id="clip-1"></clipPath>
            <linearGradient id="abc"></linearGradient>
          </defs>
          <g id="node-1"></g>
          <rect id="box" style="fill: url('#grad-1')" clip-path='url("#clip-1")' />
          <use id="u1" href="#node-1" />
          <use id="u2" xlink:href="#node-1" />
        </svg>
      </div>
    `;

    processShareCardDom(root, BASE_OPTS);

    const svg = root.querySelector("svg")!;
    expect(svg.getAttribute("id")).toBe("mermaid-1-pv0");
    expect(svg.getAttribute("aria-labelledby")).toBe("title-1-pv0 desc-1-pv0");
    expect(svg.getAttribute("aria-describedby")).toBe("desc-1-pv0 external-id");
    expect(svg.querySelector("title")!.getAttribute("id")).toBe("title-1-pv0");
    expect(svg.querySelector("desc")!.getAttribute("id")).toBe("desc-1-pv0");

    const rect = svg.querySelector("rect")!;
    expect(rect.getAttribute("style")).toBe("fill: url('#grad-1-pv0')");
    expect(rect.getAttribute("clip-path")).toBe('url("#clip-1-pv0")');

    const uses = svg.querySelectorAll("use");
    expect(uses[0]!.getAttribute("href")).toBe("#node-1-pv0");
    expect(uses[1]!.getAttribute("xlink:href")).toBe("#node-1-pv0");

    const css = svg.querySelector("style")!.textContent ?? "";
    expect(css).toContain("/* keep #mermaid-1 comment intact */");
    expect(css).toContain("#mermaid-1-pv0 .node rect");
    expect(css).toContain('stroke: url("#grad-1-pv0")');
    expect(css).toContain('content: "#mermaid-1"');
    expect(css).toContain("#abc-pv0 { fill: #abc; filter: url('#flt-1-pv0'); }");
    expect(css).toContain("#mermaid-1-pv0 .edge { marker-end: url('#arrow-1-pv0'); }");
  });

  it("deduplicates nested <svg> subtrees exactly once so outer references stay intact", () => {
    const root = document.createElement("div");
    root.innerHTML = `
      <div data-export-block>
        <svg id="outer">
          <use href="#inner-shape" />
          <svg id="inner">
            <defs><clipPath id="inner-clip"></clipPath></defs>
            <path id="inner-shape" clip-path="url(#inner-clip)" />
          </svg>
        </svg>
        <svg id="second">
          <g id="g1"></g>
        </svg>
      </div>
    `;

    processShareCardDom(root, BASE_OPTS);

    const svgs = root.querySelectorAll("svg");
    expect(svgs[0]!.getAttribute("id")).toBe("outer-pv0");
    expect(svgs[1]!.getAttribute("id")).toBe("inner-pv0");
    expect(svgs[2]!.getAttribute("id")).toBe("second-pv1");

    const innerShape = svgs[1]!.querySelector("path")!;
    expect(innerShape.getAttribute("id")).toBe("inner-shape-pv0");
    expect(innerShape.getAttribute("clip-path")).toBe("url(#inner-clip-pv0)");
    expect(svgs[0]!.querySelector("use")!.getAttribute("href")).toBe("#inner-shape-pv0");
    expect(svgs[2]!.querySelector("g")!.getAttribute("id")).toBe("g1-pv1");
  });
});
