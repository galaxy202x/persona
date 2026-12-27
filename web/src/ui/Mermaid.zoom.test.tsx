// @vitest-environment jsdom
// The zoomed Mermaid diagram is a modal: the focus moves into it, and closing it (Esc or a click) gives it back to "Enlarge".
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { renderToStaticMarkup } from "react-dom/server";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";

// jsdom has no matchMedia (useMedia reads it); the diagram is drawn already, so Mermaid itself never loads
const media = vi.hoisted(() => {
  const state = { touch: false };
  window.matchMedia ??= (query: string) => ({
    get matches() { return state.touch && query === "(hover: none)"; },
    media: query, onchange: null, addEventListener() {}, removeEventListener() {},
    addListener() {}, removeListener() {}, dispatchEvent: () => false,
  });
  return state;
});
vi.mock("../lib/mermaid", () => {
  const svg = '<svg data-drawn=""><text>Draft</text></svg>';
  return {
    cachedMermaid: vi.fn(() => svg),
    renderMermaid: () => Promise.resolve(svg),
    mermaidProblem: () => ({ summary: "", detail: "" }),
  };
});
import { t } from "../i18n";
import { cachedMermaid } from "../lib/mermaid";
import { Icon, type IconName } from "./icons";
import { MermaidBlock, MermaidViewer } from "./Mermaid";

// The zoomed view is its own chunk (Mermaid.tsx): in before the clicks, so each one draws it at once, as after a hover.
beforeAll(async () => {
  await MermaidViewer.preload();
});

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

beforeEach(() => {
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  act(() => root.render(<MermaidBlock code="graph TD; A-->B" />));
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  media.touch = false;
  window.getSelection()?.removeAllRanges();
  vi.mocked(cachedMermaid).mockReset();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

const button = (label: string) => host.querySelector<HTMLButtonElement>(`button[aria-label="${label}"]`)!;
const zoomButton = () => button(t("ui-mermaid.zoom"));
const diagram = () => host.querySelector<HTMLElement>("[data-mermaid-diagram]")!;
const dialog = () => document.querySelector<HTMLElement>('[role="dialog"]');

function open() {
  zoomButton().focus();
  act(() => zoomButton().click());
  expect(document.activeElement).toBe(dialog()); // it left "Enlarge", so getting back there is the close's doing
}

describe("Mermaid zoom", () => {
  it("uses Enlarge, Source and Show diagram icons for the toolbar actions", () => {
    function expectIcon(control: HTMLButtonElement, name: IconName) {
      const template = document.createElement("template");
      template.innerHTML = renderToStaticMarkup(<Icon name={name} size={13} />);
      expect(control.querySelector("svg")?.isEqualNode(template.content.firstElementChild)).toBe(true);
    }
    const showSource = button(t("ui-mermaid.show_source"));
    expectIcon(zoomButton(), "expand");
    expectIcon(showSource, "code");
    act(() => showSource.click());
    expect(zoomButton()).toBeNull();
    const showDiagram = button(t("ui-mermaid.show_diagram"));
    expectIcon(showDiagram, "image");
    act(() => showDiagram.click());
    expectIcon(button(t("ui-mermaid.show_source")), "code");
  });

  it.each(["mouse", "touch"] as const)("opens the viewer from the diagram with %s input", (pointerType) => {
    media.touch = pointerType === "touch";
    expect(diagram().classList.contains("cursor-zoom-in")).toBe(true);
    act(() => diagram().dispatchEvent(new PointerEvent("click", { bubbles: true, pointerType })));
    expect(dialog()).not.toBeNull();
    expect(document.activeElement).toBe(dialog());
    act(() => window.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape" })));
    expect(dialog()).toBeNull();
    expect(document.activeElement).toBe(zoomButton());
  });

  it("preloads when a pointer hovers over the diagram", () => {
    const preload = vi.spyOn(MermaidViewer, "preload");
    act(() => diagram().dispatchEvent(new PointerEvent("pointerover", { bubbles: true, pointerType: "mouse" })));
    expect(preload).toHaveBeenCalledTimes(1);
    expect(dialog()).toBeNull();
  });

  it("leaves diagram text selected without opening the viewer", () => {
    const label = diagram().querySelector("text")!;
    window.getSelection()!.selectAllChildren(label);
    expect(window.getSelection()!.toString()).toBe("Draft");
    act(() => label.dispatchEvent(new MouseEvent("click", { bubbles: true })));
    expect(dialog()).toBeNull();
    expect(window.getSelection()!.toString()).toBe("Draft");
  });

  it.each([
    ["a text", '<a href="#details"><text>Details</text></a>'],
    ["button span", '<foreignObject><button type="button"><span>Action</span></button></foreignObject>'],
  ])("leaves clicks on %s to the embedded control", (selector, control) => {
    vi.mocked(cachedMermaid).mockReturnValue(`<svg>${control}</svg>`);
    act(() => root.render(<MermaidBlock key="interactive" code="graph TD; A-->B" />));
    const label = diagram().querySelector(selector)!;
    const click = new MouseEvent("click", { bubbles: true, cancelable: true });
    act(() => label.dispatchEvent(click));
    expect(click.defaultPrevented).toBe(false);
    expect(dialog()).toBeNull();
  });

  function openStage(width = 400, height = 100) {
    vi.spyOn(HTMLElement.prototype, "clientWidth", "get").mockReturnValue(800);
    vi.spyOn(HTMLElement.prototype, "clientHeight", "get").mockReturnValue(600);
    vi.spyOn(SVGElement.prototype, "getBoundingClientRect").mockReturnValue(new DOMRect(0, 0, width, height));
    open();
    const stage = dialog()!.querySelector<HTMLElement>("[data-mermaid-stage]")!;
    vi.spyOn(stage, "getBoundingClientRect").mockReturnValue(new DOMRect(0, 0, 800, 600));
    const drawing = stage.firstElementChild as HTMLElement;
    const view = () => {
      const [x, y, zoom] = drawing.style.transform.match(/translate\(([^,]+)px, ([^)]+)px\) scale\(([^)]+)\)$/)!.slice(1).map(Number);
      return { x, y, zoom };
    };
    const wheel = (init: WheelEventInit) => {
      const event = new WheelEvent("wheel", { clientX: 400, clientY: 300, bubbles: true, cancelable: true, ...init });
      stage.dispatchEvent(event);
      return event;
    };
    const drag = (dx: number, dy: number) => {
      const pointer = (type: string, clientX: number, clientY: number) =>
        stage.dispatchEvent(new PointerEvent(type, { pointerId: 1, button: 0, clientX, clientY, bubbles: true }));
      stage.setPointerCapture = () => {};
      pointer("pointerdown", 400, 300);
      pointer("pointermove", 400 + dx, 300 + dy);
      pointer("pointerup", 400 + dx, 300 + dy);
    };
    return { stage, drawing, view, wheel, drag };
  }

  it.each(["ctrlKey", "metaKey"] as const)("keeps an off-center drawing point under the pointer while zooming with %s", (key) => {
    const { view, wheel } = openStage();
    const before = view();
    const event = wheel({ [key]: true, clientX: 500, clientY: 350, deltaY: -10 });
    const { x, y, zoom } = view();
    expect(event.defaultPrevented).toBe(true);
    expect(zoom).toBeGreaterThan(before.zoom);
    expect((100 - x) / zoom).toBeCloseTo((100 - before.x) / before.zoom);
    expect((50 - y) / zoom).toBeCloseTo((50 - before.y) / before.zoom);
  });

  it("zooms with Safari's own pinch", () => {
    const { stage, view } = openStage();
    const before = view().zoom;
    const pinch = (type: string, scale: number) => {
      const event = Object.assign(new Event(type, { bubbles: true, cancelable: true }), { scale, clientX: 400, clientY: 300 });
      stage.dispatchEvent(event);
      expect(event.defaultPrevented).toBe(true);
    };
    pinch("gesturestart", 1);
    pinch("gesturechange", 1.5);
    pinch("gesturechange", 2);
    expect(view().zoom).toBeCloseTo(before * 2);
  });

  it("opens a drawing whose text can be read whole, also a wide one", () => {
    expect(openStage(400, 700).view()).toEqual({ x: 0, y: 0, zoom: 568 / 700 });
    act(() => root.render(<MermaidBlock key="wide" code="graph LR; A-->B" />));
    expect(openStage(4000, 300).view()).toEqual({ x: 0, y: 0, zoom: 768 / 4000 });
  });

  it("opens a tall drawing at a readable width, from its top", () => {
    // 3000 px of drawing at its own size, 16 px under the bar
    expect(openStage(300, 3000).view()).toEqual({ x: 0, y: (3000 - 600) / 2 + 16, zoom: 1 });
    act(() => root.render(<MermaidBlock key="wide" code="graph LR; A-->B" />));
    // wider than the window: as wide as that
    const { x, y, zoom } = openStage(1000, 3000).view();
    expect([x, zoom]).toEqual([0, 0.768]);
    expect(y).toBeCloseTo((3000 * 0.768 - 600) / 2 + 16);
  });

  it("opens whole when the window's width would hardly make it bigger", () => {
    // 1.2 times its fit, with text still under 12 px and its end cut off
    expect(openStage(1200, 1062).view().zoom).toBeCloseTo(568 / 1062);
  });

  const press = (name: string) => act(() => dialog()!.querySelector<HTMLButtonElement>(`button[aria-label="${name}"]`)!.click());

  it("still zooms in, and drags at the same size, when a very tall drawing opens past sixteen times its fit", () => {
    const { stage, view, wheel } = openStage(168, 16_776);
    expect(view().zoom).toBe(1);
    const pointer = (type: string, clientY: number) => stage.dispatchEvent(new PointerEvent(type, { pointerId: 1, button: 0, clientX: 400, clientY, bubbles: true }));
    stage.setPointerCapture = () => {};
    pointer("pointerdown", 300);
    pointer("pointermove", 290);
    pointer("pointerup", 290);
    expect(view().zoom).toBe(1);
    wheel({ ctrlKey: true, deltaY: -10 });
    expect(view().zoom).toBeCloseTo(Math.exp(0.1));
    press(t("ui-mermaid.zoom_in"));
    expect(view().zoom).toBeCloseTo(Math.exp(0.1) * 1.25);
  });

  it("keeps a drawing that opened from its top in the window while − makes it smaller", () => {
    const { view } = openStage(300, 3000);
    for (let i = 0; i < 9; i++) {
      press(t("ui-mermaid.zoom_out"));
      const { y, zoom } = view();
      const top = 300 + y - 1500 * zoom, bottom = 300 + y + 1500 * zoom;
      if (3000 * zoom > 568) {
        expect(top, `${i + 1} presses`).toBeLessThanOrEqual(16 + 1e-6);
        expect(bottom, `${i + 1} presses`).toBeGreaterThanOrEqual(584 - 1e-6);
      } else {
        expect(top, `${i + 1} presses`).toBeGreaterThanOrEqual(16 - 1e-6);
        expect(bottom, `${i + 1} presses`).toBeLessThanOrEqual(584 + 1e-6);
      }
    }
  });

  it("leaves no gap over a drawing that opened from its top when the window grows", () => {
    let callback: ResizeObserverCallback | undefined;
    vi.stubGlobal("ResizeObserver", class {
      constructor(cb: ResizeObserverCallback) { callback = cb; }
      observe() {}
      disconnect() {}
    });
    const { stage, view } = openStage(300, 3000);
    Object.defineProperties(stage, { clientWidth: { value: 800 }, clientHeight: { value: 1100 } });
    callback?.([], {} as ResizeObserver);
    expect(view()).toEqual({ x: 0, y: (3000 - 1100) / 2 + 16, zoom: 1 });
  });

  it("draws each step at once, under Reduce Motion too", () => {
    expect(openStage().drawing.style.transition).toBe("none");
  });

  it("moves a tall drawing with a scroll, from its top to its end and no farther", () => {
    const { view, wheel } = openStage(300, 3000);
    const top = view();
    expect(wheel({ deltaY: -80 }).defaultPrevented).toBe(true);
    expect(view(), "already at its top").toEqual(top);
    expect(wheel({ deltaX: 30, deltaY: 120 }).defaultPrevented).toBe(true);
    // it fits sideways, so the horizontal scroll uses the free space; vertical goes down; the size stays
    expect(view()).toEqual({ x: -30, y: top.y - 120, zoom: 1 });
    expect(wheel({ deltaY: 50_000 }).defaultPrevented).toBe(true);
    expect(view()).toEqual({ x: -30, y: -top.y, zoom: 1 });
  });

  it("pans a portrait diagram within the free horizontal space and clamps the overflowing vertical axis", () => {
    const { view, drag } = openStage(300, 3000);
    expect(view()).toEqual({ x: 0, y: 1216, zoom: 1 });
    // 234 px of free space on each side: a 230 px right drag, 90 px up as in the issue
    drag(230, -90);
    expect(view()).toEqual({ x: 230, y: 1126, zoom: 1 });
    // keyboard pans the fitting axis too
    dialog()!.dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowRight" }));
    expect(view().x).toBeCloseTo(182);
    // beyond the free space, and back the other way
    drag(200, 0);
    expect(view().x).toBeCloseTo(234);
    drag(-500, 0);
    expect(view().x).toBeCloseTo(-234);
    // the overflowing axis stays bounded: back to the top edge, then to the bottom edge
    drag(0, 5000);
    expect(view().y).toBeCloseTo(1216);
    drag(0, -5000);
    expect(view().y).toBeCloseTo(-1216);
  });

  it("pans a landscape diagram on its fitting vertical axis and bounds it after zooming past the width", () => {
    const { view, drag } = openStage(3000, 400);
    expect(view()).toEqual({ x: 0, y: 0, zoom: 0.256 });
    // the width exactly fills the stage: horizontal drag has no room, vertical free space does
    drag(300, 120);
    expect(view()).toEqual({ x: 0, y: 120, zoom: 0.256 });
    drag(0, 5000);
    expect(view().y).toBeCloseTo(232.8);
    drag(0, -5000);
    expect(view().y).toBeCloseTo(-232.8);
    // zoom in one step: the wide axis now overflows and is bounded, the short axis still has room
    press(t("ui-mermaid.zoom_in"));
    const zoomed = view();
    expect(zoomed.zoom).toBeCloseTo(0.32);
    const widthLimit = (3000 * zoomed.zoom - 800) / 2 + 16;
    const heightLimit = Math.abs((400 * zoomed.zoom - 600) / 2 + 16);
    expect(widthLimit).toBeGreaterThan(0);
    drag(500, 0);
    expect(view().x).toBeCloseTo(widthLimit);
    drag(-1000, 0);
    expect(view().x).toBeCloseTo(-widthLimit);
    drag(0, 5000);
    expect(view().y).toBeCloseTo(heightLimit);
  });

  it("fits a portrait diagram again after panning on both axes", () => {
    const { view, drag } = openStage(300, 3000);
    drag(230, -90);
    expect(view().x).not.toBe(0);
    expect(view().y).not.toBe(1216);
    press(t("ui-mermaid.fit"));
    expect(view()).toEqual({ x: 0, y: 0, zoom: 568 / 3000 });
  });

  it("never zooms the drawing out of the window, however far beside it the pointer is", () => {
    const { view, wheel } = openStage(100, 400);
    for (let i = 0; i < 12; i++) wheel({ ctrlKey: true, clientX: 790, clientY: 590, deltaY: -25 });
    const { x, y, zoom } = view();
    // it covers the window up to its right and bottom edges, the margin aside
    expect(100 * zoom).toBeGreaterThan(800);
    expect(x + (100 * zoom) / 2).toBeCloseTo(400 - 16);
    expect(y + (400 * zoom) / 2).toBeGreaterThanOrEqual(300 - 16 - 1e-6);
  });

  it("keeps the page still when the pointer is over the window's bar", () => {
    openStage();
    const bar = dialog()!.querySelector(`button[aria-label="${t("ui-atoms.close")}"]`)!;
    for (const init of [{ deltaY: 100 }, { deltaY: -10, ctrlKey: true }]) {
      const event = new WheelEvent("wheel", { bubbles: true, cancelable: true, ...init });
      bar.dispatchEvent(event);
      expect(event.defaultPrevented).toBe(true);
    }
  });

  it("preserves pan and zoom through observer notifications and fits on request", () => {
    let callback: ResizeObserverCallback | undefined;
    vi.stubGlobal("ResizeObserver", class {
      constructor(cb: ResizeObserverCallback) { callback = cb; }
      observe() {}
      disconnect() {}
    });
    const { stage, drawing, wheel } = openStage();
    const notify = () => callback?.([], {} as ResizeObserver);
    const initial = drawing.style.transform;
    wheel({ ctrlKey: true, clientX: 700, clientY: 350, deltaY: -20 });
    dialog()!.dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowLeft" }));
    const adjusted = drawing.style.transform;
    expect(adjusted).not.toBe(initial);
    notify();
    expect(drawing.style.transform).toBe(adjusted);
    Object.defineProperties(stage, {
      clientWidth: { value: 580 },
      clientHeight: { value: 800 },
    });
    notify();
    expect(drawing.style.transform).toBe(adjusted);
    dialog()!.querySelector<HTMLButtonElement>(`button[aria-label="${t("ui-mermaid.fit")}"]`)!.click();
    expect(drawing.style.transform).toBe("translate(-50%, -50%) translate(0px, 0px) scale(1.37)");
  });

  it("opens as a modal dialog that has the focus", () => {
    open();
    const d = dialog()!;
    expect(d.getAttribute("aria-modal")).toBe("true");
    expect(d.getAttribute("aria-label")).toBe(t("ui-mermaid.diagram"));
    expect(document.activeElement).toBe(d);
  });

  it("gives the focus back to 放大 when Esc closes it", () => {
    open();
    act(() => void window.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape" })));
    expect(dialog()).toBeNull();
    expect(document.activeElement).toBe(zoomButton());
  });

  it("gives the focus back to 放大 when a click outside the diagram closes it", () => {
    open();
    act(() => dialog()!.click());
    expect(dialog()).toBeNull();
    expect(document.activeElement).toBe(zoomButton());
  });

  it("wraps Tab around the viewer controls and returns focus after Close", () => {
    open();
    const buttons = [...dialog()!.querySelectorAll("button")];
    for (const button of buttons) vi.spyOn(button, "getClientRects").mockReturnValue({ length: 1 } as DOMRectList);
    const close = buttons.at(-1)!;
    const first = buttons[0];
    const tab = (target: HTMLElement, shiftKey: boolean) => {
      const event = new KeyboardEvent("keydown", { key: "Tab", shiftKey, bubbles: true, cancelable: true });
      act(() => target.dispatchEvent(event));
      expect(event.defaultPrevented).toBe(true);
    };
    close.focus();
    tab(close, false);
    expect(document.activeElement).toBe(first);
    tab(first, true);
    expect(document.activeElement).toBe(close);
    act(() => close.click());
    expect(dialog()).toBeNull();
    expect(document.activeElement).toBe(zoomButton());
  });
});
