import test from 'node:test';
import assert from 'node:assert/strict';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { readFileSync } from 'node:fs';

registerHooks({
  resolve(specifier, context, next) {
    if (context.parentURL?.endsWith('/KnowledgeWorkspace.ets')) {
      if (specifier === './Wire') return { url: new URL('./Wire.ets', context.parentURL).href, shortCircuit: true };
      if (specifier === '../core/KBCorrections') return { url: new URL('../core/KBCorrections.ts', context.parentURL).href, shortCircuit: true };
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (!url.endsWith('.ets')) return next(url, context);
    const source = readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\s*/g, '').replace(/@Trace\s+/g, '');
    return { format: 'module', source: stripTypeScriptTypes(source), shortCircuit: true };
  }
});

const { KnowledgeWorkspace } = await import('../entry/src/main/ets/models/KnowledgeWorkspace.ets');
const { ResourceRow } = await import('../entry/src/main/ets/models/Wire.ets');

// The pre-field-revision editor wrote all five displayed values even on beginEdit alone.
const oldForm = {
  importance: 'P2', relevance: '22', tags: 'old', project_kind: 'short', status: 'active',
  agent_prompt: '', agent_launcher: '', metadata_dirty: false
};

function fixture(t, kind = 'projects', stored) {
  const row = new ResourceRow('entry', 'Entry', 'knowledge');
  row.path = kind;
  row.manager = 'writer';
  const key = 'knowledge-draft:' + JSON.stringify([row.manager, kind, row.id]);
  const local = new Map(stored ? [[key, JSON.stringify(stored)]] : []);
  const meta = { importance: 'P0', relevance: 93, tags: ['remote'], kind: 'long', status: 'done' };
  const io = { writes: [], reply: async () => ({ id: row.id }), read: async () => structuredClone(meta) };
  const repo = {
    async call(path, method = 'GET', body, op, admit) {
      assert.equal(path, '/api/v1/kb/' + kind + '/' + row.id);
      if (method === 'GET') return { detail: { id: row.id, kind, meta: await io.read() } };
      assert.equal(method, 'PUT');
      if (admit && !admit()) throw new Error('request_updated');
      io.writes.push(structuredClone(body));
      const response = await io.reply(body);
      if (response?.id === row.id && response.ok !== false) {
        for (const [field, value] of Object.entries(body)) {
          if (!response.ignored?.some(item => item.field === field)) meta[field === 'project_kind' ? 'kind' : field] = value;
        }
      }
      return response;
    }
  };
  const scope = 'fixture/' + row.manager;
  let generation = 1;
  const client = {
    profile: { id: 'fixture', manager: row.manager }, connected: true, machines: [],
    scope: () => scope, owns: (g, owner) => g === generation && owner === scope,
    connectionGeneration: () => generation, bumpGeneration: () => { generation++; }, repo: () => repo, operationBlocked: () => io.blocked === true,
    loadView: async name => local.get(name) || '',
    captureView(name) {
      return {
        valid: () => true, read: () => this.loadView(name),
        compareAndWrite: async (expected, next) => {
          if ((local.get(name) || '') !== expected) throw new Error('request_updated');
          if (io.failWrite) throw new Error('storage_unavailable');
          local.set(name, next);
        }
      };
    }
  };
  const open = async () => {
    const workspace = new KnowledgeWorkspace();
    t.after(() => workspace.hide());
    await workspace.open(client, row);
    assert.equal(workspace.error, '');
    workspace.beginEdit();
    return workspace;
  };
  return { row, client, open, io, meta, draft: () => JSON.parse(local.get(key) || '{}') };
}

function displayed(workspace) {
  return [workspace.editImportance, workspace.editRelevance, workspace.editTags, workspace.editProjectKind, workspace.editStatus];
}

test('R15 first edit after a clean upgrade stores only the changed field and preserves the agent draft', async t => {
  const { open, draft } = fixture(t, 'projects', { ...oldForm, agent_prompt: 'keep', agent_launcher: 'cli' });
  const page = await open();
  page.setEditTags('mine');
  await page.draftWrite;
  assert.deepEqual(Object.keys(draft()).sort(), ['agent_launcher', 'agent_prompt', 'metadata_dirty', 'metadata_revisions', 'tags']);
  assert.deepEqual(Object.keys(draft().metadata_revisions), ['tags']);
  assert.deepEqual([draft().agent_prompt, draft().agent_launcher], ['keep', 'cli']);
});

for (const kind of ['projects', 'docs']) {
  test('R15 clean upgrade and reopen cannot PUT stale ' + kind + ' metadata over the server', async t => {
    const { open, io, meta, draft } = fixture(t, kind, oldForm);
    const first = await open();
    assert.equal(first.canSaveEdit(), false);
    first.setEditTags('mine');
    await first.draftWrite;
    first.hide();
    const reopened = await open();
    const visible = displayed(reopened);
    assert.equal(await reopened.saveEdit(), true);
    await reopened.draftWrite;
    assert.deepEqual(io.writes, [{ tags: ['mine'] }]);
    assert.deepEqual(visible.slice(0, 3), ['P0', '93', 'mine']);
    if (kind === 'projects') assert.deepEqual(visible.slice(3), ['long', 'done']);
    assert.deepEqual(meta, { importance: 'P0', relevance: 93, tags: ['mine'], kind: 'long', status: 'done' });
    assert.deepEqual(draft(), {});
  });
}

test('R15 a revision mask overrides unversioned fields left by an earlier migration', async t => {
  const { open, io } = fixture(t, 'projects', { ...oldForm, tags: 'mine', metadata_dirty: true, metadata_revisions: { tags: 'v1' } });
  const page = await open();
  assert.deepEqual(displayed(page), ['P0', '93', 'mine', 'long', 'done']);
  assert.equal(await page.saveEdit(), true);
  assert.deepEqual(io.writes, [{ tags: ['mine'] }]);
});

test('R15 non-project legacy drafts cannot retain project-only fields after a successful save', async t => {
  const { open, draft, io } = fixture(t, 'docs', { ...oldForm, tags: 'mine', metadata_dirty: true, agent_prompt: 'keep' });
  const page = await open();
  assert.equal(await page.saveEdit(), true);
  await page.draftWrite;
  assert.equal(page.canSaveEdit(), false);
  assert.equal(draft().metadata_dirty, false);
  assert.equal(draft().agent_prompt, 'keep');
  assert.equal(Object.hasOwn(draft(), 'status'), false);
  assert.equal(Object.hasOwn(draft(), 'project_kind'), false);
  assert.deepEqual(io.writes[0].tags, ['mine']);
  assert.equal((await open()).canSaveEdit(), false);
});

test('R15 a docs editor never enables an empty PUT from project-only setters', async t => {
  const { open, draft, io } = fixture(t, 'docs');
  const page = await open();
  page.setEditStatus('paused');
  page.setEditProjectKind('short');
  await page.draftWrite;
  assert.equal(page.canSaveEdit(), false);
  assert.deepEqual(draft(), {});
  assert.equal(await page.saveEdit(), false);
  assert.deepEqual(io.writes, []);
});

test('R15 an acknowledged inherited tag cannot block another window saving its own status', async t => {
  const { open, io, draft } = fixture(t);
  const first = await open();
  first.setEditTags('first');
  await first.draftWrite;
  const second = await open();
  second.setEditStatus('paused');
  await second.draftWrite;
  assert.equal(await first.saveEdit(), true);
  await first.draftWrite;
  assert.equal(await second.saveEdit(), true, 'no reopen or blind retry');
  await second.draftWrite;
  assert.deepEqual(io.writes, [{ tags: ['first'] }, { status: 'paused' }]);
  assert.deepEqual(draft(), {});
  assert.equal(second.canSaveEdit(), false);
  assert.equal(second.error, '');
});

test('R15 a newer unsent revision in a sibling window is neither sent nor consumed by a status edit', async t => {
  const { open, io, draft } = fixture(t);
  const tags = await open();
  tags.setEditTags('first');
  await tags.draftWrite;
  const status = await open();
  status.setEditStatus('paused');
  tags.setEditTags('replaced');
  await Promise.all([status.draftWrite, tags.draftWrite]);
  assert.equal(await status.saveEdit(), true);
  await status.draftWrite;
  assert.deepEqual(io.writes, [{ status: 'paused' }]);
  assert.equal(draft().tags, 'replaced');
  assert.deepEqual(Object.keys(draft().metadata_revisions), ['tags']);
  assert.equal(await tags.saveEdit(), true);
  assert.deepEqual(io.writes[1], { tags: ['replaced'] });
});

test('R15 an obsolete save with no surviving field stops offering the same failed retry', async t => {
  const { open, io } = fixture(t);
  const old = await open();
  old.setEditTags('old');
  await old.draftWrite;
  const newer = await open();
  newer.setEditTags('current');
  assert.equal(await newer.saveEdit(), true);
  await newer.draftWrite;
  assert.equal(await old.saveEdit(), false);
  assert.equal(old.canSaveEdit(), false);
  assert.equal(old.editTags, 'current');
  assert.deepEqual(io.writes, [{ tags: ['current'] }]);
});

test('R15 saving a second window during post-ack refresh cannot submit the first window’s tag again', async t => {
  const { open, io, meta } = fixture(t);
  const a = await open();
  a.setEditTags('first');
  await a.draftWrite;
  const b = await open();
  b.setEditStatus('paused');
  await b.draftWrite;
  const entered = Promise.withResolvers(), release = Promise.withResolvers();
  let reads = 0;
  io.read = async () => {
    if (++reads === 1) { entered.resolve(); await release.promise; }
    return structuredClone(meta);
  };
  const saving = a.saveEdit();
  await entered.promise;
  const other = b.saveEdit();
  await new Promise(resolve => setImmediate(resolve));
  release.resolve();
  assert.deepEqual(await Promise.all([saving, other]), [true, true]);
  assert.deepEqual(io.writes, [{ tags: ['first'] }, { status: 'paused' }]);
});

test('R15 partial KB acknowledgement consumes only accepted revisions and retries only the ignored field', async t => {
  const { open, io, draft, row } = fixture(t);
  const page = await open();
  page.setEditTags('mine');
  page.setEditStatus('paused');
  io.reply = async () => ({ id: row.id, ignored: [{ field: 'status', reason: 'not applied' }] });
  assert.equal(await page.saveEdit(), false);
  await page.draftWrite;
  assert.equal(page.canSaveEdit(), true);
  assert.equal(page.editOpen, true);
  assert.deepEqual(Object.keys(draft().metadata_revisions), ['status']);
  assert.equal(draft().status, 'paused');
  assert.ok(page.error);
  io.reply = async () => ({ id: row.id });
  assert.equal(await page.saveEdit(), true);
  await page.draftWrite;
  assert.deepEqual(io.writes[1], { status: 'paused' });
  assert.deepEqual(draft(), {});
});

for (const [name, reply] of [['missing receipt', {}], ['wrong entry', { id: 'other' }], ['negative receipt', { ok: false }]]) {
  test('R15 a ' + name + ' cannot consume a local draft', async t => {
    const { open, io, draft } = fixture(t);
    const page = await open();
    page.setEditTags('mine');
    io.reply = async () => reply;
    assert.equal(await page.saveEdit(), false);
    await page.draftWrite;
    assert.equal(draft().tags, 'mine');
    assert.equal(page.editOpen, true);
    assert.ok(page.error);
  });
}

test('R15 hiding during the post-ack read cannot resurrect an already saved local field', async t => {
  const { open, io, meta, draft } = fixture(t);
  const page = await open();
  page.setEditTags('sent');
  const entered = Promise.withResolvers(), release = Promise.withResolvers();
  io.read = async () => { entered.resolve(); await release.promise; return structuredClone(meta); };
  const saving = page.saveEdit();
  await entered.promise;
  page.hide();
  release.resolve();
  await saving;
  await page.draftWrite;
  assert.deepEqual(draft(), {});
  assert.equal((await open()).canSaveEdit(), false);
});

test('R15 an overlapping save cannot issue the same inherited tag twice before acknowledgement', async t => {
  const { open, io, row } = fixture(t);
  const first = await open();
  first.setEditTags('first');
  await first.draftWrite;
  const second = await open();
  second.setEditStatus('paused');
  await second.draftWrite;
  const entered = Promise.withResolvers(), release = Promise.withResolvers();
  io.reply = async () => {
    if (io.writes.length === 1) {
      // MutationStore lists a local in-flight PUT as pending until its actual result arrives.
      io.blocked = true;
      entered.resolve();
      await release.promise;
      io.blocked = false;
    }
    return { id: row.id };
  };
  const a = first.saveEdit();
  await entered.promise;
  const b = second.saveEdit();
  await new Promise(resolve => setImmediate(resolve));
  release.resolve();
  assert.deepEqual(await Promise.all([a, b]), [true, true]);
  assert.deepEqual(io.writes, [{ tags: ['first'] }, { status: 'paused' }]);
});

test('R15 a draft storage interruption can recover without editing the field again', async t => {
  const { open, io, draft } = fixture(t);
  const page = await open();
  io.failWrite = true;
  page.setEditTags('retry me');
  await page.draftWrite;
  assert.equal(await page.saveEdit(), false);
  assert.equal(page.error, 'storage_unavailable');
  assert.equal(page.editTags, 'retry me');
  assert.deepEqual(io.writes, []);
  io.failWrite = false;
  assert.equal(await page.saveEdit(), true);
  assert.deepEqual(io.writes, [{ tags: ['retry', 'me'] }]);
  assert.deepEqual(draft(), {});
});

test('R15 a known successful PUT with failed receipt cleanup retries storage only', async t => {
  const { open, io, row, draft } = fixture(t);
  const page = await open();
  page.setEditTags('once');
  await page.draftWrite;
  io.reply = async () => { io.failWrite = true; return { id: row.id }; };
  assert.equal(await page.saveEdit(), false);
  await page.draftWrite;
  assert.equal(page.error, 'storage_unavailable');
  assert.deepEqual(io.writes, [{ tags: ['once'] }]);
  io.failWrite = false;
  assert.equal(await page.saveEdit(), true);
  assert.deepEqual(io.writes, [{ tags: ['once'] }]);
  assert.deepEqual(draft(), {});
});

test('R15 a malformed ignored list cannot silently acknowledge a submitted field', async t => {
  const { open, io, row, draft } = fixture(t);
  const page = await open();
  page.setEditTags('mine');
  io.reply = async () => ({ id: row.id, ignored: [{ reason: 'not applied' }] });
  assert.equal(await page.saveEdit(), false);
  assert.equal(draft().tags, 'mine');
  assert.equal(page.writeState, 'unknown');
  assert.equal(await page.saveEdit(), false);
  assert.equal(io.writes.length, 1);
});

test('R15 a reconnect while a metadata PUT completes still settles accepted revisions while lease is valid', async t => {
  const { open, client, io, meta, row, draft } = fixture(t);
  const page = await open();
  page.setEditTags('accepted');
  await page.draftWrite;
  io.reply = async () => {
    // Reconnect bumps connectionGeneration while PUT succeeds on the server.
    client.bumpGeneration();
    return { id: row.id };
  };
  assert.equal(await page.saveEdit(), false);
  assert.deepEqual(io.writes, [{ tags: ['accepted'] }]);
  assert.deepEqual(draft(), {}, 'accepted revision must be cleaned from local storage even after reconnect');

  // Another client updates tags remotely; reopening must NOT re-submit the already-accepted tag!
  meta.tags = ['newer-remote'];
  const reopened = await open();
  assert.equal(reopened.canSaveEdit(), false);
  assert.equal(reopened.editTags, 'newer-remote');
  assert.deepEqual(io.writes, [{ tags: ['accepted'] }]);
});
