// Streamed text at a steady pace: for Markdown, which loads after the first screen.
import { useEffect, useRef, useState } from "react";
import { PACE_MS, createTextThrottle, type TextThrottle } from "./throttle";

export const THROTTLE_BASE_MS = PACE_MS.front;

/** `value`, rendered at most once per interval while `enabled`; the latest value at once when it isn't. */
export function useThrottledText(value: string, enabled: boolean): string {
  const [shown, setShown] = useState(value);
  const throttle = useRef<TextThrottle | null>(null);
  throttle.current ??= createTextThrottle(setShown);
  // nothing emitted in this stream yet: `shown` may be the last stream's (a text that isn't streaming costs no state)
  const fresh = useRef(true);
  useEffect(() => {
    if (enabled) throttle.current!.push(value);
    else throttle.current!.cancel();
    fresh.current = !enabled;
  }, [value, enabled]);
  useEffect(() => () => throttle.current?.cancel(), []);
  return enabled && !fresh.current ? shown : value;
}
