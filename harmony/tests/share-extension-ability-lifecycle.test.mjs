import assert from 'node:assert/strict';
import { existsSync, readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import test from 'node:test';

const mock = {
  readPayloadCalls: 0,
  readPayloadImpl: async () => ({
    hasContent: true,
    title: 'Shared',
    text: 'Body',
    url: '',
    mediaUris: [],
    mediaItems: [],
    rejectedUris: [],
    overflowMediaCount: 0,
    scanTruncated: false,
    draftText: 'Shared\nBody'
  }),
  stringsBound: [],
  throwBind: false
};

globalThis.__shareExtTest = mock;
globalThis.LocalStorage = class FakeLocalStorage extends Map {
  setOrCreate(k, v) {
    this.set(k, v);
  }
};

const stubs = new Map([
  ['@kit.AbilityKit', `
    export class ShareExtensionAbility {}
    export const AbilityConstant = {}, UIExtensionContentSession = {}, Want = {};
  `],
  ['../xiaoyi/ShareReceiver', `
    export const ShareReceiver = {
      readPayload(want) {
        globalThis.__shareExtTest.readPayloadCalls++;
        return globalThis.__shareExtTest.readPayloadImpl(want);
      }
    };
  `],
  ['../design/Strings', `
    export const Strings = {
      bind(rm) {
        if (globalThis.__shareExtTest.throwBind) throw new Error('rm_unavailable');
        globalThis.__shareExtTest.stringsBound.push(rm);
      }
    };
  `],
  ['../platform/ShareExtensionPreFill', `
    export class ShareLaunchBridge {
      payloadJson = '';
      disposed = false;
      listener = undefined;
      subscribe(fn) { this.listener = fn; }
      unsubscribe() { this.listener = undefined; }
      publish(json) {
        if (this.disposed) return;
        this.payloadJson = json;
        if (this.listener) this.listener(json);
      }
    }
  `]
]);

registerHooks({
  resolve(specifier, context, next) {
    if (stubs.has(specifier)) {
      return { url: 'share-ext-stub:' + specifier, shortCircuit: true };
    }
    if (specifier.startsWith('.') && context.parentURL && !context.parentURL.startsWith('share-ext-stub:')) {
      for (const ext of ['.ets', '.ts']) {
        const candidate = new URL(specifier + ext, context.parentURL);
        if (existsSync(candidate)) return { url: candidate.href, shortCircuit: true };
      }
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url.startsWith('share-ext-stub:')) {
      return { format: 'module', shortCircuit: true, source: stubs.get(url.slice('share-ext-stub:'.length)) };
    }
    if (url.endsWith('.ets') || url.endsWith('.ts')) {
      const raw = readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\s*|@Trace\s+/g, '');
      return { format: 'module', shortCircuit: true, source: stripTypeScriptTypes(raw, { mode: 'transform' }) };
    }
    return next(url, context);
  }
});

const { default: PersonaShareExtensionAbility } =
  await import('../entry/src/main/ets/shareability/PersonaShareExtensionAbility.ets');

function resetMock() {
  mock.readPayloadCalls = 0;
  mock.stringsBound.length = 0;
  mock.throwBind = false;
}

test('PersonaShareExtensionAbility cleans up leaked bridge and skips ShareReceiver.readPayload if session.loadContent throws', () => {
  resetMock();
  const ability = new PersonaShareExtensionAbility();
  ability.context = { resourceManager: { tag: 'rm' } };
  ability.onCreate({});

  const badSession = {
    loadContent() {
      throw new Error('window_session_closed');
    }
  };

  assert.doesNotThrow(
    () => ability.onSessionCreate({ parameters: { text: 'hello' } }, badSession),
    'onSessionCreate must handle synchronous session.loadContent failure cleanly'
  );
  assert.equal(ability.sessionBridges.size, 0, 'failed loadContent must not leak session/bridge in sessionBridges');
  assert.equal(mock.readPayloadCalls, 0, 'failed loadContent must not start ShareReceiver.readPayload');
});

test('PersonaShareExtensionAbility ignores onSessionCreate after onDestroy without leaking sessions or loading content', () => {
  resetMock();
  const ability = new PersonaShareExtensionAbility();
  ability.context = { resourceManager: { tag: 'rm' } };
  ability.onCreate({});
  ability.onDestroy();

  let loaded = false;
  const lateSession = {
    loadContent() {
      loaded = true;
    }
  };
  ability.onSessionCreate({ parameters: { text: 'late' } }, lateSession);
  assert.equal(loaded, false, 'destroyed ShareExtensionAbility must not load content for a late session');
  assert.equal(ability.sessionBridges.size, 0, 'destroyed ShareExtensionAbility must not retain late session bridges');
  assert.equal(mock.readPayloadCalls, 0);
});

test('PersonaShareExtensionAbility guards missing or throwing resourceManager in onCreate and onSessionCreate', async () => {
  resetMock();
  const ability = new PersonaShareExtensionAbility();
  ability.context = undefined;
  assert.doesNotThrow(() => ability.onCreate({}), 'onCreate must not throw when context is undefined');

  mock.throwBind = true;
  ability.context = { resourceManager: { tag: 'broken-rm' } };
  let loadedStorage = null;
  const session = {
    loadContent(_path, storage) {
      loadedStorage = storage;
    }
  };
  assert.doesNotThrow(
    () => ability.onSessionCreate({ parameters: { text: 'ok' } }, session),
    'onSessionCreate must continue loading ShareSheetPage even if Strings.bind throws'
  );
  await Promise.resolve();
  assert.ok(loadedStorage, 'ShareSheetPage must still load when resourceManager binding fails');
  assert.equal(mock.readPayloadCalls, 1);
  ability.onSessionDestroy(session);
  assert.equal(ability.sessionBridges.size, 0);
});
