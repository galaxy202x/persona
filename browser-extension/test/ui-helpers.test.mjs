import test from "node:test";
import assert from "node:assert/strict";
import { renderQrSvg } from "../lib/qr-render.js";
import { computeFloatingPosition, resolveAttemptId, selectionPreview } from "../lib/popover-logic.js";

test("renderQrSvg builds crisp SVG path from hub qr.rows and handles empty input", () => {
  assert.equal(renderQrSvg([]), "");
  const svg = renderQrSvg(["10", "01"], { size: 160, label: 'Scan "QR"' });
  assert.match(svg, /viewBox="0 0 6 6"/);
  assert.match(svg, /width="160" height="160"/);
  assert.match(svg, /aria-label="Scan &quot;QR&quot;"/);
  assert.match(svg, /M2 2h1v1h-1zM3 3h1v1h-1z/);

  for (const badSize of [-50, 0, Number.NaN, Number.POSITIVE_INFINITY, Number.NEGATIVE_INFINITY]) {
    const fallback = renderQrSvg(["10", "01"], { size: badSize });
    assert.match(fallback, /width="184" height="184"/, `bad size ${badSize} must fall back to 184`);
  }
});

test("computeFloatingPosition clamps horizontally and flips above selection near bottom edge", () => {
  const below = computeFloatingPosition({
    rect: { left: 200, top: 100, bottom: 120, width: 80 },
    panelWidth: 344,
    panelHeight: 260,
    viewportWidth: 1000,
    viewportHeight: 800,
  });
  assert.deepEqual(below, { left: 68, top: 128 });

  const flipped = computeFloatingPosition({
    rect: { left: 950, top: 700, bottom: 720, width: 40 },
    panelWidth: 344,
    panelHeight: 260,
    viewportWidth: 1000,
    viewportHeight: 800,
  });
  assert.equal(flipped.left, 1000 - 344 - 12);
  assert.equal(flipped.top, 700 - 260 - 8);

  // Selection scrolled above the top edge of the viewport must still clamp top >= margin.
  const aboveViewport = computeFloatingPosition({
    rect: { left: 100, top: -60, bottom: -40, width: 80 },
    panelWidth: 344,
    panelHeight: 260,
    viewportWidth: 1000,
    viewportHeight: 800,
  });
  assert.equal(aboveViewport.top, 12);
  assert.equal(aboveViewport.left, 12);
});

test("resolveAttemptId reuses op ID only on uncertain retryable failures", () => {
  let seq = 0;
  const makeId = () => `bext-${++seq}`;
  assert.equal(resolveAttemptId({ currentId: "bext-old", preserveOpId: true, makeId }), "bext-old");
  assert.equal(resolveAttemptId({ currentId: "bext-old", preserveOpId: false, makeId }), "bext-1");
  assert.equal(resolveAttemptId({ currentId: "", preserveOpId: true, makeId }), "bext-2");
});

test("selectionPreview normalizes whitespace and truncates cleanly", () => {
  assert.equal(selectionPreview("  hello\n\tworld  "), "hello world");
  assert.equal(selectionPreview("abcdef", 4), "abcd…");
  assert.equal(selectionPreview("abcdef", 0), "");
  assert.equal(selectionPreview("abcdef", -1), "abcdef");
  assert.equal(selectionPreview("abc", Number.NaN), "abc");
  assert.equal(selectionPreview("a".repeat(300), Number.POSITIVE_INFINITY).length, 241);
});
