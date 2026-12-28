// How things on the page move when their values change (#2757, #3434): a number that changed counts to its new value,
// a chart's marks go to their new place, a new row fades in, a bar's fill moves. Nothing moves the first time something
// is drawn, and nothing at all with reduced motion; at rest what is shown is exactly the value. Every duration here is
// the one place it is set (the CSS that goes with one names it).
import { useLayoutEffect, useRef, useState, type RefObject } from "react";
import { EASE } from "./atoms";
import { prefersReducedMotion } from "./stream/motion";

/** How long a number takes to count to its new value, and a chart's marks to move. */
export const TWEEN_MS = 600;
/** How long a row takes to come in or go (and a text that changed to fade in). */
export const ENTER_MS = 140;
/** A fill, a highlight or a color going to its new place or value (a workflow's progress bar, its current phase, a
 *  status chip turning green). */
export const MOVE_MS = 160;
/** The quicker settle/entrance duration the starting card and the shell's drag reorder use. */
export const SETTLE_MS = 130;
/** A chart's hover read-out (its card, crosshair and dots) gliding to the label under the pointer: short, so it keeps up. */
export const GLIDE_MS = 90;
/** The running bar's token count easing up to the new one (cindy's useAnimatedNumber). */
export const COUNT_MS = 400;
/** The running bar after its turn: how long it stays as it was, then how long it fades out. */
export const LINGER_MS = 1000;
export const FADE_OUT_MS = 400;
/** The bar under a turn's last reply (#5314, cindy's MessageActionBar): how long it stays after the pointer leaves (a
 *  quick way back in keeps it steady), then how long it takes to fade out. */
export const REPLY_BAR_LINGER_MS = 250;
export const REPLY_BAR_FADE_MS = 250;

/** `cubic-bezier(x1, y1, x2, y2)` as a function of the progress (0…1), so JS moves with the same curve as CSS. */
export function bezier(css: string): (p: number) => number {
  const m = /cubic-bezier\(([^)]*)\)/.exec(css);
  const [x1, y1, x2, y2] = m ? m[1].split(",").map(Number) : [0, 0, 1, 1];
  const cx = 3 * x1, bx = 3 * (x2 - x1) - cx, ax = 1 - cx - bx;
  const cy = 3 * y1, by = 3 * (y2 - y1) - cy, ay = 1 - cy - by;
  const x = (t: number) => ((ax * t + bx) * t + cx) * t;
  const dx = (t: number) => (3 * ax * t + 2 * bx) * t + cx;
  return (p) => {
    if (p <= 0) return 0;
    if (p >= 1) return 1;
    let t = p;
    for (let i = 0; i < 8; i++) {
      const e = x(t) - p;
      if (Math.abs(e) < 1e-6) break;
      const d = dx(t);
      if (Math.abs(d) < 1e-6) break;
      t -= e / d;
    }
    if (!(t >= 0 && t <= 1) || Math.abs(x(t) - p) > 1e-4) {
      // Newton wandered off: bisect
      let lo = 0, hi = 1;
      t = p;
      for (let i = 0; i < 30 && Math.abs(x(t) - p) > 1e-6; i++) {
        if (x(t) < p) lo = t;
        else hi = t;
        t = (lo + hi) / 2;
      }
    }
    return ((ay * t + by) * t + cy) * t;
  };
}

export const ease = bezier(EASE);

/** Whether the system asks for reduced motion now. */
export const reducedMotion = () => prefersReducedMotion();

const same = (a: number[], b: number[]) => a.length === b.length && a.every((v, i) => v === b[i]);

export interface TweenOptions {
  /** How long a move takes (TWEEN_MS). */
  ms?: number;
  /** The curve, progress (0…1) to how far along (the design system's EASE). */
  curve?: (p: number) => number;
  /** Jump instead of moving from what is shown to the new values (the running bar's count going down: a new turn). */
  jump?: (from: number[], to: number[]) => boolean;
}

/**
 * Numbers on their way to `to`: null at rest (draw `to` itself), otherwise the values for this frame (as many as `to`
 * has). They move only when `to` changes with the same `shape` (the same kind of thing with new values); a new shape,
 * the first draw and reduced motion jump. A change while moving goes on from where it is.
 */
export function useTween(to: number[], shape: string, { ms = TWEEN_MS, curve = ease, jump }: TweenOptions = {}): number[] | null {
  // the frame is for one `id` (shape and target): on the render where `to` has just changed it is the old one's frame
  // (possibly another length), so it is not returned until the effect below has started the new move
  const [now, setNow] = useState<{ id: string; v: number[] } | null>(null);
  const last = useRef({ to, shape });
  const shown = useRef(to); // what is on the screen
  const id = `${shape}\n${to.join(",")}`;
  useLayoutEffect(() => {
    const prev = last.current;
    last.current = { to, shape };
    const from = shown.current.length === to.length ? shown.current : prev.to;
    if (prev.shape !== shape || same(prev.to, to) || reducedMotion() || typeof requestAnimationFrame !== "function" || jump?.(from, to)) {
      shown.current = to;
      setNow(null);
      return;
    }
    let start: number | undefined;
    let frame = 0;
    const step = (t: number) => {
      start ??= t;
      const p = Math.min(1, (t - start) / ms);
      if (p >= 1) {
        shown.current = to;
        setNow(null);
        return;
      }
      const e = curve(p);
      const v = from.map((f, i) => f + (to[i] - f) * e);
      shown.current = v;
      setNow({ id, v });
      frame = requestAnimationFrame(step);
    };
    // set before the browser paints: the first frame of the change still shows the old values
    shown.current = from;
    setNow({ id, v: from });
    frame = requestAnimationFrame(step);
    return () => cancelAnimationFrame(frame);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [id]);
  return now && now.id === id && now.v.length === to.length ? now.v : null;
}

// A number in a value: 1,234.5 or 12 or 0.75 (a sign, a currency, a unit and the rest stay as they are)
const NUMBER = /\d{1,3}(?:,\d{3})+(?:\.\d+)?|\d+(?:\.\d+)?/g;

export interface NumberParts {
  /** The text with each number as "#": two values with the same shape count from one to the other. */
  shape: string;
  /** The text around the numbers (one more than the numbers). */
  text: string[];
  nums: number[];
  /** How each number is written: its decimals, grouped by thousands, the digits before the point when it starts with 0. */
  format: { decimals: number; grouped: boolean; pad: number }[];
}

/** The numbers in a value and the text around them. */
export function numberParts(value: string): NumberParts {
  const text: string[] = [];
  const nums: number[] = [];
  const format: NumberParts["format"] = [];
  let at = 0;
  for (const m of value.matchAll(NUMBER)) {
    const s = m[0];
    text.push(value.slice(at, m.index));
    at = m.index + s.length;
    const plain = s.replace(/,/g, "");
    const [int, frac = ""] = plain.split(".");
    nums.push(Number(plain));
    format.push({ decimals: frac.length, grouped: s.includes(","), pad: /^0\d/.test(int) ? int.length : 0 });
  }
  text.push(value.slice(at));
  return { shape: text.join("#"), text, nums, format };
}

/**
 * The value with its numbers at `nums` (a frame of the count), each written with the decimals, grouping and padding of
 * the number at its place in `parts` (the value being counted to), so a frame of "1.5" → "2.25" reads "1.83".
 */
export function formatParts(parts: NumberParts, nums: number[]): string {
  let out = parts.text[0];
  nums.forEach((n, i) => {
    const f = parts.format[i];
    let s = Math.abs(n).toFixed(f.decimals);
    if (f.pad) s = s.padStart(f.pad + (f.decimals ? f.decimals + 1 : 0), "0");
    if (f.grouped) {
      const [int, frac] = s.split(".");
      s = int.replace(/\B(?=(\d{3})+(?!\d))/g, ",") + (frac !== undefined ? `.${frac}` : "");
    }
    out += s + parts.text[i + 1];
  });
  return out;
}

/**
 * A number that changes each time `id` changes after the first draw (and back to 0 once `ms` have passed): the key of
 * something that fades in for a while. 0 at rest, on the first draw and with reduced motion.
 */
export function useFlash(id: string, ms = ENTER_MS): number {
  const [n, setN] = useState(0);
  const last = useRef(id);
  useLayoutEffect(() => {
    if (last.current === id) return;
    last.current = id;
    if (reducedMotion()) {
      setN(0);
      return;
    }
    setN((k) => k + 1);
    const t = setTimeout(() => setN(0), ms + 40);
    return () => clearTimeout(t);
  }, [id, ms]);
  return n;
}

/**
 * Rows held still glide to their new places once let go (the sidebar's Persona chats, `use-held-persona-chats.ts`):
 * while `held`, where each row under `root` (`data-row-key`) is drawn is noted, relative to `root` so a scroll changes
 * nothing; released, each one the new order moved slides from there to its place over MOVE_MS, transforms only. A row
 * that was not there just appears. Nothing moves with reduced motion or without Web Animations.
 * The places are noted when the hold begins; while it lasts, a render notes them again after the next paint, when
 * the page is already laid out. Reading them in the render's own layout effect made every render of the sidebar (a
 * push, a click on a row) lay out the whole page (#36378).
 */
export function useReorderGlide(root: RefObject<HTMLElement | null>, held: boolean): void {
  const before = useRef<Map<string, number> | null>(null);
  // the note waiting for its paint; dropped (set to null) by a release, which reads the places itself
  const pending = useRef<object | null>(null);
  // where each row is drawn, relative to the root's top
  const rowPlaces = (el: HTMLElement) => {
    const rows = [...el.querySelectorAll<HTMLElement>("[data-row-key]")];
    const top = el.getBoundingClientRect().top;
    return { rows, places: new Map(rows.map((row): [string, number] => [row.dataset.rowKey ?? "", row.getBoundingClientRect().top - top])) };
  };
  useLayoutEffect(() => {
    const el = root.current;
    if (el && held && before.current) {
      // one note after the next paint covers every render until then (unmounted by then, root.current is null)
      if (pending.current) return;
      const note = (pending.current = {});
      requestAnimationFrame(() => setTimeout(() => {
        if (pending.current !== note) return;
        pending.current = null;
        if (root.current) before.current = rowPlaces(root.current).places;
      }, 0));
      return;
    }
    pending.current = null;
    if (!el || (!held && !before.current)) return;
    const { rows, places } = rowPlaces(el);
    if (held) {
      before.current = places;
      return;
    }
    const was = before.current!;
    before.current = null;
    if (reducedMotion()) return;
    for (const row of rows) {
      const from = was.get(row.dataset.rowKey ?? "");
      const dy = from === undefined ? 0 : from - (places.get(row.dataset.rowKey ?? "") ?? from);
      if (Math.abs(dy) < 1 || typeof row.animate !== "function") continue;
      row.animate([{ transform: `translateY(${dy}px)` }, { transform: "translateY(0)" }], { duration: MOVE_MS, easing: EASE });
    }
  });
}

/** A thing that just came in or changed: it fades in (opacity only, nothing moves). */
export const fadeInStyle = (ms = ENTER_MS): React.CSSProperties => ({ animation: `fade-in ${ms}ms ${EASE} both` });
