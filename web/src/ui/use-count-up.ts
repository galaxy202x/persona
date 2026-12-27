// The running bar's count, which loads with the bar after the first screen (motion.ts has the rest).
import { COUNT_MS, useTween } from "./motion";

/** The running bar's curve: fast, then settling (1 − (1 − p)³). */
export const easeOutCubic = (p: number) => 1 - (1 - p) ** 3;

const goesDown = (from: number[], to: number[]) => to[0] < from[0];

/** One number easing up to `target` over `ms` (the running bar's tokens, cindy's useAnimatedNumber): a drop (a new
 *  turn) snaps, and so does everything with reduced motion. */
export function useCountUp(target: number, ms = COUNT_MS): number {
  return useTween([target], "count", { ms, curve: easeOutCubic, jump: goesDown })?.[0] ?? target;
}
