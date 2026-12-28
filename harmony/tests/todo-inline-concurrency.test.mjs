import test from 'node:test';
import { readFileSync } from 'node:fs';
import { stripTypeScriptTypes } from 'node:module';
import assert from 'node:assert/strict';
import { localStoreDatabase } from './support/local-store-sqlite.mjs';
import { stopClientTimers, testFixture, waitForRequest } from './support/test-resources.mjs';

const { ClientModel } = await import('../entry/src/main/ets/models/ClientModel.ets');
const { HubRepository } = await import('../entry/src/main/ets/models/HubRepository.ets');
const { ResourceRow } = await import('../entry/src/main/ets/models/Wire.ets');
const { TodoWorkspace } = await import('../entry/src/main/ets/models/TodoWorkspace.ets');
const { PhoneTodoDetailEditor, todoDetailPatchAccepted } = await import('../entry/src/main/ets/models/PhoneTodoDetailEditor.ets');
const { writeResultUnknown } = await import('../entry/src/main/ets/core/TransportPolicy.ts');
const { HttpFailure } = await import('client-boundary:../platform/HubTransport');
const clientModel = testFixture(ClientModel, stopClientTimers);
const workspace = testFixture(TodoWorkspace, w => w.close());
const editor = testFixture(PhoneTodoDetailEditor, e => e.reset());
const stamp = '2026-12-27T15:30:00Z';

// Real repository, admission, view leases and SQLite. Only the wire is controlled.
// Model the Go port's separate Edit and Get, with both interleaving windows exposed.
async function fixture(t, extra = {}) {
  const local = await localStoreDatabase(t)('todo-inline.db');
  const client = clientModel(local);
  client.connected = true;
  client.generation = 1;
  client.profile.id = 'p';
  client.profile.manager = client.rosterDefaultId = 'm';
  client.managers = [ResourceRow.from({id: 'm', online: true, tasks_contracts_v1: true,
    tasks_write_routes_v1: true, module_features: ['module.personal-todos']}, 'manager')];
  const hooks = {}, calls = [];
  const row = {id: 'T', title: 'A', notes: 'old', state_revision: 1, created_at: stamp, updated_at: stamp, ...extra};
  function remote(change) { Object.assign(row, change); row.state_revision++; }
  const transport = {
    close() {},
    async request(path, method, payload, op, limit, timeout, headers) {
      assert.equal(path, '/api/v1/modules/personal-todos/items/T');
      assert.equal(headers?.['X-Persona-Manager'], 'm');
      const body = JSON.parse(payload || '{}');
      calls.push({method, body});
      if (method === 'GET') {
        await hooks.onGet?.();
        return JSON.stringify({item: row});
      }
      assert.equal(method, 'PATCH');
      await hooks.beforePatch?.();
      const {expected_version, ...fields} = body;
      if (expected_version !== undefined && row.state_revision !== expected_version) {
        // personal-todos/routes.go uses http.Error, which sends plain text plus a newline.
        const raw = hooks.raw409 ?? 'Conflict\n';
        const failure = new HttpFailure(409, 'http_error', writeResultUnknown(409, raw));
        failure.rawBody = raw;
        throw failure;
      }
      if ('due_at' in fields || 'due_date' in fields) { delete row.due_at; delete row.due_date; }
      remote(fields);
      await hooks.afterPatch?.();
      return JSON.stringify({item: row});
    }
  };
  client.repository = new HubRepository({hubId: 'p', managerId: 'm'}, local, () => {}, 'm', transport);
  const ref = ResourceRow.from({id: 'T', title: 'A', manager: 'm', item_type: 'personal'}, 'todo');
  async function open() {
    const w = workspace();
    await w.open(client, ref, false);
    assert.equal(w.source, 'personal_todos');
    assert.equal(w.error, '');
    assert.equal(w.draftReady, true);
    return w;
  }
  const w = await open(), e = editor();
  e.sync(w);
  const patches = () => calls.filter(call => call.method === 'PATCH').map(call => call.body);
  return {w, e, row, remote, open, hooks, calls, patches, client};
}

test('R09 inline title keeps the first focus through a push, re-focus, submit and blur', async t => {
  const {w, e, row, remote, open, patches} = await fixture(t);
  e.focus(w);
  e.type('C');
  remote({title: 'B'});
  await w.refresh();
  e.sync(w);
  assert.equal(e.title, 'C');
  e.focus(w);
  e.commitTitle(w);
  await e.finish(w);
  assert.deepEqual(patches(), []);
  assert.equal(row.title, 'B');
  assert.equal(w.editConflict?.titleConflict, true);
  assert.equal(w.titleDraft, 'C');
  assert.equal(w.editorOpen, true);
  w.close();
  const reopened = await open();
  assert.equal(reopened.titleDraft, 'C');
  reopened.beginEdit(reopened.selected);
  assert.equal(await reopened.save(), false);
  assert.equal(reopened.editConflict?.latest.title, 'B');
  assert.equal(reopened.resolveEditConflict(reopened.editConflict, true), true);
  assert.equal(await reopened.save(), true);
  assert.deepEqual(patches(), [{title: 'C', expected_version: 2}]);
});

test('R09 an unseen remote title is read before inline PATCH, including a legacy GET without a revision', async t => {
  const {w, e, row, patches} = await fixture(t);
  delete row.state_revision;
  e.focus(w);
  e.type('C');
  row.title = 'B';
  await e.finish(w);
  assert.deepEqual(patches(), []);
  assert.equal(w.selected.title, 'B');
  assert.equal(w.editConflict?.latest.title, 'B');
  assert.equal(w.titleDraft, 'C');
});

test('R09 a disjoint remote note is preserved and submits exactly one guarded title PATCH', async t => {
  const {w, e, row, remote, patches} = await fixture(t);
  e.focus(w);
  e.type('  C  ');
  remote({notes: 'other device'});
  e.commitTitle(w);
  await e.finish(w);
  assert.deepEqual(patches(), [{title: 'C', expected_version: 2}]);
  assert.deepEqual([w.error, w.selected.title, w.selected.notes, row.notes], ['', 'C', 'other device', 'other device']);
  w.beginEdit(w.selected);
  assert.equal(await w.save(), true);
  assert.equal(patches().length, 1);
});

test('R09 matching server value is a no-op and a malformed revision never downgrades to unconditional PATCH', async t => {
  const {w, e, row, patches} = await fixture(t);
  e.focus(w);
  e.type('B');
  row.title = 'B';
  await e.finish(w);
  assert.deepEqual(patches(), []);
  row.state_revision = '2';
  e.focus(w);
  e.type('C');
  await e.finish(w);
  assert.deepEqual(patches(), []);
  assert.equal(w.error, 'request_updated');
  assert.equal(w.titleDraft, 'C');
});

test('R09 ACK validation compares only business fields and still rejects divergent values', () => {
  assert.equal(todoDetailPatchAccepted({title: 'sent', expected_version: 0}, {title: 'sent', state_revision: 1}), true);
  assert.equal(todoDetailPatchAccepted({expected_version: 0}, {state_revision: 1}), false);
  assert.equal(todoDetailPatchAccepted({notes: 'sent', expected_version: 2}, {notes: 'other'}), false);
  assert.equal(todoDetailPatchAccepted({due_at: null, expected_version: 0}, {due_date: '2027-01-02'}), false);
});

for (const field of ['priority', 'due', 'remind']) {
  test('R09 a pushed change during ' + field + ' debounce preserves the local choice without sending or retrying', async t => {
    const {w, e, row, remote, patches} = await fixture(t);
    const plan = e.plan.copy();
    const when = Date.parse(stamp);
    if (field === 'priority') plan.priority = 'high';
    if (field === 'due') { plan.hasDue = true; plan.allDay = false; plan.due = when; }
    if (field === 'remind') { plan.hasReminder = true; plan.reminder = when; }
    e.change(w, plan, field);
    const change = field === 'priority' ? {priority: 'low'} :
      field === 'due' ? {due_date: '2027-01-02'} : {remind_at: '2026-12-29T08:00:00Z'};
    remote(change);
    await w.refresh();
    e.sync(w);
    await e.flush(w);
    await e.finish(w);
    assert.deepEqual(patches(), []);
    assert.deepEqual({...row, ...change}, row);
    assert.equal(w.error, 'request_updated');
    assert.equal(e.plan.priority, plan.priority);
    if (field === 'due') assert.equal(e.plan.due, when);
    if (field === 'remind') assert.equal(e.plan.reminder, when);
  });
}

test('R09 direct inline writes honor zero revision and use a fresh revision for the next field', async t => {
  const {w, patches} = await fixture(t, {state_revision: 0});
  assert.equal(await w.updateInlineDetail(w.selected, {priority: 'high'}), true);
  assert.equal(await w.updateInlineDetail(w.selected, {remind_at: stamp}), true);
  assert.deepEqual(patches(), [{priority: 'high', expected_version: 0}, {remind_at: stamp, expected_version: 1}]);
  assert.equal(w.error, '');
});

for (const surface of ['inline', 'sheet']) {
  for (const window of ['beforePatch', 'afterPatch']) {
    test('R09 ' + surface + ' ' + window + ' race exposes the current conflict on first save and keeps a recoverable draft', async t => {
      const {w, e, hooks, remote, row, open, patches, calls} = await fixture(t);
      const rival = window === 'beforePatch' ? 'B' : 'D';
      hooks[window] = () => remote({title: rival});
      if (surface === 'sheet') {
        w.beginEdit(w.selected);
        w.setTitleDraft('C');
        assert.equal(await w.save(), false);
      } else {
        e.focus(w);
        e.type('C');
        await e.finish(w);
      }
      assert.deepEqual(patches(), [{title: 'C', expected_version: 1}]);
      assert.equal(row.title, rival);
      assert.equal(w.selected.title, rival);
      assert.equal(w.editConflict?.latest.title, rival);
      assert.equal(w.titleDraft, 'C');
      assert.equal(w.error, 'request_updated');
      assert.equal(w.editorOpen, true);
      if (window === 'beforePatch') assert.equal(calls.at(-1).method, 'GET');
      w.close();
      assert.equal((await open()).titleDraft, 'C');
    });
  }
}

test('R09 reload remote then save before debounce does not resurrect the discarded title', async t => {
  const {w, open, remote, patches} = await fixture(t);
  w.beginEdit(w.selected);
  w.setTitleDraft('C');
  remote({title: 'B'});
  assert.equal(await w.save(), false);
  assert.equal(w.resolveEditConflict(w.editConflict, false), true);
  assert.equal(w.titleDraft, 'B');
  assert.equal(await w.save(), true);
  w.close();
  const reopened = await open();
  reopened.beginEdit(reopened.selected);
  assert.equal(reopened.titleDraft, 'B');
  assert.deepEqual(patches(), []);
});

test('R09 immediate save after an intermediate flush retires the persisted partial draft', async t => {
  const {w, open, row} = await fixture(t);
  w.beginEdit(w.selected);
  w.setNotesDraft('part');
  await w.flushSelectedDraft();
  w.setNotesDraft('final');
  assert.equal(await w.save(), true);
  assert.equal(row.notes, 'final');
  w.close();
  const reopened = await open();
  reopened.beginEdit(reopened.selected);
  assert.equal(reopened.notesDraft, 'final');
});

test('R09 cleanup must not overwrite or clear a different editor’s persisted draft', async t => {
  const {w, open, row} = await fixture(t);
  w.beginEdit(w.selected);
  w.setNotesDraft('part');
  await w.flushSelectedDraft();
  w.setNotesDraft('final');
  const other = await open();
  other.beginEdit(other.selected);
  other.setNotesDraft('keep another pane');
  await other.flushSelectedDraft();
  assert.equal(await w.save(), true);
  assert.equal(row.notes, 'final');
  w.close();
  other.close();
  assert.equal((await open()).notesDraft, 'keep another pane');
});

test('R09 a stale inline preflight cannot write after route retirement', async t => {
  const {w, e, hooks, patches} = await fixture(t);
  const first = Promise.withResolvers(), release = Promise.withResolvers();
  hooks.onGet = () => { first.resolve('GET'); return release.promise; };
  hooks.beforePatch = () => { first.resolve('PATCH'); };
  e.focus(w);
  e.type('C');
  const saving = e.finish(w);
  try {
    const event = await Promise.race([first.promise, saving.then(() => 'finished')]);
    assert.equal(event, 'GET', 'preflight must start before any PATCH or completion');
    assert.deepEqual(patches(), []);
    e.reset();
    w.close();
  } finally {
    release.resolve();
    await saving;
  }
  assert.deepEqual(patches(), []);
});

test('R09 journaled plain-text conflict remains the original HTTP failure and JSON still supplies the message', async t => {
  const {client, hooks} = await fixture(t);
  const send = () => client.repository.callPersonalTodo({
    method: 'PATCH', path: '/api/v1/modules/personal-todos/items/T', headers: {'X-Persona-Manager': 'm'},
    body: {title: 'local', expected_version: 0}
  });
  await assert.rejects(send(), error => error instanceof HttpFailure && error.status === 409 &&
    error.rawBody === 'Conflict\n' && !error.resultUnknown);
  hooks.raw409 = '{"code":"conflict","user_message":"another client"}';
  await assert.rejects(send(), error => error instanceof HttpFailure && error.status === 409 && error.userMessage === 'another client');
});

test('R09 inline ACK advances the clean title baseline before the remote client restores the original title', async t => {
  const {w, e, remote, row, patches} = await fixture(t);
  e.focus(w);
  e.type('C');
  await e.finish(w);
  assert.equal(row.title, 'C');
  remote({title: 'A'});
  await w.refresh();
  e.sync(w);
  w.beginEdit(w.selected);
  w.setNotesDraft('notes only');
  assert.equal(await w.save(), true);
  assert.equal(row.title, 'A');
  assert.deepEqual(patches().at(-1), {notes: 'notes only', expected_version: 3});
});

test('R09 an in-place row mutation cannot rewrite the first title baseline', async t => {
  const {w, e, remote, row, patches} = await fixture(t);
  e.focus(w);
  e.type('C');
  remote({title: 'B'});
  w.selected.title = 'B';
  e.sync(w);
  await e.finish(w);
  assert.deepEqual(patches(), []);
  assert.equal(row.title, 'B');
  assert.equal(w.editConflict?.titleConflict, true);
  assert.equal(w.titleDraft, 'C');
});

test('R09 queued plan edits cannot implicitly approve a conflict discovered by the preceding request', async t => {
  const {w, e, hooks, row, remote, patches} = await fixture(t);
  const started = Promise.withResolvers(), release = Promise.withResolvers();
  const pause = () => { started.resolve(); return release.promise; };
  hooks.onGet = pause;
  hooks.beforePatch = pause;
  const plan = e.plan.copy();
  plan.hasReminder = true;
  plan.reminder = Date.parse(stamp);
  e.change(w, plan, 'remind');
  const saving = e.flush(w);
  try {
    await waitForRequest(started.promise, saving);
    remote({remind_at: '2026-12-29T19:30:00Z'});
    const next = e.plan.copy();
    next.reminder = Date.parse('2026-12-30T12:30:00Z');
    e.change(w, next, 'remind');
  } finally {
    release.resolve();
    await saving;
  }
  assert.deepEqual(patches(), []);
  assert.equal(row.remind_at, '2026-12-29T19:30:00Z');
  assert.equal(e.plan.reminder, Date.parse('2026-12-30T12:30:00Z'));
  e.resolvePlan(w, true);
  await e.flush(w);
  assert.deepEqual(patches(), [{remind_at: '2026-12-30T12:30:00.000Z', expected_version: 2}]);
});

test('R09 failed refresh after a plan conflict retains the choice for explicit reload', async t => {
  const {w, e, hooks, row, remote, patches} = await fixture(t);
  hooks.beforePatch = () => {
    remote({priority: 'low'});
    hooks.onGet = () => { throw new HttpFailure(503, 'unavailable'); };
  };
  const plan = e.plan.copy();
  plan.priority = 'high';
  e.change(w, plan, 'priority');
  await e.flush(w);
  assert.equal(row.priority, 'low');
  assert.equal(e.plan.priority, 'high');
  hooks.onGet = undefined;
  await w.refresh();
  e.sync(w);
  e.resolvePlan(w, false);
  assert.equal(e.plan.priority, 'low');
  assert.equal(patches().length, 1);
});

// Execute the production menu and dialog handlers. Replace native presentation
// only, dispatching the registered monitor after the asynchronous model update.
function planForm(w, e) {
  const source = readFileSync(new URL('../entry/src/main/ets/components/PhoneTodoDetailForm.ets', import.meta.url), 'utf8');
  const menu = source.slice(source.indexOf('  private choose('), source.indexOf('  private isNeedsYou('));
  const review = source.slice(source.indexOf('  private planReviewText('), source.indexOf('  build()'));
  let notify;
  const handlers = (menu + review).replace(/@Monitor\(([^)]*)\)\s*(\w+)\(/g, (_, paths, name) => {
    if (paths.includes('editor.reviewFields')) notify = name;
    return name + '(';
  });
  const Form = new Function('tr', 'Haptics', 'return ' +
    stripTypeScriptTypes('class Form {' + handlers + '}'))(key => key, {selection() {}});
  const dialogs = [];
  const form = Object.assign(new Form(), {workspace: w, editor: e,
    getUIContext: () => ({showAlertDialog: options => dialogs.push(options)})});
  return {form, dialogs, changed: () => { if (notify) form[notify](); }};
}

test('R09 native plan dialog displays remote choice and reload never writes the discarded value', async t => {
  const {w, e, remote, patches} = await fixture(t);
  const {form, dialogs, changed} = planForm(w, e);
  form.choose('priority', 'high');
  remote({priority: 'low'});
  await e.flush(w);
  changed();
  changed();
  assert.deepEqual(patches(), []);
  assert.equal(dialogs.length, 1);
  assert.match(dialogs[0].message, /todo_detail_low/);
  assert.equal(dialogs[0].primaryButton.value, 'settings_conflict_reload');
  assert.equal(dialogs[0].secondaryButton.value, 'settings_conflict_overwrite');
  dialogs[0].primaryButton.action();
  dialogs[0].secondaryButton.action();
  await e.flush(w);
  assert.equal(e.plan.priority, 'low');
  assert.deepEqual(patches(), []);
});

test('R09 cancelling a native plan review keeps the draft and only the current reviewed version can be submitted', async t => {
  const {w, e, remote, patches} = await fixture(t);
  const {form, dialogs, changed} = planForm(w, e);
  form.choose('priority', 'high');
  remote({priority: 'low'});
  await e.flush(w);
  changed();
  assert.deepEqual(patches(), []);
  assert.equal(dialogs.length, 1);
  dialogs[0].cancel();
  form.choose('priority', '');
  assert.equal(e.plan.priority, 'high');
  assert.equal(dialogs.length, 2);
  dialogs[0].secondaryButton.action();
  await e.flush(w);
  assert.deepEqual(patches(), []);
  remote({priority: 'normal'});
  dialogs[1].secondaryButton.action();
  await e.flush(w);
  changed();
  assert.equal(dialogs.length, 3);
  assert.match(dialogs[2].message, /todo_detail_normal/);
  assert.deepEqual(patches(), []);
  dialogs[2].secondaryButton.action();
  await e.flush(w);
  assert.deepEqual(patches(), [{priority: 'high', expected_version: 3}]);
});

test('R09 title-only PATCH preserves original notes editBase when user edits notes concurrently with unseen remote notes', async t => {
  const {w, hooks, row, patches} = await fixture(t);
  w.beginEdit(w.selected);
  w.setTitleDraft('Title v2');
  const started = Promise.withResolvers(), release = Promise.withResolvers();
  hooks.beforePatch = () => { started.resolve(); return release.promise; };
  hooks.afterPatch = () => { row.notes = 'Remote notes'; };
  const saving = w.save();
  try {
    await waitForRequest(started.promise, saving);
    w.setNotesDraft('Local notes');
  } finally {
    release.resolve();
  }
  assert.equal(await saving, true);
  assert.equal(w.titleDraft, 'Title v2');
  assert.equal(w.notesDraft, 'Local notes');
  assert.equal(w.editorOpen, true);
  hooks.beforePatch = hooks.afterPatch = undefined;
  assert.equal(await w.save(), false, 'subsequent save must detect the remote notes conflict instead of silently overwriting');
  assert.equal(w.editConflict?.notesConflict, true);
  assert.equal(w.editConflict?.latest.notes, 'Remote notes');
  assert.equal(row.notes, 'Remote notes');
  assert.deepEqual(patches(), [{title: 'Title v2', expected_version: 1}]);
});

test('R09 chained A -> B -> A plan revert during in-flight PATCH sends both edits without dropping the revert', async t => {
  const {w, e, hooks, row, patches} = await fixture(t);
  const started = Promise.withResolvers(), release = Promise.withResolvers();
  let first = true;
  hooks.beforePatch = () => {
    if (!first) return;
    first = false;
    started.resolve();
    return release.promise;
  };
  const high = e.plan.copy();
  high.priority = 'high';
  e.change(w, high, 'priority');
  const saving = e.flush(w);
  try {
    await waitForRequest(started.promise, saving);
    const back = e.plan.copy();
    back.priority = '';
    e.change(w, back, 'priority');
  } finally {
    release.resolve();
    await saving;
  }
  assert.equal(w.error, '');
  assert.equal(row.priority, '');
  assert.deepEqual(patches(), [
    {priority: 'high', expected_version: 1},
    {priority: '', expected_version: 2}
  ]);
});

test('R09 sheet notes edit during inline title preflight retains both the pending inline title and the new notes', async t => {
  const {w, e, hooks, open, patches} = await fixture(t);
  const started = Promise.withResolvers(), release = Promise.withResolvers();
  hooks.onGet = () => { started.resolve(); return release.promise; };
  e.focus(w);
  e.type('Inline title');
  const saving = e.finish(w);
  try {
    await waitForRequest(started.promise, saving);
    w.setNotesDraft('Sheet note typed during preflight');
  } finally {
    release.resolve();
    await saving;
  }
  assert.deepEqual(patches(), []);
  assert.equal(w.titleDraft, 'Inline title');
  assert.equal(w.notesDraft, 'Sheet note typed during preflight');
  assert.equal(w.editorOpen, true);
  w.close();
  const reopened = await open();
  assert.equal(reopened.titleDraft, 'Inline title');
  assert.equal(reopened.notesDraft, 'Sheet note typed during preflight');
});

test('R09 typing before create-draft restore finishes adopts the disk baseline for CAS save', async t => {
  const {w, client} = await fixture(t);
  const key = 'todo:draft:' + JSON.stringify(['p', 'm', 'new']);
  await client.saveView(key, JSON.stringify({title: 'Stale create draft', notes: 'old'}));
  w.startCreate();
  w.setTitleDraft('Fresh typed title');
  await w.flushSelectedDraft();
  await new Promise(resolve => setImmediate(resolve));
  assert.equal(w.error, '');
  assert.equal(w.titleDraft, 'Fresh typed title');
  assert.deepEqual(JSON.parse(await client.loadView(key)), {title: 'Fresh typed title', notes: ''});
});

test('R09 pipelined CAS draft failure never poisons the confirmed baseline for subsequent writes', async t => {
  const {w, client} = await fixture(t);
  w.beginEdit(w.selected);
  w.setNotesDraft('saved-v0');
  await w.flushSelectedDraft();
  assert.equal(w.error, '');
  const origCapture = client.captureView.bind(client);
  let failNext = true;
  client.captureView = key => {
    const lease = origCapture(key);
    const cas = lease.compareAndWrite;
    return {
      ...lease,
      async compareAndWrite(expected, value) {
        if (failNext) {
          failNext = false;
          throw new Error('transient_io');
        }
        return cas(expected, value);
      }
    };
  };
  w.setNotesDraft('failed-v1');
  const first = w.flushSelectedDraft();
  w.setNotesDraft('recovered-v2');
  const second = w.flushSelectedDraft();
  await Promise.all([first, second]);
  const key = 'todo:draft:' + JSON.stringify(['p', 'm', 'T']);
  assert.equal(JSON.parse(await client.loadView(key)).notes, 'recovered-v2');
  client.captureView = origCapture;
});

for (const revertValue of ['', 'normal']) {
  test('R09 bundled due-date save with reverted priority (' + (revertValue || 'empty') + ') preserves priority planOrigin against concurrent remote priority', async t => {
    const {w, e, hooks, remote, row, patches} = await fixture(t, {priority: 'normal'});
    const dueWhen = Date.parse('2026-12-30T10:00:00Z');
    // User toggles priority normal -> high -> normal and also picks a due date in the same debounce window.
    const p1 = e.plan.copy(); p1.priority = 'high'; e.change(w, p1, 'priority');
    const p2 = e.plan.copy(); p2.priority = revertValue; e.change(w, p2, 'priority');
    const p3 = e.plan.copy(); p3.hasDue = true; p3.allDay = false; p3.due = dueWhen; e.change(w, p3, 'due');
    // Remote device concurrently sets priority to 'low' before our due-date PATCH runs.
    remote({priority: 'low'});
    const started = Promise.withResolvers(), release = Promise.withResolvers();
    let first = true;
    hooks.beforePatch = () => {
      if (!first) return;
      first = false;
      started.resolve();
      return release.promise;
    };
    const saving = e.flush(w);
    try {
      await waitForRequest(started.promise, saving);
      // While the due-date-only PATCH is in flight (before user ever sees remote 'low'),
      // user queues a priority edit back to 'high'.
      const p4 = e.plan.copy(); p4.priority = 'high'; e.change(w, p4, 'priority');
    } finally {
      release.resolve();
      await saving;
    }
    // Due-date PATCH succeeded (disjoint from remote priority), while the queued priority edit
    // MUST detect the conflict against original 'normal' planOrigin instead of silently overwriting 'low'.
    assert.deepEqual(patches(), [{due_at: new Date(dueWhen).toISOString(), expected_version: 2}]);
    assert.equal(row.priority, 'low');
    assert.equal(w.error, 'request_updated');
    assert.deepEqual(e.reviewFields, ['priority']);
  });
}

test('R09 inline title A -> B -> A revert during first preflight queues and restores A', async t => {
  const {w, e, hooks, row, patches} = await fixture(t);
  const started = Promise.withResolvers(), release = Promise.withResolvers();
  let first = true;
  hooks.onGet = () => {
    if (!first) return;
    first = false;
    started.resolve();
    return release.promise;
  };
  e.focus(w);
  e.type('B');
  e.commitTitle(w);
  const saving = e.flush(w);
  try {
    await waitForRequest(started.promise, saving);
    e.focus(w);
    e.type('A');
    e.commitTitle(w);
  } finally {
    release.resolve();
    await saving;
  }
  assert.equal(w.error, '');
  assert.equal(row.title, 'A');
  assert.equal(w.selected.title, 'A');
  assert.equal(e.title, 'A');
  assert.deepEqual(patches(), [
    {title: 'B', expected_version: 1},
    {title: 'A', expected_version: 2}
  ]);
});

test('R09 reopening and editing during async draft cleanup serializes behind clear and persists via CAS', async t => {
  const {w, client, row} = await fixture(t);
  w.beginEdit(w.selected);
  w.setNotesDraft('part');
  await w.flushSelectedDraft();
  w.setNotesDraft('final');
  const clearStarted = Promise.withResolvers(), clearRelease = Promise.withResolvers();
  const origCapture = client.captureView.bind(client);
  let interceptClear = true;
  client.captureView = key => {
    const lease = origCapture(key);
    const origClear = lease.clearIfUnchanged;
    return {
      ...lease,
      async clearIfUnchanged(expected) {
        if (interceptClear) {
          interceptClear = false;
          clearStarted.resolve();
          await clearRelease.promise;
        }
        return origClear(expected);
      }
    };
  };
  const saving = w.save();
  let flushing;
  try {
    await waitForRequest(clearStarted.promise, saving);
    assert.equal(row.notes, 'final');
    // Reopen and edit while the prior save's async draft cleanup is still in flight.
    w.beginEdit(w.selected);
    w.setNotesDraft('after-reopen');
    flushing = w.flushSelectedDraft();
  } finally {
    clearRelease.resolve();
    await saving;
    await flushing;
    client.captureView = origCapture;
  }
  assert.equal(w.error, '');
  const key = 'todo:draft:' + JSON.stringify(['p', 'm', 'T']);
  assert.equal(JSON.parse(await client.loadView(key)).notes, 'after-reopen');
});

test('R09 field pruned by todoInlineChanges when GET already matches remote does not advance planOrigin', async t => {
  const {w, e, hooks, remote, row, patches} = await fixture(t, {priority: 'normal'});
  const dueWhen = Date.parse('2026-12-30T10:00:00Z');
  // User changes priority normal -> high and picks a due date.
  const p1 = e.plan.copy(); p1.priority = 'high'; e.change(w, p1, 'priority');
  const p2 = e.plan.copy(); p2.hasDue = true; p2.allDay = false; p2.due = dueWhen; e.change(w, p2, 'due');
  // Remote device concurrently sets priority -> high before GET preflight.
  remote({priority: 'high'});
  const getStarted = Promise.withResolvers(), getRelease = Promise.withResolvers();
  let firstGet = true;
  hooks.onGet = () => {
    if (!firstGet) return;
    firstGet = false;
    getStarted.resolve();
    return getRelease.promise;
  };
  // After the due-only PATCH lands, remote updates priority -> low before any follow-up runs.
  let afterOnce = true;
  hooks.afterPatch = () => {
    if (!afterOnce) return;
    afterOnce = false;
    remote({priority: 'low'});
  };
  const saving = e.flush(w);
  try {
    await waitForRequest(getStarted.promise, saving);
    // During GET preflight, user reverts priority back to '' (normal).
    const revert = e.plan.copy(); revert.priority = ''; e.change(w, revert, 'priority');
  } finally {
    getRelease.resolve();
    await saving;
  }
  // Wire PATCH sent ONLY due_at (priority was pruned by todoInlineChanges as already matching remote 'high'),
  // so planOrigin.priority stayed 'normal' and the queued revert '' never overwrites remote 'low'.
  assert.deepEqual(patches(), [{due_at: new Date(dueWhen).toISOString(), expected_version: 2}]);
  assert.equal(row.priority, 'low');

  // Verify the same invariant when the user queues a non-origin priority ('urgent') while remote moved to 'low':
  // planOrigin stayed 'normal', so conflict review triggers instead of overwriting 'low'.
  const fx2 = await fixture(t, {priority: 'normal'});
  const q1 = fx2.e.plan.copy(); q1.priority = 'high'; fx2.e.change(fx2.w, q1, 'priority');
  const q2 = fx2.e.plan.copy(); q2.hasDue = true; q2.allDay = false; q2.due = dueWhen; fx2.e.change(fx2.w, q2, 'due');
  fx2.remote({priority: 'high'});
  const g2 = Promise.withResolvers(), r2 = Promise.withResolvers();
  let fg2 = true;
  fx2.hooks.onGet = () => { if (!fg2) return; fg2 = false; g2.resolve(); return r2.promise; };
  let ap2 = true;
  fx2.hooks.afterPatch = () => { if (!ap2) return; ap2 = false; fx2.remote({priority: 'low'}); };
  const s2 = fx2.e.flush(fx2.w);
  try {
    await waitForRequest(g2.promise, s2);
    const next = fx2.e.plan.copy(); next.priority = 'urgent'; fx2.e.change(fx2.w, next, 'priority');
  } finally {
    r2.resolve();
    await s2;
  }
  assert.deepEqual(fx2.patches(), [{due_at: new Date(dueWhen).toISOString(), expected_version: 2}]);
  assert.equal(fx2.row.priority, 'low');
  assert.equal(fx2.w.error, 'request_updated');
  assert.deepEqual(fx2.e.reviewFields, ['priority']);
});

for (const mode of ['conflict', 'offline']) {
  test('R09 failed B preflight (' + mode + ') during A -> B -> A revert never retains discarded B in titleDraft', async t => {
    const {w, e, hooks, remote, row, open, patches} = await fixture(t);
    const started = Promise.withResolvers(), release = Promise.withResolvers();
    let firstGet = true;
    hooks.onGet = async () => {
      if (!firstGet) return;
      firstGet = false;
      started.resolve();
      await release.promise;
      if (mode === 'offline') throw new HttpFailure(503, 'unavailable');
      remote({title: 'C'});
    };
    e.focus(w);
    e.type('B');
    e.commitTitle(w);
    const saving = e.flush(w);
    try {
      await waitForRequest(started.promise, saving);
      // User reverts B -> A while B's preflight is still in flight.
      e.focus(w);
      e.type('A');
      e.commitTitle(w);
    } finally {
      release.resolve();
      await saving;
    }
    assert.deepEqual(patches(), []);
    assert.equal(w.editorOpen, false, 'discarded B must not open conflict editor');
    assert.notEqual(w.titleDraft, 'B', 'discarded B must not be retained in titleDraft');
    // Subsequent notes-only save must NEVER submit discarded B.
    w.beginEdit(w.selected);
    w.setNotesDraft('notes only after ' + mode);
    assert.equal(await w.save(), true);
    const expectedTitle = mode === 'conflict' ? 'C' : 'A';
    const expectedVersion = mode === 'conflict' ? 2 : 1;
    assert.equal(row.title, expectedTitle);
    assert.deepEqual(patches(), [{notes: 'notes only after ' + mode, expected_version: expectedVersion}]);
    // Reopening from SQLite must also not resurrect discarded B.
    w.close();
    const reopened = await open();
    assert.notEqual(reopened.titleDraft, 'B');
  });
}

async function listFixture(t, items) {
  const local = await localStoreDatabase(t)('todo-draft-restore.db');
  const client = clientModel(local);
  client.connected = true;
  client.generation = 1;
  client.profile.id = 'p';
  client.profile.manager = client.rosterDefaultId = 'm';
  client.managers = [ResourceRow.from({id: 'm', online: true, tasks_contracts_v1: true,
    tasks_write_routes_v1: true, module_features: ['module.personal-todos']}, 'manager')];
  const byId = new Map(items.map(item => [item.id, {...item}]));
  const patches = [];
  const transport = {
    close() {},
    async request(path, method, payload) {
      if (method === 'GET' && path === '/api/v1/modules/personal-todos/items') {
        return JSON.stringify({items: [...byId.values()].map(r => ({...r}))});
      }
      const id = path.split('/').at(-1);
      const row = byId.get(id);
      assert.ok(row, 'unexpected item ' + path);
      if (method === 'GET') return JSON.stringify({item: {...row}});
      assert.equal(method, 'PATCH');
      const body = JSON.parse(payload || '{}');
      patches.push({id, body});
      const {expected_version, ...fields} = body;
      if (expected_version !== undefined && row.state_revision !== expected_version) {
        throw new HttpFailure(409, 'http_error', false);
      }
      Object.assign(row, fields);
      row.state_revision++;
      return JSON.stringify({item: {...row}});
    }
  };
  client.repository = new HubRepository({hubId: 'p', managerId: 'm'}, local, () => {}, 'm', transport);
  const w = workspace();
  await w.open(client);
  assert.equal(w.source, 'personal_todos');
  return {w, client, byId, patches};
}

test('R09 loadView rejection falls back to canonical detail edit base so beginEdit and CAS save succeed', async t => {
  const {w, client, byId, patches} = await listFixture(t, [
    {id: 'T1', title: 'List stale', notes: 'Stale notes', state_revision: 1, created_at: stamp, updated_at: stamp}
  ]);
  // Server advances canonical detail before the user taps Edit.
  byId.get('T1').title = 'Canonical A';
  byId.get('T1').notes = 'Canonical notes';
  byId.get('T1').state_revision = 2;
  const draftKey = 'todo:draft:' + JSON.stringify(['p', 'm', 'T1']);
  const origLoadView = client.loadView.bind(client);
  let failOnce = true;
  client.loadView = async key => {
    if (key === draftKey && failOnce) {
      failOnce = false;
      throw new Error('sqlite_busy');
    }
    return origLoadView(key);
  };
  w.beginEdit(w.items[0]);
  await new Promise(resolve => setImmediate(resolve));
  await new Promise(resolve => setImmediate(resolve));
  assert.equal(w.error, 'draft_restore_failed');
  assert.equal(w.draftReady, true);
  assert.equal(w.editorOpen, true);
  assert.equal(w.titleDraft, 'Canonical A');
  assert.equal(w.notesDraft, 'Canonical notes');
  w.setNotesDraft('Edited after restore error');
  assert.equal(await w.save(), true);
  assert.equal(w.error, '');
  assert.equal(w.editorOpen, false);
  assert.deepEqual(patches, [{id: 'T1', body: {notes: 'Edited after restore error', expected_version: 2}}]);
  assert.equal(byId.get('T1').title, 'Canonical A');
  assert.equal(byId.get('T1').notes, 'Edited after restore error');
});

test('R09 corrupt JSON draft falls back to canonical detail, enforces CAS conflict review, and clears corrupt bytes on save', async t => {
  const {w, client, byId, patches} = await listFixture(t, [
    {id: 'T1', title: 'Alpha', notes: 'old', state_revision: 1, created_at: stamp, updated_at: stamp}
  ]);
  const draftKey = 'todo:draft:' + JSON.stringify(['p', 'm', 'T1']);
  await client.saveView(draftKey, '{"title":');
  await w.openRow(w.items[0]);
  assert.equal(w.error, 'draft_restore_failed');
  assert.equal(w.draftReady, true);
  assert.equal(w.titleDraft, 'Alpha');
  assert.equal(w.notesDraft, 'old');
  w.beginEdit(w.selected);
  assert.equal(w.editorOpen, true);
  // Concurrent remote edit while user edits after corrupt-draft fallback must still trigger conflict review.
  byId.get('T1').notes = 'Remote notes';
  byId.get('T1').state_revision = 2;
  w.setNotesDraft('Local notes');
  assert.equal(await w.save(), false);
  assert.equal(w.error, 'request_updated');
  assert.equal(w.editConflict?.notesConflict, true);
  assert.deepEqual(patches, []);
  // Resolve by keeping local draft and save: succeeds with CAS and clears corrupt stored draft.
  assert.equal(w.resolveEditConflict(w.editConflict, true), true);
  assert.equal(await w.save(), true);
  assert.deepEqual(patches, [{id: 'T1', body: {notes: 'Local notes', expected_version: 2}}]);
  assert.equal(await client.loadView(draftKey), '');
  // Subsequent reopen succeeds cleanly without repeating draft_restore_failed.
  await w.openRow(w.selected);
  assert.equal(w.error, '');
  assert.equal(w.draftReady, true);
  assert.equal(w.notesDraft, 'Local notes');

  // Immediate save without prior flush also clears raw corrupt bytes via clearIfUnchanged.
  await client.saveView(draftKey, '{truncated');
  await w.openRow(w.selected);
  assert.equal(w.error, 'draft_restore_failed');
  assert.equal(w.draftReady, true);
  w.beginEdit(w.selected);
  w.setNotesDraft('Immediate save clears corrupt');
  assert.equal(await w.save(), true);
  assert.equal(await client.loadView(draftKey), '');
  await w.openRow(w.selected);
  assert.equal(w.error, '');
});

test('R09 corrupt-draft fallback cleanup never clobbers a newer valid draft written by another pane', async t => {
  const {w, client, byId} = await listFixture(t, [
    {id: 'T1', title: 'Alpha', notes: 'old', state_revision: 1, created_at: stamp, updated_at: stamp}
  ]);
  const draftKey = 'todo:draft:' + JSON.stringify(['p', 'm', 'T1']);
  await client.saveView(draftKey, '{"corrupt');
  await w.openRow(w.items[0]);
  assert.equal(w.error, 'draft_restore_failed');
  assert.equal(w.draftReady, true);
  // Another pane replaces the corrupt entry with a valid draft before this pane saves.
  const otherDraft = JSON.stringify({title: 'Other pane', notes: 'keep', base: {title: 'Alpha', notes: 'old'}});
  await client.saveView(draftKey, otherDraft);
  w.beginEdit(w.selected);
  w.setNotesDraft('Pane 1 saved');
  assert.equal(await w.save(), true);
  assert.equal(byId.get('T1').notes, 'Pane 1 saved');
  assert.equal(await client.loadView(draftKey), otherDraft);
});

for (const failureKind of ['reject', 'corrupt']) {
  test('R09 stale failed loadView (' + failureKind + ') from a previous todo or reopen never clobbers the active todo', async t => {
    const {w, client} = await listFixture(t, [
      {id: 'T1', title: 'One', notes: 'n1', state_revision: 1, created_at: stamp, updated_at: stamp},
      {id: 'T2', title: 'Two', notes: 'n2', state_revision: 1, created_at: stamp, updated_at: stamp}
    ]);
    const key1 = 'todo:draft:' + JSON.stringify(['p', 'm', 'T1']);
    const origLoadView = client.loadView.bind(client);
    const gate = Promise.withResolvers();
    let intercepted = false;
    client.loadView = async key => {
      if (key === key1 && !intercepted) {
        intercepted = true;
        return gate.promise;
      }
      return origLoadView(key);
    };
    const opening1 = w.openRow(w.items[0]);
    await new Promise(resolve => setImmediate(resolve));
    // Switch to T2 while T1's loadView is still pending.
    await w.openRow(w.items[1]);
    assert.equal(w.selected.id, 'T2');
    assert.equal(w.error, '');
    assert.equal(w.draftReady, true);
    assert.equal(w.titleDraft, 'Two');
    // Settle stale T1 loadView with error or corrupt JSON.
    if (failureKind === 'reject') gate.reject(new Error('stale_io_error'));
    else gate.resolve('{"corrupt');
    await opening1;
    assert.equal(w.selected.id, 'T2');
    assert.equal(w.error, '');
    assert.equal(w.draftReady, true);
    assert.equal(w.titleDraft, 'Two');
    assert.equal(w.notesDraft, 'n2');

    // Same-todo reopen race: stale first openRow(T1) fails after second openRow(T1) succeeded.
    const gate2 = Promise.withResolvers();
    let intercepted2 = false;
    client.loadView = async key => {
      if (key === key1 && !intercepted2) {
        intercepted2 = true;
        return gate2.promise;
      }
      return origLoadView(key);
    };
    const firstOpen = w.openRow(w.items[0]);
    await new Promise(resolve => setImmediate(resolve));
    await w.openRow(w.items[0]);
    w.setNotesDraft('Live edit on reopen');
    if (failureKind === 'reject') gate2.reject(new Error('stale_same_row'));
    else gate2.resolve('{broken');
    await firstOpen;
    assert.equal(w.selected.id, 'T1');
    assert.equal(w.error, '');
    assert.equal(w.draftReady, true);
    assert.equal(w.notesDraft, 'Live edit on reopen');
  });
}

test('R09 live edit typed before failed loadView settles is preserved, rebases untouched canonical fields, and saves with CAS', async t => {
  const {w, client, byId, patches} = await listFixture(t, [
    {id: 'T1', title: 'Stale title', notes: 'n1', state_revision: 1, created_at: stamp, updated_at: stamp}
  ]);
  byId.get('T1').title = 'Fresh server title';
  byId.get('T1').state_revision = 2;
  const key1 = 'todo:draft:' + JSON.stringify(['p', 'm', 'T1']);
  const origLoadView = client.loadView.bind(client);
  const gate = Promise.withResolvers();
  let blocked = true;
  client.loadView = async key => {
    if (key === key1 && blocked) {
      blocked = false;
      return gate.promise;
    }
    return origLoadView(key);
  };
  const opening = w.openRow(w.items[0]);
  await new Promise(resolve => setImmediate(resolve));
  await new Promise(resolve => setImmediate(resolve));
  w.setNotesDraft('Typed before loadView failed');
  gate.reject(new Error('transient_io'));
  await opening;
  assert.equal(w.error, 'draft_restore_failed');
  assert.equal(w.draftReady, true);
  assert.equal(w.titleDraft, 'Fresh server title');
  assert.equal(w.notesDraft, 'Typed before loadView failed');
  assert.equal(await w.save(), true);
  assert.deepEqual(patches, [{id: 'T1', body: {notes: 'Typed before loadView failed', expected_version: 2}}]);
  assert.equal(byId.get('T1').title, 'Fresh server title');
});

test('R09 rejected loadView fallback never lazily adopts or overwrites another pane’s valid draft', async t => {
  const {w, client, byId, patches} = await listFixture(t, [
    {id: 'T1', title: 'Alpha', notes: 'old', state_revision: 1, created_at: stamp, updated_at: stamp}
  ]);
  const draftKey = 'todo:draft:' + JSON.stringify(['p', 'm', 'T1']);
  const origLoadView = client.loadView.bind(client);
  let failOnce = true;
  client.loadView = async key => {
    if (key === draftKey && failOnce) {
      failOnce = false;
      throw new Error('sqlite_busy');
    }
    return origLoadView(key);
  };
  await w.openRow(w.items[0]);
  assert.equal(w.error, 'draft_restore_failed');
  assert.equal(w.draftReady, true);
  // Another pane writes a valid draft while this pane fell back from a rejected loadView.
  const otherDraft = JSON.stringify({title: 'Other pane', notes: 'do not clobber', base: {title: 'Alpha', notes: 'old'}});
  await client.saveView(draftKey, otherDraft);
  w.beginEdit(w.selected);
  w.setNotesDraft('Fallback pane edit');
  await w.flushSelectedDraft();
  assert.equal(await origLoadView(draftKey), otherDraft, 'flushSelectedDraft must not adopt or overwrite another pane draft');
  assert.equal(await w.save(), true);
  assert.deepEqual(patches, [{id: 'T1', body: {notes: 'Fallback pane edit', expected_version: 1}}]);
  assert.equal(byId.get('T1').notes, 'Fallback pane edit');
  assert.equal(await origLoadView(draftKey), otherDraft, 'save cleanup must not delete another pane draft');
});

test('R09 oversized valid draft (response_too_large) reports restore failure, stays editable, and preserves stored bytes', async t => {
  const {w, client, byId, patches} = await listFixture(t, [
    {id: 'T1', title: 'Alpha', notes: 'old', state_revision: 1, created_at: stamp, updated_at: stamp}
  ]);
  const draftKey = 'todo:draft:' + JSON.stringify(['p', 'm', 'T1']);
  const oversized = JSON.stringify({
    title: 'Oversized valid draft',
    notes: 'x'.repeat(4 * 1024 * 1024 + 64),
    base: {title: 'Alpha', notes: 'old'}
  });
  await client.saveView(draftKey, oversized);
  await w.openRow(w.items[0]);
  assert.equal(w.error, 'draft_restore_failed');
  assert.equal(w.draftReady, true);
  assert.equal(w.titleDraft, 'Alpha');
  assert.equal(w.notesDraft, 'old');
  w.beginEdit(w.selected);
  assert.equal(w.editorOpen, true);
  w.setNotesDraft('Edited after oversized restore error');
  await w.flushSelectedDraft();
  assert.equal(await client.loadView(draftKey), oversized, 'flushSelectedDraft must not overwrite oversized valid draft');
  assert.equal(await w.save(), true);
  assert.deepEqual(patches, [{id: 'T1', body: {notes: 'Edited after oversized restore error', expected_version: 1}}]);
  assert.equal(byId.get('T1').notes, 'Edited after oversized restore error');
  assert.equal(await client.loadView(draftKey), oversized, 'save cleanup must not delete oversized valid draft');
});
