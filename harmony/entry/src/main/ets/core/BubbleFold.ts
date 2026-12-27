/**
 * Long user message bubble folding matching iOS `BubbleFold.swift` (#5676).
 * Prevents multi-paragraph pasted prompts/logs from dominating the phone viewport
 * while preserving instant Show More / Show Less expansion.
 */

export interface BubbleFoldSpec {
  readonly limit: number;
  readonly shown: number;
}

export interface BubbleFoldDecision {
  readonly foldable: boolean;
  readonly estimatedLines: number;
  readonly foldedText: string;
}

function sanitizeFontScale(fontScale: number): number {
  return Number.isFinite(fontScale) && fontScale > 0 ? fontScale : 1;
}

export function bubbleFoldSpec(fontScale: number): BubbleFoldSpec {
  const safeScale = sanitizeFontScale(fontScale);
  // Large accessibility scales (>= 1.35x) fold earlier so 10 lines never exceed screen height.
  if (safeScale >= 1.35) {
    return { limit: 9, shown: 5 };
  }
  return { limit: 14, shown: 10 };
}

export function charEmWidth(codePoint: number): number {
  // CJK, Kana, Hangul, full-width punctuation, and emoji occupy ~1 em; Latin/digits ~0.52 em.
  return codePoint >= 0x2e80 ? 1.0 : 0.52;
}

/**
 * Estimates visual line count and builds a clean folded prefix for long user messages.
 */
export function evaluateBubbleFold(text: string, bubbleWidthVp: number, fontScale: number): BubbleFoldDecision {
  const raw = text || '';
  if (raw.length === 0) {
    return { foldable: false, estimatedLines: 1, foldedText: raw };
  }
  const safeScale = sanitizeFontScale(fontScale);
  const spec = bubbleFoldSpec(safeScale);
  const effectiveFontVp = 17 * Math.max(1, Math.min(safeScale, 2.2));
  const safeWidth = Number.isFinite(bubbleWidthVp) && bubbleWidthVp > 0 ? bubbleWidthVp : 260;
  const innerWidth = Math.max(140, safeWidth - 28);
  const emsPerLine = Math.max(8, innerWidth / effectiveFontVp);

  let lines = 1;
  let lineEms = 0;
  let cutIndex = -1;

  for (let i = 0; i < raw.length; ) {
    const codePoint = raw.codePointAt(i) ?? 0;
    const step = codePoint > 0xffff ? 2 : 1;
    if (codePoint === 13) {
      lines++;
      lineEms = 0;
      if (cutIndex < 0 && lines > spec.shown) {
        cutIndex = i;
      }
      i += (i + 1 < raw.length && raw.charCodeAt(i + 1) === 10) ? 2 : 1;
      continue;
    }
    if (codePoint === 10) {
      lines++;
      lineEms = 0;
    } else {
      const w = charEmWidth(codePoint);
      if (lineEms > 0 && lineEms + w > emsPerLine) {
        lines++;
        lineEms = w;
      } else {
        lineEms += w;
      }
    }
    if (cutIndex < 0 && lines > spec.shown) {
      cutIndex = i;
    }
    i += step;
  }

  if (lines <= spec.limit || cutIndex <= 0) {
    return { foldable: false, estimatedLines: lines, foldedText: raw };
  }

  let prefix = '';
  const atCut = cutIndex < raw.length ? raw.charCodeAt(cutIndex) : -1;
  if (atCut === 32 || atCut === 9 || atCut === 10 || atCut === 13) {
    // cutIndex is already at a whitespace or line-break boundary; keep the full final shown line.
    prefix = raw.slice(0, cutIndex).trimEnd();
  } else {
    // Trim back to an inline whitespace boundary on the same line (up to 24 code units back).
    // ASCII whitespace is BMP, so cutting before it never splits a UTF-16 surrogate pair.
    let safeCut = cutIndex;
    let foundWhitespace = false;
    for (let back = 0; back < 24 && safeCut > 0; back++) {
      const ch = raw.charCodeAt(safeCut - 1);
      if (ch === 10 || ch === 13) {
        break;
      }
      if (ch === 32 || ch === 9) {
        safeCut--;
        foundWhitespace = true;
        break;
      }
      safeCut--;
    }
    const trimmed = foundWhitespace ? raw.slice(0, safeCut).trimEnd() : '';
    prefix = trimmed.length > 0 ? trimmed : raw.slice(0, cutIndex).trimEnd();
  }
  return {
    foldable: true,
    estimatedLines: lines,
    foldedText: prefix + '…'
  };
}
