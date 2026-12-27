// Rows that keep their order while the pointer is on them: for the lists of the Agents page, which loads after the first screen.
import { useMemo, useRef } from "react";

/** `items` in the order they had when `frozen` began: the ones still there keep their relative places, a new one comes
 *  first (it is the newest), a gone one is gone. Not frozen it is `items` and remembers their order. */
export function useHeldOrder<T>(items: readonly T[], id: (item: T) => string, frozen: boolean): readonly T[] {
  const order = useRef<ReadonlyMap<string, number>>(new Map());
  if (!frozen) order.current = new Map(items.map((item, i) => [id(item), i]));
  // `id` is a stable function of the caller's list: the memo follows the items and the hold
  // eslint-disable-next-line react-hooks/exhaustive-deps
  return useMemo(() => {
    if (!frozen) return items;
    const held = order.current;
    return items.map((item, i) => ({ item, at: held.get(id(item)) ?? -1, i })).sort((a, b) => a.at - b.at || a.i - b.i).map((x) => x.item);
  }, [items, frozen]);
}
