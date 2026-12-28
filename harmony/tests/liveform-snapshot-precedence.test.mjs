import assert from 'node:assert/strict';
import { existsSync, readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import test from 'node:test';

const mirror = new Map();
globalThis.__liveFormPrecMock = { mirror };
globalThis.canIUse = () => true;
globalThis.LocalStorage = class extends Map {
  setOrCreate(k, v) { this.set(k, v); }
};

const kits = new Map([
  ['@kit.AbilityKit', 'export const common = {};'],
  ['@kit.FormKit', 'export class LiveFormExtensionAbility {}'],
  ['../design/Strings', 'export const Strings = { bind() {} };'],
  ['../platform/WidgetSharedStore', `
    const m = globalThis.__liveFormPrecMock.mirror;
    export const widgetSharedStore = {
      readSyncMirror(_ctx, key) { return m.get(key) || ''; }
    };
  `]
]);

registerHooks({
  resolve(specifier, context, next) {
    if (kits.has(specifier)) return { url: 'lf-prec:' + specifier, shortCircuit: true };
    if (context.parentURL?.includes('/entry/src/main/ets/') && specifier.startsWith('.')) {
      for (const ext of ['.ts', '.ets']) {
        const candidate = new URL(specifier + ext, context.parentURL);
        if (existsSync(candidate)) return { url: candidate.href, shortCircuit: true };
      }
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url.startsWith('lf-prec:')) {
      return { format: 'module', shortCircuit: true, source: kits.get(url.slice(8)) };
    }
    if (url.endsWith('.ets') || url.endsWith('.ts')) {
      const raw = readFileSync(new URL(url), 'utf8')
        .replace(/@ObservedV2\s*/g, '')
        .replace(/@Trace\s+/g, '');
      return { format: 'module', shortCircuit: true, source: stripTypeScriptTypes(raw, { mode: 'transform' }) };
    }
    return next(url, context);
  }
});

const { default: PersonaLiveFormExtensionAbility } =
  await import('../entry/src/main/ets/formability/PersonaLiveFormExtensionAbility.ets');

function renderLiveForm(cardsObj, legacyObj) {
  mirror.clear();
  if (cardsObj !== undefined) mirror.set('cards_snapshot', JSON.stringify(cardsObj));
  if (legacyObj !== undefined) mirror.set('snapshot', JSON.stringify(legacyObj));
  const ability = new PersonaLiveFormExtensionAbility();
  ability.context = { resourceManager: {} };
  let storage;
  ability.onLiveFormCreate(
    { formId: 'form-1', borderRadius: 16 },
    { loadContent(_page, s) { storage = s; } }
  );
  return JSON.parse(storage.get('liveFormParamsJson'));
}

test('fresh cards_snapshot with zero counts does not resurrect stale legacy counts', () => {
  const now = 1_790_000_000_000;
  const params = renderLiveForm(
    { version: 1, workingCount: 0, needsYouCount: 0, updatedAt: now },
    { workingCount: 4, needsYouCount: 2, updatedAt: now - 60_000 }
  );
  assert.equal(params.workingCount, 0, 'fresh cards workingCount=0 must not fall back to stale legacy workingCount');
  assert.equal(params.pendingCount, 0, 'fresh cards needsYouCount=0 must not fall back to stale legacy needsYouCount');
});

test('fresh cards_snapshot does not mix zero workingCount with legacy workingCount when pendingCount is non-zero', () => {
  const now = 1_790_000_000_000;
  const params = renderLiveForm(
    { version: 1, workingCount: 0, needsYouCount: 1, updatedAt: now },
    { workingCount: 5, needsYouCount: 0, updatedAt: now - 30_000 }
  );
  assert.equal(params.workingCount, 0);
  assert.equal(params.pendingCount, 1);
});

test('missing cards_snapshot still falls back to legacy snapshot when legacy has updatedAt > 0', () => {
  const now = 1_790_000_000_000;
  const params = renderLiveForm(
    undefined,
    { workingCount: 3, needsYouCount: 1, updatedAt: now }
  );
  assert.equal(params.workingCount, 3);
  assert.equal(params.pendingCount, 1);
});
