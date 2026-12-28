// How an extension view's list brings an entry in and takes one out (usePresence, presenceStyle). Only
// views/extensions/ViewBody.tsx draws with them, so they load with it; ui/motion.ts keeps the timings and the motion the
// first screen uses.
import { useEffect, useLayoutEffect, useRef, useState } from "react";
import { EASE } from "./atoms";
import { ENTER_MS, reducedMotion } from "./motion";

/** One thing in a list, by its key; `draw` draws it with the style that brings it in or takes it out. */
export interface Present {
  key: string;
  draw: (style?: React.CSSProperties) => React.ReactNode;
}

export type Phase = "in" | "out" | "rest";

/**
 * The list as it should be drawn: what has just come into it (by key, after the first draw) marked "in" for `ms`, what
 * has just gone from it kept in its old place marked "out" for `ms` so it can fade out. With reduced motion nothing is
 * marked or kept.
 */
export function usePresence(list: Present[], ms = ENTER_MS): { entry: Present; phase: Phase }[] {
  const [moving, setMoving] = useState<Map<string, { phase: "in" | "out"; entry: Present; at: number }>>(() => new Map());
  const prev = useRef<Present[] | null>(null);
  const timers = useRef(new Set<ReturnType<typeof setTimeout>>());
  const keys = list.map((e) => e.key).join("\n");
  useLayoutEffect(() => {
    const before = prev.current;
    prev.current = list;
    if (!before || reducedMotion()) return;
    const was = new Set(before.map((e) => e.key));
    const now = new Set(list.map((e) => e.key));
    const changed = new Map<string, { phase: "in" | "out"; entry: Present; at: number }>();
    list.forEach((e, at) => !was.has(e.key) && changed.set(e.key, { phase: "in", entry: e, at }));
    before.forEach((e, at) => !now.has(e.key) && changed.set(e.key, { phase: "out", entry: e, at }));
    if (!changed.size) return;
    setMoving((m) => {
      const next = new Map([...m].filter(([k, v]) => !changed.has(k) && (v.phase === "in" ? now.has(k) : !now.has(k))));
      changed.forEach((v, k) => next.set(k, v));
      return next;
    });
    const t = setTimeout(() => {
      timers.current.delete(t);
      setMoving((m) => {
        const next = new Map(m);
        changed.forEach((v, k) => next.get(k) === v && next.delete(k));
        return next;
      });
    }, ms + 40);
    timers.current.add(t);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [keys]);
  // a key that stays is drawn as it is now
  useLayoutEffect(() => {
    prev.current = list;
  });
  useEffect(() => {
    const ts = timers.current;
    return () => ts.forEach(clearTimeout);
  }, []);
  const out: { entry: Present; phase: Phase }[] = list.map((entry) => ({ entry, phase: moving.get(entry.key)?.phase === "in" ? "in" : "rest" }));
  if (!moving.size) return out;
  const here = new Set(list.map((e) => e.key));
  const gone = [...moving.values()].filter((v) => v.phase === "out" && !here.has(v.entry.key)).sort((a, b) => a.at - b.at);
  for (const g of gone) out.splice(Math.min(g.at, out.length), 0, { entry: g.entry, phase: "out" });
  return out;
}

/** The style that brings a thing in or takes it out (nothing at rest). */
export function presenceStyle(phase: Phase): React.CSSProperties | undefined {
  if (phase === "in") return { animation: `fade-up ${ENTER_MS}ms ${EASE} both` };
  if (phase === "out") return { animation: `fade-up ${ENTER_MS}ms ${EASE} reverse both`, pointerEvents: "none" };
  return undefined;
}
