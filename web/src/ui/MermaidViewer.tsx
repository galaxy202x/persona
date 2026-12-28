import { useLayoutEffect, useRef } from "react";
import { createPortal } from "react-dom";
import { t } from "../i18n";
import { useCloseOnBack } from "../lib/back-close";
import { listenZoomGestures, type At } from "../lib/zoom-gestures";
import { IconButton } from "./atoms";
import { NARROW, useMedia } from "./media-query";
import { useEscapeClose, useModalFocus } from "./overlay";

type Point = { x: number; y: number };
type View = Point & { zoom: number };
type Gesture = { center: Point; distance: number };

function gesture(points: Map<number, Point>): Gesture | undefined {
  const [a, b] = points.values();
  if (!a) return;
  if (!b) return { center: a, distance: 0 };
  return {
    center: { x: (a.x + b.x) / 2, y: (a.y + b.y) / 2 },
    distance: Math.hypot(a.x - b.x, a.y - b.y),
  };
}

function clamp(value: number, min: number, max: number): number {
  return Math.min(max, Math.max(min, value));
}

const STEP = 1.25;
/** Room kept around the drawing. */
const INSET = 16;
/** Mermaid's text is 16 px. Shown whole, a drawing opens with at least 12; below that as wide as the window, where that
 *  makes it clearly bigger. */
const READABLE = 0.75;
const BIGGER = 1.3;
const KEY_PAN: Readonly<Record<string, Point>> = {
  ArrowLeft: { x: 48, y: 0 },
  ArrowRight: { x: -48, y: 0 },
  ArrowUp: { x: 0, y: 48 },
  ArrowDown: { x: 0, y: -48 },
};

export function MermaidViewer({ svg, onClose }: { svg: string; onClose: () => void }) {
  const dialog = useRef<HTMLDivElement>(null);
  const stage = useRef<HTMLDivElement>(null);
  const drawing = useRef<HTMLDivElement>(null);
  const controls = useRef<{ fit: () => void; zoom: (factor: number) => void } | null>(null);
  useModalFocus(dialog);
  useCloseOnBack(true, onClose, useMedia(NARROW));
  useEscapeClose(true, onClose);

  useLayoutEffect(() => {
    const area = stage.current!;
    const layer = drawing.current!;
    const graphic = layer.querySelector("svg");
    if (!graphic) return;
    const box = graphic.viewBox?.baseVal;
    const width = box?.width || graphic.getBoundingClientRect().width || 1;
    const height = box?.height || graphic.getBoundingClientRect().height || 1;
    const points = new Map<number, Point>();
    let viewport = { x: 0, y: 0 };
    let fitZoom = 1;
    let view: View = { x: 0, y: 0, zoom: 1 };
    // Mermaid may put an intrinsic max-width directly on the SVG. Size the SVG via its wrapper instead.
    layer.style.width = `${width}px`;
    layer.style.height = `${height}px`;
    // Reduce Motion gives every element a 1 ms transition, which would draw each step a frame late.
    layer.style.transition = "none";

    function setView({ x, y, zoom }: View) {
      view = { x, y, zoom };
      layer.style.transform = `translate(-50%, -50%) translate(${view.x}px, ${view.y}px) scale(${zoom})`;
    }

    /** How far past the window's edges each side of the drawing reaches, its margin included; below 0 it fits. */
    function overflow(): Point {
      return { x: (width * view.zoom - viewport.x) / 2 + INSET, y: (height * view.zoom - viewport.y) / 2 + INSET };
    }

    /** Room the center may move each way: the overflow past an edge, or the free space when the axis fits. */
    function limits(): Point {
      const over = overflow();
      return { x: Math.abs(over.x), y: Math.abs(over.y) };
    }

    function panBy({ x, y }: Point) {
      const { x: maxX, y: maxY } = limits();
      // Zoom can leave the drawing off-center. Let pan move it back without snapping or going farther out.
      setView({
        x: clamp(view.x + x, Math.min(view.x, -maxX), Math.max(view.x, maxX)),
        y: clamp(view.y + y, Math.min(view.y, -maxY), Math.max(view.y, maxY)),
        zoom: view.zoom,
      });
    }

    function fit() {
      setView({ x: 0, y: 0, zoom: fitZoom });
    }

    /** The drawing never leaves the window: longer than it, it covers it; shorter, it stays inside. */
    function hold() {
      const { x: maxX, y: maxY } = limits();
      setView({ x: clamp(view.x, -maxX, maxX), y: clamp(view.y, -maxY, maxY), zoom: view.zoom });
    }

    /** The whole drawing while its text can be read; else as wide as the window (at most its own size), from its top. */
    function openAt(widthZoom: number) {
      fit();
      const zoom = Math.min(1, widthZoom);
      if (fitZoom >= READABLE || zoom < fitZoom * BIGGER) return;
      setView({ x: 0, y: 0, zoom });
      setView({ x: 0, y: Math.max(0, overflow().y), zoom });
    }

    function resize() {
      const x = area.clientWidth;
      const y = area.clientHeight;
      if (!x || !y || (x === viewport.x && y === viewport.y)) return;
      const firstLayout = viewport.x === 0;
      viewport = { x, y };
      const widthZoom = Math.max(1, viewport.x - 2 * INSET) / width;
      fitZoom = Math.min(widthZoom, Math.max(1, viewport.y - 2 * INSET) / height);
      if (firstLayout) {
        openAt(widthZoom);
        return;
      }
      hold(); // the established view, without a gap that the new size would leave
    }

    function zoomFrom(from: Point, to: Point, factor: number) {
      // At least four times its own size, which a very tall drawing opens at: that can be past 16 times its fit.
      const zoom = clamp(view.zoom * factor, fitZoom / 4, Math.max(fitZoom * 16, 4));
      if (zoom === view.zoom) {
        if (from.x !== to.x || from.y !== to.y) panBy({ x: to.x - from.x, y: to.y - from.y });
        return;
      }
      const ratio = zoom / view.zoom;
      // Keep the drawing point under the gesture even on an axis that still fits the viewport.
      setView({ x: to.x - (from.x - view.x) * ratio, y: to.y - (from.y - view.y) * ratio, zoom });
    }

    /** A trackpad's, a wheel's or a button's zoom. */
    function zoomAt(point: Point, factor: number) {
      zoomFrom(point, point, factor);
      hold();
    }

    function local(e: At): Point {
      const bounds = area.getBoundingClientRect();
      return { x: e.clientX - bounds.left - bounds.width / 2, y: e.clientY - bounds.top - bounds.height / 2 };
    }

    function down(e: PointerEvent) {
      if (e.button !== 0 || points.size >= 2) return;
      e.preventDefault();
      area.setPointerCapture(e.pointerId);
      points.set(e.pointerId, local(e));
    }

    function move(e: PointerEvent) {
      if (!points.has(e.pointerId)) return;
      const before = gesture(points)!;
      points.set(e.pointerId, local(e));
      const after = gesture(points)!;
      const factor = before.distance > 0 && after.distance > 0 ? after.distance / before.distance : 1;
      zoomFrom(before.center, after.center, factor);
    }

    function end(e: PointerEvent) {
      points.delete(e.pointerId);
    }

    function key(e: KeyboardEvent) {
      if (e.metaKey || e.ctrlKey || e.altKey || !Object.hasOwn(KEY_PAN, e.key)) return;
      const delta = KEY_PAN[e.key];
      e.preventDefault();
      panBy(delta);
    }

    const center = { x: 0, y: 0 };
    controls.current = { fit, zoom: (factor) => zoomAt(center, factor) };
    resize();
    const observer = typeof ResizeObserver === "undefined" ? null : new ResizeObserver(resize);
    observer?.observe(area);
    const stopGestures = listenZoomGestures(area, {
      pan: (x, y) => panBy({ x, y }),
      zoom: (factor, at) => zoomAt(local(at), factor),
    });
    area.addEventListener("pointerdown", down);
    area.addEventListener("pointermove", move);
    area.addEventListener("pointerup", end);
    area.addEventListener("pointercancel", end);
    area.addEventListener("lostpointercapture", end);
    const modal = dialog.current!;
    modal.addEventListener("keydown", key);
    return () => {
      observer?.disconnect();
      controls.current = null;
      stopGestures();
      area.removeEventListener("pointerdown", down);
      area.removeEventListener("pointermove", move);
      area.removeEventListener("pointerup", end);
      area.removeEventListener("pointercancel", end);
      area.removeEventListener("lostpointercapture", end);
      modal.removeEventListener("keydown", key);
    };
  }, [svg]);

  // A fixed overlay is outside the chat scroll container. Over its bar too, the page neither scrolls nor zooms.
  useLayoutEffect(() => listenZoomGestures(dialog.current!, { pan: () => {}, zoom: () => {} }), []);

  return createPortal(
    <div
      ref={dialog}
      role="dialog"
      aria-modal="true"
      aria-label={t("ui-mermaid.diagram")}
      tabIndex={-1}
      className="fixed inset-0 z-50 flex bg-black/55 p-2 outline-none sm:p-6"
      onClick={(e) => {
        e.stopPropagation();
        if (e.target === e.currentTarget) onClose();
      }}
    >
      <div className="relative flex min-w-0 flex-1 flex-col overflow-hidden rounded-[12px] border border-line bg-page shadow-lg">
        <div className="absolute top-3 right-3 z-10 flex shrink-0 items-center gap-0.5 rounded-control border border-line bg-surface/90 p-1 shadow-overlay backdrop-blur-md">
          <IconButton icon="minus" label={t("ui-mermaid.zoom_out")} size={36} onClick={() => controls.current?.zoom(1 / STEP)} />
          <IconButton icon="plus" label={t("ui-mermaid.zoom_in")} size={36} onClick={() => controls.current?.zoom(STEP)} />
          <IconButton icon="external" label={t("ui-mermaid.fit")} size={36} onClick={() => controls.current?.fit()} />
          <div className="mx-0.5 h-4 w-px bg-line" aria-hidden="true" />
          <IconButton icon="x" label={t("ui-atoms.close")} size={36} onClick={onClose} />
        </div>
        <div
          ref={stage}
          data-mermaid-stage=""
          style={{
            backgroundImage: "radial-gradient(circle, color-mix(in srgb, var(--ink-3) 22%, transparent) 1px, transparent 1px)",
            backgroundSize: "20px 20px",
          }}
          className="relative min-h-0 flex-1 touch-none cursor-grab overflow-hidden overscroll-none select-none active:cursor-grabbing"
        >
          <div
            ref={drawing}
            className="pointer-events-none absolute top-1/2 left-1/2 [&>svg]:block [&>svg]:h-full [&>svg]:w-full [&>svg]:max-h-none [&>svg]:max-w-none!"
            dangerouslySetInnerHTML={{ __html: svg }}
          />
        </div>
      </div>
    </div>,
    document.body,
  );
}
