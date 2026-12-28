import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import test from 'node:test';
import { setImmediate as nextTurn } from 'node:timers/promises';
import { resolveArkTSImport } from './support/arkts-import.mjs';
import {
  FLEET_LIVE_VIEW_ID, MEETING_LIVE_VIEW_ID, RECORDING_LIVE_VIEW_ID, SWARM_LIVE_VIEW_ID, parseLiveViewOpenRoute
} from '../entry/src/main/ets/core/FleetLiveState.ts';

// Only replace device APIs. Track the effect at IPC completion independently of the
// client's own active flags: rejecting a late promise cannot undo a published card.
const kit = {
  LayoutType: { LAYOUT_TYPE_CUSTOM: 100 }, ExtensionType: {}, LineType: {}, IndicatorType: {},
  CapsuleType: {}, LifeCycleMode: {}, isLiveViewEnabled: async () => true,
  startLiveView(view) { return this.submit('start', view); },
  updateLiveView(view) { return this.submit('update', view); },
  stopLiveView(view) { return this.submit('stop', view); }
};
globalThis.__liveWindowKit = kit;
const kits = new Map([
  ['@kit.AbilityKit', "export const common = {}, bundleManager = { BundleFlag: {}, getBundleInfoForSelfSync: () => ({ name: 'test' }) }, " +
    "wantAgent = { OperationType: {}, WantAgentFlags: {}, getWantAgent: async info => info.wants[0] };"],
  ['@kit.LiveViewKit', 'export const liveViewManager = globalThis.__liveWindowKit;'],
  ['../design/Strings', 'export const tr = key => key;']
]);
registerHooks({
  resolve(name, context, next) {
    if (kits.has(name)) return { url: 'live-window:' + name, shortCircuit: true };
    if (context.parentURL?.includes('/entry/src/main/ets/') && name.startsWith('.')) {
      return resolveArkTSImport(name, context.parentURL);
    }
    return next(name, context);
  },
  load(url, context, next) {
    if (url.startsWith('live-window:')) return { format: 'module', shortCircuit: true, source: kits.get(url.slice(12)) };
    if (!url.endsWith('.ets')) return next(url, context);
    const source = readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\s*|@Trace\s+/g, '');
    return { format: 'module', shortCircuit: true, source: stripTypeScriptTypes(source, { mode: 'transform' }) };
  }
});
const { NativeLiveView } = await import('../entry/src/main/ets/platform/NativeLiveView.ets');
const { ResourceRow } = await import('../entry/src/main/ets/models/Wire.ets');

const fleet = {
  name: 'Fleet', id: FLEET_LIVE_VIEW_ID, active: 'active', error: 'statusCode',
  publish(live, index) {
    return live.receiveFleetEvent({ profile: { id: 'first', manager: 'main' } },
      { fleet: { phase: 'working', working: index, items: [{ id: 'device/session', kind: 'working' }] } });
  },
  stop: live => live.stopNow()
};
const recording = {
  name: 'Recording', id: RECORDING_LIVE_VIEW_ID, active: 'recordingActive', error: 'statusCode',
  publish: (live, index) => live.startOrUpdateRecording({
    phase: 'recording', recordingId: 'sample', topic: 'Topic ' + index,
    statusText: '', startedAtMs: Date.now(), elapsedMs: 0, participantMode: false
  }),
  stop: live => live.stopRecording()
};
const swarm = {
  name: 'Swarm', id: SWARM_LIVE_VIEW_ID, active: 'swarmActive', error: 'swarmStatusCode',
  publish: (live, index) => live.startOrUpdateSwarm({
    phase: 'active', swarmId: 'workers', title: 'Workers', machine: 'device', session: 'session',
    workingCount: 2, waitingCount: 0, totalCount: 4, doneThreads: index, totalThreads: 5, lockDetails: true
  }, Date.now(), 'first', 'main'),
  stop: live => live.stopSwarm()
};
const meeting = {
  name: 'Meeting', id: MEETING_LIVE_VIEW_ID, active: 'meetingActive', error: 'meetingStatusCode',
  publish(live, index) {
    const now = Date.now();
    return live.startOrUpdateMeeting({
      phase: 'live', meetingId: 'mtg-' + index, title: 'Standup ' + index, provider: 'feishu',
      startsAtMs: now - 60_000, endsAtMs: now + 1_800_000, elapsedMs: 60_000,
      autoJoinEnabled: false, participantCount: 3, lockDetails: true
    }, now, 'first', 'main');
  },
  stop: live => live.stopMeeting()
};

function surface(t) {
  const live = new NativeLiveView();
  live.enabled = live.lockDetails = true;
  const shown = new Map();
  const events = [];
  let delay, failure;
  const failures = new Set();
  kit.submit = async (method, view) => {
    events.push([method, view.id]);
    if (delay && method === delay.method) {
      const hold = delay;
      delay = undefined;
      hold.entered.resolve();
      await hold.resume.promise;
    }
    if (method === failure || failures.has(method)) {
      if (method === failure) failure = undefined;
      failures.delete(method);
      // The capsule can fail after the primary area was already rendered.
      if (method === 'start') shown.set(view.id, view);
      return { resultCode: 4 };
    }
    if (method === 'update' && !shown.has(view.id)) {
      throw Object.assign(new Error('view missing'), { code: 1003500009 });
    }
    if (method === 'start' && shown.has(view.id)) {
      throw Object.assign(new Error('view already exists'), { code: 1003500006 });
    }
    if (method === 'stop') shown.delete(view.id);
    else shown.set(view.id, view);
    return { resultCode: 0 };
  };
  t.after(async () => {
    failure = undefined;
    failures.clear();
    await live.setEnabled(false);
  });
  return {
    live, shown, events,
    failOnce(method) { failure = method; },
    failMethods(...methods) { for (const m of methods) failures.add(m); },
    suspend(method) {
      const entered = Promise.withResolvers(), resume = Promise.withResolvers();
      delay = { method, entered, resume };
      return { entered: entered.promise, release: resume.resolve };
    }
  };
}

for (const channel of [fleet, recording]) {
  for (const step of ['start', 'update', 'stop']) {
    test('B45 ' + channel.name + ' converges to the last intent during a slow native ' + step, async t => {
      const { live, shown, suspend, events } = surface(t);
      if (step !== 'start') {
        await channel.publish(live, 1);
        assert.equal(shown.has(channel.id), true);
      }
      const pause = suspend(step);
      const reopening = step === 'stop';
      const earlier = reopening ? channel.stop(live) : channel.publish(live, 2);
      await pause.entered;
      const latest = reopening ? channel.publish(live, 3) :
        channel === fleet ? live.setEnabled(false) : channel.stop(live);
      // Drain runnable callbacks. A serialized controller may still be awaiting the first IPC.
      await nextTurn();
      pause.release();
      await Promise.all([earlier, latest]);
      assert.equal(shown.has(channel.id), reopening, JSON.stringify(events));
      assert.equal(live[channel.active], reopening);
    });
  }
}

for (const channel of [fleet, recording, swarm, meeting]) {
  for (const method of ['start', 'update', 'stop']) {
    test('B45 ' + channel.name + ' does not commit a partial ' + method + ' as success', async t => {
      const { live, shown, failOnce, events } = surface(t);
      if (method !== 'start') {
        await channel.publish(live, 1);
        assert.equal(shown.has(channel.id), true);
      }
      failOnce(method);
      if (method === 'stop') {
        await channel.stop(live);
        await channel.stop(live);
        assert.equal(shown.has(channel.id), false, 'a second stop must clear the still-visible card');
        assert.equal(live[channel.active], false);
      } else {
        await channel.publish(live, 2);
        assert.ok(events.some(([op]) => op === method));
        assert.equal(live[channel.active], method === 'update', 'active must describe a successful native publication');
        assert.ok(live[channel.error], 'a resolved nonzero result must expose failure');
        if (method === 'start') assert.equal(shown.has(channel.id), false, 'discard a partially published first view');
        await channel.publish(live, 2);
        assert.equal(shown.has(channel.id), true);
        assert.equal(events.filter(([op]) => op === method).length, 2, 'an identical retry must reach the system');
        assert.equal(live[channel.error], '');
      }
    });
  }
}

function directoryRow(group, manager, state) {
  const row = ResourceRow.from({
    id: 'same', machine_id: 'device', session_id: 'same', title: group + ' session', manager, state,
    swarm: state === 'needs_you' ? { present: true, id: 'workers', worker_count: 2, working_count: 1 } : {}
  }, 'session');
  return row.copy(group);
}

for (const channel of [fleet, swarm]) {
  test('B45 ' + channel.name + ' deep link keeps the row owner when two Hubs share machine and session IDs', async t => {
    const { live, shown } = surface(t);
    const local = directoryRow('first', 'main', 'idle');
    const urgent = directoryRow('second', 'other', 'needs_you');
    const model = {
      profile: { id: 'first', manager: 'main' }, directoryReady: true,
      sessions: [local], directorySessions: [local, urgent],
      machineName: name => name, assistantReplyWorking: () => false
    };
    await live.syncFromModel(model);
    const want = shown.get(channel.id)?.liveViewData.primary.clickAction;
    assert.ok(want);
    const decision = parseLiveViewOpenRoute(want.parameters);
    assert.equal(decision.kind, 'route');
    const route = JSON.parse(decision.routeJson);
    assert.deepEqual([route.dest, route.profile, route.manager, route.machine, route.session],
      ['session', urgent.group, urgent.manager, urgent.machine, urgent.session]);
  });
}

test('B45 Fleet follows the second Hub when only the owner changes between snapshots', async t => {
  const { live, shown } = surface(t);
  const model = {
    profile: { id: 'first', manager: 'main' }, directoryReady: true, sessions: [],
    machineName: name => name, assistantReplyWorking: () => false
  };
  for (const group of ['first', 'second']) {
    const row = directoryRow(group, 'main', 'working');
    row.title = 'same name';
    model.directorySessions = [row];
    await live.syncFromModel(model);
    const want = shown.get(FLEET_LIVE_VIEW_ID)?.liveViewData.primary.clickAction;
    assert.ok(want);
    assert.equal(want.parameters.profile, group);
  }
});

test('B45 Fleet empty state overtaking a slow start must not leave an active window indefinitely', async t => {
  const { live, shown, suspend } = surface(t);
  const pause = suspend('start');
  const first = fleet.publish(live, 1);
  await pause.entered;
  const cleared = live.receiveFleetEvent({ profile: { id: 'first', manager: 'main' } },
    { fleet: { phase: 'none', working: 0 } });
  pause.release();
  await Promise.all([first, cleared]);
  assert.ok(!shown.has(fleet.id) || live.endTimer !== -1, 'an empty snapshot must end or schedule cleanup');
});

for (const channel of [fleet, swarm]) {
  test('B45 ' + channel.name + ' does not borrow the primary manager for a foreign row without a manager', async t => {
    const { live, shown } = surface(t);
    const urgent = directoryRow('second', '', 'needs_you');
    await live.syncFromModel({
      profile: { id: 'first', manager: 'main' }, directoryReady: true, directorySessions: [urgent], sessions: [],
      machineName: name => name, assistantReplyWorking: () => false
    });
    const want = shown.get(channel.id)?.liveViewData.primary.clickAction;
    assert.ok(want);
    const decision = parseLiveViewOpenRoute(want.parameters);
    assert.equal(decision.kind, 'route');
    assert.equal(JSON.parse(decision.routeJson).dest, 'agents');
  });
}

test('B45 preview stop reports partial completion and keeps the cleanup retryable', async t => {
  const { live, shown, failOnce } = surface(t);
  assert.equal(await live.publishSample('working'), true);
  failOnce('stop');
  assert.equal(await live.publishSample('none'), false);
  assert.equal(shown.has(fleet.id), true);
  assert.equal(await live.publishSample('none'), true);
  assert.equal(shown.has(fleet.id), false);
});

for (const channel of [fleet, recording, swarm, meeting]) {
  test('B45 ' + channel.name + ' compensates a partial restart of an expired native ID', async t => {
    const { live, shown, failOnce, events } = surface(t);
    await channel.publish(live, 1);
    assert.equal(shown.delete(channel.id), true);
    failOnce('start');
    await channel.publish(live, 2);
    assert.deepEqual(events.map(([method]) => method), ['start', 'update', 'start', 'stop']);
    assert.equal(shown.has(channel.id), false);
    assert.equal(live[channel.active], false);
    assert.ok(live[channel.error]);
    await channel.publish(live, 2);
    assert.equal(shown.has(channel.id), true);
    assert.equal(live[channel.active], true);
    assert.equal(live[channel.error], '');
    assert.equal(events.at(-1)[0], 'start');
  });
}

for (const channel of [fleet, recording]) {
  test('B45 ' + channel.name + ' preserves statusCode when compensating stop after partial start also fails', async t => {
    const { live, shown, failMethods, events } = surface(t);
    failMethods('start', 'stop');
    await channel.publish(live, 1);
    assert.deepEqual(events.map(([method]) => method), ['start', 'stop']);
    assert.equal(live[channel.active], false);
    assert.equal(live[channel.error], 'live_view_unavailable', 'failed removePartial must not mask caller statusCode');
    assert.equal(shown.has(channel.id), true, 'unreclaimed partial view remains tracked until a retry clears it');
    await channel.stop(live);
    assert.equal(shown.has(channel.id), false);
  });
}

for (const mode of ['partial', 'throw', 'double_fail']) {
  test('B45 Fleet privacy downgrade removes disclosed lock-screen card fail-closed on updateLiveView ' + mode, async t => {
    const { live, shown, events, failOnce, failMethods } = surface(t);
    await fleet.publish(live, 1);
    assert.equal(shown.has(FLEET_LIVE_VIEW_ID), true);
    assert.equal(live.active, true);
    events.length = 0;

    if (mode === 'partial') {
      failOnce('update');
    } else if (mode === 'double_fail') {
      failMethods('update', 'stop');
    } else {
      const baseSubmit = kit.submit;
      let threw = false;
      kit.submit = async (method, view) => {
        if (method === 'update' && !threw) {
          threw = true;
          events.push([method, view.id]);
          throw new Error('ipc_unavailable');
        }
        return baseSubmit(method, view);
      };
    }

    await live.setLockDetails(false);
    assert.deepEqual(events.map(([method]) => method), ['update', 'stop'],
      'failed privacy downgrade update must immediately compensate with stopLiveView');
    assert.equal(live.statusCode, 'live_view_unavailable', 'statusCode must remain exposed after fail-closed cleanup');
    if (mode === 'double_fail') {
      assert.equal(shown.has(FLEET_LIVE_VIEW_ID), true);
      await live.stopNow();
      assert.equal(shown.has(FLEET_LIVE_VIEW_ID), false);
    } else {
      assert.equal(shown.has(FLEET_LIVE_VIEW_ID), false, 'previously disclosed details must be removed from lock screen');
      assert.equal(live.active, false);
    }
  });
}

for (const mode of ['partial', 'throw']) {
  test('B45 Fleet tracks fleetMayDisclose after partial detail upgrade so subsequent failed redaction stops fail-closed (' + mode + ')', async t => {
    const { live, shown, events, failOnce } = surface(t);
    live.lockDetails = false;
    await fleet.publish(live, 1);
    assert.equal(shown.has(FLEET_LIVE_VIEW_ID), true);
    assert.equal(live.active, true);
    assert.equal(live.fleetMayDisclose, false);

    // Enabling lockDetails hits a PartialLiveViewFailure: shownState stays redacted, but OS may now show details.
    failOnce('update');
    await live.setLockDetails(true);
    assert.equal(live.active, true);
    assert.equal(live.fleetMayDisclose, true, 'partial detail upgrade must conservatively mark fleetMayDisclose');

    // Subsequent privacy downgrade fails on updateLiveView: must still stop fail-closed and clear fleetMayDisclose.
    events.length = 0;
    if (mode === 'partial') {
      failOnce('update');
    } else {
      const baseSubmit = kit.submit;
      let threw = false;
      kit.submit = async (method, view) => {
        if (method === 'update' && !threw) {
          threw = true;
          events.push([method, view.id]);
          throw new Error('ipc_unavailable');
        }
        return baseSubmit(method, view);
      };
    }
    await live.setLockDetails(false);
    assert.deepEqual(events.map(([method]) => method), ['update', 'stop']);
    assert.equal(shown.has(FLEET_LIVE_VIEW_ID), false, 'partially disclosed Fleet must be removed fail-closed');
    assert.equal(live.active, false);
    assert.equal(live.fleetMayDisclose, false);
    assert.equal(live.statusCode, 'live_view_unavailable');
  });
}

test('B45 floating window pulse routes to topPendingProfile while preserving primary pulseHubId', async t => {
  const { Wire } = await import('../entry/src/main/ets/models/Wire.ets');
  const loader = registerHooks({
    resolve(specifier, context, next) {
      if (specifier.startsWith('@kit.')) return { url: 'floating-kit:' + specifier, shortCircuit: true };
      if (context.parentURL?.includes('/entry/src/main/ets/') && specifier.startsWith('.')) {
        return resolveArkTSImport(specifier, context.parentURL);
      }
      return next(specifier, context);
    },
    load(url, context, next) {
      if (url.startsWith('floating-kit:')) return {
        format: 'module', shortCircuit: true,
        source: 'export const display = {}, floatView = {}, abilityAccessCtrl = {}, deviceInfo = {};'
      };
      return next(url, context);
    }
  });
  t.after(() => loader.deregister());
  const { NativeFloatWindow } = await import('../entry/src/main/ets/platform/NativeFloatWindow.ets');
  const actual = new NativeFloatWindow();
  actual.updatePulseSummary({
    hubId: 'first', scope: 'first-scope', needsYou: 1, working: 0, unread: 0,
    topPendingTitle: 'Second session', topPendingProfile: 'second', topPendingManager: 'other',
    topPendingMachine: 'device', topPendingSession: 'same'
  });
  assert.equal(actual.pulseHubId, 'first');
  assert.equal(actual.pulseTopProfile, 'second');
  const page = readFileSync(new URL('../entry/src/main/ets/components/DetachedWindowPage.ets', import.meta.url), 'utf8');
  const handler = page.slice(page.indexOf('private openMainFromFloat('), page.indexOf('@Builder'));
  const Shell = Function('Wire', 'Haptics', stripTypeScriptTypes('class Shell {' + handler + '}\n') +
    '\nreturn Shell;')(Wire, { selection() {} });
  const opened = Promise.withResolvers();
  actual.setRestoreActionHandler(opened.resolve);
  const win = Object.assign(new Shell(), { floatWindow: actual, desktopStatusBar: { projection: { redacted: false } } });
  win.openMainFromFloat();
  assert.deepEqual(await opened.promise, {
    profile: 'second', manager: 'other', machine: 'device', session: 'same'
  });
});

test('B45 ClientBootstrap hook registration releases retired callbacks without dropping live ones', async () => {
  const { subscribeClientHook, bindClientHook, releaseClientHook } =
    await import('../entry/src/main/ets/models/ClientBootstrap.ets');
  const listeners = new Set();
  const stale = () => 'stale';
  const live = () => 'live';
  subscribeClientHook(listeners, stale);
  subscribeClientHook(listeners, live);
  releaseClientHook(stale);
  assert.equal(listeners.has(stale), false);
  assert.equal(listeners.has(live), true);
  let active = undefined;
  const setProvider = fn => {
    active = fn;
    bindClientHook(fn, () => { if (active === fn) active = undefined; });
  };
  setProvider(stale);
  setProvider(live);
  releaseClientHook(stale);
  assert.equal(active, live);
  releaseClientHook(live);
  assert.equal(active, undefined);
});
