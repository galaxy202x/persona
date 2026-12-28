import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { stripTypeScriptTypes } from 'node:module';

function deferred() {
  let resolve;
  let reject;
  const promise = new Promise((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

function makeRng(seed) {
  let s = seed >>> 0;
  return () => {
    s = (Math.imul(1664525, s) + 1013904223) >>> 0;
    return s / 0x100000000;
  };
}

function compilePreview(envOverrides) {
  const raw = readFileSync(
    new URL('../entry/src/main/ets/components/PhonePairPreview.ets', import.meta.url),
    'utf8'
  );
  const header = 'export struct PhonePairPreview {';
  const start = raw.indexOf(header);
  const stop = raw.indexOf('  build() {', start);
  assert.ok(start > 0 && stop > start);
  const body = raw
    .slice(start + header.length, stop)
    .replace(/@Monitor\([^)]*\)|@(?:Local|Require|Param|Event|Computed)\b/g, '');

  class XComponentController { getXComponentSurfaceId() { return 'surf-1'; } }
  const env = {
    XComponentController,
    canIUse: () => true,
    scanCore: { isCustomScanSupported: () => true },
    hilog: { error: () => {} },
    tr: (k) => k,
    ...envOverrides
  };
  const js = stripTypeScriptTypes(`class Subject {${body}\n}`, { mode: 'transform' });
  const Cls = new Function(...Object.keys(env), `${js}\nreturn Subject;`)(...Object.values(env));
  return { Cls, raw };
}

function createHarness(opts = {}) {
  const environment = { foreground: true, isCompactSlab: false, fontScale: 1 };
  let permStatus = opts.permStatus ?? 0; // 0=GRANTED, -1=NOT_DETERMINED, 2=DENIED
  const permRequests = [];
  const settingsRequests = [];
  const startedStreams = [];
  const stoppedOwners = [];
  const codes = [];
  const promptEvents = [];
  let nextOwner = 1;

  const phonePairScanner = {
    start(surface, onCode, onUnavailable, onInvalid) {
      const owner = nextOwner++;
      startedStreams.push({ owner, surface, onCode, onUnavailable, onInvalid });
      return owner;
    },
    stop(owner) {
      stoppedOwners.push(owner);
    }
  };

  const abilityAccessCtrl = {
    PermissionStatus: { GRANTED: 0, NOT_DETERMINED: -1, DENIED: 2 },
    createAtManager: () => ({
      getSelfPermissionStatus: () => permStatus,
      requestPermissionsFromUser: () => {
        const d = deferred();
        permRequests.push(d);
        return d.promise;
      },
      requestPermissionOnSetting: () => {
        const d = deferred();
        settingsRequests.push(d);
        return d.promise;
      }
    })
  };

  const camera = {
    getCameraManager: () => ({
      getSupportedCameras: () => [{ cameraId: 'cam-back' }]
    })
  };

  const { Cls } = compilePreview({
    nativeEnvironment: environment,
    phonePairScanner,
    abilityAccessCtrl,
    camera
  });

  const preview = new Cls();
  preview.active = true;
  preview.onCode = (v) => codes.push(v);
  preview.onPermissionPrompt = (active) => promptEvents.push(active);
  preview.getUIContext = () => ({ getHostContext: () => ({}) });
  return {
    preview,
    environment,
    setPermStatus: (s) => { permStatus = s; },
    permRequests,
    settingsRequests,
    startedStreams,
    stoppedOwners,
    codes,
    promptEvents
  };
}

test('stale scanner callbacks after stop/hide/resize cannot emit onCode or kill the active stream', async (t) => {
  const { preview, environment, startedStreams, codes } = createHarness({ permStatus: 0 });
  t.after(() => preview.aboutToDisappear());

  preview.aboutToAppear();
  await new Promise((r) => setImmediate(r));
  preview.surfaceId = 'surf-1';
  preview.widthVp = 300;
  preview.heightVp = 300;
  preview.visible = true;
  preview.updateStream();
  assert.equal(startedStreams.length, 1);
  const stream1 = startedStreams[0];

  // Simulate resize stop + restart -> stream2 becomes the active owner while lifetime stays unchanged!
  preview.stop();
  preview.updateStream();
  assert.equal(startedStreams.length, 2);
  const stream2 = startedStreams[1];

  // Old stream1 fires delayed error and buffered QR frame: MUST NOT kill stream2 or emit onCode!
  stream1.onUnavailable();
  assert.equal(preview.available, true, 'stale stream1 error must not kill active stream2');
  assert.equal(preview.previewState, 'ready', 'stale stream1 error must not set previewState=error');

  stream1.onCode('persona://pair?stale=1');
  assert.equal(codes.length, 0, 'stale stream1 QR callback must not emit onCode');

  // Hide/background active stream2 -> buffered QR callback from stream2 must not emit while hidden!
  environment.foreground = false;
  preview.updateStream();
  stream2.onCode('persona://pair?background=1');
  assert.equal(codes.length, 0, 'stopped/backgrounded stream must not emit onCode');
});

test('aboutToDisappear() blocks post-unmount foreground recheckCamera() and openSettings() deduplicates rapid double-taps', async (t) => {
  const { preview, environment, setPermStatus, permRequests, settingsRequests, promptEvents } = createHarness({ permStatus: 2 });
  t.after(() => preview.aboutToDisappear());

  preview.aboutToAppear();
  await new Promise((r) => setImmediate(r));
  assert.equal(preview.previewState, 'permission_denied');

  // Double-tap Open Settings -> must not launch duplicate concurrent requestPermissionOnSetting calls!
  const p1 = preview.openSettings();
  const p2 = preview.openSettings();
  assert.equal(settingsRequests.length, 1, 'rapid double-tap on openSettings must not fire duplicate settings prompts');
  assert.deepEqual(promptEvents, [true]);

  settingsRequests[0].resolve();
  await p1;
  await p2;
  assert.deepEqual(promptEvents, [true, false]);

  // Unmount preview, then toggle app foreground false -> true: must NOT re-trigger checkCamera() or permission prompt!
  setPermStatus(-1); // NOT_DETERMINED
  preview.aboutToDisappear();
  environment.foreground = false;
  preview.updateStream();
  environment.foreground = true;
  preview.updateStream();
  await new Promise((r) => setImmediate(r));
  assert.equal(permRequests.length, 0, 'foreground change after unmount must not invoke recheckCamera/requestPermissionsFromUser');
});

test('seeded interleaving: 50 seeds of start/stop, resize, foreground/active toggles, openSettings, callbacks, and unmount maintain invariants', async () => {
  for (let seed = 1; seed <= 50; seed++) {
    const rng = makeRng(seed);
    const {
      preview,
      environment,
      setPermStatus,
      permRequests,
      settingsRequests,
      startedStreams,
      codes,
      promptEvents
    } = createHarness({ permStatus: 0 });

    preview.aboutToAppear();
    preview.surfaceId = 'surf-1';
    preview.widthVp = 320;
    preview.heightVp = 280;
    preview.visible = true;

    try {
      for (let step = 0; step < 25; step++) {
        const r = rng();
        if (r < 0.16) {
          preview.active = !preview.active;
          preview.updateStream();
        } else if (r < 0.30) {
          environment.foreground = !environment.foreground;
          preview.updateStream();
        } else if (r < 0.40) {
          setPermStatus(rng() < 0.5 ? 0 : (rng() < 0.5 ? -1 : 2));
          preview.recheckCamera();
        } else if (r < 0.50) {
          void preview.openSettings();
        } else if (r < 0.62 && startedStreams.length > 0) {
          const st = startedStreams[Math.floor(rng() * startedStreams.length)];
          const activeNow = preview.active && environment.foreground && preview.owner === st.owner;
          const beforeCodes = codes.length;
          if (rng() < 0.5) {
            st.onCode(`code-${st.owner}`);
            if (!activeNow) {
              assert.equal(codes.length, beforeCodes, `seed=${seed}: inactive/stale stream emitted onCode`);
            }
          } else {
            st.onUnavailable();
          }
        } else if (r < 0.78 && permRequests.length > 0) {
          permRequests.shift().resolve();
        } else if (settingsRequests.length > 0) {
          settingsRequests.shift().resolve();
        }
        await new Promise((r) => setImmediate(r));
      }
    } finally {
      preview.aboutToDisappear();
    }

    const codesAtUnmount = codes.length;
    const promptsAtUnmount = promptEvents.length;
    // Settle all remaining async requests and fire every historical stream callback after unmount!
    while (permRequests.length > 0) permRequests.shift().resolve();
    while (settingsRequests.length > 0) settingsRequests.shift().resolve();
    for (const st of startedStreams) {
      st.onCode('after-unmount');
      st.onUnavailable();
    }
    environment.foreground = !environment.foreground;
    preview.updateStream();
    environment.foreground = true;
    preview.updateStream();
    await new Promise((r) => setImmediate(r));

    assert.equal(codes.length, codesAtUnmount, `seed=${seed}: post-unmount callback emitted onCode`);
    assert.equal(preview.owner, 0, `seed=${seed}: scanner owner leaked non-zero after unmount`);
    // Every permission prompt opened must be balanced closed by unmount!
    if (promptEvents.length > 0) {
      assert.equal(promptEvents[promptEvents.length - 1], false, `seed=${seed}: onPermissionPrompt left stuck true after unmount`);
    }
    assert.ok(promptEvents.length <= promptsAtUnmount, `seed=${seed}: post-unmount emitted new permission prompt events`);
  }
});
