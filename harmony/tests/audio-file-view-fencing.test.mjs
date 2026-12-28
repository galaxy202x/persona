import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { stripTypeScriptTypes } from 'node:module';
import { AUDIO_PLAYBACK_SPEEDS } from '../entry/src/main/ets/core/RichFileTypes.ts';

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

const audioViewPath = new URL('../entry/src/main/ets/components/AudioFileView.ets', import.meta.url);

function createHarness(opts = {}) {
  const source = readFileSync(audioViewPath, 'utf8');
  const helpersStart = source.indexOf('function toPlaybackSpeed(');
  const structStart = source.indexOf('@ComponentV2\nexport struct AudioFileView {');
  const fieldsStart = source.indexOf('  private player:', structStart);
  const buildStart = source.indexOf('  build() {', structStart);
  assert.ok(helpersStart > 0 && structStart > helpersStart && fieldsStart > structStart && buildStart > fieldsStart);

  const helpersSrc = source.slice(helpersStart, structStart);
  const methodsSrc = source
    .slice(fieldsStart, buildStart)
    .replace(/@Monitor\([^\n]*\)\s*/g, '');

  let nextFd = 100;
  let nextUuid = 1;
  const openedFds = new Map(); // fd -> { closedCount, path }
  const createdFiles = new Map(); // path -> { unlinkedCount }
  const players = [];
  const pendingCreates = [];

  const fileIo = {
    OpenMode: { CREATE: 1, READ_WRITE: 2, TRUNC: 4, READ_ONLY: 8 },
    accessSync: () => true,
    mkdirSync() {},
    openSync(path, flags) {
      const fd = nextFd++;
      openedFds.set(fd, { closedCount: 0, path });
      if ((flags & 1) !== 0 && !createdFiles.has(path)) {
        createdFiles.set(path, { unlinkedCount: 0 });
      }
      return { fd };
    },
    writeSync() {},
    closeSync(fd) {
      const rec = openedFds.get(fd);
      assert.ok(rec, `closing unknown fd ${fd}`);
      rec.closedCount++;
    },
    unlinkSync(path) {
      const rec = createdFiles.get(path);
      if (rec) rec.unlinkedCount++;
    }
  };

  function makePlayer(id) {
    const p = {
      id,
      duration: 120000,
      releasedCount: 0,
      speedCalls: [],
      prepared: false,
      listeners: new Map(),
      fdSrcAssigned: null,
      emit(evt, arg) {
        const cb = this.listeners.get(evt);
        if (cb) cb(arg);
      },
      on(evt, cb) {
        this.listeners.set(evt, cb);
      },
      set fdSrc(val) {
        this.fdSrcAssigned = val;
        if (opts.onFdSrc) opts.onFdSrc(this, val);
      },
      async prepare() {
        if (opts.onPrepare) return opts.onPrepare(this);
      },
      async play() {
        if (opts.onPlay) return opts.onPlay(this);
      },
      async pause() {},
      async stop() {},
      async reset() {},
      async release() {
        this.releasedCount++;
      },
      setSpeed(sp) {
        this.speedCalls.push({ speed: sp, prepared: this.prepared });
      },
      seek() {}
    };
    players.push(p);
    return p;
  }

  const media = {
    PlaybackSpeed: {
      SPEED_FORWARD_0_75_X: 0,
      SPEED_FORWARD_1_00_X: 1,
      SPEED_FORWARD_1_25_X: 2,
      SPEED_FORWARD_1_50_X: 3,
      SPEED_FORWARD_2_00_X: 4
    },
    createAVPlayer() {
      if (opts.asyncCreate) {
        const d = deferred();
        pendingCreates.push({ deferred: d, makePlayer: () => makePlayer(players.length + 1) });
        return d.promise;
      }
      return Promise.resolve(makePlayer(players.length + 1));
    }
  };

  const util = { generateRandomUUID: () => `uuid-${nextUuid++}` };

  const wrapped = `${helpersSrc}\nclass Harness {\n  fileName = 'clip.mp3';\n  bytes = new ArrayBuffer(32);\n  mime = 'audio/mpeg';\n  loading = true;\n  ready = false;\n  failed = false;\n  playing = false;\n  positionSeconds = 0;\n  durationSeconds = 0;\n  scrubSeconds = -1;\n  speedIndex = 1;\n  getUIContext() { return { getHostContext: () => ({ cacheDir: '/cache' }) }; }\n${methodsSrc}\n}`;

  const Harness = new Function(
    'fileIo',
    'media',
    'util',
    'AUDIO_PLAYBACK_SPEEDS',
    stripTypeScriptTypes(wrapped, { mode: 'transform' }) + '\nreturn Harness;'
  )(fileIo, media, util, AUDIO_PLAYBACK_SPEEDS);

  const view = new Harness();
  return { view, openedFds, createdFiles, players, pendingCreates };
}

const tick = () => new Promise((r) => setImmediate(r));

test('sourceChanged() before mount or after unmount allocates zero AVPlayers/FDs/files and aboutToDisappear clears loading', async () => {
  const { view, openedFds, createdFiles, players } = createHarness();

  // Pre-mount @Monitor fire must be ignored!
  view.sourceChanged();
  await tick();
  assert.equal(players.length, 0, 'sourceChanged before aboutToAppear must not allocate AVPlayer');
  assert.equal(openedFds.size, 0, 'sourceChanged before aboutToAppear must not open FDs');
  assert.equal(createdFiles.size, 0, 'sourceChanged before aboutToAppear must not create temp files');

  // Normal mount + unmount while still loading
  view.aboutToAppear();
  await tick();
  assert.equal(players.length, 1);
  assert.equal(view.loading, true);

  view.aboutToDisappear();
  assert.equal(view.loading, false, 'aboutToDisappear must clear loading=false immediately');
  await tick();
  assert.equal(players[0].releasedCount, 1);

  // Post-unmount @Monitor fire must be ignored!
  view.fileName = 'second.mp3';
  view.bytes = new ArrayBuffer(64);
  view.sourceChanged();
  await tick();
  assert.equal(players.length, 1, 'sourceChanged after aboutToDisappear must not allocate a leaked AVPlayer');
  assert.equal(createdFiles.size, 1, 'sourceChanged after aboutToDisappear must not write a leaked temp file');
  for (const [fd, rec] of openedFds.entries()) {
    assert.equal(rec.closedCount, 1, `fd ${fd} closed ${rec.closedCount} times (expected 1)`);
  }
});

test('sync prepared on fdSrc applies speed, runtime error tears down AVPlayer/FD/file once and clears ready, and stale play().then() is fenced', async () => {
  const playGates = [];
  const { view, openedFds, createdFiles, players } = createHarness({
    onFdSrc(player) {
      // Simulate AVPlayer immediately reaching prepared when fdSrc is assigned.
      player.prepared = true;
      player.emit('stateChange', 'prepared');
    },
    onPlay(player) {
      const d = deferred();
      playGates.push({ player, deferred: d });
      return d.promise;
    }
  });

  view.speedIndex = 3; // 1.5x
  view.aboutToAppear();
  await tick();

  assert.equal(players.length, 1);
  assert.equal(view.ready, true);
  assert.equal(view.loading, false);
  assert.equal(
    players[0].speedCalls.length,
    1,
    'synchronous prepared during fdSrc assignment must apply playback speed (this.player must already be set)'
  );
  assert.equal(players[0].speedCalls[0].speed, 3); // SPEED_FORWARD_1_50_X

  // Trigger play() on player 1, then switch source to file 2 before play() resolves.
  view.togglePlayPause();
  assert.equal(playGates.length, 1);

  view.fileName = 'track2.mp3';
  view.bytes = new ArrayBuffer(48);
  view.sourceChanged();
  await tick();
  assert.equal(players.length, 2);
  const speedCallsBeforeStalePlay = players[1].speedCalls.length;

  // Resolving stale player 1 play() must NOT call setSpeed on player 2!
  playGates[0].deferred.resolve();
  await tick();
  assert.equal(
    players[1].speedCalls.length,
    speedCallsBeforeStalePlay,
    'stale play().then() from retired player must not call setSpeed on replacement player'
  );

  // Runtime error on player 2 while scrubbing must clear ready/scrubSeconds and tear down player 2 + FD + file once!
  view.scrubSeconds = 12;
  players[1].emit('error', new Error('decode_failed'));
  players[1].emit('stateChange', 'error');
  await tick();
  assert.equal(view.failed, true);
  assert.equal(view.ready, false, 'runtime AVPlayer error must clear ready=false');
  assert.equal(view.scrubSeconds, -1, 'runtime AVPlayer error must clear scrubSeconds=-1');
  assert.equal(players[1].releasedCount, 1, 'runtime AVPlayer error must release failed player once');

  view.aboutToDisappear();
  await tick();
  for (const p of players) {
    assert.equal(p.releasedCount, 1, `player ${p.id} released ${p.releasedCount} times (expected 1)`);
  }
  for (const [fd, rec] of openedFds.entries()) {
    assert.equal(rec.closedCount, 1, `fd ${fd} closed ${rec.closedCount} times (expected 1)`);
  }
  for (const [path, rec] of createdFiles.entries()) {
    assert.equal(rec.unlinkedCount, 1, `file ${path} unlinked ${rec.unlinkedCount} times (expected 1)`);
  }
});

test('seeded interleaving: 50 seeds of mounts, source swaps, async createAVPlayer, fdSrc/runtime errors, play races, and unmount leak zero players, FDs, or temp files', async () => {
  for (let seed = 1; seed <= 50; seed++) {
    const rng = makeRng(seed);
    const playGates = [];
    const prepareGates = [];
    let fdSrcMode = 'normal';

    const { view, openedFds, createdFiles, players, pendingCreates } = createHarness({
      asyncCreate: true,
      onFdSrc(player) {
        if (fdSrcMode === 'throw') {
          throw new Error('fdsrc_err');
        } else if (fdSrcMode === 'sync_error') {
          player.emit('error', new Error('sync_err'));
        } else if (fdSrcMode === 'sync_prepared') {
          player.prepared = true;
          player.emit('stateChange', 'prepared');
        }
      },
      onPrepare(player) {
        const d = deferred();
        prepareGates.push({ player, deferred: d });
        return d.promise;
      },
      onPlay(player) {
        const d = deferred();
        playGates.push({ player, deferred: d });
        return d.promise;
      }
    });

    view.aboutToAppear();
    try {
      for (let step = 0; step < 30; step++) {
        const r = rng();
        if (r < 0.16) {
          view.fileName = `clip-${step}.mp3`;
          view.bytes = new ArrayBuffer(16 + step);
          fdSrcMode = r < 0.04 ? 'throw' : r < 0.08 ? 'sync_error' : r < 0.12 ? 'sync_prepared' : 'normal';
          view.sourceChanged();
        } else if (r < 0.34 && pendingCreates.length > 0) {
          const item = pendingCreates.splice(Math.floor(rng() * pendingCreates.length), 1)[0];
          if (rng() < 0.85) item.deferred.resolve(item.makePlayer());
          else item.deferred.reject(new Error('create_fail'));
        } else if (r < 0.48 && players.length > 0) {
          const p = players[Math.floor(rng() * players.length)];
          const ev = rng();
          if (ev < 0.25) {
            p.emit('stateChange', 'initialized');
          } else if (ev < 0.55) {
            p.prepared = true;
            p.emit('stateChange', 'prepared');
          } else if (ev < 0.75) {
            p.emit('error', new Error('runtime_err'));
            p.emit('stateChange', 'error');
          } else {
            p.emit('timeUpdate', 5000);
          }
        } else if (r < 0.58) {
          view.togglePlayPause();
        } else if (r < 0.66) {
          view.cycleSpeed();
        } else if (r < 0.74) {
          view.seekToSeconds(10);
        } else if (r < 0.84 && playGates.length > 0) {
          const g = playGates.splice(Math.floor(rng() * playGates.length), 1)[0];
          if (rng() < 0.8) g.deferred.resolve();
          else g.deferred.reject(new Error('play_err'));
        } else if (r < 0.92 && prepareGates.length > 0) {
          const g = prepareGates.splice(Math.floor(rng() * prepareGates.length), 1)[0];
          if (rng() < 0.6) g.deferred.resolve();
          else g.deferred.reject(new Error('prep_err'));
        } else if (r >= 0.96) {
          view.aboutToDisappear();
        }
        await tick();
      }
    } finally {
      view.aboutToDisappear();
      // Post-unmount sourceChanged must remain a no-op
      view.fileName = 'post-unmount.mp3';
      view.sourceChanged();

      while (pendingCreates.length > 0) {
        const item = pendingCreates.shift();
        if (rng() < 0.5) item.deferred.resolve(item.makePlayer());
        else item.deferred.reject(new Error('drain'));
      }
      while (playGates.length > 0) playGates.shift().deferred.resolve();
      while (prepareGates.length > 0) prepareGates.shift().deferred.reject(new Error('drain'));
      for (let i = 0; i < 6; i++) await tick();

      assert.equal(view.loading, false, `seed=${seed}: loading stuck true after unmount`);
      assert.equal(view.ready, false, `seed=${seed}: ready stuck true after unmount`);
      assert.equal(view.playing, false, `seed=${seed}: playing stuck true after unmount`);

      for (const p of players) {
        assert.equal(p.releasedCount, 1, `seed=${seed}: player ${p.id} released ${p.releasedCount} times (expected 1)`);
        for (const call of p.speedCalls) {
          assert.equal(call.prepared, true, `seed=${seed}: setSpeed called on unprepared player ${p.id}`);
        }
      }
      for (const [fd, rec] of openedFds.entries()) {
        assert.equal(rec.closedCount, 1, `seed=${seed}: fd ${fd} closed ${rec.closedCount} times (expected 1)`);
      }
      for (const [path, rec] of createdFiles.entries()) {
        assert.equal(rec.unlinkedCount, 1, `seed=${seed}: temp file ${path} unlinked ${rec.unlinkedCount} times (expected 1)`);
      }
    }
  }
});
