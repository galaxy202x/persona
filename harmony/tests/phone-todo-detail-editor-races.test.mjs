import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { resolveArkTSImport } from './support/arkts-import.mjs';

registerHooks({
  resolve(specifier, context, next) {
    if (specifier === './TodoWorkspace') return { url: 'ptde-stub:workspace', shortCircuit: true };
    if (context.parentURL?.endsWith('.ets') && specifier.startsWith('.')) {
      return resolveArkTSImport(specifier, context.parentURL);
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url === 'ptde-stub:workspace') {
      return { format: 'module', shortCircuit: true, source: 'export class TodoWorkspace {} export class TodoWorkspaceItem {}' };
    }
    if (url.endsWith('.ets') || url.endsWith('.ts')) {
      const cleaned = readFileSync(new URL(url), 'utf8')
        .replace(/@ObservedV2\s*/g, '')
        .replace(/@Trace\s+/g, '');
      return { format: 'module', shortCircuit: true, source: stripTypeScriptTypes(cleaned, { mode: 'transform' }) };
    }
    return next(url, context);
  }
});

const { PhoneTodoDetailEditor, PhoneTodoPlan } = await import('../entry/src/main/ets/models/PhoneTodoDetailEditor.ets');

function deferred() {
  let resolve;
  let reject;
  const promise = new Promise((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

function flushMicrotasks() {
  return new Promise((resolve) => setImmediate(resolve));
}

function makeItem(id, fields = {}) {
  const raw = {
    id,
    manager: fields.manager || 'work',
    title: fields.title || `Title ${id}`,
    priority: fields.priority || 'normal',
    project: fields.project || '',
    due_at: fields.due_at || '',
    due_date: fields.due_date || '',
    remind_at: fields.remind_at || ''
  };
  return {
    get id() { return raw.id; },
    get manager() { return raw.manager; },
    get title() { return raw.title; },
    set title(v) { raw.title = v; },
    get priority() { return raw.priority; },
    set priority(v) { raw.priority = v; },
    get project() { return raw.project; },
    set project(v) { raw.project = v; },
    get due() {
      const ts = raw.due_at ? Date.parse(raw.due_at) : raw.due_date ? Date.parse(`${raw.due_date}T18:00:00`) : Number.NaN;
      return ts;
    },
    get dueAt() { return raw.due_at; },
    data: () => ({ ...raw }),
    apply(body) {
      if ('title' in body) raw.title = String(body.title);
      if ('priority' in body) raw.priority = String(body.priority || 'normal');
      if ('project' in body) raw.project = String(body.project || '');
      if ('due_date' in body) { raw.due_date = String(body.due_date || ''); raw.due_at = ''; }
      if ('due_at' in body) { raw.due_at = body.due_at ? String(body.due_at) : ''; raw.due_date = ''; }
      if ('remind_at' in body) raw.remind_at = body.remind_at ? String(body.remind_at) : '';
    },
    askVerdict: () => '',
    askSummary: () => '',
    askRecommend: () => ''
  };
}

test('finish() waits for queued follow-up save triggered while an earlier save is still in flight', async (t) => {
  const editor = new PhoneTodoDetailEditor();
  t.after(() => editor.reset());

  const itemA = makeItem('todo-a');
  const patch1 = deferred();
  const patch2 = deferred();
  const calls = [];
  const workspace = {
    selected: itemA,
    error: '',
    writeState: '',
    detailEditable: () => true,
    updateInlineDetail: async (target, body) => {
      calls.push({ id: target.id, body: { ...body } });
      if (calls.length === 1) await patch1.promise;
      else await patch2.promise;
      target.apply(body);
      return true;
    }
  };

  editor.sync(workspace);

  // Start PATCH #1 (priority).
  const p1 = editor.plan.copy();
  p1.priority = 'high';
  editor.change(workspace, p1, 'priority');
  const firstFlush = editor.flush(workspace);
  await flushMicrotasks();
  assert.equal(calls.length, 1);
  assert.deepEqual(calls[0], { id: 'todo-a', body: { priority: 'high' } });

  // While PATCH #1 is in flight, user edits project and taps Back -> finish(workspace).
  const p2 = editor.plan.copy();
  p2.project = 'proj-alpha';
  editor.change(workspace, p2, 'project');

  let finishResolved = false;
  const finishPromise = editor.finish(workspace).then(() => {
    finishResolved = true;
  });

  // Resolve PATCH #1 -> flush #1's finally launches PATCH #2 (project).
  patch1.resolve();
  await flushMicrotasks();
  await flushMicrotasks();

  assert.equal(calls.length, 2, 'follow-up project PATCH must be dispatched');
  assert.deepEqual(calls[1], { id: 'todo-a', body: { project: 'proj-alpha' } });
  assert.equal(finishResolved, false, 'finish() must NOT resolve before PATCH #2 completes');

  patch2.resolve();
  await Promise.all([firstFlush, finishPromise]);
  assert.equal(finishResolved, true);
  assert.equal(itemA.project, 'proj-alpha');
});

test('stale flush awaiting Todo A save does not prematurely flush Todo B debounced edit after reset', async (t) => {
  const editor = new PhoneTodoDetailEditor();
  t.after(() => editor.reset());

  const itemA = makeItem('todo-a');
  const itemB = makeItem('todo-b');
  const patchA = deferred();
  const calls = [];
  const workspace = {
    selected: itemA,
    error: '',
    writeState: '',
    detailEditable: () => true,
    updateInlineDetail: async (target, body) => {
      calls.push({ id: target.id, body: { ...body } });
      if (target.id === 'todo-a') await patchA.promise;
      target.apply(body);
      return true;
    }
  };

  editor.sync(workspace);
  const pA = editor.plan.copy();
  pA.priority = 'high';
  editor.change(workspace, pA, 'priority');
  const flushA1 = editor.flush(workspace);
  const flushA2 = editor.flush(workspace);
  await flushMicrotasks();
  assert.equal(calls.length, 1);

  // Switch to Todo B via sync (which resets revision) and queue a debounced (400ms) priority edit on Todo B.
  workspace.selected = itemB;
  editor.sync(workspace);
  const pB = editor.plan.copy();
  pB.priority = 'low';
  editor.change(workspace, pB, 'priority');
  assert.equal(calls.length, 1, 'Todo B debounced edit should still be pending');

  // Resolve old Todo A PATCH -> stale flushA2 must NOT flush Todo B immediately.
  patchA.resolve();
  await Promise.all([flushA1, flushA2]);
  await flushMicrotasks();
  assert.equal(calls.length, 1, 'stale flush from Todo A must not bypass Todo B debounce timer');
  editor.reset();
});

test('cross-todo switch before sync blocks saveFields, commitTitle, and change from patching the new todo', async (t) => {
  const editor = new PhoneTodoDetailEditor();
  t.after(() => editor.reset());

  const itemA = makeItem('todo-a', { title: 'Original A' });
  const itemB = makeItem('todo-b', { title: 'Original B', project: 'proj-b', priority: 'normal' });
  const titlePatchGate = deferred();
  const calls = [];
  const workspace = {
    selected: itemA,
    error: '',
    writeState: '',
    detailEditable: () => true,
    updateInlineDetail: async (target, body) => {
      calls.push({ id: target.id, body: { ...body } });
      if (calls.length === 1) await titlePatchGate.promise;
      target.apply(body);
      return true;
    }
  };

  // Case 1: Multi-part saveFields (title + project) where workspace.selected switches to Todo B mid-PATCH.
  editor.sync(workspace);
  editor.focus(workspace);
  editor.type('Renamed A');
  editor.commitTitle(workspace);
  const planA = editor.plan.copy();
  planA.project = 'proj-a';
  editor.change(workspace, planA, 'project');

  const flushPromise = editor.flush(workspace);
  await flushMicrotasks();
  assert.equal(calls.length, 1);
  assert.deepEqual(calls[0], { id: 'todo-a', body: { title: 'Renamed A' } });

  // Workspace switches selected to Todo B before UI calls editor.sync(workspace).
  workspace.selected = itemB;
  titlePatchGate.resolve();
  await flushPromise;

  assert.equal(calls.filter((c) => c.id === 'todo-b').length, 0, 'Todo A project PATCH must never land on Todo B');
  assert.equal(itemB.project, 'proj-b');

  // Case 2: User types on Todo A, workspace switches to Todo B before onBlur calls commitTitle().
  workspace.selected = itemA;
  editor.sync(workspace);
  editor.focus(workspace);
  editor.type('Stale Draft From A');
  workspace.selected = itemB;
  editor.commitTitle(workspace);
  await editor.flush(workspace);
  assert.equal(calls.filter((c) => c.id === 'todo-b').length, 0, 'blur commitTitle from Todo A must never patch Todo B');
  assert.equal(itemB.title, 'Original B');

  // Case 3: Stale form change() callback from Todo A arrives after workspace switched to Todo B.
  workspace.selected = itemA;
  editor.sync(workspace);
  const stalePlanA = editor.plan.copy();
  stalePlanA.priority = 'high';
  workspace.selected = itemB;
  editor.change(workspace, stalePlanA, 'priority');
  await editor.flush(workspace);
  assert.equal(calls.filter((c) => c.id === 'todo-b').length, 0, 'stale change() from Todo A must never patch Todo B');
  assert.equal(itemB.priority, 'normal');
});

test('50-seed deterministic interleaving: zero cross-todo corruption and finish() never resolves mid-save', async () => {
  for (let seed = 1; seed <= 50; seed++) {
    let rng = (seed * 2654435761) >>> 0;
    const nextInt = (max) => {
      rng = (Math.imul(rng, 1664525) + 1013904223) >>> 0;
      return rng % max;
    };

    const editor = new PhoneTodoDetailEditor();
    const itemA = makeItem('todo-a', { title: 'A0' });
    const itemB = makeItem('todo-b', { title: 'B0' });
    const pendingPatches = [];
    const activeByTarget = { 'todo-a': 0, 'todo-b': 0 };
    const workspace = {
      selected: itemA,
      error: '',
      writeState: '',
      detailEditable: () => true,
      updateInlineDetail: async (target, body) => {
        // Strict invariant: A's markers ("A-*" / "proj-a") must NEVER be patched onto B, and vice versa.
        if (target.id === 'todo-b') {
          if (body.title) assert.ok(!String(body.title).startsWith('A-'), `seed ${seed}: Todo A title leaked to Todo B`);
          if (body.project) assert.notEqual(body.project, 'proj-a', `seed ${seed}: Todo A project leaked to Todo B`);
        }
        if (target.id === 'todo-a') {
          if (body.title) assert.ok(!String(body.title).startsWith('B-'), `seed ${seed}: Todo B title leaked to Todo A`);
          if (body.project) assert.notEqual(body.project, 'proj-b', `seed ${seed}: Todo B project leaked to Todo A`);
        }
        const gate = deferred();
        activeByTarget[target.id]++;
        pendingPatches.push({ target, body, gate });
        try {
          await gate.promise;
          target.apply(body);
          return true;
        } finally {
          activeByTarget[target.id]--;
        }
      }
    };

    editor.sync(workspace);
    let editCounter = 0;

    for (let step = 0; step < 24; step++) {
      const op = nextInt(9);
      const curPrefix = workspace.selected.id === 'todo-a' ? 'A' : 'B';
      const curProj = workspace.selected.id === 'todo-a' ? 'proj-a' : 'proj-b';

      if (op === 0) {
        workspace.selected = workspace.selected === itemA ? itemB : itemA;
        if (nextInt(3) === 0) editor.sync(workspace);
      } else if (op === 1) {
        editor.sync(workspace);
      } else if (op === 2) {
        editor.focus(workspace);
        editor.type(`${curPrefix}-${++editCounter}`);
        if (nextInt(2) === 0) editor.commitTitle(workspace);
      } else if (op === 3) {
        editor.commitTitle(workspace);
      } else if (op === 4) {
        const nextPlan = editor.plan.copy();
        const displayedProj = editor.title.startsWith('B') ? 'proj-b' : editor.title.startsWith('A') ? 'proj-a' : curProj;
        nextPlan.project = displayedProj;
        editor.change(workspace, nextPlan, 'project');
      } else if (op === 5) {
        editor.flush(workspace).catch(() => {});
      } else if (op === 6) {
        editor.reset();
        editor.sync(workspace);
      } else if (op >= 7 && pendingPatches.length > 0) {
        const idx = nextInt(pendingPatches.length);
        const p = pendingPatches.splice(idx, 1)[0];
        p.gate.resolve();
        await flushMicrotasks();
      }
    }

    // Call finish() while draining remaining patches; finish() must not resolve while any patch it awaits is still pending.
    let finished = false;
    const finishPromise = editor.finish(workspace).then(() => { finished = true; });
    await flushMicrotasks();
    let guard = 0;
    while ((!finished || pendingPatches.length > 0) && guard < 100) {
      guard++;
      if (pendingPatches.length > 0) {
        const p = pendingPatches.shift();
        p.gate.resolve();
      }
      await flushMicrotasks();
    }
    await finishPromise;
    assert.equal(activeByTarget['todo-a'], 0, `seed ${seed}: no active PATCH on todo-a after finish`);
    assert.equal(activeByTarget['todo-b'], 0, `seed ${seed}: no active PATCH on todo-b after finish`);
    editor.reset();
  }
});
