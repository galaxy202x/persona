import test from 'node:test';
import assert from 'node:assert/strict';
import { bubbleFoldSpec, evaluateBubbleFold } from '../entry/src/main/ets/core/BubbleFold.ts';

test('short messages never fold while multi-paragraph prompts fold past iOS thresholds', () => {
  assert.deepEqual(bubbleFoldSpec(1), { limit: 14, shown: 10 });
  assert.deepEqual(bubbleFoldSpec(1.5), { limit: 9, shown: 5 });

  const shortMsg = evaluateBubbleFold('Quick follow-up question.', 280, 1);
  assert.equal(shortMsg.foldable, false);

  const longLines = Array.from({ length: 18 }, (_, i) => `Step ${i + 1}: verify layout`).join('\n');
  const foldedRegular = evaluateBubbleFold(longLines, 280, 1);
  assert.equal(foldedRegular.foldable, true);
  assert.ok(foldedRegular.estimatedLines >= 18);
  assert.ok(foldedRegular.foldedText.endsWith('…'));
  assert.ok(foldedRegular.foldedText.split('\n').length <= 10);

  // Accessibility large font folds an 11-line message down to 5 shown lines
  const mediumLines = Array.from({ length: 11 }, (_, i) => `第${i + 1}条：鸿蒙折叠屏适配检查`).join('\n');
  assert.equal(evaluateBubbleFold(mediumLines, 280, 1).foldable, false);
  const foldedLarge = evaluateBubbleFold(mediumLines, 280, 1.5);
  assert.equal(foldedLarge.foldable, true);
  assert.ok(foldedLarge.foldedText.split('\n').length <= 5);
});

test('astral Unicode is measured by code point and folded without splitting UTF-16 surrogate pairs', () => {
  // At 260vp/1x (13 full-width ems/line), 140 emoji fit in 11 lines (<= 14) and must not fold.
  const mediumEmoji = '🚀'.repeat(140);
  const mediumRes = evaluateBubbleFold(mediumEmoji, 260, 1);
  assert.equal(mediumRes.estimatedLines, 11);
  assert.equal(mediumRes.foldable, false);

  // 200 emoji wrap to 16 lines (> 14) and must fold cleanly on a code-point boundary.
  const longEmoji = '🚀'.repeat(200);
  const emojiFold = evaluateBubbleFold(longEmoji, 260, 1);
  assert.equal(emojiFold.foldable, true);
  assert.equal(emojiFold.estimatedLines, 16);
  assert.equal(emojiFold.foldedText.isWellFormed(), true);
  assert.equal(emojiFold.foldedText, '🚀'.repeat(130) + '…');
});

test('24-char whitespace lookback honors the 24th position and handles CRLF, standalone CR, dense CJK, and invalid inputs', () => {
  // Whitespace boundary exactly 24 code units before cutIndex must be honored instead of cutting mid-word.
  const nineLines = Array.from({ length: 9 }, (_, i) => `L${i + 1}`).join('\n') + '\n';
  const lineTen = 'ab ' + 'w'.repeat(23) + 'zzzzzzzzzz\n';
  const tailLines = Array.from({ length: 10 }, (_, i) => `T${i + 1}`).join('\n');
  const lookbackRes = evaluateBubbleFold(nineLines + lineTen + tailLines, 260, 1);
  assert.equal(lookbackRes.foldable, true);
  assert.equal(lookbackRes.foldedText, nineLines + 'ab…');

  // Dense CJK under 120 chars at accessibility scale >= 1.35 wraps past limit (9) and must fold.
  const denseCjk = '测'.repeat(95);
  const cjkRes = evaluateBubbleFold(denseCjk, 260, 1.5);
  assert.equal(cjkRes.foldable, true);
  assert.equal(cjkRes.estimatedLines, 11);
  assert.equal(cjkRes.foldedText, '测'.repeat(45) + '…');

  // CRLF must not add phantom width for \r, and standalone \r must count as line breaks.
  const crlfLines = Array.from({ length: 10 }, () => '测'.repeat(13)).join('\r\n');
  const lfLines = Array.from({ length: 10 }, () => '测'.repeat(13)).join('\n');
  assert.equal(
    evaluateBubbleFold(crlfLines, 260, 1).estimatedLines,
    evaluateBubbleFold(lfLines, 260, 1).estimatedLines,
  );
  const standaloneCr = Array.from({ length: 16 }, (_, i) => `Line ${i + 1}`).join('\r');
  const crRes = evaluateBubbleFold(standaloneCr, 260, 1);
  assert.equal(crRes.foldable, true);
  assert.equal(crRes.estimatedLines, 16);

  // Non-finite or non-positive fontScale / bubbleWidthVp must fall back cleanly instead of disabling wrapping.
  const longLatin = 'word '.repeat(120);
  for (const badScale of [Number.NaN, Number.POSITIVE_INFINITY, 0, -1]) {
    assert.deepEqual(bubbleFoldSpec(badScale), { limit: 14, shown: 10 });
    const res = evaluateBubbleFold(longLatin, 260, badScale);
    assert.equal(res.foldable, true, `fontScale=${badScale} should still wrap and fold`);
  }
  for (const badWidth of [Number.NaN, Number.POSITIVE_INFINITY, 0, -50]) {
    const res = evaluateBubbleFold(longLatin, badWidth, 1);
    assert.equal(res.foldable, true, `bubbleWidthVp=${badWidth} should still wrap and fold`);
  }
});

test('keeps full final shown line at newline/space boundaries and stops mid-word lookback at line breaks', () => {
  // Multi-line prompt ending line 10 cleanly at \n must not drop the last word of line 10.
  const steps = Array.from({ length: 18 }, (_, i) => `Step ${i + 1}: verify layout`).join('\n');
  const foldedSteps = evaluateBubbleFold(steps, 280, 1);
  assert.equal(foldedSteps.foldable, true);
  assert.equal(
    foldedSteps.foldedText,
    Array.from({ length: 10 }, (_, i) => `Step ${i + 1}: verify layout`).join('\n') + '…',
  );

  // Short single-word lines ending at \n or \r\n must preserve line 10 instead of dropping back to line 9.
  const shortLf = Array.from({ length: 18 }, (_, i) => `L${i + 1}`).join('\n');
  assert.equal(
    evaluateBubbleFold(shortLf, 260, 1).foldedText,
    Array.from({ length: 10 }, (_, i) => `L${i + 1}`).join('\n') + '…',
  );
  const shortCrlf = Array.from({ length: 18 }, (_, i) => `L${i + 1}`).join('\r\n');
  assert.equal(
    evaluateBubbleFold(shortCrlf, 260, 1).foldedText,
    Array.from({ length: 10 }, (_, i) => `L${i + 1}`).join('\r\n') + '…',
  );

  // When wrapping lands directly on a space (260vp/1x => 13.647 ems/line => 26 Latin chars fit, char 27 wraps),
  // keep the full word before that space instead of walking back to an earlier space.
  const nineLines = Array.from({ length: 9 }, (_, i) => `L${i + 1}`).join('\n') + '\n';
  const spaceWrapLineTen = 'alpha beta gamma delta ok nextword\n'; // index 26 is the space after "ok"
  const tailLines = Array.from({ length: 10 }, (_, i) => `T${i + 1}`).join('\n');
  const spaceWrapRes = evaluateBubbleFold(nineLines + spaceWrapLineTen + tailLines, 260, 1);
  assert.equal(spaceWrapRes.foldable, true);
  assert.equal(spaceWrapRes.foldedText, nineLines + 'alpha beta gamma delta ok…');

  // When a spaceless CJK line wraps within 24 code units of line 9's newline, lookback must stop at \n
  // and keep the visible CJK prefix of line 10 instead of deleting line 10 entirely.
  const cjkLineTen = '测'.repeat(20) + '\n';
  const cjkWrapRes = evaluateBubbleFold(nineLines + cjkLineTen + tailLines, 260, 1);
  assert.equal(cjkWrapRes.foldable, true);
  assert.equal(cjkWrapRes.foldedText, nineLines + '测'.repeat(13) + '…');
});
