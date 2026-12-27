// The chat column's width as the first screen needs it. The heights that are kept for it load with the rows (height-cache.ts).

/** Width buckets are 64 CSS px wide: a column that crosses one can reflow, while subpixel and small window changes
 *  inside a bucket reuse the measured height. A zero/unknown width is bucket 0 (the estimate only). */
export function widthBucket(width: number): number {
  if (!Number.isFinite(width) || width <= 0) return 0;
  return Math.max(1, Math.round(width / 64));
}
