import './support/hub-http-host.mjs';
import test from 'node:test';
import assert from 'node:assert/strict';

const {HealthWorkspace} = await import('../entry/src/main/ets/models/HealthWorkspace.ets');
const {MutationStore} = await import('../entry/src/main/ets/models/MutationStore.ets');
const {HttpFailure} = await import('../entry/src/main/ets/platform/HubTransport.ets');
const draftKey = 'health-workspace';
const createPath = '/api/v1/assistant/conversations';
const ack = (id = 'created') => ({session:{id, session_id:id, space:'health', machine_id:'machine'}});
const failure = (status, message, details = {}) => Object.assign(Error(message),{status,...details});

async function fixture(t) {
  const env = {manager:'A', writes:[], before:null, after:null, onRead:null, onCAS:null, accounts:new Map(), operations:[]};
  function client(manager) {
    const state = {generation:1, scope:'group/'+manager, epoch:0, store:new Map()};
    const repository = {
      async call(path, method='GET', body={}, operation='', admit) {
        if (method === 'GET') {
          if (path === '/api/v1/managers') return {default:env.manager,managers:['A','B'].map(id=>({id,online:true}))};
          if (path === '/api/v1/machines') return {machines:[{id:'machine',online:true,manager,trust:'personal'}]};
          if (path === '/api/v1/assistant?space=health') return {machine_id:'machine',conversations:[{id:'existing',space:'health'}]};
          if (path.includes('/memory?')) return {files:[{name:'entry.md',content:'saved'}]};
          return {reports:[{name:'a.pdf',path:'/health/reports/a.pdf'}]};
        }
        const call = {manager,path,method,body,operation};
        if (env.before) await env.before(call);
        if (admit && !admit()) throw failure(0,'request_updated',{resultUnknown:false});
        env.writes.push(call);
        if (env.after) {
          const result = await env.after(call);
          if (result !== undefined) return result;
        }
        return path === createPath ? ack() : {ok:true,archived:true};
      }
    };
    const model = {
      connected:true, demo:false, features:[], profile:{manager,id:'group'},
      connectionGeneration:()=>state.generation, scope:()=>state.scope,
      owns:(g,scope)=>g===state.generation && scope===state.scope,
      repo:()=>repository, operationBlocked:()=>false,
      async viewFor(row) { return env.accounts.get(row.manager).model; },
      viewRevision:()=>state.epoch,
      async loadView(key) {
        const saved = state.store.get(key) || '';
        if (env.onRead) await env.onRead(manager,key,saved);
        return saved;
      },
      captureView(key) {
        const epoch = state.epoch, scope = state.scope;
        const valid = () => state.epoch===epoch && state.scope===scope;
        return {epoch,storageOwner:state.store,storageKey:scope+':'+key,valid,read:()=>model.loadView(key),
          async compareAndWrite(previous,next) {
            if (env.onCAS) await env.onCAS(manager,key,next);
            if (!valid() || previous !== (state.store.get(key) || '')) throw Error('request_updated');
            state.store.set(key,next);
          }};
      }
    };
    env.accounts.set(manager,{state,model});
    return model;
  }
  env.root=client('root'); client('A'); client('B');
  env.state = manager=>env.accounts.get(manager).state;
  env.record = (manager='A')=>JSON.parse(env.state(manager).store.get(draftKey) || '{}');
  env.open = async (workspace=new HealthWorkspace()) => {
    t.after(()=>workspace.hide());
    await workspace.open(env.root);
    return workspace;
  };
  env.page=await env.open();
  env.switchTo = async (manager) => { env.manager=manager; await env.page.refresh(); };
  env.hold = async (start, owner='A', when='after') => {
    const old=env[when], entered=Promise.withResolvers(), release=Promise.withResolvers();
    t.after(()=>release.resolve(ack()));
    env[when] = call => {
      if (call.manager !== owner) return old?.(call);
      env[when]=old;
      entered.resolve();
      return release.promise;
    };
    const run = start();
    await Promise.race([entered.promise,run.then(()=>{ throw Error('expected the production request to reach its boundary'); })]);
    return {run,release};
  };
  env.send = async (value='first',owner='A') => {
    env.page.setDraft(value);
    return env.hold(()=>env.page.startConversation(),owner);
  };
  return env;
}

test('R11 a successful POST after hide consumes only its admitted draft and unblocks a new page', async t => {
  const f=await fixture(t), op=await f.send();
  f.page.hide();
  op.release.resolve(ack());
  assert.equal(await op.run,undefined,'retired UI must never navigate');
  const next=await f.open();
  assert.deepEqual([f.record().write_state,f.record().draft,next.draft,next.canStartConversation()],['','','',true]);
  next.setDraft('next');
  assert.ok(await next.startConversation());
  assert.deepEqual(f.writes.map(c=>c.body.prompt),['first','next']);
});

for (const rebuild of [false,true]) {
  test('R11 a live ' + (rebuild ? 'replacement page' : 'reopened workspace') + ' observes the delayed ACK without losing new input',async t=>{
    const f=await fixture(t), op=await f.send();
    f.page.hide();
    const live=await f.open(rebuild ? undefined : f.page);
    assert.equal(live.canStartConversation(),false);
    live.setDraft('next');
    await live.draftWrite;
    op.release.resolve(ack());
    assert.equal(await op.run,undefined);
    assert.deepEqual([live.draft,f.record().draft,f.record().write_state,live.canStartConversation()],['next','next','',true]);
    assert.ok(await live.startConversation());
    assert.deepEqual(f.writes.map(c=>c.body.prompt),['first','next']);
  });
}

test('R11 a reopened unchanged composer clears when its pending operation completes',async t=>{
  const f=await fixture(t), op=await f.send();
  f.page.hide();
  const live=await f.open();
  op.release.resolve(ack());
  await op.run;
  assert.deepEqual([live.draft,live.canStartConversation(),live.busy],['',true,false]);
  await live.startConversation();
  assert.equal(f.writes.length,1);
});

test('R11 successor with the same text has its own revision and survives a hidden ACK',async t=>{
  const f=await fixture(t), op=await f.send();
  f.page.setDraft('changed'); f.page.setDraft('first');
  await f.page.draftWrite;
  const revision=f.record().draft_revision;
  f.page.hide(); op.release.resolve(ack()); await op.run;
  const live=await f.open();
  assert.deepEqual([live.draft,live.canStartConversation(),f.record().draft_revision],['first',true,revision]);
});

test('R11 suggestion success while hidden releases the receipt without consuming unrelated text',async t=>{
  const f=await fixture(t);
  f.page.setDraft('private note');
  const op=await f.hold(()=>f.page.startConversation('suggestion'));
  f.page.hide(); op.release.resolve(ack()); await op.run;
  const live=await f.open();
  assert.deepEqual([live.draft,live.canStartConversation()],['private note',true]);
  assert.deepEqual(f.writes.map(c=>c.body.prompt),['suggestion']);
});

test('R11 manager change releases the foreground slot immediately and settles the original store only',async t=>{
  const f=await fixture(t), op=await f.send();
  await f.switchTo('B');
  assert.equal(f.page.busy,false,'B cannot inherit a pending A write');
  const second=await f.send('second','B');
  const blockedB=f.record('B');
  op.release.resolve(ack('A-reply'));
  assert.equal(await op.run,undefined);
  assert.equal(f.page.busy,true,'A finally cannot release the current B send');
  assert.deepEqual(f.record('B'),blockedB);
  assert.deepEqual([f.record('A').write_state,f.record('A').draft],['','']);
  second.release.resolve(ack('B-reply'));
  assert.equal((await second.run).manager,'B');
  assert.deepEqual(f.writes.map(c=>[c.manager,c.body.prompt]),[['A','first'],['B','second']]);
});

test('R11 A to B to A must not restore the old send route or let it release another task',async t=>{
  const f=await fixture(t), op=await f.send();
  await f.switchTo('B');
  await f.switchTo('A');
  assert.equal(f.page.busy,false);
  assert.equal(f.page.canStartConversation(),false);
  const archive=await f.hold(()=>f.page.archive(f.page.conversations[0]));
  op.release.resolve(ack());
  assert.equal(await op.run,undefined);
  assert.equal(f.page.busy,true);
  archive.release.resolve({ok:true,archived:true});
  await archive.run;
  assert.equal(f.page.busy,false);
  assert.equal(f.page.canStartConversation(),true);
});

test('R11 retirement before journal dispatch releases an unsent reservation and keeps the draft',async t=>{
  const f=await fixture(t);
  f.page.setDraft('not sent');
  const op=await f.hold(()=>f.page.startConversation(),'A','before');
  f.page.hide();
  op.release.resolve();
  await op.run;
  const live=await f.open();
  assert.equal(f.writes.length,0);
  assert.deepEqual([live.draft,live.canStartConversation()],['not sent',true]);
});

test('R11 detached explicit refusal preserves the draft as retryable',async t=>{
  const f=await fixture(t),op=await f.send();
  f.page.hide(); op.release.reject(failure(403,'permission_denied',{resultUnknown:false})); await op.run;
  const live=await f.open();
  assert.deepEqual([live.draft,live.canStartConversation()],['first',true]);
});

for(const outcome of ['unknown','pending','malformed','offline','wrong owner','wrong machine','wrong space']) {
  test('R11 '+outcome+' may not clear the reserved operation or permit a duplicate',async t=>{
    const f=await fixture(t),op=await f.send();
    if(outcome==='unknown'||outcome==='pending') op.release.reject(failure(0,'result_unknown',{resultUnknown:true,resultPending:outcome==='pending'}));
    else if(outcome==='offline') op.release.reject(Error('network interrupted'));
    else if(outcome==='malformed') op.release.resolve({state:'done'});
    else {
      const body=ack();
      if(outcome==='wrong owner') body.session.manager='B';
      if(outcome==='wrong machine') body.session.machine_id='other';
      if(outcome==='wrong space') body.session.space='main';
      op.release.resolve(body);
    }
    assert.equal(await op.run,undefined);
    const live=await f.open();
    assert.equal(live.canStartConversation(),false);
    assert.equal(live.draft,'first');
    await live.startConversation();
    assert.equal(f.writes.length,1);
  });
}

test('R11 manager switch followed by A refusal cannot strand B or replace its draft',async t=>{
  const f=await fixture(t),op=await f.send();
  await f.switchTo('B');
  f.page.setDraft('private B');
  await f.page.draftWrite;
  op.release.reject(failure(403,'permission_denied',{resultUnknown:false}));
  await op.run;
  assert.deepEqual([f.page.busy,f.page.draft,f.page.canStartConversation(),f.record('A').draft,f.record('A').write_state],
    [false,'private B',true,'first','']);
});

test('R11 a different operation with identical draft bytes and revision is not consumed by an older ACK',async t=>{
  const f=await fixture(t),op=await f.send();
  const replacement={...f.record(),write_operation:'successor-op',write_state:'pending'};
  f.state('A').store.set(draftKey,JSON.stringify(replacement));
  op.release.resolve(ack());
  await op.run;
  assert.deepEqual(f.record(),replacement);
  assert.equal(f.page.canStartConversation(),false);
});

test('R11 reservation stores the exact request id and an edit preserves it until terminal settlement',async t=>{
  const f=await fixture(t),op=await f.send();
  assert.ok(f.writes[0].operation);
  assert.equal(f.record().write_operation,f.writes[0].operation);
  f.page.setDraft('next');
  await f.page.draftWrite;
  assert.equal(f.record().write_operation,f.writes[0].operation);
  op.release.resolve(ack()); await op.run;
  assert.ok(!f.record().write_operation);
  assert.equal(f.record().draft,'next');
});

test('R11 a retired lease or connection cannot settle a replacement storage epoch',async t=>{
  for(const key of ['generation','epoch']) {
    const f=await fixture(t),op=await f.send();
    f.state('A')[key]++;
    const pending=f.record();
    op.release.resolve(ack());
    assert.equal(await op.run,undefined);
    assert.deepEqual(f.record(),pending);
    const live=await f.open();
    assert.equal(live.canStartConversation(),false);
    await live.startConversation();
    assert.equal(f.writes.length,1);
  }
});

test('R11 a delayed history read cannot route a successful send after teardown',async t=>{
  const f=await fixture(t), client=f.accounts.get('A').model, repo=client.repo(), call=repo.call.bind(repo);
  const reading=Promise.withResolvers(), release=Promise.withResolvers();
  t.after(()=>release.resolve());
  repo.call=async (...args)=>{
    if (args[0]==='/api/v1/assistant?space=health') { reading.resolve(); await release.promise; }
    return call(...args);
  };
  f.page.setDraft('first');
  const run=f.page.startConversation();
  await Promise.race([reading.promise,run.then(()=>{throw Error('missing post-send history refresh');})]);
  f.page.hide();release.resolve();
  assert.equal(await run,undefined);
  assert.equal(f.record().write_state,'');
});

test('R11 a late storage failure after ACK may not expose the same draft for another POST',async t=>{
  const f=await fixture(t),op=await f.send();
  f.onCAS=(_manager,key)=>{ if(key===draftKey) throw Error('storage_unavailable'); };
  op.release.resolve(ack());
  await op.run;
  assert.equal(f.page.canStartConversation(),false);
  assert.equal(f.page.draft,'first');
  assert.equal(f.record().write_state,'unknown');
  f.onCAS=null;
  await f.page.startConversation();
  assert.equal(f.writes.length,1);
});

for (const journal of [true,false]) {
  test('R11 another already open window observes completion after a blocked ' + (journal?'journal':'reservation') + ' attempt',async t=>{
    const f=await fixture(t);
    f.page.setDraft('one only');
    await f.page.draftWrite;
    const other=await f.open();
    const op=await f.hold(()=>f.page.startConversation());
    const model=f.accounts.get('A').model;
    model.operationBlocked=()=>journal;
    await other.startConversation();
    assert.equal(other.canStartConversation(),false);
    assert.equal(f.writes.length,1);
    model.operationBlocked=()=>false;
    op.release.resolve(ack());await op.run;
    assert.deepEqual([other.draft,other.canStartConversation()],['',true]);
    other.setDraft('allowed now');
    assert.ok(await other.startConversation());
    assert.deepEqual(f.writes.map(c=>c.body.prompt),['one only','allowed now']);
  });
}

test('R11 an ACK winning during another window’s draft read does not strand a stale unknown state',async t=>{
  const f=await fixture(t),op=await f.send();
  const reading=Promise.withResolvers(), release=Promise.withResolvers();
  t.after(()=>release.resolve());
  f.onRead=async (manager,key)=>{
    if (manager==='A' && key===draftKey) {
      f.onRead=null;
      reading.resolve();
      await release.promise;
    }
  };
  const opening=f.open();
  await reading.promise;
  op.release.resolve(ack());await op.run;
  release.resolve();
  const other=await opening;
  assert.deepEqual([other.draft,other.canStartConversation()],['',true]);
});

test('R11 a manager with a slow draft writer never blocks another manager’s suggestion',async t=>{
  const f=await fixture(t);
  const entered=Promise.withResolvers(), release=Promise.withResolvers();
  t.after(()=>release.resolve());
  f.onCAS=async manager=>{
    if (manager==='A') { f.onCAS=null;entered.resolve();await release.promise; }
  };
  f.page.setDraft('held by A');
  const saving=f.page.draftWrite;
  await entered.promise;
  await f.switchTo('B');
  const send=f.page.startConversation('B suggestion');
  await new Promise(resolve=>setImmediate(resolve));
  const started=f.writes.map(w=>w.manager);
  release.resolve();
  await saving;await send;
  assert.deepEqual(started,['B']);
  assert.equal(f.record('A').draft,'held by A');
});

test('R11 a preflight connection change without any POST does not poison a fresh reconnect',async t=>{
  const f=await fixture(t), client=f.accounts.get('A').model, repo=client.repo(), call=repo.call.bind(repo);
  let first=true;
  repo.call=async (...args)=>{
    const result=await call(...args);
    if (args[0]==='/api/v1/machines' && first) { first=false;f.state('A').generation++; }
    return result;
  };
  f.page.setDraft('not dispatched');
  assert.equal(await f.page.startConversation(),undefined);
  assert.equal(f.writes.length,0);
  await f.page.refresh();
  assert.equal(f.page.canStartConversation(),true);
  assert.ok(await f.page.startConversation());
  assert.equal(f.writes.length,1);
});

test('R11 a missing default while sending clears the task slot and does not affect a later manager',async t=>{
  const f=await fixture(t),op=await f.send();
  await f.switchTo('');
  assert.equal(f.page.busy,false);
  await f.switchTo('B');
  f.page.setDraft('next manager');
  await f.page.draftWrite;
  op.release.resolve(ack());await op.run;
  assert.equal(f.page.canStartConversation(),true);
  assert.equal(f.page.draft,'next manager');
  assert.equal(f.record('A').write_state,'');
});

test('R11 an old request cannot clear a later operation that wins a concurrent storage write',async t=>{
  const f=await fixture(t),op=await f.send();
  const newer={...f.record(),write_state:'pending',write_operation:'replacement'};
  f.onCAS=async (manager,key)=>{
    if (key===draftKey) {f.onCAS=null;f.state(manager).store.set(key,JSON.stringify(newer));}
  };
  op.release.resolve(ack());
  await op.run;
  assert.deepEqual(f.record(),newer);
  assert.equal(f.page.canStartConversation(),false);
});

test('R11 mismatched identity fields cannot be bypassed by a successful-looking row',async t=>{
  for (const result of [{...ack(),ok:false},ack(' '),{session:{id:'fake',manager:42}}]) {
    const f=await fixture(t),op=await f.send();
    op.release.resolve(result);
    assert.equal(await op.run,undefined);
    assert.equal(f.record().write_state,'unknown');
    assert.equal(f.page.canStartConversation(),false);
  }
});

test('R11 a retired archive finally cannot release a new owner’s create slot',async t=>{
  const f=await fixture(t);
  const old=await f.hold(()=>f.page.archive(f.page.conversations[0]));
  await f.switchTo('B');
  assert.equal(f.page.busy,false);
  const current=await f.send('B question','B');
  old.release.resolve({ok:true,archived:true});
  assert.equal(await old.run,false);
  assert.equal(f.page.busy,true);
  assert.equal(f.page.conversationWriteState,'sending');
  current.release.resolve(ack());
  assert.ok(await current.run);
});

test('R11 persisted draft clears dirty flag so temporary owner loss and recovery does not overwrite another window', async t => {
  const f = await fixture(t);
  f.page.setDraft('first draft');
  await f.page.draftWrite;
  assert.equal(f.record('A').draft, 'first draft');

  // Temporary default-manager loss clears owner state without resetting composer.
  await f.switchTo('');
  // Another window acknowledges or edits the draft in shared storage.
  f.state('A').store.set(draftKey, JSON.stringify({ draft: 'newer window text', write_state: '', draft_revision: 'rev-remote' }));

  // Recover the same manager: must adopt authoritative storage instead of overwriting with stale 'first draft'.
  await f.switchTo('A');
  await f.page.draftWrite;
  assert.equal(f.page.draft, 'newer window text');
  assert.equal(f.record('A').draft, 'newer window text');
});

test('R11 invalidation after reserve and before observeCreate never leaves conversationWriteState stuck at sending', async t => {
  const f = await fixture(t);
  f.page.setDraft('interrupt after reserve');
  await f.page.draftWrite;
  f.onCAS = async (manager, key) => {
    if (manager === 'A' && key === draftKey) {
      f.onCAS = null;
      // Change machine immediately after reserve CAS writes so !current() fires before observeCreate().
      f.page.machine = 'changed-machine';
    }
  };
  assert.equal(await f.page.startConversation(), undefined);
  assert.equal(f.page.busy, false);
  assert.notEqual(f.page.conversationWriteState, 'sending', 'conversationWriteState must not stay stuck at sending');
  assert.equal(f.page.conversationWriteState, 'failed');
  assert.equal(f.writes.length, 0);
});

test('R11 pending and unknown journal receipts unblock the durable composer when MutationStore settles', async t => {
  for (const mode of ['live-done', 'live-checked', 'reopen-reconnect-done']) {
    const f = await fixture(t);
    const localData = new Map();
    const local = {
      storageOwner: () => localData,
      get: async k => localData.get(k) || '',
      put: async (k, v) => { localData.set(k, v); },
      remove: async k => { localData.delete(k); }
    };
    const journal = MutationStore.shared(local, JSON.stringify(['group', 'A']));
    const clientA = f.accounts.get('A').model;
    const baseRepo = clientA.repo();
    baseRepo.mutations = journal;
    const origCall = baseRepo.call.bind(baseRepo);
    baseRepo.call = async (path, method = 'GET', body = {}, op = '', admit, completedAsAck, acknowledged) => {
      if (method !== 'POST' || path !== createPath) return origCall(path, method, body, op, admit, completedAsAck, acknowledged);
      const record = await journal.begin(path, method, JSON.stringify(body), op, 'A');
      if (admit && !admit()) {
        await journal.finish(record, 'failed');
        throw new HttpFailure(0, 'request_updated', false);
      }
      f.writes.push({ manager: 'A', path, method, body, operation: op });
      const pending = mode === 'live-done';
      await journal.finish(record, pending ? 'pending' : 'unknown');
      throw new HttpFailure(202, 'result_unknown', true, pending);
    };

    f.page.setDraft('journal tracked');
    await f.page.draftWrite;
    assert.equal(await f.page.startConversation(), undefined);
    assert.equal(f.page.canStartConversation(), false);
    const opId = f.writes[0].operation;
    const record = journal.record(opId);
    assert.ok(record);

    if (mode === 'reopen-reconnect-done') {
      // Simulate reconnect + reopen before settlement: HealthCreate.lookup is invalid, so bindComposer re-attaches via journal.
      f.state('A').generation++;
      const reopened = await f.open();
      assert.equal(reopened.canStartConversation(), false);
      await journal.finish(record, 'done');
      await new Promise(resolve => setImmediate(resolve));
      assert.equal(reopened.canStartConversation(), true, 'reopened workspace must unblock when journal settles');
      assert.equal(f.record('A').write_state, '');
    } else if (mode === 'live-checked') {
      await journal.acknowledge(record.id);
      await new Promise(resolve => setImmediate(resolve));
      assert.equal(f.page.canStartConversation(), true, 'live workspace must unblock after journal acknowledge');
      assert.equal(f.page.draft, 'journal tracked');
      assert.equal(f.record('A').write_state, '');
    } else {
      await journal.finish(record, 'done');
      await new Promise(resolve => setImmediate(resolve));
      assert.equal(f.page.canStartConversation(), true, 'live workspace must unblock after pending -> done');
      assert.equal(f.page.draft, '', 'matched draft must clear on live done settlement');
      assert.equal(f.record('A').write_state, '');
    }
  }
});

test('R11 same-page reconnect unblocks the composer when journal reaches done (both before and after refresh)', async t => {
  for (const refreshBeforeSettle of [true, false]) {
    const f = await fixture(t);
    const localData = new Map();
    const local = {
      storageOwner: () => localData,
      get: async k => localData.get(k) || '',
      put: async (k, v) => { localData.set(k, v); },
      remove: async k => { localData.delete(k); }
    };
    const journal = MutationStore.shared(local, JSON.stringify(['group', 'A']));
    const clientA = f.accounts.get('A').model;
    const baseRepo = clientA.repo();
    baseRepo.mutations = journal;
    const origCall = baseRepo.call.bind(baseRepo);
    baseRepo.call = async (path, method = 'GET', body = {}, op = '', admit, completedAsAck, acknowledged) => {
      if (method !== 'POST' || path !== createPath) return origCall(path, method, body, op, admit, completedAsAck, acknowledged);
      const record = await journal.begin(path, method, JSON.stringify(body), op, 'A');
      if (admit && !admit()) {
        await journal.finish(record, 'failed');
        throw new HttpFailure(0, 'request_updated', false);
      }
      f.writes.push({ manager: 'A', path, method, body, operation: op });
      await journal.finish(record, 'pending');
      throw new HttpFailure(202, 'result_unknown', true, true);
    };

    f.page.setDraft('survives same-page reconnect');
    await f.page.draftWrite;
    assert.equal(await f.page.startConversation(), undefined);
    assert.equal(f.page.canStartConversation(), false);
    const record = journal.record(f.writes[0].operation);
    assert.ok(record);

    // Same-page reconnect: bump both root and child generation on the SAME ClientModel instances.
    f.state('root').generation++;
    f.state('A').generation++;
    if (refreshBeforeSettle) {
      await f.page.refresh();
      assert.equal(f.page.canStartConversation(), false);
    }

    // Authoritative journal settles to done: composer must unblock on this SAME page!
    await journal.finish(record, 'done');
    await new Promise(resolve => setImmediate(resolve));
    if (!refreshBeforeSettle) await f.page.refresh();
    await new Promise(resolve => setImmediate(resolve));
    assert.equal(f.page.canStartConversation(), true, 'same-page reconnect must unblock composer once journal settles done');
    assert.equal(f.page.draft, '', 'matched draft must clear on done settlement across same-page reconnect');
    assert.equal(f.record('A').write_state, '');
  }
});

test('R11 generation invalidation during reserve or competing journal admission never wedges unsent operation as unknown', async t => {
  // Case 1: generation bumps immediately after reserve CAS writes (before any wire POST).
  const f1 = await fixture(t);
  f1.page.setDraft('unsent gen bump');
  await f1.page.draftWrite;
  f1.onCAS = async (manager, key) => {
    if (manager === 'A' && key === draftKey) {
      f1.onCAS = null;
      f1.state('A').generation++;
    }
  };
  assert.equal(await f1.page.startConversation(), undefined);
  assert.equal(f1.writes.length, 0);
  assert.equal(f1.page.busy, false);
  assert.equal(f1.page.conversationWriteState, 'failed', 'unsent reservation after gen bump must not stick as unknown');
  assert.equal(f1.record('A').write_state, '', 'unsent reservation must be released from storage');
  const reopened1 = await f1.open();
  assert.equal(reopened1.canStartConversation(), true, 'reopening after unsent gen bump must not be wedged in unknown');
  assert.equal(reopened1.draft, 'unsent gen bump');

  // Case 2: competing journal admission (MutationStore.begin throws pending_action before wire POST).
  const f2 = await fixture(t);
  const localData = new Map();
  const local = {
    storageOwner: () => localData,
    get: async k => localData.get(k) || '',
    put: async (k, v) => { localData.set(k, v); },
    remove: async k => { localData.delete(k); }
  };
  const journal = MutationStore.shared(local, JSON.stringify(['group', 'A']));
  const blocker = await journal.begin(createPath, 'POST', '{}', 'competing-op', 'A');
  await journal.finish(blocker, 'unknown');
  const baseRepo = f2.accounts.get('A').model.repo();
  baseRepo.mutations = journal;
  const origCall = baseRepo.call.bind(baseRepo);
  baseRepo.call = async (path, method = 'GET', body = {}, op = '', admit, completedAsAck, acknowledged) => {
    if (method !== 'POST' || path !== createPath) return origCall(path, method, body, op, admit, completedAsAck, acknowledged);
    // Real MutationStore.begin() throws HttpFailure(0, 'pending_action', true) before wire dispatch.
    await journal.begin(path, method, JSON.stringify(body), op, 'A');
    f2.writes.push({ manager: 'A', path, method, body, operation: op });
    return ack();
  };

  f2.page.setDraft('blocked by peer');
  await f2.page.draftWrite;
  assert.equal(await f2.page.startConversation(), undefined);
  assert.equal(f2.writes.length, 0, 'competing pending_action must never dispatch');
  assert.equal(f2.record('A').write_state, '', 'unsent local reservation must not poison COMPOSER_DRAFT with dead op id');
  assert.equal(f2.page.conversationWriteState, 'pending');

  // Once the competing blocker settles, both live workspace and reopen are unblocked!
  await journal.acknowledge(blocker.id);
  await new Promise(resolve => setImmediate(resolve));
  assert.equal(f2.page.canStartConversation(), true, 'live workspace must unblock when competing blocker settles');
  const reopened2 = await f2.open();
  assert.equal(reopened2.canStartConversation(), true, 'reopened workspace must not stay wedged in unknown');
  assert.equal(reopened2.draft, 'blocked by peer');

  // Case 3: generation bumps during journal admission before admit() runs (unsent request_updated).
  const f3 = await fixture(t);
  f3.page.setDraft('unsent during admit');
  await f3.page.draftWrite;
  f3.before = async () => {
    f3.before = null;
    f3.state('A').generation++;
  };
  assert.equal(await f3.page.startConversation(), undefined);
  assert.equal(f3.writes.length, 0);
  assert.equal(f3.page.conversationWriteState, 'failed');
  assert.equal(f3.record('A').write_state, '', 'unsent admit failure after gen bump must release storage reservation');
  const reopened3 = await f3.open();
  assert.equal(reopened3.canStartConversation(), true);
  assert.equal(reopened3.draft, 'unsent during admit');
});

test('R11 explicit state=failed or status=failed reply with a valid session row never clears the draft or marks delivered', async t => {
  for (const reply of [{ ...ack('c-fail-1'), state: 'failed' }, { ...ack('c-fail-2'), status: 'failed' }]) {
    const f = await fixture(t);
    const op = await f.send('keep my draft');
    op.release.resolve(reply);
    assert.equal(await op.run, undefined, 'failed reply must never return a delivered conversation row');
    assert.equal(f.page.draft, 'keep my draft', 'failed reply must never clear the draft');
    assert.equal(f.record('A').draft, 'keep my draft');
    assert.equal(f.record('A').write_state, 'unknown');
    assert.equal(f.page.canStartConversation(), false);
  }
});

test('R11 same-page reconnect before wire ack clears both composer and storage draft immediately on done', async t => {
  const f = await fixture(t);
  const localData = new Map();
  const local = {
    storageOwner: () => localData,
    get: async k => localData.get(k) || '',
    put: async (k, v) => { localData.set(k, v); },
    remove: async k => { localData.delete(k); }
  };
  const journal = MutationStore.shared(local, JSON.stringify(['group', 'A']));
  const clientA = f.accounts.get('A').model;
  const baseRepo = clientA.repo();
  baseRepo.mutations = journal;
  const origCall = baseRepo.call.bind(baseRepo);
  const wireEntered = Promise.withResolvers(), wireRelease = Promise.withResolvers();
  baseRepo.call = async (path, method = 'GET', body = {}, op = '', admit, completedAsAck, acknowledged) => {
    if (method !== 'POST' || path !== createPath) return origCall(path, method, body, op, admit, completedAsAck, acknowledged);
    const record = await journal.begin(path, method, JSON.stringify(body), op, 'A');
    if (admit && !admit()) {
      await journal.finish(record, 'failed');
      throw new HttpFailure(0, 'request_updated', false);
    }
    f.writes.push({ manager: 'A', path, method, body, operation: op });
    wireEntered.resolve();
    const reply = await wireRelease.promise;
    if (acknowledged && !acknowledged(reply)) {
      await journal.finish(record, 'unknown');
      throw new HttpFailure(0, 'result_unknown', true);
    }
    await journal.finish(record, 'done');
    return reply;
  };

  f.page.setDraft('same draft');
  await f.page.draftWrite;
  const pending = f.page.startConversation();
  await wireEntered.promise;

  // Same-page reconnect + refresh while the wire POST is still in flight.
  f.state('root').generation++;
  f.state('A').generation++;
  await f.page.refresh();

  // Wire POST now returns ack() and journal commits done.
  wireRelease.resolve(ack('acked-after-reconnect'));
  await pending;
  await new Promise(resolve => setImmediate(resolve));

  assert.equal(f.page.conversationWriteState, 'done');
  assert.equal(f.page.canStartConversation(), true);
  assert.equal(f.page.draft, '', 'page.draft must clear when acked across reconnect');
  assert.equal(f.record('A').draft, '', 'storage.draft must clear when acked across reconnect');
  assert.equal(f.record('A').write_state, '');
});

test('R11 same-page reconnect while journal.finish(done) persists mid-put unblocks and clears draft without extra refresh', async t => {
  const f = await fixture(t);
  const localData = new Map();
  let holdDonePut = false;
  const putEntered = Promise.withResolvers(), putRelease = Promise.withResolvers();
  const local = {
    storageOwner: () => localData,
    get: async k => localData.get(k) || '',
    put: async (k, v) => {
      if (holdDonePut && k.startsWith('mutations:') && v.includes('"state":"done"')) {
        holdDonePut = false;
        putEntered.resolve();
        await putRelease.promise;
      }
      localData.set(k, v);
    },
    remove: async k => { localData.delete(k); }
  };
  const journal = MutationStore.shared(local, JSON.stringify(['group', 'A']));
  const clientA = f.accounts.get('A').model;
  const baseRepo = clientA.repo();
  baseRepo.mutations = journal;
  const origCall = baseRepo.call.bind(baseRepo);
  baseRepo.call = async (path, method = 'GET', body = {}, op = '', admit, completedAsAck, acknowledged) => {
    if (method !== 'POST' || path !== createPath) return origCall(path, method, body, op, admit, completedAsAck, acknowledged);
    const record = await journal.begin(path, method, JSON.stringify(body), op, 'A');
    f.writes.push({ manager: 'A', path, method, body, operation: op });
    await journal.finish(record, 'unknown');
    throw new HttpFailure(0, 'result_unknown', true);
  };

  f.page.setDraft('same draft');
  await f.page.draftWrite;
  assert.equal(await f.page.startConversation(), undefined);
  assert.equal(f.page.conversationWriteState, 'unknown');
  const record = journal.record(f.writes[0].operation);
  assert.ok(record);

  // Start journal.finish(record, 'done') and pause mid-put in LocalStore.
  holdDonePut = true;
  const finishing = journal.finish(record, 'done');
  await putEntered.promise;

  // Same-page reconnect + refresh runs BEFORE journal.finish(record, 'done') resolves.
  f.state('root').generation++;
  f.state('A').generation++;
  await f.page.refresh();

  // Now journal.finish(record, 'done') finishes persisting and notifies terminal observers.
  putRelease.resolve();
  await finishing;
  await new Promise(resolve => setImmediate(resolve));

  // Immediately after settlement (zero extra refresh!), composer must be unblocked with cleared draft.
  assert.equal(f.page.conversationWriteState, 'done');
  assert.equal(f.page.canStartConversation(), true);
  assert.equal(f.page.draft, '', 'page.draft must clear without requiring an extra refresh');
  assert.equal(f.record('A').draft, '', 'storage.draft must clear without requiring an extra refresh');
  assert.equal(f.record('A').write_state, '');
});

for (const pathKind of ['reconcileComposer', 'observeJournalCreate']) {
  for (const edits of [['next'], ['B', 'A']]) {
    test(`R11 ${pathKind} stale storage read does not overwrite ${JSON.stringify(edits)} completed mid-await`, async t => {
      const f = await fixture(t);
      const localData = new Map();
      const local = {
        storageOwner: () => localData,
        get: async k => localData.get(k) || '',
        put: async (k, v) => { localData.set(k, v); },
        remove: async k => { localData.delete(k); }
      };
      const journal = MutationStore.shared(local, JSON.stringify(['group', 'A']));
      const clientA = f.accounts.get('A').model;
      const baseRepo = clientA.repo();
      baseRepo.mutations = journal;
      const origCall = baseRepo.call.bind(baseRepo);
      baseRepo.call = async (path, method = 'GET', body = {}, op = '', admit, completedAsAck, acknowledged) => {
        if (method !== 'POST' || path !== createPath) return origCall(path, method, body, op, admit, completedAsAck, acknowledged);
        const record = await journal.begin(path, method, JSON.stringify(body), op, 'A');
        f.writes.push({ manager: 'A', path, method, body, operation: op });
        await journal.finish(record, 'unknown');
        throw new HttpFailure(0, 'result_unknown', true);
      };

      f.page.setDraft('A');
      await f.page.draftWrite;
      assert.equal(await f.page.startConversation(), undefined);
      const record = journal.record(f.writes[0].operation);
      assert.ok(record);

      // Reconnect same page.
      f.state('root').generation++;
      f.state('A').generation++;

      const readEntered = Promise.withResolvers(), readRelease = Promise.withResolvers();
      let armed = false;
      // In observeJournalCreate, skip reconcileJournalCreate's EditorWrites-queued read and
      // pause only the post-reconcile loadView so setDraft()+draftWrite can complete mid-await.
      let skipClearedReads = pathKind === 'observeJournalCreate' ? 1 : 0;
      f.onRead = async (manager, key, saved) => {
        if (armed && manager === 'A' && key === draftKey && JSON.parse(saved || '{}').write_state === '') {
          if (skipClearedReads > 0) { skipClearedReads--; return; }
          armed = false;
          readEntered.resolve();
          await readRelease.promise;
        }
      };

      let settlingOp;
      if (pathKind === 'reconcileComposer') {
        // Settle journal while disconnected, then pause reconcileComposer's post-reconcile loadView.
        await journal.finish(record, 'done');
        armed = true;
        settlingOp = f.page.refresh();
      } else {
        // Refresh attaches observeJournalCreate, then journal settles and pauses observeJournalCreate's loadView.
        await f.page.refresh();
        armed = true;
        settlingOp = journal.finish(record, 'done');
      }

      await readEntered.promise;
      // While the stale loadView (which captured draft='') is paused, user types edits and draftWrite completes!
      for (const value of edits) {
        f.page.setDraft(value);
      }
      await f.page.draftWrite;
      assert.equal(f.page.composerEdits.edited(), false, 'draftWrite completed and cleared dirty flag');
      const expectedDraft = edits.at(-1);
      const expectedRevision = f.record('A').draft_revision;
      assert.equal(f.record('A').draft, expectedDraft);

      // Now let the stale loadView resolve: must NOT clobber page.draft or composerEdits.identity()!
      readRelease.resolve();
      await settlingOp;
      await new Promise(resolve => setImmediate(resolve));

      assert.equal(f.page.draft, expectedDraft, `${pathKind} stale read must not overwrite ${JSON.stringify(edits)}`);
      assert.equal(f.page.composerEdits.identity(), expectedRevision, `${pathKind} stale read must preserve draft_revision`);
      assert.equal(f.record('A').draft, expectedDraft);
    });
  }
}
