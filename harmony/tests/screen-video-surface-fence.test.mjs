import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import test from 'node:test';
import { resolveArkTSImport } from './support/arkts-import.mjs';

registerHooks({
  resolve(specifier, context, next) {
    if (context.parentURL?.includes('/entry/src/main/ets/') && specifier.startsWith('.')) {
      return resolveArkTSImport(specifier, context.parentURL);
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url.endsWith('.ets') || url.endsWith('.ts')) {
      const cleaned = readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\s*|@Trace\s+/g, '');
      return { format: 'module', source: stripTypeScriptTypes(cleaned, { mode: 'transform' }), shortCircuit: true };
    }
    return next(url, context);
  }
});

const proto = await import('../entry/src/main/ets/core/ScreenVideoProtocol.ts');
const { ScreenVideoLink } = await import('../entry/src/main/ets/models/ScreenVideoLink.ets');

function toArrayBuffer(u8) {
  return u8.buffer.slice(u8.byteOffset, u8.byteOffset + u8.byteLength);
}

function makeFakeTransport() {
  const sent = [];
  let onBinary = null;
  let closed = false;
  const transport = {
    sent,
    get closed() { return closed; },
    async connect(_onMessage, _onState, binaryCb) {
      onBinary = binaryCb;
    },
    sendBinary(buf) {
      sent.push(new Uint8Array(buf));
      return true;
    },
    close() {
      closed = true;
    },
    deliver(u8) {
      onBinary?.(toArrayBuffer(u8));
    }
  };
  return transport;
}

function makeHelloBytes(width = 1920, height = 1080, codec = 'hevc') {
  return proto.encodeHelloMessage({
    version: 1,
    codec,
    display: 0,
    width,
    height,
    encoder: 'videotoolbox',
    fallback: ''
  });
}

function makeFormatBytes() {
  return proto.encodeFormatMessage({ parameterSets: [Uint8Array.from([0x40, 0x01, 0x0c])] });
}

function makeKeyframeBytes(number = 1) {
  // Single AVCC NAL (4-byte big-endian length = 3, payload = [0x26, 0x01, 0xaa]).
  const sample = Uint8Array.from([0, 0, 0, 3, 0x26, 0x01, 0xaa]);
  return proto.encodeFrameMessage({
    number,
    captureMicros: number * 16_000,
    flags: proto.SCREEN_VIDEO_FRAME_FLAG_KEYFRAME,
    sample
  });
}

test('ScreenVideoLink.setSurfaceId rebinds active decoder to new surface and requests a keyframe', async (t) => {
  const decoders = [];
  const decoderFactory = () => {
    const dec = {
      id: decoders.length + 1,
      openedSurface: '',
      closeCount: 0,
      fedFrames: [],
      isSupported: () => true,
      openSurface(_codec, _w, _h, surfaceId) {
        this.openedSurface = surfaceId;
        return true;
      },
      feedFrame(data, ptsMs, flags) {
        this.fedFrames.push({ bytes: data.byteLength, ptsMs, flags });
        return true;
      },
      flush() {},
      close() { this.closeCount++; },
      stats: () => ({ active: true, framesRendered: this.fedFrames.length, droppedFrames: 0 })
    };
    decoders.push(dec);
    return dec;
  };

  const link = new ScreenVideoLink(decoderFactory, 60_000, 60_000, 30_000, 300_000, 60_000);
  t.after(() => link.close());

  const transport = makeFakeTransport();
  link.setSurfaceId('surface-1');
  link.want({ displayId: 0, codecs: ['hevc', 'h264'] });
  link.rfb({ machineId: 'm1', pairToken: 'abcd1234', createTransport: () => transport });
  await Promise.resolve();
  await Promise.resolve();

  transport.deliver(makeHelloBytes(1920, 1080));
  transport.deliver(makeFormatBytes());
  await Promise.resolve();
  transport.deliver(makeKeyframeBytes(1));

  assert.equal(decoders.length, 1);
  assert.equal(decoders[0].openedSurface, 'surface-1');
  assert.equal(decoders[0].fedFrames.length, 1);
  assert.equal(link.showing, true);

  const sentBeforeRebind = transport.sent.length;

  // XComponent recreates the surface (e.g., fold/unfold or rotation) with a new surfaceId.
  link.setSurfaceId('surface-2');
  await Promise.resolve();
  await Promise.resolve();

  assert.equal(decoders[0].closeCount, 1, 'old decoder bound to destroyed surface-1 must be closed');
  assert.equal(decoders.length, 2, 'must allocate a fresh decoder for surface-2');
  assert.equal(decoders[1].openedSurface, 'surface-2', 'replacement decoder must open on surface-2');
  const parser = new proto.ScreenVideoParser();
  const postRebindMessages = [];
  for (let i = sentBeforeRebind; i < transport.sent.length; i++) {
    for (const raw of parser.push(transport.sent[i])) {
      postRebindMessages.push(proto.decodeScreenVideoMessage(raw.type, raw.body).kind);
    }
  }
  assert.ok(postRebindMessages.includes('keyframe'), 'rebind must request a fresh keyframe for the new surface');

  // Next keyframe must decode on surface-2 with format parameter sets re-prefixed.
  transport.deliver(makeKeyframeBytes(2));
  assert.equal(decoders[1].fedFrames.length, 1, 'frames after surface change must feed the new surface-2 decoder');
  assert.ok(decoders[1].fedFrames[0].bytes > 7, 'new decoder must receive format parameter sets before the keyframe');
  assert.equal(link.showing, true);
});

test('stale async openSurface settling after mid-stream hello does not corrupt or kill replacement decoder', async (t) => {
  const dec1Gate = Promise.withResolvers();
  const dec2Gate = Promise.withResolvers();
  const decoders = [];

  const decoderFactory = () => {
    const idx = decoders.length + 1;
    const dec = {
      id: idx,
      opened: false,
      closeCount: 0,
      fedFrames: [],
      isSupported: () => true,
      async openSurface() {
        const res = idx === 1 ? await dec1Gate.promise : await dec2Gate.promise;
        if (res) this.opened = true;
        return res;
      },
      feedFrame(data) {
        if (!this.opened) return false;
        this.fedFrames.push(data.byteLength);
        return true;
      },
      flush() {},
      close() {
        this.opened = false;
        this.closeCount++;
      },
      stats: () => ({ active: this.opened, framesRendered: this.fedFrames.length, droppedFrames: 0 })
    };
    decoders.push(dec);
    return dec;
  };

  const link = new ScreenVideoLink(decoderFactory, 60_000, 60_000, 30_000, 300_000, 60_000);
  t.after(() => link.close());

  const transport = makeFakeTransport();
  link.setSurfaceId('surface-1');
  link.want({ displayId: 0, codecs: ['hevc', 'h264'] });
  link.rfb({ machineId: 'm1', pairToken: 'abcd1234', createTransport: () => transport });
  await Promise.resolve();
  await Promise.resolve();

  // First hello starts decoder 1 async openSurface.
  transport.deliver(makeHelloBytes(1920, 1080, 'hevc'));
  assert.equal(decoders.length, 1);

  // Mid-stream hello (resolution switch on same WS generation) replaces decoder 1 with decoder 2.
  transport.deliver(makeHelloBytes(2560, 1440, 'hevc'));
  assert.equal(decoders.length, 2);
  const closeCountBeforeLateResolve = decoders[0].closeCount;

  // Frame arrives for hello #2 while decoder 2 is still opening.
  transport.deliver(makeKeyframeBytes(1));

  // Stale decoder 1 finishes opening late — must close itself and NOT feed unopened decoder 2 or trigger fallback!
  dec1Gate.resolve(true);
  await Promise.resolve();
  await Promise.resolve();

  assert.equal(
    decoders[0].closeCount,
    closeCountBeforeLateResolve + 1,
    'late-opening superseded decoder 1 must be closed to prevent native decoder leak'
  );
  assert.equal(link.fallback, 'none', 'superseded decoder 1 settling late must not trigger fallback on healthy stream');
  assert.equal(decoders[1].fedFrames.length, 0, 'unopened decoder 2 must not be fed frames before its own openSurface resolves');

  // Now decoder 2 finishes opening cleanly and drains the queued keyframe.
  dec2Gate.resolve(true);
  await Promise.resolve();
  await Promise.resolve();

  assert.equal(decoders[1].fedFrames.length, 1, 'decoder 2 must decode the queued keyframe once its own openSurface finishes');
  assert.equal(link.showing, true);
  assert.equal(link.fallback, 'none');
});

test('late async openSurface resolving after close() releases the newly opened decoder handle', async (t) => {
  const openGate = Promise.withResolvers();
  let closeCount = 0;
  let openCount = 0;
  const decoderFactory = () => ({
    isSupported: () => true,
    async openSurface() {
      openCount++;
      return await openGate.promise;
    },
    feedFrame: () => true,
    flush() {},
    close() { closeCount++; },
    stats: () => ({ active: false, framesRendered: 0, droppedFrames: 0 })
  });

  const link = new ScreenVideoLink(decoderFactory, 60_000, 60_000, 30_000, 300_000, 60_000);
  const transport = makeFakeTransport();
  link.setSurfaceId('surface-1');
  link.want({ displayId: 0, codecs: ['hevc'] });
  link.rfb({ machineId: 'm1', pairToken: 'abcd1234', createTransport: () => transport });
  await Promise.resolve();
  await Promise.resolve();

  transport.deliver(makeHelloBytes(1920, 1080));
  assert.equal(openCount, 1);

  // User closes the screen viewer while openSurface() is still pending.
  link.close();
  const closesAtStop = closeCount;

  // Hardware decoder finishes opening late after stopStream().
  openGate.resolve(true);
  await Promise.resolve();
  await Promise.resolve();

  assert.equal(
    closeCount,
    closesAtStop + 1,
    'openSurface resolving true after stopStream/close must close the newly opened decoder'
  );
});
