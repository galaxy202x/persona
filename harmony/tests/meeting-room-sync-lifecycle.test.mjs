import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';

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

registerHooks({
  resolve(specifier, context, next) {
    if (context.parentURL?.endsWith('/MeetingRoom.ets') && specifier === './Wire') {
      return { url: new URL('./Wire.ets', context.parentURL).href, shortCircuit: true };
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url.endsWith('.ets')) {
      const code = readFileSync(new URL(url), 'utf8')
        .replace(/@ObservedV2\s*/g, '')
        .replace(/@Trace\s+/g, '');
      return { format: 'module', source: stripTypeScriptTypes(code, { mode: 'transform' }), shortCircuit: true };
    }
    return next(url, context);
  }
});

const { MeetingRoom, newMeetingJournal } = await import('../entry/src/main/ets/models/MeetingRoom.ets');

function makeJournal({ id = 'rec-1', role = 'listener', transcription = 'hub', opened = true } = {}) {
  const j = newMeetingJournal(
    id,
    'prof-1',
    'hub-1',
    'mgr-1',
    new Date().toISOString(),
    'Weekly Sync',
    'en',
    role,
    false,
    transcription
  );
  j.opened = opened;
  if (transcription === 'hub') {
    j.effectiveTranscription = 'hub';
  }
  return j;
}

test('hub-transcription GET /live advancing remoteNext must not clobber concurrent changeSpeaker, ask, or finish wakes', async (t) => {
  const room = new MeetingRoom();
  t.after(() => room.detach());

  const journal = makeJournal({ role: 'listener', transcription: 'hub', opened: true });
  const liveGetGate = deferred();
  const requests = [];
  let roleOnServer = 'listener';

  const io = {
    current: () => true,
    audioClock: () => 12,
    audioMode: () => {},
    audioRole: () => {},
    audioSpeaking: () => {},
    save: async () => {},
    request: async (path, method, body) => {
      requests.push({ path, method, body });
      if (method === 'GET' && path.endsWith('/live') && requests.filter((r) => r.method === 'GET').length === 1) {
        return liveGetGate.promise;
      }
      if (method === 'PUT') {
        roleOnServer = body.room.attendance;
        return {
          id: journal.id,
          status: 'active',
          attendance: roleOnServer,
          transcription: 'hub',
          room: { state: 'ready' }
        };
      }
      if (method === 'POST' && path.endsWith('/ask')) {
        return { ask: { id: body.id, state: 'pending', answer: '' } };
      }
      if (method === 'GET' && path.endsWith('/live')) {
        return { next: 3, asks: [], room: { state: 'ready' } };
      }
      return {};
    }
  };

  room.attach(journal, io);
  const initialPoll = room.sync();
  while (!requests.some((r) => r.method === 'GET' && r.path.endsWith('/live'))) {
    await Promise.resolve();
  }

  // While hub-mode GET /live is in flight, user switches to participant.
  const speakerChangeP = room.changeSpeaker(true);
  await Promise.resolve();

  // First GET /live returns with remoteNext=3 (different from journal.next=0).
  liveGetGate.resolve({ next: 3, asks: [], room: { state: 'ready' } });
  await initialPoll;
  const changed = await speakerChangeP;

  assert.equal(changed, true, 'changeSpeaker(true) must succeed after GET /live advances remoteNext in hub mode');
  assert.equal(journal.opened, true, 'room must reopen with updated participant role immediately');
  assert.equal(roleOnServer, 'participant', 'PUT with updated participant role must be sent without waiting for retry timer');
});

test('concurrent changeSpeaker arriving during live_gap recovery runs immediately instead of dropping wake behind retry backoff', async (t) => {
  const room = new MeetingRoom();
  t.after(() => room.detach());

  const journal = makeJournal({ role: 'listener', transcription: '', opened: true });
  journal.lines.push({ start: 0, end: 1, text: 'hello' });
  const gapGetGate = deferred();
  const requests = [];
  let failFirstLivePost = true;
  let roleOnServer = 'listener';

  const io = {
    current: () => true,
    save: async () => {},
    request: async (path, method, body) => {
      requests.push({ path, method, body });
      if (method === 'POST' && path.endsWith('/live') && failFirstLivePost) {
        failFirstLivePost = false;
        throw { code: 'live_gap', status: 409 };
      }
      if (method === 'GET' && path.endsWith('/live') && requests.filter((r) => r.method === 'GET').length === 1) {
        return gapGetGate.promise;
      }
      if (method === 'PUT') {
        roleOnServer = body.room.attendance;
        return { id: journal.id, status: 'active', attendance: roleOnServer, room: { state: 'ready' } };
      }
      if (method === 'POST' && path.endsWith('/live')) {
        return { next: body.from + body.segments.length };
      }
      if (method === 'GET' && path.endsWith('/live')) {
        return { next: journal.lines.length, asks: [], room: { state: 'ready' } };
      }
      return {};
    }
  };

  room.attach(journal, io);
  const firstSync = room.sync();
  while (!requests.some((r) => r.method === 'GET' && r.path.endsWith('/live'))) {
    await Promise.resolve();
  }

  // While live_gap catch block awaits GET /live, user switches role to participant.
  const speakerChangeP = room.changeSpeaker(true);
  await Promise.resolve();

  gapGetGate.resolve({ next: 0 });
  await firstSync;
  const ok = await speakerChangeP;

  assert.equal(ok, true, 'changeSpeaker(true) arriving during live_gap recovery must not be dropped behind retry backoff');
  assert.equal(roleOnServer, 'participant');
  assert.equal(journal.opened, true);
});

test('detach and ownership loss while io.speak is in flight always clear audioSpeaking(false)', async (t) => {
  // Case A: detach() while TTS is playing.
  {
    const room = new MeetingRoom();
    t.after(() => room.detach());
    const journal = makeJournal({ role: 'participant', transcription: 'hub', opened: true });
    const speakGate = deferred();
    const speakingEvents = [];

    const io = {
      current: () => true,
      audioClock: () => 5,
      audioMode: () => {},
      audioRole: () => {},
      audioSpeaking: (on, text) => speakingEvents.push({ on, text }),
      speak: async () => speakGate.promise,
      save: async () => {},
      request: async (path, method, body) => {
        if (method === 'POST' && path.endsWith('/ask')) {
          return { ask: { id: body.id, state: 'answered', answer: 'Yes, confirmed.', speak: true, lang: 'en' } };
        }
        return { next: 0, asks: [], room: { state: 'ready' } };
      }
    };

    room.attach(journal, io);
    const askP = room.ask('ask-1', 'Can we ship?', 1);
    while (speakingEvents.length === 0) {
      await Promise.resolve();
    }
    assert.deepEqual(speakingEvents[0], { on: true, text: 'Yes, confirmed.' });

    // User leaves or stops the meeting while TTS is still speaking.
    room.detach();
    assert.deepEqual(
      speakingEvents[speakingEvents.length - 1],
      { on: false, text: '' },
      'detach() must immediately clear audioSpeaking(false) when TTS is active'
    );

    speakGate.resolve();
    await askP;
    assert.equal(speakingEvents.filter((e) => e.on === false).length, 1, 'audioSpeaking(false) must fire exactly once');
  }

  // Case B: io.current() drops to false (e.g. Hub switch) while TTS is playing.
  {
    const room = new MeetingRoom();
    t.after(() => room.detach());
    const journal = makeJournal({ role: 'participant', transcription: 'hub', opened: true });
    const speakGate = deferred();
    const speakingEvents = [];
    let owned = true;

    const io = {
      current: () => owned,
      audioClock: () => 5,
      audioMode: () => {},
      audioRole: () => {},
      audioSpeaking: (on, text) => speakingEvents.push({ on, text }),
      speak: async () => speakGate.promise,
      save: async () => {},
      request: async (path, method, body) => {
        if (method === 'POST' && path.endsWith('/ask')) {
          return { ask: { id: body.id, state: 'answered', answer: 'On it.', speak: true, lang: 'en' } };
        }
        return { next: 0, asks: [], room: { state: 'ready' } };
      }
    };

    room.attach(journal, io);
    const askP = room.ask('ask-2', 'Status?', 1);
    while (speakingEvents.length === 0) {
      await Promise.resolve();
    }

    owned = false;
    speakGate.resolve();
    await askP;

    assert.deepEqual(
      speakingEvents[speakingEvents.length - 1],
      { on: false, text: '' },
      'dropping ownership while io.speak is active must still emit audioSpeaking(false) in finally'
    );
  }
});

test('deterministic 50-seed interleaving: hub/device modes, role switches, asks, live_gap, and speaking balance invariants', async () => {
  for (let seed = 1; seed <= 50; seed++) {
    const rand = makeRng(seed);
    const room = new MeetingRoom();
    const hubMode = seed % 2 === 0;
    let journal = makeJournal({
      id: `rec-${seed}`,
      role: 'listener',
      transcription: hubMode ? 'hub' : '',
      opened: true
    });

    const pending = [];
    let draining = false;
    let owned = true;
    let speakingDepth = 0;
    let serverNext = 0;
    let serverRole = 'listener';
    let askSeq = 0;
    let lineSeq = 0;

    const makeIO = () => ({
      current: () => owned,
      audioClock: () => lineSeq + 1,
      audioMode: () => {},
      audioRole: () => {},
      audioSpeaking: (on) => {
        speakingDepth += on ? 1 : -1;
        assert.ok(speakingDepth >= 0 && speakingDepth <= 1, `seed ${seed}: unbalanced audioSpeaking depth=${speakingDepth}`);
      },
      speak: () => {
        if (draining) return Promise.resolve();
        const d = deferred();
        pending.push({ kind: 'speak', d });
        return d.promise;
      },
      save: async () => {},
      request: (path, method, body) => {
        const makeResp = () => {
          if (method === 'PUT') {
            serverRole = body.room.attendance;
            return {
              id: journal.id,
              status: 'active',
              attendance: serverRole,
              transcription: hubMode ? 'hub' : 'device',
              room: { state: 'ready' }
            };
          }
          if (method === 'POST' && path.endsWith('/live')) {
            serverNext = body.from + body.segments.length;
            return { next: serverNext };
          }
          if (method === 'POST' && path.endsWith('/ask')) {
            return {
              ask: {
                id: body.id,
                state: 'answered',
                answer: `ans-${body.id}`,
                speak: serverRole === 'participant',
                lang: 'en'
              }
            };
          }
          if (method === 'GET' && path.endsWith('/live')) {
            if (hubMode) serverNext += 1;
            const nextVal = hubMode ? serverNext : Math.min(serverNext, journal.lines.length);
            return { next: nextVal, asks: [], room: { state: 'ready' } };
          }
          return {};
        };
        if (draining) return Promise.resolve(makeResp());
        const d = deferred();
        pending.push({ kind: 'http', path, method, body, makeResp, d });
        return d.promise;
      }
    });

    room.attach(journal, makeIO());
    const ops = [];

    for (let step = 0; step < 28; step++) {
      const r = rand();
      if (r < 0.18) {
        lineSeq++;
        ops.push(room.line(lineSeq - 1, lineSeq, `line-${lineSeq}`));
      } else if (r < 0.34) {
        askSeq++;
        ops.push(room.ask(`ask-${seed}-${askSeq}`, `q-${askSeq}`, 1));
      } else if (r < 0.48) {
        ops.push(room.changeSpeaker(rand() < 0.5));
      } else if (r < 0.56) {
        ops.push(room.sync());
      } else if (r < 0.62) {
        owned = false;
        room.detach();
        assert.equal(speakingDepth, 0, `seed ${seed} step ${step}: detach must clear active speaking`);
        owned = true;
        serverNext = 0;
        serverRole = 'listener';
        journal = makeJournal({
          id: `rec-${seed}-${step}`,
          role: 'listener',
          transcription: hubMode ? 'hub' : '',
          opened: true
        });
        room.attach(journal, makeIO());
      } else if (pending.length > 0) {
        const idx = Math.floor(rand() * pending.length);
        const [req] = pending.splice(idx, 1);
        if (req.kind === 'speak') {
          if (rand() < 0.25) req.d.reject(new Error('tts_err'));
          else req.d.resolve();
        } else if (req.method === 'POST' && req.path.endsWith('/live') && rand() < 0.3) {
          req.d.reject({ code: 'live_gap', status: 409 });
        } else if (rand() < 0.15) {
          req.d.reject({ code: 'network_err', status: 503 });
        } else {
          req.d.resolve(req.makeResp());
        }
        await Promise.resolve();
        await Promise.resolve();
      }
    }

    draining = true;
    while (pending.length > 0) {
      const req = pending.shift();
      if (req.kind === 'speak') req.d.resolve();
      else req.d.resolve(req.makeResp());
      await Promise.resolve();
    }
    await Promise.allSettled(ops);

    // Every non-erroring journal with all pending ops resolved must not leave audioSpeaking stuck
    // and must not remain closed when the last operation was an un-errored changeSpeaker.
    assert.equal(speakingDepth, 0, `seed ${seed}: audioSpeaking must be balanced after drain`);
    assert.equal(room.sending, false, `seed ${seed}: sending must not wedge`);

    // Final convergence check: changeSpeaker(true) must succeed and audioSpeaking must be balanced.
    const switched = await room.changeSpeaker(true);
    assert.equal(switched, true, `seed ${seed}: final changeSpeaker(true) must converge`);
    assert.equal(journal.opened, true, `seed ${seed}: journal must be opened after convergence`);
    assert.equal(serverRole, 'participant', `seed ${seed}: serverRole must match participant`);
    assert.equal(room.sending, false, `seed ${seed}: sending must not wedge after final switch`);
    assert.equal(speakingDepth, 0, `seed ${seed}: audioSpeaking must be balanced after final switch`);
    room.detach();
    assert.equal(speakingDepth, 0, `seed ${seed}: audioSpeaking must be 0 after final detach`);
  }
});
