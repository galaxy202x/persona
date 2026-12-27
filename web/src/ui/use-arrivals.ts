// Rows that fade in as they join a list: a workflow's agents, whose card loads after the first screen (motion.ts has the rest).
import { useEffect, useLayoutEffect, useRef, useState } from "react";
import { ENTER_MS, reducedMotion } from "./motion";

/**
 * The keys that joined `keys` since the last draw, each for `ms` (the rows that fade in): none on the first draw, none
 * with reduced motion. Keys that leave are simply gone (nothing slides or is kept in their place).
 */
export function useArrivals(keys: string[], ms = ENTER_MS): ReadonlySet<string> {
  const [fresh, setFresh] = useState<ReadonlySet<string>>(NONE);
  const prev = useRef<Set<string> | null>(null);
  const timers = useRef(new Set<ReturnType<typeof setTimeout>>());
  const joined = keys.join("\n");
  useLayoutEffect(() => {
    const before = prev.current;
    const now = new Set(keys);
    prev.current = now;
    if (!before || reducedMotion()) return;
    const came = keys.filter((k) => !before.has(k));
    if (!came.length) return;
    setFresh((f) => new Set([...[...f].filter((k) => now.has(k)), ...came]));
    const t = setTimeout(() => {
      timers.current.delete(t);
      setFresh((f) => {
        const next = new Set(f);
        came.forEach((k) => next.delete(k));
        return next.size ? next : NONE;
      });
    }, ms + 40);
    timers.current.add(t);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [joined]);
  useEffect(() => {
    const ts = timers.current;
    return () => ts.forEach(clearTimeout);
  }, []);
  return fresh;
}

const NONE: ReadonlySet<string> = new Set();
