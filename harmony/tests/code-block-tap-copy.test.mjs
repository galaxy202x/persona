import assert from 'node:assert/strict';
import test from 'node:test';
import { readFileSync } from 'node:fs';
import { stripTypeScriptTypes } from 'node:module';
import { CODE_TAP_AFTER_SELECTION_MS, CODE_TAP_HOLD_MS, CODE_TAP_SLOP_VP, codeTapCopies } from '../entry/src/main/ets/core/ChatCode.ts';

const markdownSource = readFileSync(new URL('../entry/src/main/ets/components/MarkdownText.ets', import.meta.url), 'utf8');

function between(source, from, to) {
  const start = source.indexOf(from), end = source.indexOf(to, start);
  assert.ok(start >= 0 && end > start, from);
  return source.slice(start, end);
}

// MarkdownText's code-tap members, run as a plain class with the Copy button's copyCode recorded.
function codeTapView({ transcript = true, ownMessage = false, quoteInk = false } = {}) {
  const members = between(markdownSource, '  private codeTapCopies()', '  private tableColumnCount(');
  const View = new Function('codeTapCopies', 'TouchType',
    'return ' + stripTypeScriptTypes('class View {' + members + '}'))(codeTapCopies, { Down: 0, Up: 1, Move: 2, Cancel: 3 });
  const view = new View();
  Object.assign(view, { transcript, ownMessage, quoteInk, codePress: undefined, textSelected: false, selectionClearedAt: 0 });
  view.copies = [];
  view.selections = [];
  view.copyCode = (text, key) => view.copies.push([text, key]);
  view.onSelectionChange = selected => view.selections.push(selected);
  return view;
}
const down = (x, y) => ({ type: 0, touches: [{ displayX: x, displayY: y }] });
const click = (x, y) => ({ displayX: x, displayY: y });

test('a tap counts only where it went down, before a long press, and not on the heels of a selection (#34241)', () => {
  const press = { x: 100, y: 200, at: 10_000 };
  assert.equal(codeTapCopies(press, 102, 203, 10_120, false, 0), true);
  assert.equal(codeTapCopies(undefined, 100, 200, 10_120, false, 0), false, 'no press went down on the code');
  assert.equal(codeTapCopies(press, 100 + CODE_TAP_SLOP_VP, 200, 10_120, false, 0), false, 'a sideways drag scrolls');
  assert.equal(codeTapCopies(press, 100, 200 - CODE_TAP_SLOP_VP, 10_120, false, 0), false, 'a drag selects or scrolls the chat');
  assert.equal(codeTapCopies(press, 100, 200, 10_000 + CODE_TAP_HOLD_MS, false, 0), false, 'a long press is the menu');
  assert.equal(codeTapCopies(press, 100, 200, 10_120, true, 0), false, 'a tap with text selected clears the selection');
  assert.equal(codeTapCopies(press, 100, 200, 10_120, false, 10_120 - CODE_TAP_AFTER_SELECTION_MS), false,
    'the tap that just cleared a selection');
  assert.equal(codeTapCopies(press, 100, 200, 10_120, false, 10_120 - CODE_TAP_AFTER_SELECTION_MS - 1), true);
  // Negative duration (clock stepped backward or stale press) and non-finite inputs must not copy.
  assert.equal(codeTapCopies(press, 100, 200, 9_900, false, 0), false, 'negative hold duration must not count as a tap');
  assert.equal(codeTapCopies(press, Number.NaN, 200, 10_120, false, 0), false, 'non-finite coordinate must not copy');
  // Unset selectionClearedAt (0) must not block valid taps at low timestamps (at <= 300ms).
  assert.equal(codeTapCopies({ x: 10, y: 20, at: 100 }, 11, 21, 180, false, 0), true);
});

test('a tap on a reply code block copies it through the Copy button path; drags, long presses and selections do not', async (t) => {
  let now = 50_000;
  t.mock.method(Date, 'now', () => now);
  const view = codeTapView();
  assert.equal(view.codeTapCopies(), true);

  view.codeTouch(down(40, 60)); now += 90;
  view.codeTap(click(41, 61), 'echo one\necho two', 'b0');
  assert.deepEqual(view.copies, [['echo one\necho two', 'b0']]);

  view.codeTap(click(41, 61), 'echo one\necho two', 'b0');
  assert.equal(view.copies.length, 1, 'a click without its own press, e.g. a second click, does not copy again');

  view.codeTouch(down(40, 60)); now += 90;
  view.codeTap(click(90, 60), 'x', 'b0');
  view.codeTouch(down(40, 60)); now += CODE_TAP_HOLD_MS + 10;
  view.codeTap(click(40, 60), 'x', 'b0');
  assert.equal(view.copies.length, 1);

  view.selectionChanged(true);
  view.codeTouch(down(40, 60)); now += 90;
  view.codeTap(click(40, 60), 'x', 'b0');
  view.selectionChanged(false);
  view.codeTouch(down(40, 60)); now += 90;
  view.codeTap(click(40, 60), 'x', 'b0');
  assert.equal(view.copies.length, 1);
  assert.deepEqual(view.selections, [true, false], 'the selection still reaches the message');

  now += CODE_TAP_AFTER_SELECTION_MS + 1;
  view.codeTouch(down(40, 60)); now += 90;
  view.codeTap(click(40, 60), 'later', 'b1');
  assert.deepEqual(view.copies.at(-1), ['later', 'b1']);
});

test('only reply code copies on a tap: a user bubble and its quotes keep the tap for the sent time', () => {
  assert.equal(codeTapView({ ownMessage: true }).codeTapCopies(), false);
  assert.equal(codeTapView({ quoteInk: true }).codeTapCopies(), false);
  assert.equal(codeTapView({ transcript: false }).codeTapCopies(), false, 'outside a chat (lift, export, pages)');

  const card = between(markdownSource, '  @Builder codeBlockCardWithMetrics(', '  private copyInlineCode(');
  const tap = '.onClick(this.codeTapCopies() ? (event: ClickEvent) => this.codeTap(event, metrics.trimmed, blockKey) : undefined)';
  assert.equal(card.split(tap).length - 1, 2, 'both the wrapped and the scrolling code text');
  assert.equal(card.split('.onTouch((event: TouchEvent) => this.codeTouch(event))').length - 1, 2);
  // the title bar keeps its own actions, and Copy copies the same text
  assert.match(card, /\.onClick\(\(\) => this\.toggleCodeWrap\(blockKey\)\)\s*\.id\('markdown\.code\.wrap'\)/);
  assert.match(card, /\.onClick\(\(\) => this\.copyCode\(metrics\.trimmed, blockKey\)\)\s*\.id\('markdown\.code\.copy'\)/);
  assert.doesNotMatch(markdownSource, /this\.onSelectionChange\((?!selected\)|false\))/, 'every selection change is noted for the tap');
  assert.match(markdownSource, /this\.textSelected = false;\s*this\.onSelectionChange\(false\)/, 'a cleared selection too');
});
