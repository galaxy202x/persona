import test from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';
import vm from 'node:vm';
import { stripTypeScriptTypes } from 'node:module';

const repoRoot = path.resolve(import.meta.dirname, '..', '..');
const etsRoot = path.join(repoRoot, 'harmony', 'entry', 'src', 'main', 'ets');

function readEts(rel) {
  return fs.readFileSync(path.join(etsRoot, rel), 'utf8');
}

function loadTurnChanges() {
  const raw = readEts('core/TurnChanges.ts');
  const js = stripTypeScriptTypes(raw, { mode: 'transform' })
    .replace(/import\s+type\s+[\s\S]*?;\s*/g, '')
    .replace(/export\s+function\s+/g, 'function ')
    .replace(/export\s+const\s+/g, 'const ');
  const fn = new Function(`${js}\nreturn { gitReviewFilePatch, isInsideWorkspace, parseGitReviewResponse, relativeWorkspacePath, turnReviewInsideFiles };`);
  return fn();
}

function extractStructBody(src, structName) {
  const marker = `export struct ${structName} {`;
  const start = src.indexOf(marker);
  assert.ok(start >= 0, `struct ${structName} not found`);
  let i = src.indexOf('{', start);
  let depth = 0;
  let end = -1;
  for (; i < src.length; i++) {
    const ch = src[i];
    if (ch === '{') depth++;
    else if (ch === '}') {
      depth--;
      if (depth === 0) {
        end = i;
        break;
      }
    }
  }
  assert.ok(end > start, `unterminated struct ${structName}`);
  return src.slice(src.indexOf('{', start) + 1, end);
}

function stripUiMembers(body) {
  let out = body;
  const stripBlock = (regex) => {
    while (true) {
      const m = regex.exec(out);
      if (!m) break;
      const braceStart = out.indexOf('{', m.index + m[0].length - 1);
      let depth = 0;
      let i = braceStart;
      for (; i < out.length; i++) {
        if (out[i] === '{') depth++;
        else if (out[i] === '}') {
          depth--;
          if (depth === 0) {
            out = out.slice(0, m.index) + out.slice(i + 1);
            break;
          }
        }
      }
    }
  };
  stripBlock(/@Builder\s+[A-Za-z0-9_]+\s*\([^)]*\)\s*\{/);
  stripBlock(/\n\s*build\s*\(\)\s*\{/);
  return out;
}

function compileTurnReviewSheet() {
  const src = readEts('components/TurnReviewSheet.ets');
  const rawBody = stripUiMembers(extractStructBody(src, 'TurnReviewSheet'));
  const classTs = `class TurnReviewSheet {\n${rawBody}\n}`
    .replace(/@Require\s+@Param\s+/g, '')
    .replace(/@Param\s+/g, '')
    .replace(/@Local\s+/g, '')
    .replace(/@Event\s+/g, '')
    .replace(/@Computed\s+/g, '')
    .replace(/@Monitor\([^)]*\)\s*/g, '');
  const js = stripTypeScriptTypes(classTs, { mode: 'transform' });
  const turnChanges = loadTurnChanges();
  const sandbox = {
    ...turnChanges,
    tr: (k) => k,
    Haptics: { tap() {}, selection() {}, success() {}, error() {} },
    nativeEnvironment: { isCompactSlab: false, dark: false }
  };
  vm.createContext(sandbox);
  vm.runInContext(`${js}\nglobalThis.TurnReviewSheet = TurnReviewSheet;`, sandbox);
  return { TurnReviewSheet: sandbox.TurnReviewSheet, src };
}

function flush() {
  return new Promise((resolve) => setImmediate(resolve));
}

function deferred() {
  let resolve;
  let reject;
  const promise = new Promise((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

function makeChangeSet(paths) {
  return {
    files: paths.map((p) => ({
      path: p,
      shown: p.split('/').pop() || p,
      additions: 1,
      deletions: 0,
      exact: true
    }))
  };
}

function makeReviewPayload(relPath, hunkLine = '+new line', extra = {}) {
  return {
    root: '/repo',
    scope: 'turn',
    truncated: false,
    files: [
      {
        path: relPath,
        status: 'modified',
        untracked: false,
        added: 1,
        deleted: 0,
        binary: false,
        generated: false,
        refused: false,
        big: false,
        hunks: [{ header: '@@ -1,1 +1,2 @@', old_start: 1, new_start: 1, lines: [hunkLine] }],
        ...extra
      }
    ]
  };
}

function makeModel(scopeId, handler) {
  let gen = 1;
  const calls = [];
  const model = {
    connected: true,
    demo: false,
    profile: { id: scopeId },
    calls,
    connectionGeneration() { return gen; },
    scope() { return scopeId; },
    owns(g, s) { return model.connected && g === gen && s === scopeId; },
    bumpGeneration() { gen++; },
    disconnect() { model.connected = false; gen++; },
    reconnect() { model.connected = true; gen++; },
    repo() {
      return {
        gitReview(machine, cwd, paths, admit) {
          const entry = { machine, cwd, paths: paths.slice(), admit };
          calls.push(entry);
          return handler(entry, calls.length);
        }
      };
    }
  };
  return model;
}

function createSheet(TurnReviewSheet, props) {
  const sheet = new TurnReviewSheet();
  sheet.model = props.model;
  sheet.changes = props.changes;
  sheet.machineId = props.machineId ?? 'm1';
  sheet.cwd = props.cwd ?? '/repo';
  sheet.canReview = props.canReview ?? true;
  sheet.initialTargetPath = props.initialTargetPath ?? '';
  sheet.onOpenFile = props.onOpenFile ?? (() => {});
  sheet.onClose = props.onClose ?? (() => {});
  return sheet;
}

test('TurnReviewSheet declares aboutToDisappear and monitors model, machineId, cwd, and canReview', () => {
  const { src } = compileTurnReviewSheet();
  assert.match(src, /aboutToDisappear\s*\(\)\s*:\s*void/);
  assert.match(
    src,
    /@Monitor\([^)]*'model'[^)]*'model\.profile'[^)]*'model\.connected'[^)]*'machineId'[^)]*'cwd'[^)]*'canReview'[^)]*\)/
  );
});

test('fetchSingleFile and fetchReview do not deadlock each other via shared sequence counter', async () => {
  const { TurnReviewSheet } = compileTurnReviewSheet();
  const gates = [];
  const model = makeModel('hub-a', (call) => {
    const g = deferred();
    gates.push({ call, gate: g });
    return g.promise;
  });
  const changes = makeChangeSet(['/repo/a.ts', '/repo/big.ts']);
  const sheet = createSheet(TurnReviewSheet, { model, changes });
  sheet.aboutToAppear();
  assert.equal(sheet.loading, true);
  assert.equal(gates.length, 1);

  // Trigger single-file reload while full review is still in flight
  const singleP = sheet.fetchSingleFile(changes.files[1]);
  assert.equal(sheet.loadingSingle, true);
  assert.equal(gates.length, 2);

  // Resolve full review first, then single file: neither spinner may stay wedged true
  gates[0].gate.resolve(makeReviewPayload('a.ts', '+from full'));
  await flush();
  assert.equal(sheet.loading, false, 'fetchReview loading must clear even when fetchSingleFile ran concurrently');
  assert.equal(sheet.errorText, '');

  gates[1].gate.resolve(makeReviewPayload('big.ts', '+from single'));
  await singleP;
  assert.equal(sheet.loadingSingle, false, 'fetchSingleFile loadingSingle must clear cleanly');
  assert.deepEqual(Array.from(sheet.reviewFiles, (f) => f.path), ['a.ts', 'big.ts']);

  // Reverse order: fetchSingleFile starts, then inputsChanged triggers a new fetchReview
  const singleP2 = sheet.fetchSingleFile(changes.files[1]);
  assert.equal(sheet.loadingSingle, true);
  assert.equal(gates.length, 3);

  sheet.changes = makeChangeSet(['/repo/b.ts']);
  sheet.inputsChanged();
  assert.equal(sheet.loading, true);
  assert.equal(sheet.loadingSingle, false, 'new fetchReview must reset stale single-file spinner');
  assert.equal(gates.length, 4);

  // Stale single-file fetch completes after new review starts: must not merge old file or wedge loadingSingle
  gates[2].gate.resolve(makeReviewPayload('big.ts', '+stale single'));
  await singleP2;
  assert.equal(sheet.loadingSingle, false);

  gates[3].gate.resolve(makeReviewPayload('b.ts', '+fresh b'));
  await flush();
  assert.equal(sheet.loading, false);
  assert.deepEqual(Array.from(sheet.reviewFiles, (f) => f.path), ['b.ts']);
});

test('early return on empty/outside/canReview=false invalidates in-flight fetchReview and clears stale state', async () => {
  const { TurnReviewSheet } = compileTurnReviewSheet();
  const gate1 = deferred();
  const model = makeModel('hub-a', () => gate1.promise);
  const sheet = createSheet(TurnReviewSheet, {
    model,
    changes: makeChangeSet(['/repo/a.ts'])
  });
  sheet.aboutToAppear();
  assert.equal(sheet.loading, true);

  // Switch to changes outside workspace -> early return
  sheet.changes = makeChangeSet(['/outside/x.ts']);
  sheet.inputsChanged();
  assert.equal(sheet.loading, false);
  assert.equal(sheet.reviewFiles.length, 0);

  // Old in-flight response resolves -> must NOT overwrite reviewFiles
  gate1.resolve(makeReviewPayload('a.ts', '+stale a'));
  await flush();
  assert.equal(sheet.reviewFiles.length, 0, 'stale response must not populate reviewFiles after early return');
  assert.equal(sheet.loading, false);
});

test('Hub disconnect, reconnect, target switch, and unmount fence in-flight reviews and pass admit', async () => {
  const { TurnReviewSheet } = compileTurnReviewSheet();
  const gateA = deferred();
  const gateB = deferred();
  const modelA = makeModel('hub-a', () => gateA.promise);
  const modelB = makeModel('hub-b', () => gateB.promise);
  const sheet = createSheet(TurnReviewSheet, {
    model: modelA,
    machineId: 'm-a',
    cwd: '/repo-a',
    changes: makeChangeSet(['/repo-a/a.ts'])
  });
  sheet.aboutToAppear();
  assert.equal(typeof modelA.calls[0].admit, 'function', 'gitReview must receive an admit predicate');
  assert.equal(modelA.calls[0].admit(), true);

  // Switch Hub & machine while hub-a request is still in flight
  sheet.model = modelB;
  sheet.machineId = 'm-b';
  sheet.cwd = '/repo-b';
  sheet.changes = makeChangeSet(['/repo-b/b.ts']);
  sheet.inputsChanged();
  assert.equal(modelA.calls[0].admit(), false, 'hub-a admit must turn false after Hub switch');
  assert.equal(modelB.calls[0].admit(), true);

  // Stale hub-a resolves first: must not pollute hub-b or clear hub-b loading
  gateA.resolve(makeReviewPayload('a.ts', '+leak from hub-a'));
  await flush();
  assert.equal(sheet.loading, true);
  assert.equal(sheet.reviewFiles.length, 0);

  // Disconnect hub-b mid-flight: admit turns false and loading must not wedge when rejected
  modelB.disconnect();
  assert.equal(modelB.calls[0].admit(), false);
  gateB.reject(new Error('network_lost'));
  await flush();
  assert.equal(sheet.loading, false, 'loading must clear even when generation bumped before rejection');
  assert.equal(sheet.errorText, '', 'stale error from dead generation must not surface');

  // Unmount mid-flight invalidates admit and clears spinners
  const gateC = deferred();
  const modelC = makeModel('hub-c', () => gateC.promise);
  const sheet2 = createSheet(TurnReviewSheet, {
    model: modelC,
    changes: makeChangeSet(['/repo/c.ts'])
  });
  sheet2.aboutToAppear();
  assert.equal(modelC.calls[0].admit(), true);
  sheet2.aboutToDisappear();
  assert.equal(modelC.calls[0].admit(), false);
  assert.equal(sheet2.loading, false);
  assert.equal(sheet2.loadingSingle, false);
  gateC.resolve(makeReviewPayload('c.ts', '+post unmount'));
  await flush();
  assert.equal(sheet2.reviewFiles.length, 0);
});

test('50-seed deterministic interleaving never wedges loading spinners or leaks cross-scope diffs', async () => {
  const { TurnReviewSheet } = compileTurnReviewSheet();

  function mulberry32(seed) {
    let a = seed >>> 0;
    return () => {
      a = (a + 0x6D2B79F5) >>> 0;
      let t = Math.imul(a ^ (a >>> 15), 1 | a);
      t = (t + Math.imul(t ^ (t >>> 7), 61 | t)) ^ t;
      return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
    };
  }

  for (let seed = 1; seed <= 50; seed++) {
    const rand = mulberry32(seed * 977 + 13);
    const pending = [];
    const models = [
      makeModel('hub-a', (call) => {
        const g = deferred();
        pending.push({ scope: 'hub-a', machine: call.machine, cwd: call.cwd, paths: call.paths, gate: g });
        return g.promise;
      }),
      makeModel('hub-b', (call) => {
        const g = deferred();
        pending.push({ scope: 'hub-b', machine: call.machine, cwd: call.cwd, paths: call.paths, gate: g });
        return g.promise;
      })
    ];
    let curHub = 0;
    let curMachine = 'm1';
    let curCwd = '/repo1';
    const sheet = createSheet(TurnReviewSheet, {
      model: models[0],
      machineId: curMachine,
      cwd: curCwd,
      canReview: true,
      changes: makeChangeSet(['/repo1/a.ts', '/repo1/big.ts'])
    });
    sheet.aboutToAppear();

    for (let step = 0; step < 18; step++) {
      const r = rand();
      if (r < 0.16) {
        // Switch Hub
        curHub = 1 - curHub;
        sheet.model = models[curHub];
        sheet.inputsChanged();
      } else if (r < 0.30) {
        // Switch machine + cwd + changes
        curMachine = curMachine === 'm1' ? 'm2' : 'm1';
        curCwd = curMachine === 'm1' ? '/repo1' : '/repo2';
        sheet.machineId = curMachine;
        sheet.cwd = curCwd;
        sheet.changes = makeChangeSet([`${curCwd}/f_${curMachine}.ts`, `${curCwd}/big_${curMachine}.ts`]);
        sheet.inputsChanged();
      } else if (r < 0.42) {
        // Toggle canReview or outside-workspace changes
        if (rand() < 0.5) {
          sheet.canReview = !sheet.canReview;
        } else {
          sheet.changes = makeChangeSet(['/outside/other.ts']);
        }
        sheet.inputsChanged();
      } else if (r < 0.56) {
        // Disconnect or reconnect current Hub
        if (models[curHub].connected) models[curHub].disconnect();
        else models[curHub].reconnect();
        sheet.inputsChanged();
      } else if (r < 0.72) {
        // Trigger single-file reload on current change
        const f = sheet.changes.files[0];
        if (f) void sheet.fetchSingleFile(f);
      } else if (pending.length > 0) {
        // Settle a random pending request
        const idx = Math.floor(rand() * pending.length);
        const item = pending.splice(idx, 1)[0];
        if (rand() < 0.75) {
          const rel = item.paths[0] || 'x.ts';
          item.gate.resolve(makeReviewPayload(rel, `+${item.scope}:${item.machine}:${item.cwd}`));
        } else {
          item.gate.reject(new Error('transient'));
        }
        await Promise.resolve();
        await Promise.resolve();
      }
    }

    // Drain all remaining pending promises
    while (pending.length > 0) {
      const item = pending.shift();
      const rel = item.paths[0] || 'x.ts';
      item.gate.resolve(makeReviewPayload(rel, `+${item.scope}:${item.machine}:${item.cwd}`));
      await flush();
    }
    await flush();

    assert.equal(sheet.loading, false, `seed=${seed}: loading must never stay wedged true after drain`);
    assert.equal(sheet.loadingSingle, false, `seed=${seed}: loadingSingle must never stay wedged true after drain`);
    const activeScope = models[curHub].scope();
    for (const rf of sheet.reviewFiles) {
      for (const h of rf.hunks) {
        for (const line of h.lines) {
          assert.ok(
            line.startsWith(`+${activeScope}:${curMachine}:${curCwd}`),
            `seed=${seed}: cross-scope/cross-target leak detected: ${line} vs ${activeScope}:${curMachine}:${curCwd}`
          );
        }
      }
    }

    // Finally unmount and verify clean state
    sheet.aboutToDisappear();
    assert.equal(sheet.loading, false);
    assert.equal(sheet.loadingSingle, false);
  }
});
