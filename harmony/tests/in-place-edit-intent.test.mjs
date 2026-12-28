import test from 'node:test';
import assert from 'node:assert/strict';
import {
  InPlaceEditJournal,
  currentEditBranches,
  editMessageFits,
  hydratedEditSource,
  matchesEditTail
} from '../entry/src/main/ets/core/RewindEdit.ts';

function memoryLease(store, key, options = {}) {
  const state = {
    valid: true,
    epoch: options.epoch ?? 1,
    failWrite: options.failWrite ?? null,
    writes: 0
  };
  return {
    state,
    lease: {
      storageOwner: options.owner || store,
      get epoch() { return state.epoch; },
      storageKey: key,
      valid: () => state.valid,
      read: async () => store.get(key) || '',
      compareAndWrite: async (expected, value) => {
        state.writes++;
        if (state.failWrite) {
          const err = state.failWrite();
          if (err) throw err;
        }
        if ((store.get(key) || '') !== expected) throw new Error('request_updated');
        store.set(key, value);
      },
      clearIfUnchanged: async expected => {
        if ((store.get(key) || '') !== expected) throw new Error('request_updated');
        store.delete(key);
      }
    }
  };
}

function editingIntent(overrides = {}) {
  return {
    phase: 'editing',
    target: 'chat-1',
    itemId: 'u1#0',
    rewindId: '',
    messageId: '',
    prefix: '',
    text: 'draft text',
    original: 'old text',
    review: false,
    version: 'v1',
    images: false,
    terminal: false,
    groupId: '',
    history: 'h1',
    clearDraft: '',
    ...overrides
  };
}

function rewindingIntent(overrides = {}) {
  return {
    phase: 'rewinding',
    target: 'chat-1',
    itemId: 'u1#0',
    rewindId: 'rw-1',
    messageId: 'msg-1',
    prefix: '',
    text: 'replacement',
    images: false,
    terminal: false,
    groupId: '',
    history: 'h1',
    clearDraft: '',
    ...overrides
  };
}

test('InPlaceEditJournal validates phase transitions and rejects corrupted records', async () => {
  const store = new Map();
  const { lease } = memoryLease(store, 'edit:1');
  const journal = new InPlaceEditJournal(lease, 'chat-1');
  assert.equal(await journal.load(), undefined);

  // editing -> rewinding -> ready -> sending -> ready -> clear
  await journal.checkpoint(editingIntent({ text: 'typing' }));
  assert.equal(journal.current().phase, 'editing');
  assert.equal(journal.current().text, 'typing');

  const rw = rewindingIntent();
  await journal.save(rw);
  // Cannot jump directly from rewinding to sending or change messageId.
  await assert.rejects(journal.save({ ...rw, phase: 'sending' }), /request_updated/);
  await assert.rejects(journal.save({ ...rw, phase: 'ready', messageId: 'other' }), /request_updated/);

  await journal.save({ ...rw, phase: 'ready', groupId: 'bg-1', history: 'h2' });
  await journal.save({ ...rw, phase: 'sending', groupId: 'bg-1', history: 'h2' });
  await journal.save({ ...rw, phase: 'ready', groupId: 'bg-1', history: 'h2' });
  await journal.clear();
  assert.equal(journal.current(), undefined);
  assert.equal(store.has('edit:1'), false);

  // Corrupted record throws invalid_edit on load.
  store.set('edit:1', JSON.stringify({ phase: 'rewinding', target: 'chat-1', itemId: 'u1#0', rewindId: '', messageId: '', prefix: '', text: 'x', images: false, terminal: false, groupId: '', history: '', clearDraft: '' }));
  const broken = new InPlaceEditJournal(lease, 'chat-1');
  await assert.rejects(broken.load(), /invalid_edit/);
});

test('InPlaceEditJournal coalesces checkpoints and retains transient editing failure until load retries', async () => {
  const store = new Map();
  const owner = {};
  let failOnce = true;
  const first = memoryLease(store, 'edit:coalesce', {
    owner,
    failWrite: () => (failOnce ? (failOnce = false, new Error('disk_busy')) : null)
  });
  const journal = new InPlaceEditJournal(first.lease, 'chat-1');
  await journal.load();

  await assert.rejects(journal.checkpoint(editingIntent({ text: 'unsaved keystroke' })), /disk_busy/);
  assert.equal(journal.hasUnsavedDraft(), true);
  assert.equal(store.has('edit:coalesce'), false);

  // A new controller on the same owner + epoch flushes the failed editing draft on load.
  const second = memoryLease(store, 'edit:coalesce', { owner });
  const reopened = new InPlaceEditJournal(second.lease, 'chat-1');
  const recovered = await reopened.load();
  assert.equal(recovered.text, 'unsaved keystroke');
  assert.equal(reopened.hasUnsavedDraft(), false);
  assert.equal(JSON.parse(store.get('edit:coalesce')).text, 'unsaved keystroke');

  // Re-pair (epoch change) discards a stale unsaved failure instead of reviving old hub drafts.
  failOnce = true;
  const third = memoryLease(store, 'edit:coalesce', { owner, epoch: 1, failWrite: () => new Error('io_err') });
  const j3 = new InPlaceEditJournal(third.lease, 'chat-1');
  await j3.load();
  await assert.rejects(j3.checkpoint(editingIntent({ text: 'old pairing draft' })), /io_err/);
  const fourth = memoryLease(store, 'edit:coalesce', { owner, epoch: 2 });
  const j4 = new InPlaceEditJournal(fourth.lease, 'chat-1');
  const afterRepair = await j4.load();
  assert.equal(afterRepair.text, 'unsaved keystroke');
  assert.equal(j4.hasUnsavedDraft(), false);
});

test('InPlaceEditJournal rolls back a disconnected rewind save to the prior editing draft', async () => {
  const store = new Map();
  const { lease } = memoryLease(store, 'edit:rollback');
  const journal = new InPlaceEditJournal(lease, 'chat-1');
  await journal.load();
  await journal.checkpoint(editingIntent({ text: 'before disconnect' }));

  let calls = 0;
  // First admit check passes before write; second fails after write (disconnect mid-save).
  await assert.rejects(
    journal.save(rewindingIntent({ text: 'before disconnect' }), () => ++calls === 1),
    /request_updated/
  );
  assert.equal(journal.current().phase, 'editing');
  assert.equal(journal.current().text, 'before disconnect');
  assert.equal(JSON.parse(store.get('edit:rollback')).phase, 'editing');
});

test('P2 InPlaceEditJournal clears an uncommitted editing save on empty storage when admit turns false', async () => {
  const store = new Map();
  const { lease } = memoryLease(store, 'edit:empty-rollback');
  const journal = new InPlaceEditJournal(lease, 'chat-1');
  await journal.load();

  let calls = 0;
  await assert.rejects(
    journal.save(editingIntent({ text: 'lost admission' }), () => ++calls === 1),
    /request_updated/
  );
  assert.equal(journal.current(), undefined);
  assert.equal(store.has('edit:empty-rollback'), false);
});

test('P2 InPlaceEditJournal discards rejected edit when admission is lost alongside a transient write failure', async () => {
  const store = new Map();
  const owner = {};
  let admitted = true;
  const first = memoryLease(store, 'edit:admit-fail', {
    owner,
    failWrite: () => {
      admitted = false;
      return new Error('disk_busy');
    }
  });
  const journal = new InPlaceEditJournal(first.lease, 'chat-1');
  await journal.load();

  await assert.rejects(
    journal.save(editingIntent({ text: 'rejected transient edit' }), () => admitted),
    /request_updated/
  );
  assert.equal(journal.hasUnsavedDraft(), false, 'rejected edit must not remain cached as an unsaved failure');
  assert.equal(store.has('edit:admit-fail'), false);

  // Reopening on the same owner + epoch must NOT auto-persist the rejected edit.
  const second = memoryLease(store, 'edit:admit-fail', { owner });
  const reopened = new InPlaceEditJournal(second.lease, 'chat-1');
  assert.equal(await reopened.load(), undefined);
  assert.equal(reopened.hasUnsavedDraft(), false);
  assert.equal(store.has('edit:admit-fail'), false);
});

test('RewindEdit pure helpers enforce UTF-8 budget, full-item hydration integrity, and active edit tail matching', () => {
  assert.equal(editMessageFits('hello'), true);
  assert.equal(editMessageFits('x'.repeat(100000)), true);
  assert.equal(editMessageFits('x'.repeat(100001)), false);
  assert.equal(editMessageFits('🌿'.repeat(25000)), true);
  assert.equal(editMessageFits('🌿'.repeat(25001)), false);

  const prefix = '<persona-context kind="quote">quoted</persona-context>\n\n';
  const full = prefix + 'actual question';
  const fullBytes = Buffer.byteLength(full, 'utf8');
  assert.deepEqual(hydratedEditSource(full, prefix, 'actual question', fullBytes), {
    prefix,
    editable: 'actual question'
  });
  // Clipped quote where prefix differs from full re-splits against visible question.
  assert.deepEqual(hydratedEditSource(full, '<persona-context kind="quote">q</persona-context>\n\n', 'actual question', fullBytes), {
    prefix,
    editable: 'actual question'
  });
  // Byte mismatch or zero bytes fails closed.
  assert.equal(hydratedEditSource(full, prefix, 'actual question', fullBytes + 1), undefined);
  assert.equal(hydratedEditSource(full, prefix, 'actual question', 0), undefined);

  const items = [
    { id: 'u1#0', seq: 1, role: 'user', kind: 'text', text: 'first prompt' },
    { id: 'a1#0', seq: 2, role: 'assistant', kind: 'text', text: 'reply 1' },
    { id: 'u2#0', seq: 3, role: 'user', kind: 'text', text: 'second prompt' },
    { id: 'a2#0', seq: 4, role: 'assistant', kind: 'text', text: 'reply 2' },
    { id: 'wake#0', seq: 5, role: 'user', kind: 'text', text: 'wake', wake: true },
    { id: 'task#0', seq: 6, role: 'user', kind: 'text', text: 'task note', task: { id: 't1' } }
  ];
  assert.equal(matchesEditTail(items, 'a2#0'), true);
  assert.equal(matchesEditTail(items, 'task#0'), true);
  assert.equal(matchesEditTail(items, 'u2#0'), true);
  // Displaced behind a newer owner prompt u2#0 -> expired!
  assert.equal(matchesEditTail(items, 'a1#0'), false);
  assert.equal(matchesEditTail(items, 'u1#0'), false);
  assert.equal(matchesEditTail([], ''), true);
  assert.equal(matchesEditTail(items, ''), false);

  const branches = [
    { group_id: 'g-old', kind: 'edit', anchor_item_id: 'a1#0' },
    { group_id: 'g-live', kind: 'edit', anchor_item_id: 'a2#0' },
    { group_id: 'g-rewind', kind: 'rewind', anchor_item_id: 'u1#0' }
  ];
  assert.deepEqual(
    currentEditBranches(items, branches).map(b => b.group_id),
    ['g-live', 'g-rewind']
  );
});
