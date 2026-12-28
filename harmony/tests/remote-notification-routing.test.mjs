import assert from 'node:assert/strict';
import { existsSync, readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import test from 'node:test';

const stubs = new Map([
  ['@kit.AbilityKit', 'export const common = {};'],
  ['@kit.PushKit', `
    export class RemoteNotificationExtensionAbility {}
    export const pushService = {};
  `]
]);

registerHooks({
  resolve(specifier, context, next) {
    if (stubs.has(specifier)) {
      return { url: 'remote-push-stub:' + specifier, shortCircuit: true };
    }
    if (specifier.startsWith('.') && context.parentURL && !context.parentURL.startsWith('remote-push-stub:')) {
      for (const ext of ['.ets', '.ts']) {
        const candidate = new URL(specifier + ext, context.parentURL);
        if (existsSync(candidate)) return { url: candidate.href, shortCircuit: true };
      }
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url.startsWith('remote-push-stub:')) {
      return { format: 'module', shortCircuit: true, source: stubs.get(url.slice('remote-push-stub:'.length)) };
    }
    if (url.endsWith('.ets') || url.endsWith('.ts')) {
      const raw = readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\s*|@Trace\s+/g, '');
      return { format: 'module', shortCircuit: true, source: stripTypeScriptTypes(raw, { mode: 'transform' }) };
    }
    return next(url, context);
  }
});

const { default: PersonaRemoteNotificationAbility } =
  await import('../entry/src/main/ets/push/PersonaRemoteNotificationAbility.ets');
const { parseXiaoYiWant } =
  await import('../entry/src/main/ets/core/XiaoYiRoutes.ts');
const { parseMeetingGuardOpenRequest } =
  await import('../entry/src/main/ets/core/MeetingGuard.ts');

function makeAbility() {
  const ext = new PersonaRemoteNotificationAbility();
  ext.context = {
    resourceManager: {
      getStringByNameSync(name) {
        if (name === 'push_remote_notification_title') return 'Persona';
        if (name === 'push_remote_notification_body') return 'Open Persona';
        return '';
      }
    }
  };
  return ext;
}

test('session remote push notification builds a WantAgent route that EntryAbility/parseXiaoYiWant can open', async () => {
  const ext = makeAbility();
  const content = await ext.onReceiveMessage({
    id: 1,
    type: 'ALERT',
    data: JSON.stringify({
      title: 'Approval needed',
      body: 'Approve bash command',
      profile: 'hub-1',
      manager: 'personal',
      machine: 'mac-1',
      session: 'sess-9'
    })
  });

  assert.equal(content.wantAgent.abilityName, 'EntryAbility');
  // Both full Want (with uri) and parameters-only warm launch must resolve to the target session.
  const withUri = parseXiaoYiWant(content.wantAgent.uri || '', content.wantAgent.parameters);
  assert.ok(withUri, 'remote session push must resolve via parseXiaoYiWant with wantAgent.uri');
  assert.equal(withUri.dest, 'session');
  assert.equal(withUri.profile, 'hub-1');
  assert.equal(withUri.manager, 'personal');
  assert.equal(withUri.machine, 'mac-1');
  assert.equal(withUri.session, 'sess-9');

  const paramsOnly = parseXiaoYiWant('', content.wantAgent.parameters);
  assert.ok(paramsOnly, 'remote session push must also resolve from parameters alone if PushKit drops Want.uri');
  assert.equal(paramsOnly.dest, 'session');
  assert.equal(paramsOnly.machine, 'mac-1');
  assert.equal(paramsOnly.session, 'sess-9');
});

test('allowlisted push link notifications map path and tab links to valid XiaoYi routes', async () => {
  const ext = makeAbility();
  const cases = [
    { link: '/inbox?id=item-1', expectedDest: 'inbox' },
    { link: '/todos', expectedDest: 'todos' },
    { link: '/swarms', expectedDest: 'agents' },
    { link: '/agents', expectedDest: 'agents' },
    { link: '/meetings', expectedDest: 'recording' },
    { link: '/health', expectedDest: 'health' },
    { link: '/overview', expectedDest: 'assistant' },
    { link: 'persona://open?tab=inbox', expectedDest: 'inbox' },
    { link: 'persona://open?dest=todos&profile=hub-q&manager=mgr-q', expectedDest: 'todos', expectedProfile: 'hub-q', expectedManager: 'mgr-q' },
    { link: '/sessions?machine=mac-2&session=sess-2', expectedDest: 'session', expectedMachine: 'mac-2', expectedSession: 'sess-2' }
  ];

  for (let i = 0; i < cases.length; i++) {
    const tc = cases[i];
    const content = await ext.onReceiveMessage({
      id: 10 + i,
      type: 'ALERT',
      data: JSON.stringify({
        title: `Notice ${i}`,
        body: 'Details',
        profile: tc.expectedProfile ? '' : 'hub-1',
        manager: tc.expectedManager ? '' : 'mgr-1',
        link: tc.link
      })
    });
    const parsed = parseXiaoYiWant(content.wantAgent.uri || '', content.wantAgent.parameters);
    assert.ok(parsed, `push link ${tc.link} must resolve via parseXiaoYiWant`);
    assert.equal(parsed.dest, tc.expectedDest, `wrong dest for ${tc.link}`);
    assert.equal(parsed.profile, tc.expectedProfile || 'hub-1');
    assert.equal(parsed.manager, tc.expectedManager || 'mgr-1');
    if (tc.expectedMachine) assert.equal(parsed.machine, tc.expectedMachine);
    if (tc.expectedSession) assert.equal(parsed.session, tc.expectedSession);
  }
});

test('MEETING_GUARD remote notification preserves MeetingGuard open handling without conflicting route fields', async () => {
  const ext = makeAbility();
  const content = await ext.onReceiveMessage({
    id: 99,
    type: 'ALERT',
    data: JSON.stringify({
      title: 'Meeting still recording',
      body: 'Tap to inspect',
      profile: 'hub-1',
      manager: 'work',
      category: 'MEETING_GUARD',
      recording_id: '11111111-2222-4333-8444-555555555555'
    })
  });
  assert.equal(parseMeetingGuardOpenRequest(content.wantAgent.parameters), true);
  assert.equal(content.wantAgent.parameters.link, '/meetings');
  assert.equal(content.wantAgent.parameters.meeting_guard_recording_id, '11111111-2222-4333-8444-555555555555');
});
