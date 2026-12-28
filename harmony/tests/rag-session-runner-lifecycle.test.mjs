import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import test from 'node:test';
import { resolveArkTSImport } from './support/arkts-import.mjs';

const stubs = new Map([
  ['@kit.AbilityKit', 'export const common = {};'],
  ['@kit.ArkData', 'export const relationalStore = { SecurityLevel: { S3: 3 } };'],
  ['@kit.BasicServicesKit', 'export {};'],
  ['@kit.DataAugmentationKit', `
    export const rag = {
      ChatLLM: class ChatLLM {},
      LLMRequestStatus: { LLM_SUCCESS: 0, LLM_REQUEST_ERROR: 1 },
      StreamType: { ANSWER: 1 },
      createRagSession: async () => { throw new Error('unexpected default createRagSession'); }
    };
    export const retrieval = {
      ChannelType: { INVERTED_INDEX_DATABASE: 0 },
      Operator: { OP_EQ: 0 }
    };
  `],
  ['./IndexedArchiveStore', 'export const ARCHIVE_DB_NAME = "archive.db";']
]);

registerHooks({
  resolve(specifier, context, next) {
    if (stubs.has(specifier)) {
      return { url: 'rag-runner-stub:' + specifier, shortCircuit: true };
    }
    if (specifier.startsWith('.') && context.parentURL?.includes('/entry/src/main/ets/')) {
      return resolveArkTSImport(specifier, context.parentURL);
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url.startsWith('rag-runner-stub:')) {
      return { format: 'module', source: stubs.get(url.slice('rag-runner-stub:'.length)), shortCircuit: true };
    }
    if (url.endsWith('.ets') || url.endsWith('.ts')) {
      const cleaned = readFileSync(new URL(url), 'utf8')
        .replace(/@ObservedV2\s*/g, '')
        .replace(/@Trace\s+/g, '');
      return { format: 'module', source: stripTypeScriptTypes(cleaned, { mode: 'transform' }), shortCircuit: true };
    }
    return next(url, context);
  }
});

const { runRagKitSession } = await import('../entry/src/main/ets/platform/RagSessionRunner.ets');

test('createRagSession timeout closes a late-resolving native RagSession', async (t) => {
  t.mock.timers.enable({ apis: ['setTimeout'] });
  const createDeferred = Promise.withResolvers();
  let closeCalls = 0;

  const runPromise = runRagKitSession({
    context: {},
    question: 'What changed today?',
    scope: 'hub-1/mgr-1',
    timeoutMs: 500,
    chatRunner: async () => 'unused',
    adapter: {
      createRagSession: () => createDeferred.promise
    }
  });

  t.mock.timers.tick(500);
  await assert.rejects(runPromise, /rag_create_timeout/);

  // Native DataAugmentationKit finishes initializing after timeout elapsed.
  createDeferred.resolve({
    async streamRun() {},
    async close() { closeCalls++; }
  });
  await Promise.resolve();
  await Promise.resolve();

  assert.equal(closeCalls, 1, 'late-resolving native RagSession must be closed after rag_create_timeout');
});

test('streamRun timeout disposes LocalModelRagBridge so late chatRunner completion does not call closed session callback', async (t) => {
  t.mock.timers.enable({ apis: ['setTimeout'] });
  const chatDeferred = Promise.withResolvers();
  let closeCalls = 0;
  let callbackCalls = 0;
  let streamChatPromise = null;

  const runPromise = runRagKitSession({
    context: {},
    question: 'Summarize notes',
    scope: 'hub-1/mgr-1',
    timeoutMs: 500,
    chatRunner: () => chatDeferred.promise,
    adapter: {
      createRagSession: async (_ctx, config) => ({
        async streamRun(_question, _opt, _cb) {
          streamChatPromise = config.llm.streamChat('rag prompt', () => {
            callbackCalls++;
          });
        },
        async close() { closeCalls++; }
      })
    }
  });

  // Let createRagSession and streamRun start before advancing timeout.
  await Promise.resolve();
  await Promise.resolve();
  t.mock.timers.tick(500);
  await assert.rejects(runPromise, /rag_stream_timeout/);
  assert.equal(closeCalls, 1, 'session must be closed on stream timeout');

  // Local chat model finishes after RagSession was already closed.
  chatDeferred.resolve('late generated answer');
  const result = await streamChatPromise;

  assert.equal(callbackCalls, 0, 'disposed bridge must not invoke native LLM callback after session.close()');
  assert.equal(result.status, 1, 'disposed bridge must return LLM_REQUEST_ERROR');
});

test('runRagKitSession streams answer chunks and closes session on success', async () => {
  let closeCalls = 0;
  const answer = await runRagKitSession({
    context: {},
    question: 'Project status',
    scope: 'hub-1/mgr-1',
    timeoutMs: 500,
    chatRunner: async (prompt) => `Answer for ${prompt}`,
    adapter: {
      createRagSession: async (_ctx, config) => ({
        async streamRun(question, _opt, onStream) {
          let emitted = '';
          const req = await config.llm.streamChat(question, (chunk) => {
            emitted += chunk.chunk;
          });
          assert.equal(req.status, 0);
          onStream(null, { type: 1, answer: { chunk: emitted }, isFinished: true });
        },
        async close() { closeCalls++; }
      })
    }
  });

  assert.equal(answer, 'Answer for Project status');
  assert.equal(closeCalls, 1);
});
