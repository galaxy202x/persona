// The running bar's breath, which loads with the bar after the first screen (motion.ts has the rest).
import { useEffect, useRef, useState } from "react";
import { reducedMotion } from "./motion";

/**
 * One breath (`.status-breath` in ui/stream/stream.css, 1.5 s) each time `value` moves while `on`: the next cycle replays the
 * one-shot animation. A change during a breath queues one more, so steady output breathes continuously and silence (a
 * long think, a tool) stays still.
 */
export function useBreath(value: number | undefined, on: boolean): { cycle: number; ended: () => void } {
  const [cycle, setCycle] = useState(0);
  const playing = useRef(false);
  const pending = useRef(false);
  const seen = useRef(value);
  useEffect(() => {
    if (!on) {
      playing.current = pending.current = false;
      seen.current = value;
      return;
    }
    if (value === seen.current) return;
    seen.current = value;
    if (value === undefined || reducedMotion()) return; // reduced: the animation never ends
    if (playing.current) {
      pending.current = true;
      return;
    }
    playing.current = true;
    setCycle((n) => n + 1);
  }, [value, on]);
  const ended = () => {
    playing.current = false;
    if (!pending.current) return;
    pending.current = false;
    playing.current = true;
    setCycle((n) => n + 1);
  };
  return { cycle, ended };
}
