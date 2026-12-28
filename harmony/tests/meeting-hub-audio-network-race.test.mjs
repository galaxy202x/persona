import assert from 'node:assert/strict';
import { existsSync, readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import test from 'node:test';

registerHooks({
  resolve(specifier, context, next) {
    if (context.parentURL?.includes('/entry/src/main/ets/') && specifier.startsWith('.')) {
      for (const ext of ['.ts', '.ets']) {
        const candidate = new URL(specifier + ext, context.parentURL);
        if (existsSync(candidate)) return { url: candidate.href, shortCircuit: true };
      }
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url.endsWith('.ets') || url.endsWith('.ts')) {
      const raw = readFileSync(new URL(url), 'utf8')
        .replace(/@ObservedV2\s*/g, '')
        .replace(/@Trace\s+/g, '');
      return { format: 'module', shortCircuit: true, source: stripTypeScriptTypes(raw, { mode: 'transform' }) };
    }
    return next(url, context);
  }
});

const { MeetingHubAudio } = await import('../entry/src/main/ets/models/MeetingHubAudio.ets');

function deferred() {
  let resolve;
  let reject;
  const promise = new Promise((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

function makeFakePipe(network, connectImpl) {
  const pipe = {
    network,
    closed: false,
    sentFrames: [],
    onMessage: null,
    onState: null,
    async connect(onMessage, onState) {
      pipe.onMessage = onMessage;
      pipe.onState = onState;
      return await connectImpl(pipe);
    },
    send(body) {
      if (pipe.closed) return false;
      pipe.sentFrames.push(JSON.parse(body));
      return true;
    },
    async sendBinaryAsync() {},
    close() {
      pipe.closed = true;
    }
  };
  return pipe;
}

test('network switch during authorize() in stopped/finishing recording does not deadlock open() in connecting state', async () => {
  const audio = new MeetingHubAudio();
  let activeNetwork = 'wifi:home';
  const authGates = [deferred(), deferred()];
  let authCall = 0;
  const createdPipes = [];

  const io = {
    current: () => true,
    network: () => activeNetwork,
    authorize: async () => {
      const gate = authGates[authCall++] ?? { promise: Promise.resolve(true) };
      return await gate.promise;
    },
    pipe: (net) => {
      const p = makeFakePipe(net, async () => {});
      createdPipes.push(p);
      return p;
    },
    pcm: async (_from, samples) => new ArrayBuffer(samples * 2),
    live: async () => ({ transcription: { state: 'finishing', mode: 'hub' }, lines: [] }),
    timeline: () => ({})
  };

  audio.begin(io, 'listener');
  audio.effective({ transcription: 'hub' });
  // Simulate stopped recording where no further captured() ticks will arrive.
  audio.finish(16000);
  await new Promise((r) => setImmediate(r));

  assert.equal(authCall, 1);
  assert.equal(createdPipes.length, 0);

  // Network switches from wifi:home -> wifi:office while authorize() is suspended.
  activeNetwork = 'wifi:office';
  audio.networkChanged();
  authGates[0].resolve(true);
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));

  // Must re-trigger open() on wifi:office instead of staying stuck with no socket and no retry.
  assert.equal(authCall, 2, 'must re-authorize and open on the new network after mid-authorize switch');
  authGates[1].resolve(true);
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));

  assert.equal(createdPipes.length, 1);
  assert.equal(createdPipes[0].network, 'wifi:office');
  assert.equal(createdPipes[0].closed, false);
  audio.clear();
});

test('network switch during pipe.connect() closes the stale socket and reconnects on the new network', async () => {
  const audio = new MeetingHubAudio();
  let activeNetwork = 'wifi:net-a';
  const firstConnect = deferred();
  const secondConnect = deferred();
  const createdPipes = [];

  const io = {
    current: () => true,
    network: () => activeNetwork,
    authorize: async () => true,
    pipe: (net) => {
      const idx = createdPipes.length;
      const p = makeFakePipe(net, async () => {
        if (idx === 0) await firstConnect.promise;
        else await secondConnect.promise;
      });
      createdPipes.push(p);
      return p;
    },
    pcm: async (_from, samples) => new ArrayBuffer(samples * 2),
    live: async () => ({ transcription: { state: 'finishing', mode: 'hub' }, lines: [] }),
    timeline: () => ({})
  };

  audio.begin(io, 'listener');
  audio.effective({ transcription: 'hub' });
  audio.finish(16000);
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));

  assert.equal(createdPipes.length, 1);
  assert.equal(createdPipes[0].network, 'wifi:net-a');

  // Network switches without prior networkChanged() while pipe[0].connect() is still pending.
  activeNetwork = 'wifi:net-b';
  firstConnect.resolve();
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));

  assert.equal(createdPipes[0].closed, true, 'stale socket opened on old network must be closed immediately');
  assert.equal(createdPipes.length, 2, 'must open a replacement socket on wifi:net-b');
  assert.equal(createdPipes[1].network, 'wifi:net-b');

  secondConnect.resolve();
  await new Promise((r) => setImmediate(r));
  assert.equal(createdPipes[1].closed, false);
  assert.equal(createdPipes[1].sentFrames[0]?.type, 'start');
  audio.clear();
});

test('losing io.current() ownership during pipe.connect() closes the socket and transitions to revoked', async () => {
  const audio = new MeetingHubAudio();
  let owned = true;
  const connectGate = deferred();
  const createdPipes = [];

  const io = {
    current: () => owned,
    network: () => 'wifi:net-a',
    authorize: async () => true,
    pipe: (net) => {
      const p = makeFakePipe(net, async () => {
        await connectGate.promise;
      });
      createdPipes.push(p);
      return p;
    },
    pcm: async (_from, samples) => new ArrayBuffer(samples * 2),
    live: async () => ({}),
    timeline: () => ({})
  };

  audio.begin(io, 'listener');
  audio.effective({ transcription: 'hub' });
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));

  assert.equal(createdPipes.length, 1);
  assert.equal(createdPipes[0].closed, false);

  // Hub scope/ownership is lost while pipe.connect() is in flight.
  owned = false;
  connectGate.resolve();
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));

  assert.equal(createdPipes[0].closed, true, 'socket must be closed when ownership is lost during connect');
  assert.equal(audio.phase, 'revoked', 'audio session must withdraw when io.current() turns false');
  audio.clear();
});

test('bounded deterministic seeded interleaving of authorize/connect/network switches and ownership drops never leaks sockets or deadlocks', async () => {
  function lcg(seed) {
    let s = seed >>> 0;
    return () => {
      s = (Math.imul(1664525, s) + 1013904223) >>> 0;
      return s / 0x100000000;
    };
  }

  for (let seed = 1; seed <= 25; seed++) {
    const rand = lcg(seed);
    const audio = new MeetingHubAudio();
    const networks = ['wifi:a', 'wifi:b', 'cell:c'];
    let activeNetwork = networks[0];
    let owned = true;
    const pendingAuths = [];
    const pendingConnects = [];
    const allPipes = [];

    const io = {
      current: () => owned,
      network: () => activeNetwork,
      authorize: async () => {
        const g = deferred();
        pendingAuths.push(g);
        return await g.promise;
      },
      pipe: (net) => {
        const g = deferred();
        const p = makeFakePipe(net, async () => await g.promise);
        allPipes.push(p);
        pendingConnects.push({ pipe: p, gate: g });
        return p;
      },
      pcm: async (_from, samples) => new ArrayBuffer(samples * 2),
      live: async () => ({ transcription: { state: 'finishing', mode: 'hub' }, lines: [] }),
      timeline: () => ({})
    };

    audio.begin(io, 'listener');
    audio.effective({ transcription: 'hub' });
    audio.finish(16000);

    for (let step = 0; step < 25; step++) {
      const op = Math.floor(rand() * 5);
      if (op === 0 && pendingAuths.length > 0) {
        const idx = Math.floor(rand() * pendingAuths.length);
        const [g] = pendingAuths.splice(idx, 1);
        g.resolve(true);
      } else if (op === 1 && pendingConnects.length > 0) {
        const idx = Math.floor(rand() * pendingConnects.length);
        const [item] = pendingConnects.splice(idx, 1);
        if (rand() < 0.7) item.gate.resolve();
        else item.gate.reject(new Error('connect_failed'));
      } else if (op === 2) {
        activeNetwork = networks[Math.floor(rand() * networks.length)];
        if (rand() < 0.5) audio.networkChanged();
      } else if (op === 3 && step > 15 && (pendingAuths.length > 0 || pendingConnects.length > 0) && rand() < 0.35) {
        owned = false;
      } else if (op === 4) {
        audio.networkChanged();
      }
      await Promise.resolve();
      await Promise.resolve();
      await Promise.resolve();
    }

    // Drain all pending auths/connects and check invariant: at most 1 open pipe, 0 if !owned.
    for (let round = 0; round < 6; round++) {
      while (pendingAuths.length > 0) pendingAuths.shift().resolve(true);
      while (pendingConnects.length > 0) pendingConnects.shift().gate.resolve();
      await new Promise((r) => setImmediate(r));
    }

    const openPipesBeforeSync = allPipes.filter((p) => !p.closed);
    if (!owned) {
      assert.equal(openPipesBeforeSync.length, 0, `seed=${seed}: unowned session must have 0 open pipes`);
    } else {
      assert.ok(openPipesBeforeSync.length <= 1, `seed=${seed}: at most 1 pipe may remain open, got ${openPipesBeforeSync.length}`);
      // Once the host notifies networkChanged for any idle-time network change, the active pipe must converge to activeNetwork.
      audio.networkChanged();
      for (let round = 0; round < 6; round++) {
        while (pendingAuths.length > 0) pendingAuths.shift().resolve(true);
        while (pendingConnects.length > 0) pendingConnects.shift().gate.resolve();
        await new Promise((r) => setImmediate(r));
      }
      const openPipes = allPipes.filter((p) => !p.closed);
      assert.ok(openPipes.length <= 1, `seed=${seed}: at most 1 pipe may remain open after sync, got ${openPipes.length}`);
      if (openPipes.length === 1) {
        assert.equal(openPipes[0].network, activeNetwork, `seed=${seed}: open pipe must match current network`);
      }
    }
    audio.clear();
    assert.equal(allPipes.filter((p) => !p.closed).length, 0, `seed=${seed}: clear() must close every pipe`);
  }
});
