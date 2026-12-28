import assert from 'node:assert/strict';
import { registerHooks } from 'node:module';
import test from 'node:test';
import './support/client-model-host.mjs';
import { resolveArkTSImport } from './support/arkts-import.mjs';
import { stopClientTimers } from './support/test-resources.mjs';
import { messageAttachmentImages } from '../entry/src/main/ets/core/MessageImageGallery.ts';

const { ClientModel } = await import('../entry/src/main/ets/models/ClientModel.ets');
const { ResourceRow, HubProfile } = await import('../entry/src/main/ets/models/Wire.ets');
const { ChatDraftStore } = await import('../entry/src/main/ets/models/ChatDraftStore.ets');

// Use the production transcript projection, original-image routes and recipient draft store.
// The kit boundary packs deterministic bytes instead of invoking a device image decoder.
registerHooks({
  resolve(specifier, context, next) {
    if (context.parentURL?.endsWith('/PhoneChatForward.ets')) {
      if (specifier === '@kit.ArkTS' || specifier === './ChatAttachments' || specifier === '../design/Strings') {
        return { url: 'inline-photo:boundary', shortCircuit: true };
      }
      if (specifier.startsWith('.')) return resolveArkTSImport(specifier, context.parentURL);
    }
    if (/\/(MessageImage|SessionSpace)\.ets$/.test(context.parentURL) && specifier.startsWith('.')) {
      return resolveArkTSImport(specifier, context.parentURL);
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url === 'inline-photo:boundary') return {
      format: 'module', shortCircuit: true,
      source: 'export const util = {generateRandomUUID: () => crypto.randomUUID()}, tr = key => key; ' +
        'export class ChatAttachments { static async forwardImage(bytes) {' +
        'return {mime:"image/png",data:Buffer.from(bytes).toString("base64")}; } }'
    };
    return next(url, context);
  }
});
const { PhoneChatForward } = await import('../entry/src/main/ets/models/PhoneChatForward.ets');

const text = (id, value, seq = 1) => ({ id, seq, role: 'user', kind: 'text', text: value });
const image = (id, seq = 1) => ({ id, seq, role: 'user', kind: 'image', image: { media_type: 'image/png' } });
const attached = (...paths) => 'Please review\n<attached_images>\n' + paths.join('\n') + '\n</attached_images>';
const itemRoute = index => '/api/v1/sessions/device/chat/items/entry%23' + index + '/image';
const pathRoute = '/api/v1/machines/device/file/download?path=%2Fphotos%2Fone.png&cwd=~';

function fixture(t, items) {
  const model = new ClientModel();
  t.after(() => stopClientTimers(model));
  model.profile = new HubProfile('workspace');
  model.profile.manager = 'work';
  const session = id => ResourceRow.from({
    id, session_id: id, machine_id: 'device', title: id, manager: 'work',
    agent: 'claude', capabilities: { send: true }
  }, 'session').copy('workspace');
  const target = session('destination');
  model.selected = session('chat');
  model.sessions = [model.selected, target];
  model.machines = [ResourceRow.from({ id: 'device', online: true, title: 'Device' }, 'machine')];
  model.connected = true;
  const paths = [];
  const transport = {
    async requestBytes(path) {
      paths.push(path);
      if (this.fail === path) throw new Error('unavailable');
      const bytes = new TextEncoder().encode(path);
      return { data: bytes.buffer, contentType: 'image/png' };
    }
  };
  model.repository = { transport };
  model.publishTranscript(items, false, true);
  const state = new PhoneChatForward();
  const first = model.messages.find(entry => entry.role === 'user' && entry.text);
  assert.ok(first);
  state.startForward(model, first);
  assert.equal(state.isChoosing(model), true);
  assert.equal(model.canForwardTo(target), true);
  const store = new ChatDraftStore(model.local), key = model.target(target);
  const read = () => store.read(key);
  async function restored() {
    const draft = await read();
    const files = await new ChatDraftStore(model.local).forwardedImages(key, draft.context, 4, () => true);
    return files.map(file => Buffer.from(file.data, 'base64').toString());
  }
  return { model, state, target, paths, transport, read, restored, first };
}

test('R23 separate user image blocks survive forwarding and belong to the text reference', async t => {
  const { model, state, target, paths, first, restored, read } = fixture(t,
    [image('entry#0'), text('entry#1', 'Please review'), image('entry#2')]);
  assert.deepEqual(messageAttachmentImages(first, model.target()).map(item => item.itemId), ['entry#0', 'entry#2']);
  assert.equal(await state.choose(model, target), true);
  assert.deepEqual(paths, [itemRoute(0), itemRoute(2)]);
  const refs = JSON.parse((await read()).context).contexts;
  assert.deepEqual(refs.map(ref => [ref.msg, ref.text, ref.local_images.length]), [['entry#1', 'Please review', 2]]);
  assert.deepEqual(await restored(), paths);
});

test('R23 mixed file and inline image failures preserve the draft and retry as a single complete transfer', async t => {
  const { model, state, target, paths, transport, restored, read } = fixture(t,
    [text('entry#0', attached('/photos/one.png')), image('entry#1'), image('entry#2')]);
  await new ChatDraftStore(model.local).save(model.target(target), { text: 'Already typed', revision: 'before', context: '' });
  const previous = await read();
  transport.fail = itemRoute(2);
  assert.equal(await state.choose(model, target), false);
  assert.equal(state.error, 'chat_attachment_file_read_failed');
  assert.equal(state.isChoosing(model), true);
  assert.deepEqual(await read(), previous);
  assert.deepEqual(await model.local.keys('draftmedia:'), []);
  const expected = [pathRoute, itemRoute(1), itemRoute(2)];
  assert.deepEqual(paths, expected);
  transport.fail = '';
  assert.equal(await state.choose(model, target), true);
  assert.deepEqual(paths, [...expected, ...expected]);
  assert.deepEqual(await restored(), expected);
  assert.equal((await read()).text, 'Already typed');
  assert.equal(JSON.parse((await read()).context).contexts.length, 1);
});

test('R23 the shared transfer limit is checked across all selected rows before downloading any photos', async t => {
  const { model, state, target, paths, read, first } = fixture(t, [
    text('entry#0', attached('/photos/one.png')), image('entry#1'), image('entry#2'),
    text('other#0', 'And these', 2), image('other#1', 2), image('other#2', 2)
  ]);
  const second = model.messages.find(message => message.itemId === 'other#0');
  assert.deepEqual(second.imageIds, ['other#1', 'other#2']);
  state.startPicking(model, first);
  state.toggle(model, second);
  state.forwardPicks(model);
  assert.equal(await state.choose(model, target), false);
  assert.equal(state.error, 'chat_attachment_limit_reached');
  assert.deepEqual(paths, []);
  assert.equal((await read()).context, '');
  assert.equal(state.isChoosing(model), true);
});

test('R23 a new Agent receives each selected image under the matching text item, in transcript order', async t => {
  const { model, state, first } = fixture(t, [
    text('entry#0', attached('/photos/one.png')), image('entry#1'),
    image('other#0', 2), text('other#1', 'Second question', 2), image('other#2', 2)
  ]);
  state.startPicking(model, model.messages.find(message => message.itemId === 'other#1'));
  state.toggle(model, first);
  state.forwardPicks(model);
  assert.equal(await state.chooseNewAgent(model), true);
  const draft = state.newFor(model);
  assert.deepEqual(draft.refs.map(ref => ref.msg), ['entry#0', 'other#1']);
  assert.deepEqual(draft.images.map(photo => photo.item), ['entry#0', 'entry#0', 'other#1', 'other#1']);
  assert.equal(new Set(draft.images.map(photo => photo.id)).size, 4);
  assert.equal(state.newAllows(model, {agent: 'codex'}), false);
  state.removeNewPhotos(model);
  assert.equal(state.newFor(model).images.length, 0);
  assert.equal(state.newAllows(model, {agent: 'codex'}), true);
});

test('R23 text copy skips photos but exporting a clipped body restores file and sibling item routes exactly once', async t => {
  const { model, state, paths } = fixture(t,
    [{ ...text('entry#0', 'Please review'), full_size: 120 }, image('entry#1')]);
  model.repository.call = async route => {
    assert.equal(route, '/api/v1/sessions/device/chat/items/entry%230/full');
    return text('entry#0', attached('/photos/one.png'));
  };
  const copied = await state.complete(model, false, () => true, true);
  assert.deepEqual(copied.images, []);
  assert.deepEqual(paths, []);
  const exported = await state.complete(model, true, () => true, true);
  assert.deepEqual(paths, [pathRoute, itemRoute(1)]);
  assert.deepEqual(exported.images.map(photo => photo.item), ['entry#0', 'entry#0']);
});

test('R23 cancelling a slow inline read stops the remaining images and never writes a recipient draft', async t => {
  const { model, state, target, paths, transport, read } = fixture(t,
    [text('entry#0', 'Review'), image('entry#1'), image('entry#2')]);
  const entered = Promise.withResolvers(), resume = Promise.withResolvers();
  const request = transport.requestBytes.bind(transport);
  transport.requestBytes = async route => {
    entered.resolve('loading');
    await resume.promise;
    return request(route);
  };
  const pending = state.choose(model, target);
  const first = await Promise.race([entered.promise, pending.then(() => 'delivered')]);
  state.cancelPicker();
  resume.resolve();
  assert.equal(first, 'loading');
  assert.equal(await pending, false);
  assert.deepEqual(paths, [itemRoute(1)]);
  assert.equal((await read()).context, '');
});

test('R23 auto-included questions transfer their own photos, never an assistant or tool image', async t => {
  const { model, state, target, restored, read } = fixture(t, [
    text('entry#0', 'Check the picture'), image('entry#1'),
    { ...image('entry#2', 1), tool_use_id: 'terminal-snapshot' },
    { id: 'reply', seq: 2, role: 'assistant', kind: 'text', text: 'Looks good' },
    { ...image('reply#1', 2), role: 'assistant' }
  ]);
  const reply = model.messages.find(message => message.itemId === 'reply');
  assert.ok(reply);
  state.startPicking(model, reply);
  assert.equal(state.offersQuestions(model), true);
  state.forwardPicks(model);
  assert.equal(await state.choose(model, target), true);
  assert.deepEqual(await restored(), [itemRoute(1)]);
  const refs = JSON.parse((await read()).context).contexts;
  assert.deepEqual(refs.map(ref => [ref.msg, ref.local_images?.length ?? 0]), [['entry#0', 1], ['reply', 0]]);
});
