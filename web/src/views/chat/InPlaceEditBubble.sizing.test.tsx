// @vitest-environment jsdom
// In-place editor autosizing must not collapse the box while typing, so the chat scroll offset is never clamped (#42536).
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../i18n";
import { InPlaceEditBubble } from "./InPlaceEditBubble";

vi.hoisted(() => {
  const g = globalThis as Record<string, unknown>;
  g.IS_REACT_ACT_ENVIRONMENT = true;
  g.matchMedia = (query: string) => ({
    matches: query.includes("fine"),
    addEventListener() {},
    removeEventListener() {},
    addListener() {},
    removeListener() {},
  });
});

const SAMPLE = "Plan a weekend trip by train.\n\nWe walk around the lake.\n\nCheck the weather.";

interface Layout {
  scrollHeight: number;
  cardHeight: number;
}

const layout: Layout = { scrollHeight: 216, cardHeight: 320 };
/** Every scrollHeight read records the inline height and the card's held min-height at that moment. */
const reads: Array<{ height: string; minHeight: string }> = [];

const proto = HTMLTextAreaElement.prototype;
const originalDescriptors = {
  scrollHeight: Object.getOwnPropertyDescriptor(proto, "scrollHeight"),
  clientHeight: Object.getOwnPropertyDescriptor(proto, "clientHeight"),
  scrollTop: Object.getOwnPropertyDescriptor(proto, "scrollTop"),
};

let host: HTMLDivElement;
let root: Root;
let textarea: HTMLTextAreaElement;
let card: HTMLElement;
let onSubmit: ReturnType<typeof vi.fn<(text: string) => void>>;
let onCancel: ReturnType<typeof vi.fn<() => void>>;

const setValue = (text: string) =>
  act(() => {
    const setter = Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!;
    setter.call(textarea, text);
    textarea.dispatchEvent(new Event("input", { bubbles: true }));
  });

const keyDown = (init: KeyboardEventInit & { isComposing?: boolean }) =>
  act(() => {
    const event = new KeyboardEvent("keydown", { bubbles: true, cancelable: true, ...init });
    if (init.isComposing !== undefined) Object.defineProperty(event, "isComposing", { value: init.isComposing });
    textarea.dispatchEvent(event);
  });

beforeEach(async () => {
  await initI18n("en");
  reads.length = 0;
  layout.scrollHeight = 216;
  layout.cardHeight = 320;
  onSubmit = vi.fn<(text: string) => void>();
  onCancel = vi.fn<() => void>();

  // Simulate real layout before the first render: scrollHeight is content height, clientHeight follows inline height,
  // and collapsing resets the box's own scroll offset as the browser does.
  let boxScrollTop = 30;
  Object.defineProperty(HTMLTextAreaElement.prototype, "scrollHeight", {
    configurable: true,
    get() {
      if (this.style.height === "auto") boxScrollTop = 0;
      reads.push({ height: this.style.height, minHeight: this.parentElement?.style.minHeight ?? "" });
      return layout.scrollHeight;
    },
  });
  Object.defineProperty(HTMLTextAreaElement.prototype, "clientHeight", {
    configurable: true,
    get() {
      const px = Number.parseFloat(this.style.height);
      return Number.isFinite(px) ? px : 0;
    },
  });
  Object.defineProperty(HTMLTextAreaElement.prototype, "scrollTop", {
    configurable: true,
    get() {
      return boxScrollTop;
    },
    set(value: number) {
      boxScrollTop = value;
    },
  });

  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  act(() =>
    root.render(
      <InPlaceEditBubble
        mid="m1"
        sid="s1"
        initialText={SAMPLE}
        turnsAfter={0}
        backgroundTurnsAfter={0}
        submitting={false}
        onSubmit={onSubmit}
        onCancel={onCancel}
      />,
    ),
  );
  textarea = host.querySelector<HTMLTextAreaElement>("[data-in-place-edit-input]")!;
  card = textarea.parentElement!;
  vi.spyOn(card, "getBoundingClientRect").mockReturnValue({ height: layout.cardHeight } as DOMRect);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  for (const key of ["scrollHeight", "clientHeight", "scrollTop"] as const) {
    const descriptor = originalDescriptors[key];
    if (descriptor) Object.defineProperty(proto, key, descriptor);
    else Reflect.deleteProperty(proto, key);
  }
});

describe("InPlaceEditBubble sizing (#42536)", () => {
  it("measures the initial text height and leaves the card style untouched", () => {
    expect(textarea.style.height).toBe("216px");
    expect(card.style.minHeight).toBe("");
  });

  it("grows without collapsing on a definite append, and holds the card while measuring a shrink", () => {
    layout.scrollHeight = 240;
    setValue(`${SAMPLE}\nOne more line.`);

    // Appending at the end can only grow: no collapse, no card min-height write.
    expect(reads.at(-1)).toMatchObject({ height: "216px", minHeight: "" });
    expect(textarea.style.height).toBe("240px");
    expect(card.style.minHeight).toBe("");

    // Deletion needs the collapse to read the true height; the card keeps its height across that layout.
    layout.scrollHeight = 120;
    setValue("Short text");
    expect(reads.at(-1)).toMatchObject({ height: "auto", minHeight: "320px" });
    expect(textarea.style.height).toBe("120px");
    expect(card.style.minHeight).toBe("");
  });

  it("shrinks on an equal-length replacement that reflows to fewer lines (#42536 review)", () => {
    // Wide CJK glyphs wrap to more lines than the same number of narrow Latin glyphs.
    layout.scrollHeight = 72;
    setValue("中".repeat(85));
    expect(textarea.style.height).toBe("72px");

    layout.scrollHeight = 48;
    setValue("a".repeat(85));
    expect(reads.at(-1)).toMatchObject({ height: "auto", minHeight: "320px" });
    expect(textarea.style.height).toBe("48px");
    expect(card.style.minHeight).toBe("");
  });

  it("does not collapse while an IME composition is open and remeasures when it ends", () => {
    act(() => textarea.dispatchEvent(new CompositionEvent("compositionstart", { bubbles: true })));
    layout.scrollHeight = 240;
    setValue(`${SAMPLE} wo`);

    const duringComposition = reads.at(-1)!;
    expect(duringComposition.height).not.toBe("auto");
    expect(duringComposition.minHeight).toBe("");
    expect(textarea.style.height).toBe("240px");
    expect(card.style.minHeight).toBe("");

    // Ending the composition runs the held measurement, so a reflow after commit can shrink too.
    act(() => textarea.dispatchEvent(new CompositionEvent("compositionend", { bubbles: true, data: "wo" })));
    expect(reads.at(-1)).toMatchObject({ height: "auto", minHeight: "320px" });
    expect(textarea.style.height).toBe("240px");
    expect(card.style.minHeight).toBe("");
  });

  it("keeps the 260px cap while appending past it and preserves the box scroll offset on shrink", () => {
    layout.scrollHeight = 400;
    setValue(`${SAMPLE}\n${"line\n".repeat(30)}`);
    expect(textarea.style.height).toBe("260px");
    expect(card.style.minHeight).toBe("");

    // A replacement shrink collapses the box (resetting its own scroll offset); the effect restores it.
    textarea.scrollTop = 30;
    layout.scrollHeight = 120;
    setValue("Short text");
    expect(textarea.scrollTop).toBe(30);
  });

  it("submits on plain Enter, cancels on Escape, and ignores Enter during composition", () => {
    setValue("Changed text");
    keyDown({ key: "Enter" });
    expect(onSubmit).toHaveBeenCalledWith("Changed text");

    keyDown({ key: "Escape" });
    expect(onCancel).toHaveBeenCalledTimes(1);

    onSubmit.mockClear();
    act(() => textarea.dispatchEvent(new CompositionEvent("compositionstart", { bubbles: true })));
    keyDown({ key: "Enter", isComposing: true });
    expect(onSubmit).not.toHaveBeenCalled();
  });
});
