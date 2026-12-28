import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import test from 'node:test';
import { resolveArkTSImport } from './support/arkts-import.mjs';

registerHooks({
  resolve(specifier, context, next) {
    if (context.parentURL?.includes('/entry/src/main/ets/') && specifier.startsWith('.')) {
      return resolveArkTSImport(specifier, context.parentURL);
    }
    return next(specifier, context);
  }
});

const { widgetRouteParams } = await import('../entry/src/main/ets/core/CardRoutes.ts');
const { parseHomeLaunchWant } = await import('../entry/src/main/ets/core/HomeShortcuts.ts');

const widgetPath = new URL('../entry/src/main/ets/widget/pages/TodosInteractiveWidget.ets', import.meta.url);

function loadTodosWidget(props = {}) {
  const source = readFileSync(widgetPath, 'utf8');
  const parseFnStart = source.indexOf('function parseCardTodos(');
  const entryStart = source.indexOf('@Entry(cardStorage)');
  const methodsStart = source.indexOf('  private hasMeeting():', entryStart);
  const builderStart = source.indexOf('  @Builder ', methodsStart);
  assert.ok(parseFnStart > 0 && methodsStart > entryStart && builderStart > methodsStart);

  const parseFnSrc = source.slice(parseFnStart, entryStart);
  const methodsSrc = source.slice(methodsStart, builderStart);
  const posted = [];
  const postCardAction = (_self, action) => posted.push(action);

  const wrapped = `${parseFnSrc}
class TodosWidgetHarness {
  todosJson = '[]';
  openTodos = 0;
  pendingToggleCount = 0;
  demoMode = false;
  dimension = '2*4';
  profileId = '';
  managerId = '';
  nextMeetingId = '';
  nextMeetingPhase = 'none';
  nextMeetingTitle = '';
  nextMeetingProvider = '';
  nextMeetingAutoJoin = false;
  nextMeetingRedacted = false;
  nextMeetingCountdown = '';
${methodsSrc}
}`;

  const Widget = new Function(
    'widgetRouteParams',
    'postCardAction',
    stripTypeScriptTypes(wrapped, { mode: 'transform' }) + '\nreturn TodosWidgetHarness;'
  )(widgetRouteParams, postCardAction);

  const inst = Object.assign(new Widget(), props);
  return { inst, posted, source };
}

test('TodosInteractiveWidget treats empty or unknown nextMeetingPhase as no meeting so todo rows are not crowded out', () => {
  const todos = JSON.stringify([
    { id: 't1', title: 'First todo', done: false, urgent: false, dueLabel: '' },
    { id: 't2', title: 'Second todo', done: false, urgent: false, dueLabel: '' }
  ]);
  for (const phase of ['', 'ended', 'none', 'bogus']) {
    const { inst } = loadTodosWidget({ todosJson: todos, dimension: '2*4', nextMeetingPhase: phase });
    assert.equal(inst.hasMeeting(), false, `nextMeetingPhase=${JSON.stringify(phase)} must not render a phantom meeting`);
    assert.equal(inst.visibleRows().length, 2, `nextMeetingPhase=${JSON.stringify(phase)} must keep 2 visible todos`);
  }
  for (const phase of ['live', 'starting_soon', 'upcoming']) {
    const { inst } = loadTodosWidget({ todosJson: todos, dimension: '2*4', nextMeetingPhase: phase });
    assert.equal(inst.hasMeeting(), true);
    assert.equal(inst.visibleRows().length, 1);
  }
});

test('TodosInteractiveWidget falls back to a valid route when todoId, profileId, or managerId would yield an empty card URI', () => {
  // 1. todoId accepted by sanitizeWidgetId (e.g. contains space or '@') but rejected by validCardId
  const { inst: badIdWidget, posted: badIdPosted } = loadTodosWidget({
    profileId: 'hub-1',
    managerId: 'mgr-1'
  });
  badIdWidget.openTodo('todo with spaces');
  assert.equal(badIdPosted.length, 1);
  const badIdRoute = parseHomeLaunchWant('', badIdPosted[0].params);
  assert.ok(badIdRoute, 'openTodo with non-CardId todoId must fall back to opening Todos instead of posting empty URI');
  assert.equal(badIdRoute.dest, 'todos');
  assert.equal(badIdRoute.profile, 'hub-1');
  assert.equal(badIdRoute.manager, 'mgr-1');

  // 2. Empty profileId with orphan managerId/todoId/nextMeetingId must still open Todos/Meetings cleanly
  const { inst: unscoped, posted: unscopedPosted } = loadTodosWidget({
    profileId: '',
    managerId: 'orphan-mgr',
    nextMeetingId: 'm-1',
    nextMeetingPhase: 'live'
  });
  unscoped.openTodo('t-1');
  unscoped.openAllTodos(false);
  unscoped.openNextMeeting();
  assert.equal(unscopedPosted.length, 3);
  assert.equal(parseHomeLaunchWant('', unscopedPosted[0].params)?.dest, 'todos');
  assert.equal(parseHomeLaunchWant('', unscopedPosted[1].params)?.dest, 'todos');
  assert.equal(parseHomeLaunchWant('', unscopedPosted[2].params)?.dest, 'meetings');
});

test('TodosInteractiveWidget ForEach key includes title, urgent, and dueLabel so Hub edits re-render existing todo rows', () => {
  const source = readFileSync(widgetPath, 'utf8');
  const forEachIdx = source.indexOf('ForEach(this.visibleRows()');
  assert.ok(forEachIdx > 0);
  const keyLineStart = source.indexOf('=> item.id', forEachIdx);
  const keyExpr = source.slice(keyLineStart, source.indexOf('\n', keyLineStart));
  assert.match(keyExpr, /item\.title/, 'ForEach key must include item.title so renamed todos re-render');
  assert.match(keyExpr, /item\.urgent/, 'ForEach key must include item.urgent so urgency badge/tint updates re-render');
  assert.match(keyExpr, /item\.dueLabel/, 'ForEach key must include item.dueLabel so due badge updates re-render');
});
