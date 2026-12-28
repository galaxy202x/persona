import test from 'node:test';
import assert from 'node:assert/strict';
import { existsSync, readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';

registerHooks({
  resolve(specifier, context, next) {
    if (specifier === '@kit.ImageKit') return { url: 'persona-presenter-test:image', shortCircuit: true };
    if (context.parentURL?.endsWith('.ts') && specifier.startsWith('.') && !specifier.endsWith('.ts')) {
      return { url: new URL(specifier + '.ts', context.parentURL).href, shortCircuit: true };
    }
    if (context.parentURL?.endsWith('.ets') && specifier.startsWith('.')) {
      const base = new URL(specifier, context.parentURL);
      for (const ext of ['.ets', '.ts']) {
        const candidate = new URL(base.href + ext);
        if (existsSync(candidate)) return { url: candidate.href, shortCircuit: true };
      }
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url === 'persona-presenter-test:image') {
      return {
        format: 'module',
        shortCircuit: true,
        source: 'export const image = { PixelMapFormat: { BGRA_8888: 1 }, createPixelMapFromPixels: (...args) => globalThis.presenterTestBitmap(...args) };'
      };
    }
    if (url.endsWith('.ets') || url.endsWith('.ts')) {
      let source = readFileSync(new URL(url), 'utf8');
      if (url.endsWith('.ets')) source = source.replace(/@(?:ObservedV2|Concurrent)\s*/g, '').replace(/@Trace\s+/g, '');
      return { format: 'module', source: stripTypeScriptTypes(source), shortCircuit: true };
    }
    return next(url, context);
  }
});

const { ScreenPresenter } = await import('../entry/src/main/ets/platform/ScreenPresenter.ets');
const { RFBFramebuffer } = await import('../entry/src/main/ets/core/RFBFramebuffer.ts');

function deferred() {
  let resolve;
  let reject;
  const promise = new Promise((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

function tick() {
  return new Promise((resolve) => setTimeout(resolve, 0));
}

function makeRng(seed) {
  let s = seed >>> 0;
  return () => {
    s = (Math.imul(1664525, s) + 1013904223) >>> 0;
    return s / 0x100000000;
  };
}

function makeSource(w, h, color = 100) {
  const fb = new RFBFramebuffer(w, h);
  fb.fill(0, 0, w, h, color, color, color);
  fb.changed(0, 0, w, h);
  return fb;
}

test('ScreenPresenter releases stale resolution PixelMaps when clear() runs mid-update on a resized/switched framebuffer', async () => {
  const presenter = new ScreenPresenter();
  const created = [];
  let pendingCreate = null;

  globalThis.presenterTestBitmap = async (_data, options) => {
    const map = {
      width: options.size.width,
      height: options.size.height,
      released: 0,
      release() { this.released++; return Promise.resolve(); },
      async writePixels() {}
    };
    created.push(map);
    if (pendingCreate) {
      const gate = pendingCreate;
      pendingCreate = null;
      await gate.promise;
    }
    return map;
  };

  try {
    // 1. Render initial frame on sourceA -> allocates PixelMap #1
    const srcA = makeSource(64, 64, 10);
    const pmA = await presenter.update(srcA, 1);
    assert.ok(pmA);
    assert.equal(created.length, 1);
    assert.equal(pmA.released, 0);

    // 2. Switch to sourceB while createPixelMapFromPixels is in flight (srcA moved into stale resolutions)
    const gateB = deferred();
    pendingCreate = gateB;
    const srcB = makeSource(80, 64, 20);
    const updateB = presenter.update(srcB, 1);
    await tick();

    // 3. clear() runs BEFORE updateB finishes -> MUST retire/release srcA's PixelMap #1 immediately!
    presenter.clear();
    assert.equal(pmA.released, 1, 'clear() must release stale PixelMaps held across an in-flight resize/switch');

    // 4. Complete updateB -> must return undefined and release PixelMap #2 too!
    gateB.resolve();
    const resB = await updateB;
    assert.equal(resB, undefined, 'cleared update must return undefined');
    assert.equal(created.length, 2);
    assert.ok(created.every((m) => m.released === 1), `all PixelMaps must be released once: ${JSON.stringify(created.map((m) => m.released))}`);
  } finally {
    presenter.clear();
    delete globalThis.presenterTestBitmap;
  }
});

test('ScreenPresenter rejects stale in-flight update from previous framebuffer when a replacement source starts first', async () => {
  const presenter = new ScreenPresenter();
  const created = [];
  const gates = [];

  globalThis.presenterTestBitmap = async (_data, options) => {
    const gate = deferred();
    const map = {
      tag: `${options.size.width}x${options.size.height}`,
      released: 0,
      release() { this.released++; return Promise.resolve(); },
      async writePixels() {}
    };
    created.push(map);
    gates.push(gate);
    await gate.promise;
    return map;
  };

  try {
    // Start update for source A (64x64)
    const srcA = makeSource(64, 64, 10);
    const upA = presenter.update(srcA, 1);
    await tick();
    assert.equal(gates.length, 1);

    // Before A finishes, switch to source B (128x64)
    const srcB = makeSource(128, 64, 20);
    const upB = presenter.update(srcB, 1);
    await tick();
    assert.equal(gates.length, 2);

    // Source A's createPixelMapFromPixels finishes FIRST -> must NOT return stale PixelMap or overwrite shown!
    gates[0].resolve();
    const resA = await upA;
    assert.equal(resA, undefined, 'superseded source A update must return undefined, not a doomed PixelMap');
    assert.equal(created[0].released, 1, 'superseded source A PixelMap must be released immediately');

    // Source B finishes -> returns B cleanly
    gates[1].resolve();
    const resB = await upB;
    assert.equal(resB, created[1]);
    assert.equal(created[1].released, 0);

    presenter.clear();
    assert.equal(created[1].released, 1);
  } finally {
    presenter.clear();
    delete globalThis.presenterTestBitmap;
  }
});

test('ScreenPresenter releases stale resolutions even when retired mid-patch loop during writePixels', async () => {
  const presenter = new ScreenPresenter();
  const created = [];
  let writeGate = null;

  globalThis.presenterTestBitmap = async (_data, options) => {
    const map = {
      width: options.size.width,
      released: 0,
      release() { this.released++; return Promise.resolve(); },
      async writePixels() {
        if (writeGate) {
          const g = writeGate;
          writeGate = null;
          await g.promise;
        }
      }
    };
    created.push(map);
    return map;
  };

  try {
    const src = makeSource(64, 64, 10);
    await presenter.update(src, 1);
    src.fill(0, 0, 16, 16, 20, 20, 20);
    src.changed(0, 0, 16, 16);
    await presenter.update(src, 1); // both slots allocated

    // Trigger writePixels on slot 0 with two distinct regions, pause during first patch
    src.fill(0, 0, 8, 8, 30, 30, 30);
    src.changed(0, 0, 8, 8);
    src.fill(32, 32, 8, 8, 40, 40, 40);
    src.changed(32, 32, 8, 8);
    writeGate = deferred();
    const gate = writeGate;
    const midPatch = presenter.update(src, 1);
    await tick();

    // Clear while writePixels is suspended
    presenter.clear();
    gate.resolve();
    const res = await midPatch;
    assert.equal(res, undefined);
    assert.ok(created.every((m) => m.released === 1), `every PixelMap must be released once, got ${JSON.stringify(created.map((m) => m.released))}`);
  } finally {
    presenter.clear();
    delete globalThis.presenterTestBitmap;
  }
});

test('seeded interleaving: 50 seeds of concurrent updates, resizes, source switches, errors, and clear() leak zero PixelMaps and never double-release', async () => {
  for (let seed = 1; seed <= 50; seed++) {
    const rng = makeRng(seed);
    const presenter = new ScreenPresenter();
    const created = [];
    const pendingOps = [];

    globalThis.presenterTestBitmap = async (_data, options) => {
      const gate = deferred();
      pendingOps.push({ kind: 'create', gate, shouldFail: rng() < 0.12 });
      await gate.promise;
      const map = {
        tag: `${options.size.width}x${options.size.height}`,
        released: 0,
        release() { this.released++; return Promise.resolve(); },
        async writePixels() {
          const wGate = deferred();
          pendingOps.push({ kind: 'write', gate: wGate, shouldFail: rng() < 0.12 });
          await wGate.promise;
        }
      };
      created.push(map);
      return map;
    };

    try {
      let curSource = makeSource(64, 64, 1);
      const inFlight = [];

      for (let step = 0; step < 35; step++) {
        const r = rng();
        if (r < 0.35) {
          curSource.fill(0, 0, 8, 8, step % 255, 10, 20);
          curSource.changed(0, 0, 8, 8);
          const s = rng() < 0.5 ? 1 : 2;
          inFlight.push(presenter.update(curSource, s).catch(() => undefined));
        } else if (r < 0.50) {
          const w = 32 + Math.floor(rng() * 4) * 32;
          curSource = makeSource(w, 64, step % 255);
          inFlight.push(presenter.update(curSource, 1).catch(() => undefined));
        } else if (r < 0.60) {
          curSource.resize(64 + Math.floor(rng() * 3) * 16, 64);
          curSource.fill(0, 0, curSource.storedWidth, curSource.storedHeight, 7, 8, 9);
          curSource.changed(0, 0, curSource.storedWidth, curSource.storedHeight);
        } else if (r < 0.70) {
          presenter.clear();
        } else if (pendingOps.length > 0) {
          const op = pendingOps.splice(Math.floor(rng() * pendingOps.length), 1)[0];
          if (op.shouldFail) op.gate.reject(new Error('gpu_fail'));
          else op.gate.resolve();
        }
        await tick();
      }

      // Drain all remaining ops
      while (pendingOps.length > 0) {
        const op = pendingOps.shift();
        if (op.shouldFail) op.gate.reject(new Error('drain_fail'));
        else op.gate.resolve();
        await tick();
      }
      await Promise.all(inFlight);
      presenter.clear();
      await tick();

      for (let i = 0; i < created.length; i++) {
        assert.equal(
          created[i].released,
          1,
          `seed=${seed}: PixelMap #${i} (${created[i].tag}) released ${created[i].released} times instead of 1`
        );
      }
    } finally {
      while (pendingOps.length > 0) pendingOps.shift().gate.reject(new Error('cleanup'));
      presenter.clear();
      delete globalThis.presenterTestBitmap;
    }
  }
});
