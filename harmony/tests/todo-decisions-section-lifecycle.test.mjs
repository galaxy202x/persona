import test from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';
import { stripTypeScriptTypes } from 'node:module';
import * as todoDecisions from '../entry/src/main/ets/core/TodoDecisions.ts';

const repoRoot = path.resolve(import.meta.dirname, '..', '..');
const sectionPath = path.join(repoRoot, 'harmony', 'entry', 'src', 'main', 'ets', 'components', 'TodoDecisionsSection.ets');
const sectionSrc = fs.readFileSync(sectionPath, 'utf8');

function deferred() {
  let resolve;
  let reject;
  const promise = new Promise((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

function flush() {
  return new Promise((resolve) => setImmediate(resolve));
}

function compileSection() {
  const start = sectionSrc.indexOf('  @Local private env:');
  const end = sectionSrc.indexOf('  @Builder decisionMenu(');
  assert.ok(start > 0 && end > start, 'Failed to slice TodoDecisionsSection class body');
  const body = sectionSrc
    .slice(start, end)
    .replace(/@Local\s+/g, '')
    .replace(/@Computed\s+/g, '')
    .replace(/@Monitor\([^)]*\)\s*/g, '');

  const classTs = `
class TodoDecisionsSection {
  model: any;
  todo: any;
  editable: boolean = true;
  titleKey: string = 'todo_decisions_title';
  preloaded: any = undefined;
  onChanged: () => void = () => {};
  onLink: (address: string) => void = () => {};
${body}
}`;
  const js = stripTypeScriptTypes(classTs, { mode: 'transform' });

  const toasts = [];
  const haptics = [];
  class FakeHttpFailure extends Error {
    constructor(status, code = '') {
      super(code || `http_${status}`);
      this.status = status;
      this.code = code;
    }
  }
  const scope = {
    ...todoDecisions,
    HttpFailure: FakeHttpFailure,
    tr: (k) => k,
    nativeEnvironment: { isCompactSlab: false, dark: false },
    Haptics: {
      tap() { haptics.push('tap'); },
      success() { haptics.push('success'); },
      error() { haptics.push('error'); }
    },
    toastCenter: {
      success(m) { toasts.push({ kind: 'success', m }); },
      error(m) { toasts.push({ kind: 'error', m }); }
    }
  };
  const TodoDecisionsSection = new Function(...Object.keys(scope), `${js}\nreturn TodoDecisionsSection;`)(...Object.values(scope));
  return { TodoDecisionsSection, toasts, haptics, FakeHttpFailure };
}

function makeModel(scopeId, callHandler) {
  let gen = 1;
  const calls = [];
  const [hubId, manager] = scopeId.split(':');
  const model = {
    connected: true,
    demo: false,
    profile: { id: hubId, manager: manager || 'm1' },
    calls,
    scope() { return `${model.profile.id}:${model.profile.manager}`; },
    connectionGeneration() { return gen; },
    owns(g, s) { return g === gen && s === model.scope(); },
    bumpGeneration() { gen++; },
    repo() {
      return {
        call(p, method = 'GET', body = {}, op = '', admit) {
          const entry = { path: p, method, body, op, admit };
          calls.push(entry);
          if (callHandler) return callHandler(entry);
          return Promise.resolve({ decisions: [] });
        }
      };
    }
  };
  return model;
}

test('unmounting while submitDecision or markSupersedes is in flight suppresses toast, haptics, reload, and onChanged', async () => {
  const { TodoDecisionsSection, toasts, haptics } = compileSection();
  const postGate = deferred();
  const model = makeModel('hub-a:m1', (req) => {
    if (req.method === 'POST') return postGate.promise;
    return Promise.resolve({ decisions: [] });
  });

  let changedCount = 0;
  const section = new TodoDecisionsSection();
  section.model = model;
  section.todo = { id: 'todo-1', manager: 'm1', updatedAt: '1' };
  section.onChanged = () => { changedCount++; };
  section.aboutToAppear();
  await flush();

  assert.equal(typeof model.calls[0].admit, 'function', 'load() GET must pass an admit predicate');

  section.openAddSheet(undefined);
  section.questionDraft = 'Ship today?';
  section.choiceDraft = 'Yes';
  const submitTask = section.submitDecision();
  await flush();
  assert.equal(section.saving, true);

  // User leaves task detail while POST is still in flight.
  assert.equal(typeof section.aboutToDisappear, 'function', 'TodoDecisionsSection must implement aboutToDisappear');
  section.aboutToDisappear();
  assert.equal(section.saving, false, 'aboutToDisappear must clear saving');
  assert.equal(section.loading, false, 'aboutToDisappear must clear loading');

  postGate.resolve({ ok: true });
  await submitTask;
  assert.equal(toasts.length, 0, 'unmounted submitDecision must not fire toast');
  assert.equal(haptics.filter((h) => h === 'success').length, 0, 'unmounted submitDecision must not trigger success haptic');
  assert.equal(changedCount, 0, 'unmounted submitDecision must not invoke onChanged');
});

test('switching todos during an in-flight save clears saving for Todo B and stale Todo A finally cannot unlock Todo B save', async () => {
  const { TodoDecisionsSection } = compileSection();
  const postAGate = deferred();
  const postBGate = deferred();
  const model = makeModel('hub-a:m1', (req) => {
    if (req.method === 'POST' && req.path.includes('todo-A')) return postAGate.promise;
    if (req.method === 'POST' && req.path.includes('todo-B')) return postBGate.promise;
    return Promise.resolve({ decisions: [] });
  });

  const section = new TodoDecisionsSection();
  section.model = model;
  section.todo = { id: 'todo-A', manager: 'm1', updatedAt: '1' };
  section.aboutToAppear();
  await flush();

  // Start saving on Todo A.
  section.openAddSheet(undefined);
  section.questionDraft = 'Question A';
  section.choiceDraft = 'Choice A';
  const saveA = section.submitDecision();
  await flush();
  assert.equal(section.saving, true);

  // Switch to Todo B while Todo A POST is still in flight.
  section.todo = { id: 'todo-B', manager: 'm1', updatedAt: '1' };
  section.todoChanged();
  await flush();
  assert.equal(section.saving, false, 'switching to Todo B must clear Todo A saving lock');

  // Start saving on Todo B.
  section.openAddSheet(undefined);
  section.questionDraft = 'Question B';
  section.choiceDraft = 'Choice B';
  const saveB = section.submitDecision();
  await flush();
  assert.equal(section.saving, true);

  // Stale Todo A POST settles now — must NOT clear Todo B's saving lock!
  postAGate.resolve({ ok: true });
  await saveA;
  assert.equal(section.saving, true, 'stale Todo A finally must not unlock Todo B in-flight save');

  // Duplicate click while Todo B save is still in flight must be blocked.
  await section.submitDecision();
  const todoBPosts = model.calls.filter((c) => c.method === 'POST' && c.path.includes('todo-B'));
  assert.equal(todoBPosts.length, 1, 'duplicate POST on Todo B must remain blocked until Todo B save completes');

  postBGate.resolve({ ok: true });
  await saveB;
  assert.equal(section.saving, false);
});

test('onChanged is not fired when unmounting during post-save reload, and @Monitor tracks model and model.profile', async () => {
  assert.match(sectionSrc, /@Monitor\([^)]*'model'[^)]*'model\.profile'[^)]*\)/, 'todoChanged must monitor model and model.profile');

  const { TodoDecisionsSection } = compileSection();
  const reloadGate = deferred();
  let getCount = 0;
  const model = makeModel('hub-a:m1', (req) => {
    if (req.method === 'GET') {
      getCount++;
      if (getCount === 2) return reloadGate.promise;
      return Promise.resolve({ decisions: [] });
    }
    return Promise.resolve({ ok: true });
  });

  let changedCount = 0;
  const section = new TodoDecisionsSection();
  section.model = model;
  section.todo = { id: 'todo-1', manager: 'm1', updatedAt: '1' };
  section.onChanged = () => { changedCount++; };
  section.aboutToAppear();
  await flush();

  section.openAddSheet(undefined);
  section.questionDraft = 'Q';
  section.choiceDraft = 'C';
  const task = section.submitDecision();
  await flush();
  await flush();
  assert.equal(getCount, 2, 'post-save reload should be in flight');

  // Unmount while post-save reload is pending.
  section.aboutToDisappear();
  reloadGate.resolve({ decisions: [] });
  await task;
  assert.equal(changedCount, 0, 'onChanged must not fire after unmounting during post-save reload');
});

test('50-seed deterministic interleaving: loading/saving never deadlock and cross-todo/unmounted writes never leak', async () => {
  const { TodoDecisionsSection } = compileSection();

  for (let seed = 1; seed <= 50; seed++) {
    let rng = seed * 2654435761 >>> 0;
    const nextInt = (max) => {
      rng = (Math.imul(rng, 1664525) + 1013904223) >>> 0;
      return rng % max;
    };

    const pending = [];
    const enqueue = (req) => {
      const gate = deferred();
      pending.push({ req, gate });
      return gate.promise;
    };

    const models = {
      a: makeModel('hub-a:m1', enqueue),
      b: makeModel('hub-b:m2', enqueue)
    };
    let activeModelKey = 'a';
    let activeTodoId = 'todo-1';
    let mountedNow = true;
    let unmountedOnChanged = 0;

    const section = new TodoDecisionsSection();
    section.model = models[activeModelKey];
    section.todo = { id: activeTodoId, manager: 'm1', updatedAt: '1' };
    section.onChanged = () => {
      if (!mountedNow) unmountedOnChanged++;
    };
    section.aboutToAppear();

    for (let step = 0; step < 18; step++) {
      const op = nextInt(8);
      if (op === 0) {
        section.openAddSheet(undefined);
        section.questionDraft = `Q-${seed}-${step}`;
        section.choiceDraft = `C-${step}`;
        void section.submitDecision();
      } else if (op === 1) {
        void section.markSupersedes({ id: 'd1', question: 'Q', choice: 'A', reason: '', source: 'manual', createdAt: '', links: [], supersededBy: '', supersedesId: '', todoId: activeTodoId }, 'd0');
      } else if (op === 2) {
        activeTodoId = activeTodoId === 'todo-1' ? 'todo-2' : 'todo-1';
        section.todo = { id: activeTodoId, manager: section.model.profile.manager, updatedAt: String(step) };
        section.todoChanged();
      } else if (op === 3) {
        activeModelKey = activeModelKey === 'a' ? 'b' : 'a';
        section.model = models[activeModelKey];
        section.todo = { id: activeTodoId, manager: section.model.profile.manager, updatedAt: String(step) };
        section.todoChanged();
      } else if (op === 4) {
        section.model.connected = !section.model.connected;
        section.todoChanged();
      } else if (op === 5) {
        section.model.bumpGeneration();
      } else if (op === 6 && pending.length > 0) {
        const idx = nextInt(pending.length);
        const item = pending.splice(idx, 1)[0];
        if (nextInt(4) === 0) {
          item.gate.reject(new Error('net_fail'));
        } else if (item.req.method === 'GET') {
          item.gate.resolve({ decisions: [] });
        } else {
          item.gate.resolve({ ok: true });
        }
        await flush();
      } else if (op === 7) {
        mountedNow = false;
        section.aboutToDisappear();
        assert.equal(section.loading, false, `seed ${seed}: unmount must clear loading`);
        assert.equal(section.saving, false, `seed ${seed}: unmount must clear saving`);
        mountedNow = true;
        section.aboutToAppear();
      }
    }

    while (pending.length > 0) {
      const idx = nextInt(pending.length);
      const item = pending.splice(idx, 1)[0];
      if (nextInt(5) === 0) item.gate.reject(new Error('net_fail'));
      else if (item.req.method === 'GET') item.gate.resolve({ decisions: [] });
      else item.gate.resolve({ ok: true });
      await flush();
    }
    await flush();

    assert.equal(unmountedOnChanged, 0, `seed ${seed}: onChanged must never fire while unmounted`);
    assert.equal(section.loading, false, `seed ${seed}: loading must never deadlock after drain`);
    assert.equal(section.saving, false, `seed ${seed}: saving must never deadlock after drain`);
    mountedNow = false;
    section.aboutToDisappear();
  }
});
