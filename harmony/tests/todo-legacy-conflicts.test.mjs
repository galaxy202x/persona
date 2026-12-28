import test from 'node:test';
import assert from 'node:assert/strict';
import { localStoreDatabase } from './support/local-store-sqlite.mjs';
import { stopClientTimers, testFixture } from './support/test-resources.mjs';

const { ClientModel } = await import('../entry/src/main/ets/models/ClientModel.ets');
const { HubRepository } = await import('../entry/src/main/ets/models/HubRepository.ets');
const { ResourceRow } = await import('../entry/src/main/ets/models/Wire.ets');
const { TodoWorkspace } = await import('../entry/src/main/ets/models/TodoWorkspace.ets');
const { PhoneTodoDetailEditor } = await import('../entry/src/main/ets/models/PhoneTodoDetailEditor.ets');
const { buildPersonalTodoDelegateRequest, parsePersonalTodoHandoffResult } = await import('../entry/src/main/ets/core/PersonalTodos.ts');
const { HttpFailure } = await import('client-boundary:../platform/HubTransport');
const model = testFixture(ClientModel, stopClientTimers);
const workspace = testFixture(TodoWorkspace, w => w.close());
const editor = testFixture(PhoneTodoDetailEditor, e => e.reset());
const stamp = '2026-12-27T15:30:00Z';
const id = 'todo A+1', item = '/' + encodeURIComponent(id);
const primary = '/api/v1/modules/personal-todos/items', legacy = '/api/v1/todos';

// Route availability changes after opening a canonical row. Exercise the actual
// legacy transport retry, journal, item decoder, field merge and draft storage.
async function open(t, revision = 1, scheduleOnly = false) {
  const local = await localStoreDatabase(t)('todo-legacy.db'), client = model(local);
  client.connected = true;
  client.generation = 1;
  client.profile.id = 'p';
  client.profile.manager = client.rosterDefaultId = 'm';
  client.managers = [ResourceRow.from({id: 'm', online: true, tasks_contracts_v1: true,
    tasks_write_routes_v1: true, module_features: ['module.personal-todos']}, 'manager')];
  const row = {id, manager: 'm', title: 'A', notes: 'old', created_at: stamp, updated_at: stamp, state_revision: revision};
  const requests = [], absent = new Set(), hooks = {};
  const transport = {
    close() {},
    async request(path, verb, payload, op, limit, timeout, headers) {
      const body = JSON.parse(payload || '{}');
      requests.push({path, verb, body, op, manager: headers?.['X-Persona-Manager']});
      const wide = path.startsWith(legacy);
      if (!wide && absent.has(verb)) throw hooks.refusal ?? new HttpFailure(404, 'route_not_found');
      const prefix = wide ? legacy : primary;
      assert.equal(path, verb === 'POST' ? prefix : prefix + item);
      if (verb === 'PATCH') {
        hooks.beforeEdit?.(row);
        const {expected_version, ...fields} = body;
        if (expected_version !== undefined && expected_version !== row.state_revision) {
          const failure = new HttpFailure(409, 'version_conflict');
          failure.rawBody = JSON.stringify({code: 'version_conflict', current_version: row.state_revision});
          throw failure;
        }
        Object.assign(row, fields);
        row.state_revision++;
        hooks.afterEdit?.(row);
      }
      const data = verb === 'POST' ? {...row, ...body, id: 'created'} : {...row};
      if (!wide && scheduleOnly) data.schedule_only = true;
      if (wide && data.state_revision === 0) delete data.state_revision; // Go Todo uses omitempty.
      const reply = wide ? {todo: data} : {item: data};
      return JSON.stringify(hooks.reply?.(verb, reply) ?? reply);
    }
  };
  client.repository = new HubRepository({hubId: 'p', managerId: 'm'}, local, () => {}, 'm', transport);
  const w = workspace(), e = editor();
  await w.open(client, ResourceRow.from({id, manager: 'm', title: 'A', item_type: 'personal'}, 'todo'), false);
  assert.equal(w.draftReady, true);
  assert.equal(w.source, 'personal_todos');
  e.sync(w);
  requests.length = 0;
  absent.add('GET').add('PATCH').add('POST');
  const save = async surface => {
    if (surface === 'inline') {
      e.focus(w);
      e.type('C');
      await e.finish(w);
      return !w.error;
    }
    w.beginEdit(w.selected);
    w.setTitleDraft('C');
    return w.save();
  };
  const patches = () => requests.filter(r => r.verb === 'PATCH');
  return {client, w, e, row, hooks, absent, requests, save, patches};
}

for (const surface of ['sheet', 'inline']) {
  test('R37 ' + surface + ' preserves the encoded ID, manager, body and journal receipt across a real N-1 fallback', async t => {
    const {w, row, save, requests, patches} = await open(t);
    row.notes = 'another device';
    row.state_revision = 7;
    assert.equal(await save(surface), true);
    assert.deepEqual(requests.map(r => [r.verb, r.path]), [
      ['GET', primary + item], ['GET', legacy + item], ['PATCH', primary + item], ['PATCH', legacy + item]
    ]);
    assert.ok(requests.every(r => r.manager === 'm'));
    const [first, retry] = patches();
    assert.ok(first.op);
    assert.equal(retry.op, first.op);
    assert.deepEqual(first.body, {title: 'C', expected_version: 7});
    assert.deepEqual(retry.body, first.body);
    assert.deepEqual([w.selected.id, w.selected.title, w.selected.notes, w.error], [id, 'C', 'another device', '']);
  });

  test('R37 ' + surface + ' retains local draft and does not replay a wide 409', async t => {
    const {w, save, hooks, patches, requests} = await open(t);
    hooks.beforeEdit = row => { row.title = 'B'; row.state_revision++; };
    assert.equal(await save(surface), false);
    assert.equal(w.error, 'request_updated');
    assert.equal(w.editConflict?.latest.title, 'B');
    assert.equal(w.titleDraft, 'C');
    assert.equal(w.editorOpen, true);
    assert.equal(patches().length, 2);
    assert.deepEqual(requests.slice(-2).map(r => r.verb), ['GET', 'GET']);
  });
}

test('R37 an omitted zero in a legacy row is still a guarded edit', async t => {
  const {save, patches} = await open(t, 0);
  assert.equal(await save('inline'), true);
  assert.deepEqual(patches().map(r => r.body.expected_version), [0, 0]);
});

test('R37 a module without advertised versions remains compatible even when only the PATCH falls back', async t => {
  const {save, absent, hooks, patches} = await open(t);
  absent.delete('GET');
  hooks.reply = (verb, response) => { if (verb === 'GET') delete response.item.state_revision; };
  assert.equal(await save('sheet'), true);
  assert.deepEqual(patches().map(r => r.body), [{title: 'C'}, {title: 'C'}]);
});

test('R37 a legacy preflight does not force a working module PATCH onto the old route', async t => {
  const {save, absent, patches} = await open(t);
  absent.delete('PATCH');
  assert.equal(await save('sheet'), true);
  assert.deepEqual(patches().map(r => [r.path, r.body]), [[primary + item, {title: 'C', expected_version: 1}]]);
});

test('R37 a wide ACK with the right ID and a different submitted field must not clear the sheet', async t => {
  const {save, hooks, w} = await open(t);
  hooks.afterEdit = row => { row.title = 'D'; row.state_revision++; };
  assert.equal(await save('sheet'), false);
  assert.equal(w.editConflict?.latest.title, 'D');
  assert.equal(w.titleDraft, 'C');
  assert.equal(w.editorOpen, true);
});

test('R37 a fallback collection create accepts only the returned wide row and keeps its assigned ID', async t => {
  const {w, requests} = await open(t);
  w.startCreate();
  w.setTitleDraft('created locally');
  assert.equal(await w.save(), true);
  assert.equal(w.selected.id, 'created');
  assert.deepEqual(requests.map(r => [r.verb, r.path]), [['POST', primary], ['POST', legacy]]);
});

test('R37 invalid GET identity, malformed version and conflicting envelopes fail closed', async t => {
  const {w, hooks, patches, save} = await open(t);
  for (const bad of [{id: 'wrong'}, {manager: 'wrong'}, {state_revision: '1'}, {state_revision: null}]) {
    hooks.reply = (verb, response) => { if (verb === 'GET') Object.assign(response.todo, bad); };
    assert.equal(await save('sheet'), false);
    assert.equal(w.selected.id, id);
    assert.deepEqual(patches(), []);
  }
  hooks.reply = (verb, response) => ({...response, item: {...response.todo, id: 'wrong'}});
  assert.equal(await save('sheet'), false);
  assert.deepEqual(patches(), []);
});

test('R37 incorrect legacy acknowledgement identity leaves the original item and draft intact', async t => {
  const {w, hooks, patches, save} = await open(t);
  hooks.reply = (verb, response) => { if (verb === 'PATCH') response.todo.id = 'another'; };
  assert.equal(await save('inline'), false);
  assert.equal(patches().length, 2);
  assert.equal(w.selected.id, id);
  assert.equal(w.titleDraft, 'C');
});

test('R37 business 404 and module-only delegation or handoff do not acquire a legacy twin', async t => {
  const {w, row, hooks, save, requests, client} = await open(t);
  hooks.refusal = new HttpFailure(404, 'item_not_found');
  assert.equal(await save('sheet'), false);
  assert.equal(w.error, 'todo_gone');
  assert.deepEqual(requests.map(r => r.path), [primary + item]);
  hooks.refusal = undefined;
  await assert.rejects(client.repository.callPersonalTodo(buildPersonalTodoDelegateRequest('m', id)),
    e => e instanceof HttpFailure && e.code === 'route_not_found');
  assert.deepEqual(requests.map(r => r.path), [primary + item, primary + item + '/delegate']);
  assert.throws(() => parsePersonalTodoHandoffResult({todo: row, session: {machine_id: 'a', session_id: 'b'}, reused: false}, id),
    /invalid_personal_todos_response/);
});

test('R37 a wide scheduling ACK cannot make a module schedule-only item editable as a task', async t => {
  const {w, e, patches} = await open(t, 3, true);
  assert.equal(w.selected.scheduleOnly, true);
  const plan = e.plan.copy();
  plan.priority = 'high';
  e.change(w, plan, 'priority');
  await e.flush(w);
  assert.equal(w.error, '');
  assert.equal(w.selected.priority, 'high');
  assert.equal(w.selected.scheduleOnly, true);
  await w.refresh();
  assert.equal(w.selected.scheduleOnly, true);
  assert.equal(await w.updateInlineDetail(w.selected, {title: 'unintended'}), false);
  assert.deepEqual(patches().map(r => r.body), [
    {priority: 'high', expected_version: 3}, {priority: 'high', expected_version: 3}
  ]);
});

test('R37 cold detail fallback onto legacy {todo} preserves initialRow schedule_only', async t => {
  const local = await localStoreDatabase(t)('todo-legacy-cold.db'), client = model(local);
  client.connected = true;
  client.generation = 1;
  client.profile.id = 'p';
  client.profile.manager = client.rosterDefaultId = 'm';
  client.managers = [ResourceRow.from({id: 'm', online: true, tasks_contracts_v1: true,
    tasks_write_routes_v1: true, module_features: ['module.personal-todos']}, 'manager')];
  const row = {id, manager: 'm', title: 'A', notes: 'old', created_at: stamp, updated_at: stamp, state_revision: 2};
  const requests = [];
  const transport = {
    close() {},
    async request(path, verb) {
      requests.push([verb, path]);
      if (path.startsWith(primary)) throw new HttpFailure(404, 'route_not_found');
      assert.equal(path, legacy + item);
      return JSON.stringify({todo: row});
    }
  };
  client.repository = new HubRepository({hubId: 'p', managerId: 'm'}, local, () => {}, 'm', transport);
  const w = workspace();
  await w.open(client, ResourceRow.from({id, manager: 'm', title: 'A', item_type: 'personal', schedule_only: true}, 'todo'), false);
  assert.equal(w.source, 'personal_todos');
  assert.equal(w.selected.scheduleOnly, true);
  assert.equal(await w.updateInlineDetail(w.selected, {title: 'Blocked on cold fallback'}), false);
  assert.deepEqual(requests, [['GET', primary + item], ['GET', legacy + item]]);
});
