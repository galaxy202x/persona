import assert from 'node:assert/strict';
import { existsSync, readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import test from 'node:test';

globalThis.LocalStorage = class FakeLocalStorage extends Map {
  setOrCreate(k, v) {
    this.set(k, v);
  }
};

const stubs = new Map([
  ['@kit.AbilityKit', 'export const common = {};'],
  ['@kit.LiveViewKit', 'export class LiveViewCardExtensionAbility {}'],
  ['../design/Strings', 'export const Strings = { bind() {} }; export const tr = (k) => k;']
]);

registerHooks({
  resolve(specifier, context, next) {
    if (stubs.has(specifier)) {
      return { url: 'lv-card-stub:' + specifier, shortCircuit: true };
    }
    if (specifier.startsWith('.') && context.parentURL && !context.parentURL.startsWith('lv-card-stub:')) {
      for (const ext of ['.ets', '.ts']) {
        const candidate = new URL(specifier + ext, context.parentURL);
        if (existsSync(candidate)) return { url: candidate.href, shortCircuit: true };
      }
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url.startsWith('lv-card-stub:')) {
      return { format: 'module', shortCircuit: true, source: stubs.get(url.slice('lv-card-stub:'.length)) };
    }
    if (url.endsWith('.ets') || url.endsWith('.ts')) {
      const raw = readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\s*|@Trace\s+/g, '');
      return { format: 'module', shortCircuit: true, source: stripTypeScriptTypes(raw, { mode: 'transform' }) };
    }
    return next(url, context);
  }
});

const { default: PersonaLiveViewCardAbility } =
  await import('../entry/src/main/ets/liveview/PersonaLiveViewCardAbility.ets');

const cardPagePath = new URL('../entry/src/main/ets/pages/LiveViewCardPage.ets', import.meta.url);

function loadLiveViewCardPage(storage) {
  const source = readFileSync(cardPagePath, 'utf8');
  const helperFnStart = source.indexOf('function readStorageString(');
  const structStart = source.indexOf('struct LiveViewCardPage {');
  const builderStart = source.indexOf('  @Builder', structStart);
  assert.ok(helperFnStart >= 0 && structStart > helperFnStart && builderStart > structStart);

  const helperFnSrc = source.slice(helperFnStart, source.indexOf('@Entry', helperFnStart));
  const bodySrc = source
    .slice(source.indexOf('{', structStart) + 1, builderStart)
    .replace(/@Local\s+/g, '');

  const wrapped = `${helperFnSrc}
class LiveViewCardPageHarness {
  ${bodySrc}
  getUIContext() {
    return {
      getHostContext: () => ({ resourceManager: {} }),
      getSharedLocalStorage: () => storage
    };
  }
}`;

  const Colors = {
    ink: 'ink',
    working: 'working',
    workingWash: 'workingWash',
    action: 'action',
    accentWell: 'accentWell',
    danger: 'danger',
    dangerWash: 'dangerWash',
    positive: 'positive',
    positiveWash: 'positiveWash'
  };
  const Strings = { bind() {} };
  const tr = (k) => `TR:${k}`;

  const Page = new Function(
    'Colors',
    'Strings',
    'tr',
    'storage',
    stripTypeScriptTypes(wrapped, { mode: 'transform' }) + '\nreturn LiveViewCardPageHarness;'
  )(Colors, Strings, tr, storage);

  const page = new Page();
  page.aboutToAppear();
  return page;
}

test('locked meeting, recording, and swarm LiveView cards leave title empty so LiveViewCardPage renders localized redacted labels', () => {
  const ability = new PersonaLiveViewCardAbility();

  for (const [mode, fallbackKey] of [
    ['meeting', 'live_view_meeting_redacted'],
    ['recording', 'live_view_recording_default_topic'],
    ['swarm', 'live_view_swarm_redacted']
  ]) {
    const info = ability.onRender({
      mode,
      phase: mode === 'meeting' ? 'live' : mode === 'recording' ? 'recording' : 'working',
      locked: '1',
      title: 'Confidential 1:1 with Finance',
      topic: 'Confidential 1:1 with Finance',
      working: '2',
      total: '4',
      'ohos.extra.param.key.fontColor': '#FFFFFFFF'
    });

    assert.equal(
      info.storage.get('title'),
      '',
      `locked ${mode} card must not inject hardcoded "Persona" title over localized redacted fallback`
    );

    const page = loadLiveViewCardPage(info.storage);
    assert.equal(page.title, '', `LiveViewCardPage must preserve empty redacted title for ${mode}`);
    const displayedHeading = mode === 'swarm'
      ? (page.title || `TR:${fallbackKey}`)
      : (page.topic || page.title || `TR:${fallbackKey}`);
    assert.equal(
      displayedHeading,
      `TR:${fallbackKey}`,
      `locked ${mode} card must reach localized fallback ${fallbackKey} instead of hardcoded Persona`
    );
  }
});

test('locked LiveView custom card preserves strictly validated hex fontColor and drops invalid/sensitive fontColor values', () => {
  const ability = new PersonaLiveViewCardAbility();

  const lockedHex = ability.onRender({
    mode: 'meeting',
    phase: 'live',
    locked: '1',
    title: 'Private planning',
    'ohos.extra.param.key.fontColor': '#FFEFEFEF'
  });
  assert.equal(
    lockedHex.storage.get('fontColor'),
    '#FFEFEFEF',
    'locked LiveView card must retain system hex fontColor for lock-screen contrast'
  );
  const lockedPage = loadLiveViewCardPage(lockedHex.storage);
  assert.equal(lockedPage.primaryTextColor(), '#FFEFEFEF');

  // Non-hex or sensitive string stuffed into fontColor must be rejected on both locked and unlocked cards.
  for (const locked of ['0', '1']) {
    const badColor = ability.onRender({
      mode: 'fleet',
      phase: 'working',
      locked,
      'ohos.extra.param.key.fontColor': 'Bearer secret-token-12345'
    });
    assert.equal(
      badColor.storage.get('fontColor'),
      '',
      `non-hex fontColor must be stripped when locked=${locked}`
    );
  }
});
