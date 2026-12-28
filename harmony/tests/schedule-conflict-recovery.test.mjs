import './support/client-model-host.mjs';
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { resolveArkTSImport } from './support/arkts-import.mjs';

registerHooks({
  resolve(specifier, context, next) {
    if (/\/(ManagementModel|SessionModes)\.ets$/.test(context.parentURL)) {
      if (specifier === './ClientModel') return { url: 'data:text/javascript,export%20class%20ClientModel%20%7B%7D', shortCircuit: true };
      if (specifier === '../platform/HubTransport') return { url: 'client-boundary:' + specifier, shortCircuit: true };
      if (specifier.startsWith('.')) return resolveArkTSImport(specifier, context.parentURL);
    }
    return next(specifier, context);
  }
});

const { ManagementModel } = await import('../entry/src/main/ets/models/ManagementModel.ets');
const { HubRepository } = await import('../entry/src/main/ets/models/HubRepository.ets');
const { LocalStore } = await import('client-boundary:../platform/LocalStore');
const list = '/api/v1/assistant/tasks';
const drain = () => new Promise(resolve => setImmediate(resolve));

// Only the HTTP and native storage boundaries are simulated. As in Go's
// decodeTaskEdit, the URL picks the task and absent fields keep their values.
async function fixture(overrides = {}) {
  const state = {
    task: { id: 'task-a', title: 'Original', prompt: 'Original prompt', repeat: 'daily', time: '09:00',
      weekdays: [1, 5], enabled: true, push: '', session_id: 'chat', permission_mode: 'default', tags: ['Work'],
      ...overrides },
    writes: [], receipt: task => ({ task })
  };
  const transport = {
    async request(path, method, raw, op) {
      if (method === 'GET') {
        if (path === '/api/v1/assistant/runs') return '{"runs":[]}';
        assert.equal(path, list);
        await state.beforeList?.();
        return JSON.stringify({ tasks: [state.task] });
      }
      const body = JSON.parse(raw);
      assert.equal(path, method === 'POST' ? list : list + '/' + state.task.id);
      state.writes.push({ method, body, op });
      await state.beforeCommit?.();
      const task = method === 'POST' ? { ...body, id: 'created' } : { ...state.task, ...body, id: state.task.id };
      if (method === 'PUT' && state.task.repeat === 'cron' && !('cron' in body)) {
        task.repeat = 'cron';
        task.cron = state.task.cron;
      }
      if (task.repeat !== 'cron') delete task.cron;
      if (task.repeat !== 'daily') { delete task.time; delete task.weekdays; }
      if (task.repeat !== 'interval') delete task.every_minutes;
      if (task.weekdays?.length === 7) delete task.weekdays;
      else task.weekdays?.sort((a, b) => a - b);
      if (!task.session_id) delete task.session_id;
      if (!task.permission_mode) delete task.permission_mode;
      if (!task.push) delete task.push;
      task.prompt = task.prompt.trim();
      task.title = task.title.trim();
      state.task = task;
      await state.beforeReceipt?.();
      return JSON.stringify(state.receipt(task));
    }
  };
  const repo = new HubRepository({ hubId: 'hub', managerId: 'owner' }, new LocalStore(), () => {}, 'owner', transport);
  const model = {
    profile: { id: 'workspace', manager: 'owner' }, epoch: 1, forgottenEpoch: 0, features: ['task_push'],
    scope() { return this.profile.id + '/' + this.profile.manager; },
    connectionGeneration() { return this.epoch; },
    owns(n, scope) { return n === this.epoch && scope === this.scope(); },
    repo: () => repo
  };
  const page = new ManagementModel();
  await page.load('schedules', model);
  assert.equal(page.error, '');
  page.beginSchedule(page.rows[0]);
  return { page, model, repo, state };
}

function confirmation(page, model) {
  const src = readFileSync(new URL('../entry/src/main/ets/components/SettingsPage.ets', import.meta.url), 'utf8');
  const method = src.slice(src.indexOf('  private confirmScheduleSave('), src.indexOf('  private confirmScheduleDelete('));
  const Screen = new Function('tr', stripTypeScriptTypes('class Screen {' + method + '}') + '; return Screen;')(key => key);
  let result;
  const ui = Object.assign(new Screen(), { management: page, model, scheduleEditOpen: true,
    getUIContext: () => ({ showAlertDialog: options => { result = options; } }) });
  ui.confirmScheduleSave();
  return result;
}

for (const visible of [true, false]) {
  test('R17 a title edit never re-enables a task after ' + (visible ? 'visible reconnect' : 'parking and reopening'), async () => {
    const { page, model, state } = await fixture();
    page.changeSchedule('title', 'Only rename');
    model.epoch++;
    Object.assign(state.task, { prompt: 'Remote prompt', time: '15:00', enabled: false, tags: ['Remote'],
      permission_mode: 'plan', push: 'asked', session_id: '' });
    await page.load('schedules', model, '', visible);
    if (!visible) page.beginSchedule(page.rows[0]);
    const rendered = [page.scheduleDraft.title, page.scheduleDraft.prompt, page.scheduleDraft.time, page.scheduleDraft.enabled,
      page.scheduleDraft.push, page.scheduleDraft.sessionId, page.scheduleDraft.permissionMode, page.scheduleDraft.pendingTags()];
    assert.equal(await page.saveSchedule(model), true);
    await drain();
    assert.deepEqual([state.task.enabled, state.task.time, state.task.prompt], [false, '15:00', 'Remote prompt']);
    assert.deepEqual(state.writes.map(w => w.body), [{ title: 'Only rename' }]);
    assert.deepEqual(rendered, ['Only rename', 'Remote prompt', '15:00', false, 'asked', '', 'plan', ['Remote']]);
  });
}

test('R17 a conflicting prompt stays visible through reloads and requires a reviewed choice', async () => {
  const { page, model, state } = await fixture();
  page.changeSchedule('prompt', 'My local prompt');
  state.task.prompt = 'Another window';
  await page.load('schedules', model, '', true);
  await page.load('schedules', model, '', true);
  assert.equal(await page.saveSchedule(model), false);
  assert.equal(state.writes.length, 0);
  assert.equal(page.scheduleDraft.prompt, 'My local prompt');
  assert.equal(page.error, 'schedule_edit_conflict');
  const dialog = confirmation(page, model);
  assert.match(dialog.message, /Another window/);
  dialog.secondaryButton.action();
  await drain();
  assert.deepEqual(state.writes.map(w => w.body), [{ prompt: 'My local prompt' }]);
});

test('R17 a save checks same-field changes made before dispatch even without reconnect', async () => {
  const { page, model, state } = await fixture();
  page.changeSchedule('title', 'My title');
  state.task.title = 'New remote title';
  assert.equal(await page.saveSchedule(model), false);
  assert.deepEqual([state.writes.length, page.scheduleDraft.title, state.task.title], [0, 'My title', 'New remote title']);
  assert.equal(page.error, 'schedule_edit_conflict');
});

test('R17 a confirmation cannot accept a later conflict for the same task', async () => {
  const { page, model, state } = await fixture();
  page.changeSchedule('prompt', 'Mine');
  state.task.prompt = 'Remote A';
  await page.load('schedules', model, '', true);
  const stale = confirmation(page, model);
  state.task.prompt = 'Remote B';
  await page.load('schedules', model, '', true);
  stale.secondaryButton.action();
  await drain();
  assert.deepEqual([state.writes.length, state.task.prompt, page.scheduleDraft.prompt], [0, 'Remote B', 'Mine']);
});

test('R17 simultaneous local and remote daily edits merge distinct fields without rearming the task', async () => {
  const { page, model, state } = await fixture();
  page.changeSchedule('weekdays', '6,2');
  state.task.time = '15:00';
  state.task.enabled = false;
  await page.load('schedules', model, '', true);
  assert.equal(await page.saveSchedule(model), true);
  assert.deepEqual(state.writes.map(w => w.body), [{ weekdays: [2, 6] }]);
  assert.deepEqual([state.task.enabled, state.task.time, state.task.weekdays], [false, '15:00', [2, 6]]);
});

test('R17 a local daily time and remote change of repeat mode conflict as one rule', async () => {
  const { page, model, state } = await fixture();
  page.changeSchedule('time', '11:30');
  Object.assign(state.task, { repeat: 'cron', cron: '*/20 9-17 * * 1-5', time: '', weekdays: [] });
  await page.load('schedules', model, '', true);
  assert.equal(await page.saveSchedule(model), false);
  assert.deepEqual([page.scheduleDraft.repeat, page.scheduleDraft.time, state.writes.length], ['daily', '11:30', 0]);
  const dialog = confirmation(page, model);
  dialog.secondaryButton.action();
  await drain();
  assert.deepEqual(state.writes.map(w => w.body), [{ repeat: 'daily', cron: '', time: '11:30', weekdays: [1, 5] }]);
});

test('R17 switching out of cron sends the explicit rule clear required by keepLegacyCronRule', async () => {
  const { page, model, state } = await fixture({ repeat: 'cron', cron: '0 8 * * 1-5', time: '', weekdays: [] });
  page.changeSchedule('repeat', 'interval');
  page.changeSchedule('every_minutes', '60');
  assert.equal(await page.saveSchedule(model), true);
  assert.deepEqual(state.writes.map(w => w.body), [{ repeat: 'interval', cron: '', every_minutes: 60 }]);
  assert.deepEqual([state.task.repeat, state.task.every_minutes], ['interval', 60]);
});

test('R17 toggles change only enabled and preserve the current remote cron expression', async () => {
  const { page, model, state } = await fixture({ repeat: 'cron', cron: '0 8 * * 1-5', time: '', weekdays: [] });
  page.cancelSchedule();
  Object.assign(state.task, { cron: '30 9 * * 1-5', prompt: 'New remote policy' });
  assert.equal(await page.setScheduleEnabled(model, page.rows[0], false), true);
  assert.deepEqual(state.writes.map(w => w.body), [{ enabled: false }]);
  assert.deepEqual([state.task.enabled, state.task.cron, state.task.prompt], [false, '30 9 * * 1-5', 'New remote policy']);
});

test('R17 an asked push changes only push and its intentional conversation clear', async () => {
  const { page, model, state } = await fixture();
  page.changeSchedule('push', 'asked');
  assert.equal(await page.saveSchedule(model), true);
  assert.deepEqual(state.writes.map(w => w.body), [{ push: 'asked', session_id: '' }]);
  assert.equal(state.task.session_id, undefined);
});

test('R17 unedited or already converged forms close without writing an obsolete snapshot', async () => {
  const { page, model, state } = await fixture();
  page.changeSchedule('title', 'Already done');
  state.task.title = 'Already done';
  state.task.enabled = false;
  assert.equal(await page.saveSchedule(model), true);
  assert.deepEqual([state.writes.length, state.task.enabled, page.hasScheduleDraft()], [0, false, false]);
});

test('R17 edits typed while the PUT settles keep their own baseline without resending accepted fields', async () => {
  const { page, model, state } = await fixture();
  const entered = Promise.withResolvers(), release = Promise.withResolvers();
  state.beforeReceipt = () => { entered.resolve(); return release.promise; };
  page.changeSchedule('title', 'Submitted');
  const first = page.saveSchedule(model);
  await entered.promise;
  page.changeSchedule('prompt', 'For the next save');
  release.resolve();
  assert.equal(await first, true);
  assert.equal(page.scheduleDraft.prompt, 'For the next save');
  state.task.enabled = false;
  assert.equal(await page.saveSchedule(model), true);
  assert.deepEqual(state.writes.map(w => w.body), [{ title: 'Submitted' }, { prompt: 'For the next save' }]);
  assert.equal(state.task.enabled, false);
});

test('R17 a failed preflight retains local edits and never guesses the current task', async () => {
  const { page, model, state } = await fixture();
  page.changeSchedule('title', 'Retry after read');
  state.beforeList = () => { throw Error('offline'); };
  assert.equal(await page.saveSchedule(model), false);
  assert.deepEqual([state.writes.length, page.saving, page.scheduleDraft.title], [0, false, 'Retry after read']);
  state.beforeList = undefined;
  assert.equal(await page.saveSchedule(model), true);
  assert.deepEqual(state.writes.map(w => w.body), [{ title: 'Retry after read' }]);
});

for (const reason of ['missing task', 'wrong id', 'wrong changed value', 'incomplete task']) {
  test('R17 an edit receipt with ' + reason + ' cannot clear the draft or mark a mutation done', async () => {
    const { page, model, state, repo } = await fixture();
    page.changeSchedule('title', 'Keep this draft');
    state.receipt = task => {
      if (reason === 'missing task') return {};
      if (reason === 'wrong id') return { task: { ...task, id: 'other' } };
      if (reason === 'incomplete task') return { task: { id: task.id, title: task.title } };
      return { task: { ...task, title: 'Not accepted' } };
    };
    assert.equal(await page.saveSchedule(model), false);
    assert.deepEqual([page.saving, page.hasScheduleDraft(), page.scheduleDraft.title], [false, true, 'Keep this draft']);
    assert.equal(page.error, 'result_unknown');
    assert.equal(repo.mutations.record(state.writes[0].op).state, 'unknown');
    assert.equal(await page.saveSchedule(model), false);
    assert.equal(state.writes.length, 1);
  });
}

test('R17 a mismatched enabled receipt is not a successful toggle', async () => {
  const { page, model, state, repo } = await fixture();
  page.cancelSchedule();
  state.receipt = task => ({ task: { ...task, enabled: true } });
  assert.equal(await page.setScheduleEnabled(model, page.rows[0], false), false);
  assert.equal(repo.mutations.record(state.writes[0].op).state, 'unknown');
  assert.equal(page.error, 'result_unknown');
});

test('R17 a malformed create receipt keeps the editor without offering a duplicate create', async () => {
  const { page, model, state, repo } = await fixture();
  page.beginSchedule();
  page.applyScheduleTemplate('weekly_report', 'Report', 'Create once');
  state.receipt = () => ({ task: {} });
  assert.equal(await page.saveSchedule(model), false);
  assert.equal(page.scheduleDraft.title, 'Report');
  assert.equal(page.scheduleValid(), false);
  assert.equal(repo.mutations.record(state.writes[0].op).state, 'unknown');
  assert.equal(await page.saveSchedule(model), false);
  assert.equal(state.writes.length, 1);
});

test('R17 a receipt cannot synthesize a missing interval from the blank form default', async () => {
  const { page, model, state, repo } = await fixture({ repeat: 'interval', every_minutes: 30 });
  page.changeSchedule('every_minutes', '60');
  state.receipt = task => {
    const incomplete = { ...task };
    delete incomplete.every_minutes;
    return { task: incomplete };
  };
  assert.equal(await page.saveSchedule(model), false);
  assert.equal(repo.mutations.record(state.writes[0].op).state, 'unknown');
  assert.equal(page.scheduleDraft.everyMinutes, '60');
});

test('R17 an edit during the final current-task read invalidates the submitted content', async () => {
  const { page, model, state } = await fixture();
  const entered = Promise.withResolvers(), release = Promise.withResolvers();
  page.changeSchedule('title', 'Reviewed value');
  state.beforeList = () => { entered.resolve(); return release.promise; };
  const save = page.saveSchedule(model);
  await entered.promise;
  page.changeSchedule('prompt', 'Typed while reading');
  release.resolve();
  assert.equal(await save, false);
  assert.deepEqual([state.writes.length, page.scheduleDraft.prompt, page.saving], [0, 'Typed while reading', false]);
});

test('R17 a reviewed conflict that reverts to original baseline during preflight rejects the stale confirmation key', async () => {
  const { page, model, state } = await fixture();
  page.changeSchedule('prompt', 'My local prompt');
  state.task.prompt = 'Remote A';
  await page.load('schedules', model, '', true);
  assert.deepEqual(page.scheduleDraft.conflicts, ['prompt']);
  const review = page.scheduleReviewKey();

  // Another client reverts remote prompt back to the original baseline before the confirmed save runs preflight.
  state.task.prompt = 'Original prompt';
  assert.equal(await page.saveSchedule(model, review), false, 'stale review key must not silently overwrite a reverted value');
  assert.equal(state.writes.length, 0);
  assert.equal(page.error, 'request_updated');
  assert.deepEqual(page.scheduleDraft.conflicts, []);
  assert.equal(page.scheduleDraft.prompt, 'My local prompt');
});

test('R17 pre-dispatch pending_action on create does not permanently disable the draft once the blocker settles', async () => {
  const { page, model, state, repo } = await fixture();
  // Seed an existing unresolved POST on /api/v1/assistant/tasks in MutationStore.
  const blocker = await repo.mutations.begin(list, 'POST', '{}', 'existing-create');
  await repo.mutations.finish(blocker, 'unknown');

  page.beginSchedule();
  page.applyScheduleTemplate('weekly_report', 'Weekly Sync', 'Summarize progress');
  assert.equal(page.scheduleValid(), true);

  // Attempting to create hits pre-dispatch pending_action from MutationStore.begin() before any HTTP dispatch.
  assert.equal(await page.saveSchedule(model), false);
  assert.equal(page.error, 'result_unknown');
  assert.equal(state.writes.length, 0);
  assert.equal(page.scheduleValid(), true, 'pre-dispatch pending_action must not set missingCreateId');

  // Once the original blocker settles, retrying saveSchedule on the same draft succeeds!
  await repo.mutations.acknowledge(blocker.id);
  assert.equal(await page.saveSchedule(model), true);
  assert.equal(state.writes.length, 1);
  assert.equal(state.writes[0].method, 'POST');
  assert.equal(state.writes[0].body.title, 'Weekly Sync');
});

test('R17 50-seed interleaving property: schedule conflict recovery never clobbers unedited remote fields, honors review keys, and never wedges saving', async () => {
  function mulberry32(seed) {
    let a = seed >>> 0;
    return () => {
      a |= 0;
      a = (a + 0x6d2b79f5) | 0;
      let t = Math.imul(a ^ (a >>> 15), 1 | a);
      t = (t + Math.imul(t ^ (t >>> 7), 61 | t)) ^ t;
      return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
    };
  }

  let allMutations = 0;
  let allTagAdditions = 0;
  let allTagRemovals = 0;
  for (let seed = 1; seed <= 50; seed++) {
    const rand = mulberry32(seed * 2654435761 + 1013904223);
    const { page, model, state } = await fixture();
    let localEdited = new Set();
    let pendingReview = null;

    const reopenIfClosed = async () => {
      if (!page.hasScheduleDraft()) {
        await page.load('schedules', model, '', false);
        page.beginSchedule(page.rows[0]);
        localEdited = new Set();
        pendingReview = null;
      }
    };

    const touchRemote = (step) => {
      const pick = Math.floor(rand() * 5);
      if (pick === 0) state.task.title = rand() < 0.3 ? 'Original' : `RemoteTitle-${seed}-${step}`;
      else if (pick === 1) state.task.prompt = rand() < 0.3 ? 'Original prompt' : `RemotePrompt-${seed}-${step}`;
      else if (pick === 2) state.task.enabled = !state.task.enabled;
      else if (pick === 3) state.task.tags = rand() < 0.5 ? ['Work'] : ['Ops', `T${step}`];
      else state.task.permission_mode = state.task.permission_mode === 'plan' ? 'default' : 'plan';
    };

    for (let step = 0; step < 25; step++) {
      await reopenIfClosed();
      const op = Math.floor(rand() * 8);
      if (op === 0) {
        // Local field edits using real supported ManagementModel/ScheduleDraft mutators
        const beforeContent = page.scheduleDraft.contentKey();
        const field = ['title', 'prompt', 'enabled', 'tags', 'time'][Math.floor(rand() * 5)];
        if (field === 'title') page.changeSchedule('title', `LocalTitle-${seed}-${step}`);
        else if (field === 'prompt') page.changeSchedule('prompt', `LocalPrompt-${seed}-${step}`);
        else if (field === 'enabled') page.changeSchedule('enabled', !page.scheduleDraft.enabled);
        else if (field === 'time') page.changeSchedule('time', page.scheduleDraft.time === '10:30' ? '14:15' : '10:30');
        else {
          // Exercise both real tag additions and removals deterministically across seeds
          if (page.scheduleDraft.tags.length > 0 && (page.scheduleDraft.tags.length >= 6 || rand() < 0.5)) {
            page.scheduleDraft.removeTag(page.scheduleDraft.tags[0]);
            allTagRemovals++;
          } else {
            page.changeSchedule('tagInput', `LocalTag-${seed}-${step}`);
            page.scheduleDraft.addTag();
            allTagAdditions++;
          }
        }
        assert.notEqual(
          page.scheduleDraft.contentKey(),
          beforeContent,
          `seed=${seed} step=${step}: generated edit for '${field}' must mutate draft (no silent no-op)`
        );
        allMutations++;
        localEdited.add(field);
      } else if (op === 1) {
        // Remote out-of-band edit
        touchRemote(step);
      } else if (op === 2) {
        // Reconnect + reload (visible or park-and-reopen)
        const visible = rand() < 0.6;
        if (rand() < 0.5) model.epoch++;
        await page.load('schedules', model, '', visible);
        if (!visible && !page.hasScheduleDraft()) {
          page.beginSchedule(page.rows[0]);
        }
      } else if (op === 3) {
        // Capture review key if currently conflicted
        if (page.scheduleDraft.conflicts.length > 0) {
          pendingReview = {
            key: page.scheduleReviewKey(),
            remoteSnapshot: JSON.stringify(state.task),
            draftContent: page.scheduleDraft.contentKey()
          };
        }
      } else if (op === 4) {
        // Normal save without review
        const writesBefore = state.writes.length;
        const remoteBefore = structuredClone(state.task);
        const saved = await page.saveSchedule(model);
        if (saved && state.writes.length > writesBefore) {
          const body = state.writes.at(-1).body;
          for (const key of Object.keys(body)) {
            assert.ok(
              localEdited.has(key),
              `seed=${seed} step=${step}: PUT must never include unedited field '${key}' (body=${JSON.stringify(body)}, edited=${[...localEdited]})`
            );
          }
          // Every unedited field on remoteBefore must remain unchanged!
          for (const key of ['title', 'prompt', 'enabled', 'permission_mode']) {
            if (!localEdited.has(key)) {
              assert.equal(state.task[key], remoteBefore[key], `seed=${seed} step=${step}: unedited remote '${key}' was clobbered`);
            }
          }
          if (!page.hasScheduleDraft()) { localEdited = new Set(); pendingReview = null; }
        }
      } else if (op === 5 && pendingReview) {
        // Confirmed save using previously captured review key (possibly stale!)
        const remoteChangedSinceReview = JSON.stringify(state.task) !== pendingReview.remoteSnapshot;
        const draftChangedSinceReview = page.scheduleDraft.contentKey() !== pendingReview.draftContent;
        const writesBefore = state.writes.length;
        const saved = await page.saveSchedule(model, pendingReview.key);
        if (remoteChangedSinceReview || draftChangedSinceReview) {
          assert.equal(saved, false, `seed=${seed} step=${step}: stale review key must never succeed after remote/local drift`);
          assert.equal(state.writes.length, writesBefore, `seed=${seed} step=${step}: stale review key must never dispatch PUT`);
        }
        pendingReview = null;
        if (saved && !page.hasScheduleDraft()) localEdited = new Set();
      } else if (op === 6) {
        // Failed preflight read must retain local edits and release saving
        state.beforeList = () => { throw new Error('offline'); };
        const writesBefore = state.writes.length;
        const saved = await page.saveSchedule(model);
        state.beforeList = undefined;
        assert.equal(saved, false);
        assert.equal(state.writes.length, writesBefore);
        assert.equal(page.saving, false);
      } else if (op === 7) {
        // Concurrent local edit while PUT is in flight preserves new edit for next save
        const entered = Promise.withResolvers(), release = Promise.withResolvers();
        let intercepted = false;
        state.beforeReceipt = () => {
          intercepted = true;
          entered.resolve();
          return release.promise;
        };
        const savingP = page.saveSchedule(model);
        await Promise.race([entered.promise, savingP]);
        if (intercepted) {
          page.changeSchedule('title', `PostSubmit-${seed}-${step}`);
          localEdited = new Set(['title']);
          release.resolve();
        }
        state.beforeReceipt = undefined;
        await savingP;
        pendingReview = null;
      }
      assert.equal(page.saving, false, `seed=${seed} step=${step}: saving must never wedge`);
    }
    await drain();
    assert.equal(page.saving, false, `seed=${seed}: saving wedged at quiescence`);
  }
  assert.ok(allMutations > 100, `expected >100 real draft mutations, got ${allMutations}`);
  assert.ok(allTagAdditions >= 10, `expected >=10 real tag additions, got ${allTagAdditions}`);
  assert.ok(allTagRemovals >= 10, `expected >=10 real tag removals, got ${allTagRemovals}`);
});
