import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { stripTypeScriptTypes } from 'node:module';
import test from 'node:test';
import { AUDIO_PLAYBACK_SPEEDS } from '../entry/src/main/ets/core/RichFileTypes.ts';

const audioViewPath = new URL('../entry/src/main/ets/components/AudioFileView.ets', import.meta.url);

function loadAudioViewHarness({ throwOnFdSrc = false, throwOnListener = false } = {}) {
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

  const closedFds = [];
  const unlinkedPaths = [];
  const releasedPlayers = [];
  let nextFd = 40;

  const fileIo = {
    OpenMode: { CREATE: 1, READ_WRITE: 2, TRUNC: 4, READ_ONLY: 8 },
    access: async () => true,
    mkdir: async () => {},
    open: async () => ({ fd: nextFd++ }),
    write: async () => {},
    close: async (fd) => { closedFds.push(fd); },
    unlink: async (path) => { unlinkedPaths.push(path); }
  };

  const media = {
    PlaybackSpeed: {
      SPEED_FORWARD_0_75_X: 0,
      SPEED_FORWARD_1_00_X: 1,
      SPEED_FORWARD_1_25_X: 2,
      SPEED_FORWARD_1_50_X: 3,
      SPEED_FORWARD_2_00_X: 4
    },
    async createAVPlayer() {
      const player = {
        released: 0,
        listeners: new Map(),
        on(evt, cb) {
          if (throwOnListener) throw new Error('listener_attach_failed');
          this.listeners.set(evt, cb);
        },
        set fdSrc(_val) {
          if (throwOnFdSrc) throw new Error('unsupported_audio_fdsrc');
        },
        async prepare() {},
        async play() {},
        async pause() {},
        async stop() {},
        async reset() {},
        async release() {
          this.released++;
          releasedPlayers.push(this);
        },
        setSpeed() {},
        seek() {},
        duration: 0
      };
      return player;
    }
  };

  const util = { generateRandomUUID: () => 'uuid-test-1' };

  const wrapped = `${helpersSrc}\nclass Harness {\n  fileName = 'clip.mp3';\n  bytes = new ArrayBuffer(16);\n  mime = 'audio/mpeg';\n  loading = true;\n  ready = false;\n  failed = false;\n  playing = false;\n  positionSeconds = 0;\n  durationSeconds = 0;\n  scrubSeconds = -1;\n  speedIndex = 1;\n  getUIContext() { return { getHostContext: () => ({ cacheDir: '/cache' }) }; }\n${methodsSrc}\n}`;
  const Harness = new Function(
    'fileIo',
    'media',
    'util',
    'AUDIO_PLAYBACK_SPEEDS',
    stripTypeScriptTypes(wrapped, { mode: 'transform' }) + '\nreturn Harness;'
  )(fileIo, media, util, AUDIO_PLAYBACK_SPEEDS);

  return { harness: new Harness(), closedFds, unlinkedPaths, releasedPlayers };
}

test('AudioFileView releases AVPlayer immediately and never double-closes tempFd when fdSrc throws', async () => {
  const { harness, closedFds, unlinkedPaths, releasedPlayers } = loadAudioViewHarness({ throwOnFdSrc: true });

  await harness.preparePlayer();
  assert.equal(harness.loading, false);
  assert.equal(harness.failed, true);
  assert.equal(releasedPlayers.length, 1, 'failed AVPlayer must be released in catch rather than leaked while view stays open');
  assert.equal(unlinkedPaths.length, 1);

  // One close for writeFile.fd (40), one close for readFile.fd (41).
  assert.deepEqual(closedFds, [40, 41]);

  // Unmounting after failure must NOT close fd 41 a second time or release the player again.
  await harness.teardownPlayer();
  assert.deepEqual(closedFds, [40, 41], 'teardownPlayer must not double-close already-closed readFile.fd');
  assert.equal(releasedPlayers.length, 1, 'teardownPlayer must not release an already-released failed player');
});

test('AudioFileView releases AVPlayer and avoids fd double-close when listener registration throws', async () => {
  const { harness, closedFds, releasedPlayers } = loadAudioViewHarness({ throwOnListener: true });

  await harness.preparePlayer();
  assert.equal(harness.failed, true);
  assert.equal(releasedPlayers.length, 1, 'AVPlayer must be released when listener registration fails');
  assert.deepEqual(closedFds, [40, 41]);

  await harness.teardownPlayer();
  assert.deepEqual(closedFds, [40, 41], 'teardownPlayer must not double-close fd after listener failure');
});

test('AudioFileView commits ownership and tears down cleanly once on normal lifecycle', async () => {
  const { harness, closedFds, unlinkedPaths, releasedPlayers } = loadAudioViewHarness();

  await harness.preparePlayer();
  assert.equal(harness.failed, false);
  assert.deepEqual(closedFds, [40]);
  assert.equal(releasedPlayers.length, 0);

  await harness.teardownPlayer();
  assert.deepEqual(closedFds, [40, 41]);
  assert.equal(unlinkedPaths.length, 1);
  assert.equal(releasedPlayers.length, 1);
});
