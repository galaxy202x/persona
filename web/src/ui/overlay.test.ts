import { describe, expect, it, vi } from "vitest";
import { placeMenu, placePickerCard, placeSubmenu, trapTab } from "./overlay";

describe("Tab inside a dialog", () => {
  it("wraps from the last control to the first and back", () => {
    expect(trapTab(3, 2, false)).toBe(0);
    expect(trapTab(3, 0, true)).toBe(2);
  });
  it("leaves the browser's order alone between two controls", () => {
    expect(trapTab(3, 0, false)).toBeNull();
    expect(trapTab(3, 1, true)).toBeNull();
  });
  it("brings a focus that is on the dialog itself (or got out) to its first or last control", () => {
    expect(trapTab(3, -1, false)).toBe(0);
    expect(trapTab(3, -1, true)).toBe(2);
  });
  it("keeps it on the dialog when there is nothing to land on", () => {
    expect(trapTab(0, -1, false)).toBe(-1);
  });
  // Chrome lets the keyboard focus a scrolling body with no control inside (the shortcut help's list): Tab went from it
  // back to the first control, so the footer's button after it was never reached going forward
  it("goes on in the browser's order from something inside that is no control, wrapping only past either end", () => {
    // Close, the body, Edit in Settings: the body sits before control 1
    expect(trapTab(2, -1, false, 1)).toBeNull(); // on to Edit in Settings
    expect(trapTab(2, -1, true, 1)).toBeNull(); // back to Close
    // a body after every control: Tab wraps to the first, Shift+Tab goes back as usual
    expect(trapTab(2, -1, false, 2)).toBe(0);
    expect(trapTab(2, -1, true, 2)).toBeNull();
    // one before every control: Shift+Tab wraps to the last
    expect(trapTab(2, -1, true, 0)).toBe(1);
  });
});

const wide = { width: 208, align: "left" as const, side: "bottom" as const, screenW: 1280, screenH: 800 };

describe("menu placement", () => {
  it("opens under the anchor on a wide screen, as before", () => {
    expect(placeMenu({ left: 100, right: 130, top: 50, bottom: 80 }, 200, wide)).toEqual({ left: 100, top: 86, width: 208 });
  });
  it("flips above when there is no room below, and never above the window's top", () => {
    expect(placeMenu({ left: 100, right: 130, top: 700, bottom: 730 }, 200, wide).top).toBe(494);
    expect(placeMenu({ left: 100, right: 130, top: 140, bottom: 160 }, 290, { ...wide, screenH: 300 }).top).toBe(8);
  });
  it("pins a menu the window can hold whole to the roomier side when neither side fits it, scrolling instead of covering its anchor (#40294)", () => {
    const beside = { ...wide, beside: true };
    // a 700px menu from a button low in an 800px window (586px above, 156 below): held above the button, scrolled
    expect(placeMenu({ left: 100, right: 130, top: 600, bottom: 630 }, 700, beside)).toEqual({ left: 100, top: 8, width: 208, maxHeight: 586 });
    // a right-click menu of 500px at y = 450 in a 1280 × 820 window: 442px above, 362 below, pinned above
    expect(placeMenu({ left: 300, right: 300, top: 450, bottom: 450 }, 500, { ...beside, screenH: 820, gap: 0 })).toEqual({ left: 300, top: 8, width: 208, maxHeight: 442 });
    // the session's ⋯ (about 610px) from the middle of a 1440 × 900 window: the 430px below wins, directly under it
    expect(placeMenu({ left: 700, right: 726, top: 430, bottom: 456 }, 610, { ...beside, screenW: 1440, screenH: 900 })).toEqual({ left: 700, top: 462, width: 208, maxHeight: 430 });
  });
  it("keeps a long menu under a trigger near the top at the room below it, never jumping to the top edge (#40294)", () => {
    const beside = { ...wide, beside: true, screenH: 900 };
    // the reported video geometry: trigger 70–100, a natural 820px menu in a 900px window (below 786, above 56)
    expect(placeMenu({ left: 100, right: 130, top: 70, bottom: 100 }, 820, beside)).toEqual({ left: 100, top: 106, width: 208, maxHeight: 786 });
  });
  it("keeps a long menu above a trigger near the bottom when above is the roomier side (#40294)", () => {
    const beside = { ...wide, beside: true, screenH: 900 };
    // 686px above, 156 below: the menu is shorter than the whole band (884px) but fits neither side whole
    const at = placeMenu({ left: 100, right: 130, top: 700, bottom: 730 }, 820, beside);
    expect(at.top).toBe(8);
    expect(at.maxHeight).toBe(686);
    expect(at.top! + at.maxHeight!).toBeLessThanOrEqual(700 - 6); // leaves the gap and never covers the trigger
  });
  it("honours an optional caller maxHeight, bounded by the room on the chosen side (#40294)", () => {
    const beside = { ...wide, beside: true, screenH: 900, maxHeight: 360 };
    // plenty of room below: compact 360px cap directly under the trigger
    expect(placeMenu({ left: 100, right: 130, top: 70, bottom: 100 }, 820, beside)).toEqual({ left: 100, top: 106, width: 208, maxHeight: 360 });
    // the below room is smaller than 360: the cap is the room itself (306px), still pinned below the anchor
    const tight = placeMenu({ left: 100, right: 130, top: 280, bottom: 310 }, 820, { ...beside, screenH: 600 });
    expect(tight).toEqual({ left: 100, top: 316, width: 208, maxHeight: 276 });
    // with side: "top" and a cap smaller than the room above, it hugs the trigger instead of hanging at `lo`
    const up = placeMenu({ left: 100, right: 130, top: 700, bottom: 730 }, 820, { ...beside, side: "top" });
    expect(up).toEqual({ left: 100, top: 334, width: 208, maxHeight: 360 });
  });
  it("opens a menu taller than the window on the roomier side of its button, as tall as that room, not over it", () => {
    const beside = { ...wide, beside: true };
    // the session header's ⋯ in a short window: under it, scrolling inside
    expect(placeMenu({ left: 470, right: 496, top: 14, bottom: 40 }, 610, { ...beside, screenH: 560 })).toEqual({ left: 470, top: 46, width: 208, maxHeight: 506 });
    // a button low on the page: above it, from the window's top margin
    expect(placeMenu({ left: 100, right: 130, top: 400, bottom: 430 }, 700, { ...beside, screenH: 600 })).toEqual({ left: 100, top: 8, width: 208, maxHeight: 386 });
    // with little room on both sides it opens over the button, as tall as the window allows
    expect(placeMenu({ left: 100, right: 130, top: 150, bottom: 170 }, 330, { ...beside, screenH: 320 })).toEqual({ left: 100, top: 8, width: 208 });
    // a card that does not scroll (the turn's cost, an info tip), or a menu on a phone, is placed as before: over the button
    expect(placeMenu({ left: 470, right: 496, top: 14, bottom: 40 }, 610, { ...wide, screenH: 560 })).toEqual({ left: 470, top: 8, width: 208 });
  });
  it("keeps to the screen's width and the right edge for a right-aligned one", () => {
    expect(placeMenu({ left: 300, right: 380, top: 0, bottom: 30 }, 100, { ...wide, align: "right", screenW: 390 })).toMatchObject({ left: 172, width: 208 });
    expect(placeMenu({ left: 0, right: 30, top: 0, bottom: 30 }, 100, { ...wide, screenW: 200 }).width).toBe(184);
  });
  it("on a phone keeps above the keyboard: inside the visible viewport, capped to its height", () => {
    // the keyboard leaves the top 400px; the anchor is near its bottom
    const p = placeMenu({ left: 10, right: 40, top: 360, bottom: 390 }, 300, { ...wide, screenW: 390, screenH: 844, view: { top: 0, height: 400 } });
    expect(p.maxHeight).toBe(384);
    expect(p.top).toBe(54); // above the anchor: 360 - 300 - 6
    const tall = placeMenu({ left: 10, right: 40, top: 200, bottom: 230 }, 600, { ...wide, screenW: 390, screenH: 844, view: { top: 0, height: 400 } });
    expect(tall.top).toBe(8);
    expect(tall.top + Math.min(600, tall.maxHeight!)).toBeLessThanOrEqual(392);
  });
  it("follows the visible viewport when iOS scrolled it down (offsetTop)", () => {
    const p = placeMenu({ left: 10, right: 40, top: 310, bottom: 340 }, 100, { ...wide, screenW: 390, screenH: 844, view: { top: 300, height: 380 } });
    expect(p.top).toBe(346);
    const up = placeMenu({ left: 10, right: 40, top: 600, bottom: 630 }, 100, { ...wide, side: "top", screenW: 390, screenH: 844, view: { top: 300, height: 300 } });
    expect(up.top).toBeGreaterThanOrEqual(308);
    expect(up.top + 100).toBeLessThanOrEqual(592);
  });
});

describe("menu at the cursor", () => {
  const point = { left: 300, right: 300, top: 200, bottom: 200 };
  it("opens at the pointer, with no gap", () => {
    expect(placeMenu(point, 160, { ...wide, gap: 0 })).toEqual({ left: 300, top: 200, width: 208 });
  });
  it("flips above the pointer near the bottom and stays inside on the right", () => {
    const low = { left: 1200, right: 1200, top: 700, bottom: 700 };
    expect(placeMenu(low, 160, { ...wide, gap: 0 })).toEqual({ left: 1064, top: 540, width: 208 });
  });
});

describe("submenu placement", () => {
  const row = { left: 100, right: 308, top: 120, bottom: 152 };
  const o = { width: 208, screenW: 1280, screenH: 800 };
  it("opens beside the row, lined up with it and overlapping the parent a little", () => {
    expect(placeSubmenu(row, 120, o)).toEqual({ left: 304, top: 116, width: 208 });
  });
  it("opens on the left when the right has no room", () => {
    const edge = { left: 1000, right: 1208, top: 120, bottom: 152 };
    expect(placeSubmenu(edge, 120, o).left).toBe(796);
  });
  it("slides up to stay on screen and never above the top", () => {
    expect(placeSubmenu({ ...row, top: 700, bottom: 732 }, 200, o).top).toBe(592);
    expect(placeSubmenu({ ...row, top: 0, bottom: 32 }, 200, o).top).toBe(8);
  });
  it("keeps to what the keyboard leaves on a phone", () => {
    const view = { top: 0, height: 400 };
    expect(placeSubmenu({ ...row, top: 300, bottom: 332 }, 300, { ...o, view })).toEqual({ left: 304, top: 92, width: 208, maxHeight: 384 });
  });
});

it("keeps the picker detail within its dialog even on a wide viewport", () => {
  vi.stubGlobal("innerWidth", 1400);
  try {
    const panel = (dialog?: { left: number; right: number }) => ({
      getBoundingClientRect: () => ({ left: 480, top: 10 }),
      offsetHeight: 300,
      offsetWidth: 480,
      closest: () => dialog ? { getBoundingClientRect: () => dialog } : null,
    }) as unknown as HTMLElement;
    const list = { offsetTop: 25, scrollTop: 20 } as HTMLElement;
    const row = { offsetTop: 110 } as HTMLElement;
    const card = { scrollHeight: 150 } as HTMLElement;
    const size = { width: 480, cardWidth: 280, edge: 8 };

    expect(placePickerCard(panel(), list, row, card, size)).toEqual({ side: "right", top: 115, height: 302 });
    expect(placePickerCard(panel({ left: 100, right: 1100 }), list, row, card, size).side).toBe("left");
    expect(placePickerCard(panel({ left: 400, right: 1020 }), list, row, card, size).side).toBe("inside");
  } finally {
    vi.unstubAllGlobals();
  }
});
