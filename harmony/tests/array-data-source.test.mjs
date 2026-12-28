import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { stripTypeScriptTypes } from 'node:module';

const readEts = (rel) => readFileSync(new URL(`../entry/src/main/ets/${rel}`, import.meta.url), 'utf8');

const source = readEts('models/ArrayDataSource.ets');
const executable = stripTypeScriptTypes(source.replace(/\bexport\s+/g, ''));
const { ArrayDataSource } = new Function(executable + '\nreturn { ArrayDataSource };')();

function makeListener(events, tag = 'a') {
  return {
    onDataReloaded() { events.push([tag, 'reload']); },
    onDataAdd(index) { events.push([tag, 'add', index]); },
    onDataDelete(index) { events.push([tag, 'delete', index]); },
    onDataChange(index) { events.push([tag, 'change', index]); },
    onDataMove(from, to) { events.push([tag, 'move', from, to]); },
    onDatasetChange(ops) { events.push([tag, 'dataset', ops]); }
  };
}

test('ArrayDataSource stays strictly typed without any/unknown or onDatasetChange mixing', () => {
  assert.doesNotMatch(source, /:\s*(any|unknown)\b/);
  assert.match(source, /export class ArrayDataSource<T> implements IDataSource/);
  assert.doesNotMatch(source, /\.onDatasetChange\(/);
  assert.doesNotMatch(source, /import\s+.*IDataSource/);
});

test('ArrayDataSource initializes defensively and implements IDataSource listener lifecycle', () => {
  const input = ['a', 'b'];
  const ds = new ArrayDataSource(input);
  input.push('c');
  assert.equal(ds.totalCount(), 2);
  assert.equal(ds.getData(0), 'a');
  assert.equal(ds.getData(1), 'b');
  assert.deepEqual(ds.itemsSnapshot(), ['a', 'b']);

  const snap = ds.itemsSnapshot();
  snap.push('z');
  assert.equal(ds.totalCount(), 2);

  const events = [];
  const l1 = makeListener(events, 'l1');
  const selfUnregister = {
    onDataReloaded() {
      events.push(['self', 'reload']);
      ds.unregisterDataChangeListener(selfUnregister);
    },
    onDataAdd() {},
    onDataDelete() {},
    onDataChange() {},
    onDataMove() {},
    onDatasetChange() {}
  };
  ds.registerDataChangeListener(selfUnregister);
  ds.registerDataChangeListener(l1);
  ds.registerDataChangeListener(l1); // deduplicated
  ds.notifyDataReloaded();
  assert.deepEqual(events, [['self', 'reload'], ['l1', 'reload']]);

  events.length = 0;
  ds.notifyDataReloaded();
  assert.deepEqual(events, [['l1', 'reload']]);

  ds.unregisterDataChangeListener(l1);
  ds.unregisterDataChangeListener(l1); // harmless no-op
  events.length = 0;
  ds.notifyDataReloaded();
  assert.deepEqual(events, []);
});

test('replaceAll skips unchanged arrays and detects external key-snapshot changes even for same item refs', () => {
  const r1 = Object.freeze({ id: '1' });
  const r2 = Object.freeze({ id: '2' });
  const ds = new ArrayDataSource();
  const events = [];
  ds.registerDataChangeListener(makeListener(events));

  assert.equal(ds.replaceAll([r1, r2], (r) => r.id + ':0'), true);
  assert.deepEqual(events, [['a', 'reload']]);

  events.length = 0;
  assert.equal(ds.replaceAll([r1, r2], (r) => r.id + ':0'), false);
  assert.deepEqual(events, []);

  // Same object references, but external render state changed key for r2.
  let selected = '2';
  assert.equal(ds.replaceAll([r1, r2], (r) => r.id + ':' + (r.id === selected ? '1' : '0')), true);
  assert.deepEqual(events, [['a', 'reload']]);

  // Repeating with identical computed keys is a no-op.
  events.length = 0;
  assert.equal(ds.replaceAll([r1, r2], (r) => r.id + ':' + (r.id === selected ? '1' : '0')), false);
  assert.deepEqual(events, []);

  // forceNotify overrides equality check.
  assert.equal(ds.replaceAll([r1, r2], (r) => r.id + ':' + (r.id === selected ? '1' : '0'), true), true);
  assert.deepEqual(events, [['a', 'reload']]);

  // Calling replaceAll without keyOf clears key snapshot so subsequent keyed call reloads cleanly.
  events.length = 0;
  assert.equal(ds.replaceAll([r1, r2]), false);
  assert.equal(ds.replaceAll([r1, r2], (r) => r.id + ':0'), true);
  assert.deepEqual(events, [['a', 'reload']]);
});

test('incremental mutations enforce bounds, mutate before delete notify, swap on move, and clear once', () => {
  const ds = new ArrayDataSource(['a']);
  const events = [];
  const deleteObservedCounts = [];
  ds.registerDataChangeListener({
    ...makeListener(events),
    onDataDelete(index) {
      deleteObservedCounts.push(ds.totalCount());
      events.push(['a', 'delete', index]);
    }
  });

  ds.pushData('b');
  ds.addData(-5, 'head');
  ds.addData(99, 'tail');
  assert.deepEqual(ds.itemsSnapshot(), ['head', 'a', 'b', 'tail']);
  assert.deepEqual(events, [
    ['a', 'add', 1],
    ['a', 'add', 0],
    ['a', 'add', 3]
  ]);

  events.length = 0;
  assert.equal(ds.updateData(-1, 'x'), false);
  assert.equal(ds.updateData(99, 'x'), false);
  assert.equal(ds.updateData(1, 'a'), false);
  assert.equal(ds.updateData(1, 'A'), true);
  assert.deepEqual(events, [['a', 'change', 1]]);

  events.length = 0;
  assert.equal(ds.moveData(1, 1), false);
  assert.equal(ds.moveData(-1, 2), false);
  assert.equal(ds.moveData(0, 10), false);
  assert.equal(ds.moveData(0, 2), true);
  assert.deepEqual(ds.itemsSnapshot(), ['b', 'A', 'head', 'tail']);
  assert.deepEqual(events, [['a', 'move', 0, 2]]);

  events.length = 0;
  assert.equal(ds.deleteData(-1), undefined);
  assert.equal(ds.deleteData(99), undefined);
  assert.equal(ds.deleteData(1), 'A');
  assert.deepEqual(deleteObservedCounts, [3]); // SDK contract: item removed before onDataDelete
  assert.deepEqual(ds.itemsSnapshot(), ['b', 'head', 'tail']);
  assert.deepEqual(events, [['a', 'delete', 1]]);

  events.length = 0;
  assert.equal(ds.clear(), true);
  assert.equal(ds.clear(), false);
  assert.equal(ds.totalCount(), 0);
  assert.deepEqual(events, [['a', 'reload']]);
});

test('ConversationVoiceHost replaces .overlay() with safe Stack layering and synced COMPOSER_GLOW_OUTSET', () => {
  const host = readEts('components/ConversationVoiceHost.ets');
  const glow = readEts('components/PhoneComposerGlow.ets');
  const glowOutset = glow.match(/export const COMPOSER_GLOW_OUTSET:\s*number\s*=\s*(\d+);/);
  const hostOutset = host.match(/const COMPOSER_GLOW_OUTSET:\s*number\s*=\s*(\d+);/);
  assert.ok(glowOutset && hostOutset, 'COMPOSER_GLOW_OUTSET defined in both files');
  assert.equal(hostOutset[1], glowOutset[1], 'ConversationVoiceHost glow outset matches PhoneComposerGlow');
  assert.doesNotMatch(host, /\.overlay\(/);
  assert.match(host, /Stack\(\{ alignContent: Alignment\.TopStart \}\)\s*\{[\s\S]*this\.composerBody\(\)[\s\S]*Stack\(\) \{ this\.replyGlowOverlay\(\) \}\s*\.position\(\{ x: -COMPOSER_GLOW_OUTSET, y: -COMPOSER_GLOW_OUTSET \}\)\s*\.hitTestBehavior\(HitTestMode\.None\)\s*\.accessibilityLevel\('no-hide-descendants'\)[\s\S]*this\.talkFloatingOverlay\(\)/);
  assert.match(host, /@Builder talkFloatingOverlay\(\)[\s\S]*\.hitTestBehavior\(HitTestMode\.None\)\s*\.accessibilityLevel\('no'\)/);
});

test('Wave 28 LazyForEach pilot lists wire ArrayDataSource, cachedCount, keys, and onMove', () => {
  const allChats = readEts('components/PhoneAllChats.ets');
  assert.match(allChats, /import \{ ArrayDataSource \} from '\.\.\/models\/ArrayDataSource';/);
  assert.match(allChats, /LazyForEach\(this\.rowsDataSource,/);
  assert.match(allChats, /\.onMove\(this\.batchSelection\.active \? undefined :/);
  assert.match(allChats, /\.cachedCount\(5\)/);
  assert.match(allChats, /@Monitor\('batchSelection', 'reordering', 'focusedRowIndex', 'orderSnapRev'\)/);

  const archived = readEts('components/ArchivedConversationsSheet.ets');
  assert.match(archived, /import \{ ArrayDataSource \} from '\.\.\/models\/ArrayDataSource';/);
  assert.match(archived, /LazyForEach\(this\.archivedRowsDataSource,/);
  assert.match(archived, /LazyForEach\(this\.archivedAgentsDataSource,/);
  assert.equal((archived.match(/\.cachedCount\(6\)/g) || []).length, 2);
  assert.match(archived, /@Monitor\('archivedRows'\)/);
  assert.match(archived, /@Monitor\('filteredAgents'\)/);

  const auto = readEts('components/AutoConversationsSheet.ets');
  assert.match(auto, /import \{ ArrayDataSource \} from '\.\.\/models\/ArrayDataSource';/);
  assert.match(auto, /LazyForEach\(this\.itemsDataSource,/);
  assert.match(auto, /\.cachedCount\(6\)/);
  assert.match(auto, /@Monitor\('visibleItems'\)/);
  assert.match(auto, /@Monitor\('busyKeys', 'actions\.pending', 'model\.sidebarConfig'\)/);
});
