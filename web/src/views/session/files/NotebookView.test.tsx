// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it } from "vitest";
import type { Notebook } from "../../../lib/notebook";
import { NotebookView } from "./NotebookView";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

beforeEach(() => {
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

describe("NotebookView", () => {
  it("survives malformed #nb-attachment percent-encoding and ignores prototype keys while resolving valid attachments", () => {
    const nb: Notebook = {
      language: "python",
      format: "4.5",
      cells: [
        {
          type: "markdown",
          source: [
            "![bad](#nb-attachment=%E0%A4)",
            "![proto](attachment:toString)",
            "![good](attachment:plot.png)",
          ].join("\n\n"),
          outputs: [],
          attachments: {
            "plot.png": "data:image/png;base64,AAAA",
          },
        },
      ],
    };

    expect(() => {
      act(() => root.render(<NotebookView nb={nb} />));
    }).not.toThrow();

    const imgs = [...host.querySelectorAll<HTMLImageElement>("img")];
    const byAlt = new Map(imgs.map((img) => [img.alt, img.getAttribute("src")]));
    expect(byAlt.get("bad")).toBe("#nb-attachment=%E0%A4");
    expect(byAlt.get("proto")).toBe("#nb-attachment=toString");
    expect(byAlt.get("good")).toBe("data:image/png;base64,AAAA");
  });
});
