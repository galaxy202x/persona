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

class FakeResourceRow {
  constructor(raw, kind = 'session') {
    this._raw = { ...raw };
    this.kind = kind;
    this.id = String(raw.id || raw.session_id || raw.conversation_id || '');
    this.session = String(raw.session_id || raw.id || '');
    this.machine = String(raw.machine_id || raw.machine || '');
    this.title = String(raw.title || '');
    this.path = String(raw.path || '');
    this.group = String(raw.group || '');
    this.manager = String(raw.manager || '');
  }
  data() { return { ...this._raw }; }
  key() { return `${this.machine}:${this.session || this.id}`; }
  static from(raw, kind = 'session') { return new FakeResourceRow(raw, kind); }
}

const FakeWire = {
  rows(res, key) {
    const arr = res && Array.isArray(res[key]) ? res[key] : [];
    return arr;
  },
  text(obj, key, fallback = '') {
    const v = obj && obj[key];
    return typeof v === 'string' ? v : fallback;
  },
  bool(obj, key) {
    return Boolean(obj && obj[key] === true);
  }
};

function compileArchivedSheet() {
  const src = readEts('components/ArchivedConversationsSheet.ets');
  const rawBody = stripUiMembers(extractStructBody(src, 'ArchivedConversationsSheet'));
  const classTs = `type ArchivedTab = 'chats' | 'agents';\nclass ArchivedConversationsSheet {\n${rawBody}\n}`
    .replace(/@Require\s+@Param\s+/g, '')
    .replace(/@Param\s+/g, '')
    .replace(/@Local\s+/g, '')
    .replace(/@Event\s+/g, '')
    .replace(/@Computed\s+/g, '')
    .replace(/@Monitor\([^)]*\)\s*/g, '');
  const js = stripTypeScriptTypes(classTs, { mode: 'transform' });

  const toasts = [];
  const haptics = [];
  const sandbox = {
    ArrayDataSource: class ArrayDataSource {
      constructor() { this.items = []; }
      replaceAll(next) { this.items = Array.isArray(next) ? next.slice() : []; }
    },
    ResourceRow: FakeResourceRow,
    Wire: FakeWire,
    segment: (s) => encodeURIComponent(s),
    tr: (k) => k,
    trError: (k) => `err:${k}`,
    isDeletedConversation: () => false,
    sidebarConversationTitle: (r) => r.title || r.id,
    secondaryPlacementLayout: () => ({ visibility: new Map() }),
    canDeleteConversationRecord: () => false,
    confirmAndDeleteAssistantConversation: () => {},
    Haptics: {
      tap() { haptics.push('tap'); },
      selection() { haptics.push('selection'); },
      success() { haptics.push('success'); },
      error() { haptics.push('error'); }
    },
    toastCenter: {
      success(m) { toasts.push({ kind: 'success', m }); },
      error(m) { toasts.push({ kind: 'error', m }); }
    },
    nativeEnvironment: { isCompactSlab: false, dark: false }
  };
  vm.createContext(sandbox);
  vm.runInContext(`${js}\nglobalThis.ArchivedConversationsSheet = ArchivedConversationsSheet;`, sandbox);
  return { ArchivedConversationsSheet: sandbox.ArchivedConversationsSheet, src, toasts, haptics };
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

function makeModel(scopeId, callHandler) {
  let gen = 1;
  const calls = [];
  const archivedMutations = [];
  const errors = [];
  let refreshes = 0;
  const model = {
    connected: true,
    profile: { id: scopeId, manager: 'mgr-1' },
    conversations: [],
    error: '',
    publicPlacementRead: null,
    calls,
    archivedMutations,
    errors,
    get refreshes() { return refreshes; },
    connectionGeneration() { return gen; },
    scope() { return scopeId; },
    owns(g, s) { return model.connected && g === gen && s === scopeId; },
    bumpGeneration() { gen++; },
    disconnect() { model.connected = false; gen++; },
    reconnect() { model.connected = true; gen++; },
    operationBlocked() { return false; },
    machineName(m) { return m; },
    setConversationArchived(machine, id, archived) {
      archivedMutations.push({ machine, id, archived });
    },
    reportError(err) {
      model.error = err?.message || 'failed';
      errors.push(model.error);
    },
    async refresh() { refreshes++; },
    repo() {
      return {
        call(url, method = 'GET', body = {}, op = '', admit) {
          const entry = { url, method, body, op, admit };
          calls.push(entry);
          return callHandler(entry, calls.length);
        }
      };
    }
  };
  return model;
}

function makeSheet(ArchivedConversationsSheet, model, initialTab = 'chats') {
  const sheet = new ArchivedConversationsSheet();
  sheet.model = model;
  sheet.initialTab = initialTab;
  sheet.placementFormFactor = 'compact';
  sheet.onOpen = () => {};
  sheet.onClose = () => {};
  sheet.onConversationDeleted = () => {};
  return sheet;
}

test('ArchivedConversationsSheet declares aboutToDisappear lifecycle teardown', () => {
  const { src } = compileArchivedSheet();
  assert.match(src, /aboutToDisappear\s*\(\)\s*:\s*void/);
});

test('loadArchivedAgents clears loadingAgents on generation bump, tab switch + Hub change, and passes admit', async () => {
  const { ArchivedConversationsSheet } = compileArchivedSheet();

  // Case 1: Same-Hub connection generation bump mid-load must NOT permanently wedge loadingAgents
  const gate1 = deferred();
  const model1 = makeModel('hub-a', () => gate1.promise);
  const sheet = makeSheet(ArchivedConversationsSheet, model1, 'agents');
  sheet.aboutToAppear();
  assert.equal(sheet.loadingAgents, true);
  assert.equal(typeof model1.calls[0].admit, 'function', 'GET /api/v1/sessions/archived must pass admit');
  assert.equal(model1.calls[0].admit(), true);

  model1.bumpGeneration();
  assert.equal(model1.calls[0].admit(), false);
  gate1.resolve({ sessions: [{ session_id: 's1', machine_id: 'm1', title: 'Stale' }] });
  await flush();
  assert.equal(sheet.loadingAgents, false, 'loadingAgents must not stay wedged true after generation bump');
  assert.equal(sheet.archivedAgents.length, 0, 'stale generation response must not populate archivedAgents');

  // Case 2: Start loading on agents tab, switch to chats tab, switch Hub -> loadingAgents must reset and stale response ignored
  const gate2 = deferred();
  const model2 = makeModel('hub-a', () => gate2.promise);
  const model3 = makeModel('hub-b', async () => ({ sessions: [] }));
  const sheet2 = makeSheet(ArchivedConversationsSheet, model2, 'agents');
  sheet2.aboutToAppear();
  assert.equal(sheet2.loadingAgents, true);
  sheet2.selectTab('chats');
  sheet2.model = model3;
  sheet2.onModelChanged();
  assert.equal(sheet2.loadingAgents, false, 'onModelChanged must reset loadingAgents even when on chats tab');
  gate2.resolve({ sessions: [{ session_id: 's2', machine_id: 'm1', title: 'Leak' }] });
  await flush();
  assert.equal(sheet2.archivedAgents.length, 0);
  assert.equal(sheet2.loadingAgents, false);
});

test('unarchive and unarchiveAgent roll back optimistic archived=false on disconnect/generation loss and suppress post-unmount UI side effects', async () => {
  const { ArchivedConversationsSheet, toasts, haptics } = compileArchivedSheet();

  // Case 1: unarchive() fails after Hub disconnect -> must STILL roll back optimistic setConversationArchived(..., true)
  const gateChat = deferred();
  const modelChat = makeModel('hub-a', () => gateChat.promise);
  const chatRow = FakeResourceRow.from({ id: 'c1', machine_id: 'm1', archived: true, title: 'Chat 1' }, 'conversation');
  modelChat.conversations = [chatRow];
  const sheetChat = makeSheet(ArchivedConversationsSheet, modelChat, 'chats');
  sheetChat.aboutToAppear();

  const pChat = sheetChat.unarchive(chatRow);
  assert.deepEqual(modelChat.archivedMutations, [{ machine: 'm1', id: 'c1', archived: false }]);
  modelChat.disconnect();
  gateChat.reject(new Error('network_drop'));
  await pChat;
  assert.deepEqual(
    modelChat.archivedMutations,
    [
      { machine: 'm1', id: 'c1', archived: false },
      { machine: 'm1', id: 'c1', archived: true }
    ],
    'failed unarchive after disconnect on same scope must roll back optimistic unarchive'
  );
  assert.equal(toasts.length, 0, 'disconnect rollback must not show stale error toast');
  assert.equal(haptics.length, 0);

  // Case 2: unarchiveAgent() fails after unmount -> must roll back optimistic state and NOT show toast/haptics
  const gateAgent = deferred();
  const modelAgent = makeModel('hub-a', () => gateAgent.promise);
  const agentRow = FakeResourceRow.from({ session_id: 'a1', machine_id: 'm1', title: 'Agent 1' }, 'session');
  const sheetAgent = makeSheet(ArchivedConversationsSheet, modelAgent, 'agents');
  sheetAgent.aboutToAppear();
  sheetAgent.archivedAgents = [agentRow];

  const pAgent = sheetAgent.unarchiveAgent(agentRow);
  assert.equal(modelAgent.calls.at(-1).admit(), true);
  sheetAgent.aboutToDisappear();
  assert.equal(modelAgent.calls.at(-1).admit(), false, 'admit must turn false on unmount');
  gateAgent.reject(new Error('request_updated'));
  await pAgent;
  assert.deepEqual(
    modelAgent.archivedMutations,
    [
      { machine: 'm1', id: 'a1', archived: false },
      { machine: 'm1', id: 'a1', archived: true }
    ],
    'unarchiveAgent failure after unmount must roll back optimistic archived=false'
  );
  assert.equal(toasts.length, 0);
  assert.equal(haptics.length, 0);
  assert.equal(sheetAgent.busyKeys.length, 0);
});

test('50-seed deterministic interleaving never wedges loadingAgents/busyKeys, never leaks cross-Hub agents, and balances optimistic archive state', async () => {
  const { ArchivedConversationsSheet } = compileArchivedSheet();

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
    const rand = mulberry32(seed * 613 + 7);
    const pending = [];
    const optimisticState = new Map(); // `${scope}:${m}:${id}` -> boolean

    const mkHub = (scopeId) => {
      const m = makeModel(scopeId, (call) => {
        const g = deferred();
        pending.push({ scope: scopeId, call, gate: g });
        return g.promise;
      });
      m.setConversationArchived = (machine, id, archived) => {
        optimisticState.set(`${scopeId}:${machine}:${id}`, archived);
      };
      m.conversations = [
        FakeResourceRow.from({ id: `${scopeId}-c1`, machine_id: 'm1', archived: true, title: `${scopeId} chat` }, 'conversation')
      ];
      return m;
    };

    const hubs = [mkHub('hub-a'), mkHub('hub-b')];
    let cur = 0;
    const sheet = makeSheet(ArchivedConversationsSheet, hubs[0], 'agents');
    sheet.aboutToAppear();

    const succeededUnarchives = new Set();

    for (let step = 0; step < 20; step++) {
      const r = rand();
      if (r < 0.16) {
        sheet.selectTab(sheet.tab === 'chats' ? 'agents' : 'chats');
      } else if (r < 0.30) {
        cur = 1 - cur;
        sheet.model = hubs[cur];
        sheet.onModelChanged();
      } else if (r < 0.44) {
        if (hubs[cur].connected) hubs[cur].disconnect();
        else hubs[cur].reconnect();
        sheet.onModelChanged();
      } else if (r < 0.54) {
        hubs[cur].bumpGeneration();
      } else if (r < 0.66) {
        void sheet.unarchive(hubs[cur].conversations[0]);
      } else if (r < 0.76) {
        const row = FakeResourceRow.from({ session_id: `${hubs[cur].scope()}-a1`, machine_id: 'm1', title: 'A1' }, 'session');
        void sheet.unarchiveAgent(row);
      } else if (pending.length > 0) {
        const idx = Math.floor(rand() * pending.length);
        const item = pending.splice(idx, 1)[0];
        if (item.call.url === '/api/v1/sessions/archived') {
          if (rand() < 0.75) {
            item.gate.resolve({
              sessions: [{ session_id: `${item.scope}-a1`, machine_id: 'm1', title: `${item.scope} agent` }]
            });
          } else {
            item.gate.reject(new Error('load_fail'));
          }
        } else {
          const admitted = typeof item.call.admit === 'function' ? item.call.admit() : true;
          if (admitted && rand() < 0.5) {
            const matchChat = item.call.url.match(/\/conversations\/([^/]+)\/unarchive/);
            const matchAgent = item.call.url.match(/\/sessions\/([^/]+)\/([^/]+)\/unarchive/);
            if (matchChat) succeededUnarchives.add(`${item.scope}:m1:${decodeURIComponent(matchChat[1])}`);
            if (matchAgent) succeededUnarchives.add(`${item.scope}:${decodeURIComponent(matchAgent[1])}:${decodeURIComponent(matchAgent[2])}`);
            item.gate.resolve({ ok: true });
          } else {
            item.gate.reject(new Error('unarchive_fail'));
          }
        }
        await flush();
      }
    }

    // Drain remaining pending requests as failures so any in-flight optimistic state must roll back
    while (pending.length > 0) {
      const item = pending.shift();
      item.gate.reject(new Error('drain_fail'));
      await flush();
    }
    await flush();

    assert.equal(sheet.loadingAgents, false, `seed=${seed}: loadingAgents must not stay wedged true`);
    assert.equal(sheet.busyKeys.length, 0, `seed=${seed}: busyKeys must drain cleanly`);
    const activeScope = hubs[cur].scope();
    for (const ag of sheet.archivedAgents) {
      assert.equal(ag.group, activeScope, `seed=${seed}: cross-Hub agent leaked (${ag.group} vs ${activeScope})`);
    }
    for (const [k, archivedVal] of optimisticState.entries()) {
      if (!succeededUnarchives.has(k)) {
        assert.equal(archivedVal, true, `seed=${seed}: failed unarchive ${k} leaked optimistic archived=false`);
      }
    }

    sheet.aboutToDisappear();
    assert.equal(sheet.loadingAgents, false);
    assert.equal(sheet.busyKeys.length, 0);
  }
});
