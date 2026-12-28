import assert from 'node:assert/strict';
import { existsSync, readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import test from 'node:test';

const mockState = {
  uuidSeq: 0,
  photoUris: [],
  fileUris: [],
  fileBytesByUri: new Map(),
  encodedPhoto: { mime: 'image/jpeg', data: 'abc123' }
};
globalThis.__newAgentAttachTest = mockState;

const stubs = new Map([
  ['@kit.ArkTS', `
    const m = globalThis.__newAgentAttachTest;
    export const util = {
      generateRandomUUID: () => 'uuid-' + String(++m.uuidSeq)
    };
  `],
  ['@kit.CoreFileKit', `
    const m = globalThis.__newAgentAttachTest;
    let nextFd = 1;
    const openFds = new Map();
    export const fileIo = {
      OpenMode: { READ_ONLY: 1 },
      async open(uri) {
        const bytes = m.fileBytesByUri.get(uri);
        if (!bytes) throw new Error('enoent');
        const fd = nextFd++;
        openFds.set(fd, bytes);
        return { fd };
      },
      async stat(fd) {
        const bytes = openFds.get(fd);
        return { size: bytes ? bytes.byteLength : 0 };
      },
      async read(fd, buf) {
        const bytes = openFds.get(fd);
        const dst = new Uint8Array(buf);
        const src = new Uint8Array(bytes);
        dst.set(src);
        return src.byteLength;
      },
      async close(file) {
        openFds.delete(file.fd);
      }
    };
    export const picker = {
      DocumentSelectOptions: class { maxSelectNumber = 1; },
      DocumentViewPicker: class {
        async select() { return m.fileUris.slice(); }
      }
    };
  `],
  ['@kit.MediaLibraryKit', `
    const m = globalThis.__newAgentAttachTest;
    export const photoAccessHelper = {
      PhotoViewMIMETypes: { IMAGE_TYPE: 'image/*' },
      PhotoSelectOptions: class { MIMEType = ''; maxSelectNumber = 1; },
      PhotoViewPicker: class {
        async select() { return { photoUris: m.photoUris.slice() }; }
      }
    };
  `],
  ['./ChatAttachments', `
    const m = globalThis.__newAgentAttachTest;
    export class ChatImagePayload {
      constructor(mime, data) { this.mime = mime; this.data = data; }
    }
    export const ChatAttachments = {
      async forwardImage() { return m.encodedPhoto; }
    };
  `],
  ['./HubRepository', 'export const segment = (v) => encodeURIComponent(String(v));'],
  ['../design/Strings', 'export const tr = (k) => k;']
]);

registerHooks({
  resolve(specifier, context, next) {
    if (stubs.has(specifier)) {
      return { url: 'naa-stub:' + specifier, shortCircuit: true };
    }
    if (context.parentURL?.includes('/entry/src/main/ets/') && specifier.startsWith('.')) {
      for (const ext of ['.ts', '.ets']) {
        const candidate = new URL(specifier + ext, context.parentURL);
        if (existsSync(candidate)) return { url: candidate.href, shortCircuit: true };
      }
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url.startsWith('naa-stub:')) {
      return { format: 'module', shortCircuit: true, source: stubs.get(url.slice('naa-stub:'.length)) };
    }
    if (url.endsWith('.ets') || url.endsWith('.ts')) {
      const raw = readFileSync(new URL(url), 'utf8')
        .replace(/@ObservedV2\s*/g, '')
        .replace(/@Trace\s+/g, '');
      return { format: 'module', shortCircuit: true, source: stripTypeScriptTypes(raw, { mode: 'transform' }) };
    }
    return next(url, context);
  }
});

const { NewAgentAttachments } = await import('../entry/src/main/ets/models/NewAgentAttachments.ets');

function deferred() {
  let resolve;
  let reject;
  const promise = new Promise((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

function makeOwner(uploadImpl) {
  let generation = 1;
  let scope = 'hub-1:mgr-1';
  let connected = true;
  return {
    get generation() { return generation; },
    setGeneration(next) { generation = next; },
    setScope(next) { scope = next; },
    setConnected(next) { connected = next; },
    scope: () => scope,
    connectionGeneration: () => generation,
    owns: (g, s) => connected && g === generation && s === scope,
    imageLimits: () => ({ requestBytes: 4 * 1024 * 1024 }),
    repo: () => ({
      upload: uploadImpl,
      send: async () => ({})
    })
  };
}

function resetMocks() {
  mockState.uuidSeq = 0;
  mockState.photoUris = [];
  mockState.fileUris = [];
  mockState.fileBytesByUri.clear();
}

test('Hub reconnect during in-flight upload transitions staged file to failed instead of deadlocking uploading=true', async () => {
  resetMocks();
  const uri = 'file://docs/report.pdf';
  mockState.fileUris = [uri];
  mockState.fileBytesByUri.set(uri, new Uint8Array([1, 2, 3, 4]).buffer);

  const started = deferred();
  const uploadGate = deferred();
  const owner = makeOwner(async (_path, _bytes, _admit) => {
    started.resolve();
    return await uploadGate.promise;
  });

  const attachments = new NewAgentAttachments();
  const pickPromise = attachments.pickFiles(owner, 'm-1', 'key-1', 'MacBook');
  await started.promise;

  assert.equal(attachments.uploading, true);
  assert.equal(attachments.files.length, 1);
  assert.equal(attachments.files[0].status, 'uploading');

  // Hub WebSocket reconnects while the upload is in flight (generation increments 1 -> 2).
  owner.setGeneration(2);
  uploadGate.resolve({ path: '/tmp/report.pdf' });
  await pickPromise;

  assert.equal(attachments.uploadingCount, 0);
  assert.equal(attachments.uploading, false, 'uploading must not remain deadlocked after reconnect');
  assert.equal(attachments.files[0].status, 'failed', 'orphaned upload after reconnect must transition to failed');
  assert.equal(attachments.errorKey, 'chat_attachment_upload_failed');
});

test('removing a file while uploading immediately releases uploadingCount and fences late errors', async () => {
  resetMocks();
  const uri = 'file://docs/notes.txt';
  mockState.fileUris = [uri];
  mockState.fileBytesByUri.set(uri, new Uint8Array([9, 8, 7]).buffer);

  const started = deferred();
  const uploadGate = deferred();
  let capturedAdmit = null;
  const owner = makeOwner(async (_path, _bytes, admit) => {
    capturedAdmit = admit;
    started.resolve();
    return await uploadGate.promise;
  });

  const attachments = new NewAgentAttachments();
  const pickPromise = attachments.pickFiles(owner, 'm-1', 'key-1', 'MacBook');
  await started.promise;

  assert.equal(attachments.uploadingCount, 1);
  const id = attachments.files[0].id;

  // User taps remove while upload is still in flight.
  attachments.removeFile(id);
  assert.equal(attachments.files.length, 0);
  assert.equal(attachments.uploadingCount, 0, 'removing an uploading file must immediately drop uploadingCount');
  assert.equal(attachments.uploading, false, 'removing an uploading file must immediately clear uploading');
  assert.equal(attachments.hasItems, false, 'removing the only uploading file must clear hasItems');
  assert.equal(capturedAdmit(), false, 'admit() must become false after the uploading file is removed');

  // Late failure from the removed upload must not resurface an error banner.
  uploadGate.reject(new Error('network_lost'));
  await pickPromise;
  assert.equal(attachments.errorKey, '', 'late error from removed upload must not set errorKey');
  assert.equal(attachments.uploadingCount, 0);
});

test('picking files for a different machine without prior syncMachine does not self-invalidate epoch or deadlock', async () => {
  resetMocks();
  const uriA = 'file://docs/a.txt';
  const uriB = 'file://docs/b.txt';
  mockState.fileBytesByUri.set(uriA, new Uint8Array([1, 2]).buffer);
  mockState.fileBytesByUri.set(uriB, new Uint8Array([3, 4]).buffer);

  const owner = makeOwner(async (path, _bytes, admit) => {
    assert.equal(admit(), true, 'upload must remain admitted for target machine');
    return { path: '/remote/' + path.split('name=')[1] };
  });

  const attachments = new NewAgentAttachments();
  mockState.fileUris = [uriA];
  await attachments.pickFiles(owner, 'm-a', 'key-a', 'Machine A');
  assert.equal(attachments.readyFilePaths.length, 1);

  // Picker invoked directly with a new machine key (caller has not called syncMachine separately).
  mockState.fileUris = [uriB];
  await attachments.pickFiles(owner, 'm-b', 'key-b', 'Machine B');

  assert.equal(attachments.uploading, false, 'upload for machine B must not deadlock');
  assert.equal(attachments.uploadingCount, 0);
  assert.deepEqual(attachments.readyFilePaths, ['/remote/b.txt']);
});

test('fileNameFromUri tolerates unencoded literal percent signs in filenames without throwing URIError', async () => {
  resetMocks();
  const uri = 'file://docs/100%_Q4_report.pdf';
  mockState.fileUris = [uri];
  mockState.fileBytesByUri.set(uri, new Uint8Array([5, 6, 7]).buffer);

  let uploadedUrl = '';
  const owner = makeOwner(async (path) => {
    uploadedUrl = path;
    return { path: '/remote/100%_Q4_report.pdf' };
  });

  const attachments = new NewAgentAttachments();
  await attachments.pickFiles(owner, 'm-1', 'key-1', 'MacBook');

  assert.equal(attachments.errorKey, '');
  assert.equal(attachments.files.length, 1);
  assert.equal(attachments.files[0].name, '100%_Q4_report.pdf');
  assert.equal(attachments.files[0].status, 'ready');
  assert.ok(uploadedUrl.includes(encodeURIComponent('100%_Q4_report.pdf')));
});

test('bounded deterministic seeded interleaving of concurrent uploads, removals, machine switches, reconnects, and cancels preserves state invariants', async () => {
  function lcg(seed) {
    let s = seed >>> 0;
    return () => {
      s = (Math.imul(1664525, s) + 1013904223) >>> 0;
      return s / 0x100000000;
    };
  }

  for (let seed = 1; seed <= 25; seed++) {
    resetMocks();
    const rand = lcg(seed);
    const pendingUploads = [];
    let fileCounter = 0;

    const owner = makeOwner(async (path, _bytes, admit) => {
      const gate = deferred();
      pendingUploads.push({ path, admit, gate });
      return await gate.promise;
    });

    const attachments = new NewAgentAttachments();
    let activeMachine = 'm-1';
    const flights = [];

    const checkInvariants = () => {
      const liveUploadingEntries = attachments.files.filter((f) => f.status === 'uploading').length;
      assert.equal(
        attachments.uploadingCount,
        liveUploadingEntries,
        `seed=${seed}: uploadingCount (${attachments.uploadingCount}) must equal live uploading entries (${liveUploadingEntries})`
      );
      assert.equal(
        attachments.uploading,
        liveUploadingEntries > 0,
        `seed=${seed}: uploading getter must match live uploading entries`
      );
      if (attachments.photos.length === 0 && attachments.files.length === 0) {
        assert.equal(attachments.hasItems, false, `seed=${seed}: empty attachments must have hasItems=false`);
      }
    };

    for (let step = 0; step < 30; step++) {
      const op = Math.floor(rand() * 7);
      if (op === 0 || op === 1) {
        // Start a file pick + upload on activeMachine.
        const uri = `file://docs/f${++fileCounter}_${seed % 2 === 0 ? '50%' : 'ok'}.bin`;
        mockState.fileUris = [uri];
        mockState.fileBytesByUri.set(uri, new Uint8Array([1, 2, 3]).buffer);
        flights.push(attachments.pickFiles(owner, activeMachine, 'key-' + activeMachine, activeMachine));
        for (let t = 0; t < 8; t++) await Promise.resolve();
      } else if (op === 2 && pendingUploads.length > 0) {
        // Settle a random pending upload (resolve or reject).
        const idx = Math.floor(rand() * pendingUploads.length);
        const [item] = pendingUploads.splice(idx, 1);
        if (rand() < 0.6) item.gate.resolve({ path: '/remote/' + item.path.split('name=')[1] });
        else item.gate.reject(new Error('upload_failed'));
        for (let t = 0; t < 4; t++) await Promise.resolve();
      } else if (op === 3 && attachments.files.length > 0) {
        // Remove a random staged file (ready, uploading, or failed).
        const idx = Math.floor(rand() * attachments.files.length);
        attachments.removeFile(attachments.files[idx].id);
      } else if (op === 4) {
        // Switch machine.
        activeMachine = activeMachine === 'm-1' ? 'm-2' : 'm-1';
        attachments.syncMachine('key-' + activeMachine, activeMachine);
      } else if (op === 5) {
        // Simulate Hub reconnect (generation bump).
        owner.setGeneration(owner.generation + 1);
      } else if (op === 6) {
        // Cancel uploads or full reset.
        if (rand() < 0.5) attachments.cancelUploads();
        else attachments.reset();
      }
      checkInvariants();
    }

    // Drain all remaining pending uploads across microtask turns until every flight settles.
    let allSettled = false;
    const done = Promise.all(flights).then(() => { allSettled = true; });
    while (!allSettled) {
      while (pendingUploads.length > 0) {
        const item = pendingUploads.shift();
        if (rand() < 0.5) item.gate.resolve({ path: '/remote/final.bin' });
        else item.gate.reject(new Error('aborted'));
      }
      await new Promise((r) => setImmediate(r));
    }
    await done;
    checkInvariants();
    assert.equal(attachments.uploadingCount, 0, `seed=${seed}: all settled flights must leave uploadingCount=0`);
    assert.equal(attachments.uploading, false, `seed=${seed}: all settled flights must leave uploading=false`);
  }
});
