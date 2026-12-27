export interface SessionTitleReserve {
  action: number;
  gap: number;
  minTouch: number;
  minSpace: number;
  width: number;
  horizontalPadding: number;
  pinnedCount: number;
  hasScreenAction: boolean;
  swarm: boolean;
}

export function compactSessionTitlePadding(reserve: SessionTitleReserve): { left: number; right: number } {
  const { action, gap, minTouch, minSpace, width, horizontalPadding, pinnedCount, hasScreenAction, swarm } = reserve;
  const shortcutSize = Math.max(action, minTouch);
  const shortcutGap = Math.max(gap, minSpace);
  const left = action + gap;
  const right = pinnedCount * (shortcutSize + shortcutGap) + (hasScreenAction ? action + gap : 0) +
    action + gap + (swarm ? 56 + gap : 0);
  const innerWidth = Math.max(0, width - horizontalPadding * 2);
  const symmetric = Math.max(left, right);
  if (innerWidth > 0 && innerWidth - symmetric * 2 >= 132) return { left: symmetric, right: symmetric };
  return { left, right };
}

export function agentActionBottom(
  keyboardHeightPx: number,
  safeBottomPx: number,
  windowHeightPx: number,
  fullHeightPhone: boolean,
  px2vp: (pixels: number) => number,
  gap: number
): number {
  if (!fullHeightPhone) return 12;
  if (keyboardHeightPx > 0) return 16;
  try {
    const bottom = safeBottomPx > 0 ? px2vp(windowHeightPx - safeBottomPx) : 0;
    return Math.max(34, bottom) + gap;
  } catch (_) {
    return 34 + gap;
  }
}

export function agentMachineSymbolScale(icon: string, size: (regular: number, largest: number) => number): number {
  if (icon !== 'laptop') return 1;
  return size(0.97, 0.97 * 28 / 22) / size(1, 1.35);
}

export function agentMachineCardHeight(icon: string, size: (regular: number, largest: number) => number): number {
  return size(icon === 'desktop' ? 99 : 96.67, icon === 'desktop' ? 120.67 : 117.67);
}
