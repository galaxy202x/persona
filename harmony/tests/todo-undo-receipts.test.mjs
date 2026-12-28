import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { resolveArkTSImport } from './support/arkts-import.mjs';
import { localStoreDatabase } from './support/local-store-sqlite.mjs';
import { testFixture, stopClientTimers } from './support/test-resources.mjs';
import { formatCount } from '../entry/src/main/ets/core/LocalePluralize.ts';
import { exitBatchSelection, summarizeBatchExecution } from '../entry/src/main/ets/core/BatchSelection.ts';

registerHooks({
  resolve(name, context, next) {
    if (context.parentURL?.endsWith('/ToastCenter.ets') && name.startsWith('.')) return resolveArkTSImport(name, context.parentURL);
    return next(name, context);
  }
});
const { ClientModel } = await import('../entry/src/main/ets/models/ClientModel.ets');
const { HubRepository } = await import('../entry/src/main/ets/models/HubRepository.ets');
const { ResourceRow } = await import('../entry/src/main/ets/models/Wire.ets');
const { TodoWorkspace, TodoWorkspaceItem } = await import('../entry/src/main/ets/models/TodoWorkspace.ets');
const { ToastCenter } = await import('../entry/src/main/ets/models/ToastCenter.ets');
const { HttpFailure } = await import('client-boundary:../platform/HubTransport');
const createClient = testFixture(ClientModel, stopClientTimers);
const createWorkspace = testFixture(TodoWorkspace, w => w.close());
const createToast = testFixture(ToastCenter, toast => toast.dismiss());
const source = readFileSync(new URL('../entry/src/main/ets/components/TodoWorkspacePage.ets', import.meta.url), 'utf8');
function handler(from, until) {
  const start = source.indexOf('  private ' + from + '(');
  const end = source.indexOf(until, start);
  assert.ok(start >= 0 && end > start);
  return source.slice(start, end);
}
const code = handler('async toggleCalendarListTodoDone', '  @Computed get calendarWeekDays') +
  handler('stageTodoBatchDelete', '  private handleTodoBatchAction');
const stamp = '2026-12-27T15:30:00Z';
const settle = () => new Promise(resolve => setImmediate(resolve));

async function fixture(t) {
  t.mock.timers.enable({apis: ['Date', 'setTimeout'], now: Date.parse(stamp)});
  const local = await localStoreDatabase(t)('todo-undo.db');
  const client = createClient(local);
  client.connected = true;
  client.generation = 1;
  client.profile.id = 'p';
  client.profile.manager = client.rosterDefaultId = 'm';
  client.managers = [ResourceRow.from({id: 'm', online: true, tasks_contracts_v1: true,
    tasks_write_routes_v1: true, module_features: ['module.personal-todos']}, 'manager')];
  const rows = new Map(['T','U','V'].map(id => [id, {id, title: id, state_revision: 0, created_at: stamp, updated_at: stamp}]));
  const patches = [], deleted = [], deleteAttempts = [], failedDeletes = new Set(), hooks = {};
  let wire404Deletes = 0;
  const transport = {
    close() {},
    async request(path, method, payload) {
      if (method === 'GET' && path === '/api/v1/modules/personal-todos/items') return JSON.stringify({items: [...rows.values()]});
      const id = path.split('/').at(-1), row = rows.get(id);
      if (method === 'DELETE') {
        deleteAttempts.push(id);
        if (!row) { wire404Deletes++; throw new HttpFailure(404, 'not_found'); }
        if (failedDeletes.has(id)) throw new HttpFailure(409, 'conflict');
        rows.delete(id);
        deleted.push(id);
        return '{}';
      }
      if (!row) throw new HttpFailure(404, 'not_found');
      if (method === 'PATCH') {
        const body = JSON.parse(payload);
        patches.push(body);
        hooks.beforePatch?.(row);
        if ('expected_version' in body && body.expected_version !== row.state_revision) throw new HttpFailure(409, 'conflict');
        if (body.done) row.done_at = stamp;
        else delete row.done_at;
        if ('state_revision' in row) row.state_revision++;
        hooks.afterPatch?.(row);
      }
      return JSON.stringify({item: row});
    }
  };
  client.repository = new HubRepository({hubId: 'p', managerId: 'm'}, local, () => {}, 'm', transport);
  const w = createWorkspace(), toastCenter = createToast();
  await w.open(client);
  assert.equal(w.source, 'personal_todos');
  assert.equal(w.items.length, 3);
  const noop = () => {};
  const deps = {toastCenter, exitBatchSelection, summarizeBatchExecution, formatCount, tr: key => key + ' {count}',
    trError: key => key, Haptics: {tap: noop, success: noop, selection: noop, warning: noop}};
  const Page = new Function(...Object.keys(deps), 'return ' +
    stripTypeScriptTypes('class PhonePage {' + code + '}'))(...Object.values(deps));
  const makePage = ws => Object.assign(new Page(), {workspace: ws, model: client, pageAvailable: true});
  const page = makePage(w);
  const item = (id, ws = w) => ws.items.find(todo => todo.id === id);
  const toggle = async () => {
    await page.toggleCalendarListTodoDone(item('T'));
    await settle();
    assert.equal(typeof toastCenter.current?.onAction, 'function');
    return toastCenter.current.onAction;
  };
  const stage = (id, targetPage = page) => targetPage.stageTodoBatchDelete(
    [item(id, targetPage.workspace)], client.connectionGeneration(), client.scope());
  // Mirror FloatingToastOverlay.ets:88-90 verbatim: dismisses current toast BEFORE invoking onAction.
  const tapToastAction = () => {
    const cb = toastCenter.current?.onAction;
    toastCenter.dismiss();
    if (cb) cb();
  };
  const advance = async ms => { t.mock.timers.tick(ms); await settle(); };
  return {w, client, hooks, rows, row: rows.get('T'), toast: toastCenter, toggle, patches, stage,
    makePage, tapToastAction, failedDeletes, advance, deleted, deleteAttempts,
    get wire404Deletes() { return wire404Deletes; }};
}

for (const pushed of [true, false]) {
  test('R31 ' + (pushed ? 'pushed' : 'unseen') + ' reopen and re-complete cannot be undone by a prior receipt', async t => {
    const {w, row, toggle, patches} = await fixture(t);
    const undo = await toggle();
    // Same wall-clock instant: only the server revision distinguishes these completions.
    row.state_revision += 2;
    if (pushed) await w.refresh();
    undo();
    await settle();
    assert.equal(row.done_at, stamp);
    assert.equal(patches.length, 1);
  });
}

test('R31 conditional completion and one-shot undo survive row replacement', async t => {
  const {w, row, toggle, patches} = await fixture(t);
  const undo = await toggle();
  await w.refresh();
  undo();
  await settle();
  undo();
  await settle();
  assert.deepEqual(patches, [{done: true, expected_version: 0}, {done: false, expected_version: 1}]);
  assert.equal(row.done_at, undefined);
});

test('R31 an undo race after GET is rejected by the guarded PATCH without replay', async t => {
  const {hooks, row, toggle, patches} = await fixture(t);
  const undo = await toggle();
  hooks.beforePatch = live => { live.state_revision += 2; };
  undo();
  await settle();
  assert.equal(row.done_at, stamp);
  assert.deepEqual(patches.at(-1), {done: false, expected_version: 1});
});

test('R31 legacy completion receipts compare done_at before reversal', async t => {
  const {w, row, toggle, patches} = await fixture(t);
  delete row.state_revision;
  await w.refresh();
  const undo = await toggle();
  row.done_at = '2026-12-27T16:30:00Z';
  undo();
  await settle();
  assert.equal(row.done_at, '2026-12-27T16:30:00Z');
  assert.equal(patches.length, 1);
});

test('R31 a toast cannot follow a rebound workspace into the same manager and item', async t => {
  const {w, client, toggle, patches} = await fixture(t);
  const undo = await toggle();
  w.close();
  client.generation++;
  await w.open(client);
  undo();
  await settle();
  assert.equal(patches.length, 1);
});

test('R31 the one visible Undo cancels both pending batches, even after leaving the page', async t => {
  const {w, stage, advance, toast, deleted} = await fixture(t);
  stage('T');
  await advance(40);
  stage('U');
  const second = toast.current;
  w.close();
  second.onAction();
  toast.dismiss();
  await advance(5300);
  assert.deepEqual(deleted, []);
  assert.match(second.message, / 2$/);
});

test('R31 a stale first Undo does not cancel a newer batch or move its deadline', async t => {
  const {stage, advance, toast, deleted} = await fixture(t);
  stage('T');
  const first = toast.current;
  await advance(1000);
  stage('U');
  first.onAction();
  await advance(5199);
  assert.deepEqual(deleted, []);
  await advance(1);
  assert.deepEqual(deleted, ['U']);
});

test('R31 teardown and reopen on same owner inherits held delete keys and Undo cancels original detached timer', async t => {
  const {w, client, stage, makePage, tapToastAction, advance, toast, deleted} = await fixture(t);
  stage('T');
  await advance(1000);
  w.close();
  await advance(500);
  const w2 = createWorkspace();
  await w2.open(client);
  assert.deepEqual(w2.scopedItems().map(i => i.id), ['U', 'V'], 'reopened page must inherit held delete key for T');
  const page2 = makePage(w2);
  stage('U', page2);
  assert.match(toast.current.message, / 2$/, 'reopened page Undo combines surviving detached batch T with new batch U');
  tapToastAction();
  await advance(10000);
  assert.deepEqual(deleted, [], 'Undo on reopened page must cancel the original detached timer too');
  assert.deepEqual(w2.scopedItems().map(i => i.id), ['T', 'U', 'V']);
});

test('R31 partial Undo through real FloatingToastOverlay dismiss-before-callback surfaces request_updated warning', async t => {
  const {stage, tapToastAction, advance, toast, deleted, w} = await fixture(t);
  stage('T');
  await advance(1000);
  stage('U');
  await advance(4200);
  assert.deepEqual(deleted, ['T'], 'first batch commits at its original 5200ms deadline');
  assert.equal(typeof toast.current?.onAction, 'function');
  tapToastAction();
  await advance(2000);
  assert.deepEqual(deleted, ['T'], 'second batch was undone before its deadline');
  assert.deepEqual(w.scopedItems().map(i => i.id), ['U', 'V']);
  assert.equal(toast.current?.kind, 'error', 'partial Undo after FloatingToastOverlay dismiss must still warn user');
  assert.match(toast.current.message, /request_updated/);
});

test('R31 earlier batch failure toast preserves still-live Undo action for newer pending batch', async t => {
  const {stage, tapToastAction, failedDeletes, advance, toast, deleted, w} = await fixture(t);
  failedDeletes.add('T');
  stage('T');
  await advance(2000);
  stage('U');
  await advance(3200);
  assert.deepEqual(deleted, []);
  assert.equal(toast.current?.kind, 'error', 'batch 1 failure reports error');
  assert.equal(typeof toast.current?.onAction, 'function', 'error toast must keep live Undo action for batch 2');
  tapToastAction();
  await advance(3000);
  assert.deepEqual(deleted, [], 'tapping Undo on the failure toast cancels batch 2 before its deadline');
  assert.deepEqual(w.scopedItems().map(i => i.id), ['T', 'U', 'V']);
});

test('R31 ordinary setDone on personal todos sends expected_version, rejects conflicts, and rejects malformed revisions', async t => {
  const {w, row, patches} = await fixture(t);
  assert.equal(await w.setDone(w.items[0], true, true), true);
  assert.deepEqual(patches, [{done: true, expected_version: 0}]);
  // Let refreshAfterMutation settle before mutating the server row.
  await settle();
  row.state_revision = 5;
  assert.equal(await w.setDone(w.items[0], false, true), false, 'stale expected_version must be rejected with 409');
  assert.equal(w.error, 'request_updated');
  assert.deepEqual(patches.at(-1), {done: false, expected_version: 1});
  await settle();
  row.state_revision = 'bad';
  await w.refresh();
  const countBeforeBad = patches.length;
  assert.equal(await w.setDone(w.items[0], false, true), false, 'malformed advertised revision must fail closed without PATCH');
  assert.equal(w.error, 'request_updated');
  assert.equal(patches.length, countBeforeBad);
});

test('R31 TodoCalendarDayCard and PhoneTodoDetailForm Undo use revision-bound toggleDoneWithUndo receipts', async t => {
  const {w, client, row, toast, patches} = await fixture(t);
  const dayCardSrc = readFileSync(new URL('../entry/src/main/ets/components/TodoCalendarDayCard.ets', import.meta.url), 'utf8');
  const start = dayCardSrc.indexOf('  private async toggleTodoDone(');
  const end = dayCardSrc.indexOf('  private async openTodoInline(', start);
  assert.ok(start >= 0 && end > start);
  const noop = () => {};
  const DayCard = new Function('toastCenter', 'Haptics', 'tr',
    'return ' + stripTypeScriptTypes('class DayCard {' + dayCardSrc.slice(start, end) + '}'))(
    toast, {tap: noop, success: noop}, key => key);
  const card = Object.assign(new DayCard(), {workspace: w, model: client});
  await card.toggleTodoDone(w.items[0]);
  await settle();
  const undo = toast.current?.onAction;
  assert.equal(typeof undo, 'function');
  row.state_revision += 2;
  toast.dismiss();
  undo();
  await settle();
  assert.equal(row.done_at, stamp, 'day-card Undo must not reverse a later remote completion');
  assert.equal(patches.length, 1);
  const detailSrc = readFileSync(new URL('../entry/src/main/ets/components/PhoneTodoDetailForm.ets', import.meta.url), 'utf8');
  assert.match(detailSrc, /toggleSubtaskDone[\s\S]*?toggleDoneWithUndo\(/);
});

test('R31 earlier batch failure toast preserves surviving Undo only until surviving deletion deadline', async t => {
  const {stage, failedDeletes, advance, toast, deleted} = await fixture(t);
  failedDeletes.add('T');
  stage('T');
  await advance(1200);
  stage('U');
  // At t=5200ms, batch T fails while batch U has only 1200ms left until irreversible deletion.
  await advance(4000);
  assert.deepEqual(deleted, []);
  assert.equal(toast.current?.kind, 'error');
  assert.equal(typeof toast.current?.onAction, 'function');
  // 1ms before U commits: Undo toast is still active.
  await advance(1199);
  assert.deepEqual(deleted, []);
  assert.equal(typeof toast.current?.onAction, 'function');
  // Exact instant U commits (t=6400ms): Undo toast MUST dismiss immediately rather than lingering for 5s.
  await advance(1);
  assert.deepEqual(deleted, ['U']);
  assert.equal(toast.current, undefined, 'surviving Undo toast must never outlive its deletion deadline');
});

test('R31 legacy {todos} collection row with populated created_at and omitted zero revision preflights before setDone', async t => {
  const local = await localStoreDatabase(t)('todo-legacy-preflight.db');
  const client = createClient(local);
  client.connected = true;
  client.generation = 1;
  client.profile.id = 'p';
  client.profile.manager = client.rosterDefaultId = 'm';
  client.managers = [ResourceRow.from({id: 'm', online: true, tasks_contracts_v1: true,
    tasks_write_routes_v1: true, module_features: ['module.personal-todos']}, 'manager')];
  const calls = [];
  let row = {id: 'T', title: 'T', created_at: stamp, updated_at: stamp};
  const transport = {
    close() {},
    async request(path, method, payload) {
      calls.push([method, path, payload ? JSON.parse(payload) : undefined]);
      if (method === 'GET' && path === '/api/v1/modules/personal-todos/items') {
        // Legacy fallback collection envelope omitting zero state_revision while populating created_at.
        return JSON.stringify({todos: [row]});
      }
      if (method === 'GET' && path === '/api/v1/modules/personal-todos/items/T') {
        return JSON.stringify({todo: row});
      }
      if (method === 'PATCH' && path === '/api/v1/modules/personal-todos/items/T') {
        const body = JSON.parse(payload);
        assert.equal(body.expected_version, 0, 'preflight must synthesize omitted zero revision onto PATCH');
        row = {...row, done_at: stamp, state_revision: 1};
        return JSON.stringify({todo: row});
      }
      throw new Error('Unexpected route: ' + method + ' ' + path);
    }
  };
  client.repository = new HubRepository({hubId: 'p', managerId: 'm'}, local, () => {}, 'm', transport);
  const w = createWorkspace();
  await w.open(client);
  assert.equal(w.items.length, 1);
  assert.equal(w.items[0].createdAt, stamp);
  assert.equal(await w.setDone(w.items[0], true, true), true);
  assert.deepEqual(
    calls.filter(([m, p]) => p.endsWith('/items/T')).map(([m, , b]) => [m, b]),
    [['GET', undefined], ['PATCH', {done: true, expected_version: 0}]]
  );
});

test('R31 legacy /api/v1/todos Undo binds expected_version on PATCH and rejects post-GET TOCTOU races', async t => {
  const local = await localStoreDatabase(t)('todo-legacy-undo-cas.db');
  const client = createClient(local);
  client.connected = true;
  client.generation = 1;
  client.profile.id = 'p';
  client.profile.manager = client.rosterDefaultId = 'm';
  client.managers = [ResourceRow.from({id: 'm', online: true}, 'manager')];
  const row = {id: 'T', manager: 'm', title: 'Legacy', state_revision: 0, created_at: stamp, updated_at: stamp};
  const patches = [];
  let raceBeforeUndoPatch = false;
  const transport = {
    close() {},
    async request(path, method, payload) {
      if (method === 'GET' && path.startsWith('/api/v1/todos?')) return JSON.stringify({todos: [row]});
      if (method === 'GET' && path === '/api/v1/todos/T?manager=m') return JSON.stringify({todo: row});
      if (method === 'PATCH' && path === '/api/v1/todos/T?manager=m') {
        const body = JSON.parse(payload);
        patches.push(body);
        if (raceBeforeUndoPatch) {
          raceBeforeUndoPatch = false;
          row.state_revision += 2;
        }
        if ('expected_version' in body && body.expected_version !== row.state_revision) {
          throw new HttpFailure(409, 'conflict');
        }
        if (body.done) row.done_at = stamp;
        else delete row.done_at;
        row.state_revision++;
        return JSON.stringify({todo: row});
      }
      throw new Error('Unexpected route: ' + method + ' ' + path);
    }
  };
  client.repository = new HubRepository({hubId: 'p', managerId: 'm'}, local, () => {}, 'm', transport);
  const w = createWorkspace();
  await w.open(client);
  assert.equal(w.source, 'legacy');
  const undo = await w.toggleDoneWithUndo(w.items[0], true);
  assert.equal(typeof undo, 'function');
  assert.deepEqual(patches[0], {done: true, expected_version: 0});
  raceBeforeUndoPatch = true;
  assert.equal(await undo(), false, 'post-GET TOCTOU race on legacy Undo must fail via expected_version 409');
  assert.deepEqual(patches[1], {done: false, expected_version: 1});
  assert.equal(row.done_at, stamp, 'conflicting legacy Undo must not revert the remote write');
  assert.equal(w.error, 'request_updated');
});

test('R31 core_tasks blocks TodoWorkspace completion writes and toggleCompletion routes reads through /api/v1/tasks/', async t => {
  const local = await localStoreDatabase(t)('todo-core-undo.db');
  const client = createClient(local);
  client.connected = true;
  client.generation = 1;
  client.profile.id = 'p';
  client.profile.manager = client.rosterDefaultId = 'm';
  client.managers = [ResourceRow.from({id: 'm', online: true, tasks_contracts_v1: true,
    tasks_write_routes_v1: true, module_features: []}, 'manager')];
  const seenPaths = [];
  const task = {id: 'task_1', manager: 'm', title: 'Core task', phase: 'active', created_at: stamp, updated_at: stamp};
  const transport = {
    close() {},
    async request(path, method) {
      seenPaths.push([method, path]);
      if (path.startsWith('/api/v1/todos')) throw new Error('Forbidden legacy route: ' + method + ' ' + path);
      if (method === 'GET' && path === '/api/v1/tasks/task_1?manager=m') return JSON.stringify({task});
      if (method === 'PATCH' && path === '/api/v1/tasks/task_1?manager=m') {
        return JSON.stringify({task: {...task, phase: 'done', done_at: stamp}});
      }
      throw new Error('Unexpected route: ' + method + ' ' + path);
    }
  };
  client.repository = new HubRepository({hubId: 'p', managerId: 'm'}, local, () => {}, 'm', transport);
  const w = createWorkspace();
  await w.open(client);
  assert.equal(w.source, 'core_tasks');
  const item = new TodoWorkspaceItem(task, 'm');
  w.items = [item];
  assert.equal(await w.toggleDoneWithUndo(item, true), undefined);
  // Directly exercise toggleCompletion with a live core_tasks owner snapshot to prove
  // its HTTP preflight and write both hit canonical /api/v1/tasks/{id} and never /api/v1/todos/{id}.
  const coreOwner = {
    binding: w.binding, ownerProfileId: client.profile.id, root: client, client, repo: client.repo(),
    rootGeneration: client.connectionGeneration(), rootScope: client.scope(),
    generation: client.connectionGeneration(), scope: client.scope(),
    revision: w.revision, groupId: client.profile.id, managerId: 'm', source: 'core_tasks',
    todoId: 'task_1', todoManagerId: 'm'
  };
  const updated = await w.toggleCompletion(coreOwner, item, true, false);
  assert.equal(updated, undefined, 'core_tasks write() remains fenced closed after canonical /api/v1/tasks/ preflight');
  assert.deepEqual(seenPaths, [['GET', '/api/v1/tasks/task_1?manager=m']]);
});

test('R31 40-seed deterministic delete-window model: teardown, reopen, failures and FloatingToastOverlay Undo preserve invariants', async t => {
  for (let seed = 1; seed <= 40; seed++) {
    let rng = (seed * 2654435761) >>> 0;
    const nextInt = max => {
      rng = (Math.imul(rng, 1664525) + 1013904223) >>> 0;
      return rng % max;
    };
    const fx = await fixture(t);
    const {w, client, rows, failedDeletes, makePage, tapToastAction, toast, advance, deleted, deleteAttempts} = fx;
    let activeWorkspace = w;
    let activePage = makePage(w);
    let nowMs = 0;
    const modelWindows = [];
    const ids = ['T', 'U', 'V'];
    if (nextInt(2) === 0) failedDeletes.add(ids[nextInt(ids.length)]);

    for (let step = 0; step < 18; step++) {
      const op = nextInt(6);
      if (op === 0 && activeWorkspace) {
        const visible = activeWorkspace.scopedItems();
        if (visible.length) {
          const target = visible[nextInt(visible.length)];
          activePage.stageTodoBatchDelete([target], client.connectionGeneration(), client.scope());
          modelWindows.push({id: target.id, dueAt: nowMs + 5200, undone: false, settled: false});
        }
      } else if (op === 1 && activeWorkspace) {
        activeWorkspace.close();
        activeWorkspace = undefined;
        activePage = undefined;
      } else if (op === 2 && !activeWorkspace) {
        activeWorkspace = createWorkspace();
        await activeWorkspace.open(client);
        activePage = makePage(activeWorkspace);
        const pendingIds = new Set(modelWindows.filter(x => !x.undone && !x.settled).map(x => x.id));
        for (const shown of activeWorkspace.scopedItems()) {
          assert.equal(pendingIds.has(shown.id), false, `seed ${seed}: reopened page exposed pending delete ${shown.id}`);
        }
      } else if (op === 3) {
        const dt = 600 + nextInt(2200);
        nowMs += dt;
        await advance(dt);
        for (const mw of modelWindows) {
          if (!mw.undone && !mw.settled && mw.dueAt <= nowMs) mw.settled = true;
        }
      } else if (op === 4) {
        // Real UI Undo tap via FloatingToastOverlay dismissal ordering.
        const hadUndoAction = typeof toast.current?.onAction === 'function';
        const expectedUndone = hadUndoAction
          ? modelWindows.filter(x => !x.undone && !x.settled && x.dueAt > nowMs)
          : [];
        tapToastAction();
        for (const mw of expectedUndone) mw.undone = true;
      } else if (op === 5 && activeWorkspace) {
        await activeWorkspace.refresh();
      }
    }
    // Drain all remaining timers to quiescence.
    await advance(10000);
    if (!activeWorkspace) {
      activeWorkspace = createWorkspace();
      await activeWorkspace.open(client);
    } else {
      await activeWorkspace.refresh();
    }
    // Strict invariants:
    // 1. Zero 404 DELETE attempts and exact per-ID wire DELETE count matching expired non-undone windows.
    assert.equal(fx.wire404Deletes, 0, `seed ${seed}: duplicate DELETE hit 404 on wire`);
    const expectedAttempts = modelWindows.filter(x => !x.undone).map(x => x.id).sort();
    assert.deepEqual([...deleteAttempts].sort(), expectedAttempts,
      `seed ${seed}: wire DELETE attempts (including 409/404) must match exact non-undone expired windows`);
    assert.equal(new Set(deleted).size, deleted.length, `seed ${seed}: duplicate DELETE emitted`);
    // 2. Every item whose Undo button was tapped before its deadline must survive unless re-staged & expired later.
    const shouldBeDeleted = new Set(
      modelWindows.filter(x => !x.undone && !failedDeletes.has(x.id)).map(x => x.id)
    );
    assert.deepEqual([...deleted].sort(), [...shouldBeDeleted].sort(),
      `seed ${seed}: server deletions must match exact non-undone, non-failed model windows`);
    // 3. Every failed delete ID survived intact on server and UI.
    for (const id of failedDeletes) {
      assert.equal(deleted.includes(id), false, `seed ${seed}: failed delete ${id} was recorded deleted`);
      assert.equal(rows.has(id), true, `seed ${seed}: failed delete ${id} disappeared from server`);
    }
    // 4. Final UI list matches server truth with zero stranded holds.
    assert.deepEqual(
      activeWorkspace.scopedItems().map(i => i.id).sort(),
      [...rows.keys()].sort(),
      `seed ${seed}: final UI items must match server truth with zero stranded holds`
    );
    t.mock.timers.reset();
  }
});
