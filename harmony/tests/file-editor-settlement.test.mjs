import test from 'node:test';
import assert from 'node:assert/strict';
import {readFileSync} from 'node:fs';
import {registerHooks,stripTypeScriptTypes} from 'node:module';
import {resolveArkTSImport} from './support/arkts-import.mjs';
import * as fileEdit from '../entry/src/main/ets/core/RemoteFileEdit.ts';

const mocks={
  '@kit.ArkTS':'export const util={generateRandomUUID:()=>crypto.randomUUID()}',
  './ClientModel':'export class ClientModel {}',
  './HubRepository':'export const segment=encodeURIComponent',
  '../platform/HubTransport': 'export class HubTransport{};export class HttpFailure extends Error{constructor(status,code,resultUnknown=false,resultPending=false){super(code);Object.assign(this,{status,code,resultUnknown,resultPending})}}'
};
registerHooks({
  resolve(id,context,next) {
    if (id in mocks) return {url:'file-host:'+id,shortCircuit:true};
    if (context.parentURL?.includes('/entry/src/main/ets/') && id.startsWith('.')) return resolveArkTSImport(id,context.parentURL);
    return next(id,context);
  },
  load(url,context,next) {
    if(url.startsWith('file-host:')) return {format:'module',source:mocks[url.slice(10)],shortCircuit:true};
    if(url.endsWith('.ets')) return {format:'module',shortCircuit:true,source:stripTypeScriptTypes(
      readFileSync(new URL(url),'utf8').replace(/@(?:ObservedV2|Trace)\s+/g,''))};
    return next(url,context);
  }
});
const {SessionWorkspace}=await import('../entry/src/main/ets/models/SessionWorkspace.ets');
const {ResourceRow}=await import('../entry/src/main/ets/models/Wire.ets');
const {HttpFailure}=await import('../platform/HubTransport');
const read=path=>readFileSync(new URL(path,import.meta.url),'utf8');
const between=(text,start,end)=>{
  const a=text.indexOf(start),b=text.indexOf(end,a);
  assert.ok(a>=0&&b>a,start);
  return text.slice(a,b);
};
const harness=read('./session-workspace.test.mjs');
const {fixture,session}=new Function('SessionWorkspace','ResourceRow','HttpFailure',
  between(harness,'function clone(', '\ntest(')+'\nreturn {fixture,session};')(SessionWorkspace,ResourceRow,HttpFailure);

// Run the actual sheet controller and both input callbacks without an ArkUI renderer.
const sheet=read('../entry/src/main/ets/components/FileEditSheet.ets');
const parent=read('../entry/src/main/ets/components/SessionTools.ets');
const input=key=>{
  const binding=sheet.slice(0,sheet.indexOf(".id('files.edit."+key+"')"));
  return binding.slice(binding.lastIndexOf('.onChange(')+10).trim().replace(/\)$/,'');
};
const types=sheet.slice(0,sheet.indexOf('@ComponentV2')).replace(/^import [^;]+;\s*/gm,'').replaceAll('export ','');
const methods=between(sheet,'  @Local private fileNameDraft:', '  build() {')
  .replace(/@(?:Local|Computed)\s+/g,'').replace(/  get isCompact[^\n]+/,'');
const source=types+'\nclass Editor {\n'+methods+'\ninput(val:string){('+input('textarea')+')(val);}\nrename(val:string){('+
  input('filename')+')(val);}\n}';
const identity=v=>v;
const deps={...fileEdit,Haptics:{success(){},selection(){},tap(){}},toastCenter:{success(){}},tr:identity,trError:identity};
const {Editor,Gate}=new Function(...Object.keys(deps),stripTypeScriptTypes(source)+
  '\nreturn {Editor,Gate:typeof FileEditDismissal==="function"?FileEditDismissal:undefined};')(...Object.values(deps));
const options=between(parent,'.bindSheet($$this.textEditSheetOpen','\n\n');
const dismissCallback=options.match(/onWillDismiss:\s*(\(action:\s*DismissSheetAction\).*?)(?:\n| \}\))/)?.[1];
const dismiss=dismissCallback?new Function('action',stripTypeScriptTypes('('+dismissCallback.replace(/,$/,'')+')(action);')):action=>action.dismiss();
const tick=()=>new Promise(resolve=>setImmediate(resolve));
const original='\uFEFF原文\r\n';
const path='/repo/note.txt';
function preview(text=original,revision='r1',name='note.txt') {
  return {name,path:'/repo/'+name,text,revision,mime:'text/plain',size:Buffer.byteLength(text),
    mtime:revision+'-mtime',editable:true,sha256:fileEdit.sha256HexUtf8(text)};
}
function receipt(call,revision='r2') {
  return {...preview(call.body.text,revision),path:call.body.path,canonical_path:call.body.path};
}
async function setup(t,mode='edit',{previewRead,readFile,write}={}) {
  const writes=[],callbacks=[],dialogs=[],dismissed=[];
  let disk=preview();
  const hub=fixture(t,{features:['file_edit','file_write','upload_dir','file_download','file_stream','file_zip'],
    handle:async call=>{
      if(call.path.includes('/fs?')) return {path:new URLSearchParams(call.path.split('?')[1]).get('path')||'/repo',entries:[]};
      if(call.path.includes('/files/preview?')) return previewRead?previewRead(call):disk;
      if(call.path.includes('/file?')) return readFile?readFile(call):disk;
      if(call.path.endsWith('/files/write')||call.path.endsWith('/files/content')) {
        writes.push(call);
        const res=write?await write(call,writes.length):receipt(call,'r'+(writes.length+1));
        disk={...res,text:call.body.text};
        return res;
      }
    }});
  const workspace=hub.workspace;
  await tick();
  await workspace.openFile(path,'note.txt');
  assert.equal(workspace.selectedFileText,original);
  const gate=Gate?new Gate():undefined;
  const mount=()=>{
    const view=Object.assign(new Editor(),{workspace,mode,folderPath:workspace.currentPath,dismissal:gate,
      onSaved:file=>callbacks.push(['saved',file]),onClose:()=>callbacks.push(['closed']),
      getUIContext:()=>({showAlertDialog:options=>dialogs.push(options)})});
    view.aboutToAppear();
    t.after(()=>view.aboutToDisappear());
    return view;
  };
  const editor=mount();
  const swipe=()=>dismiss.call({textEditDismissal:gate},{dismiss:()=>dismissed.push('dismissed')});
  await tick();
  return {...hub,editor,mount,writes,callbacks,dialogs,swipe,dismissed};
}

function slowFirst() {
  const gate=Promise.withResolvers(),entered=Promise.withResolvers();
  return { gate, entered, async write(call,n) {
    if(n===1) {entered.resolve(call);await gate.promise;}
    return receipt(call,'r'+(n+1));
  }};
}

for (const kind of ['edit','cas','create','copy','cas-copy']) {
  test('R42 '+kind+' settles only the submitted text and the next save updates the accepted file once',async t=>{
    const first=slowFirst(),mode=kind==='copy'?'edit':kind==='cas-copy'?'cas':kind;
    const {editor,writes,callbacks}=await setup(t,mode,first);
    if(mode==='create')editor.rename('created.txt');
    editor.input('A\n');
    assert.equal(editor.canSubmit(),true);
    const saving=kind.endsWith('copy')?editor.saveAsCopy():editor.save();
    const sent=await first.entered.promise;
    assert.equal(sent.body.text,mode==='create'?'A\n':'\uFEFFA\r\n');
    editor.input('A\nB\n');
    await editor.save();
    assert.equal(writes.length,1);
    first.gate.resolve();
    await saving;
    assert.deepEqual(callbacks,[],'onSaved also closes the parent sheet');
    assert.equal(editor.baselineBody,'A\n');
    assert.equal(editor.draftText,'A\nB\n');
    assert.equal(editor.isDirty,true);
    assert.equal(editor.canSubmit(),true);
    await editor.save();
    assert.equal(writes.length,2);
    const follow=writes[1].body;
    assert.equal(follow.path,sent.body.path);
    assert.ok(!follow.create);
    assert.equal(follow.revision??follow.expected_revision,'r2');
    assert.equal(follow.sha256??follow.expected_sha256,fileEdit.sha256HexUtf8(sent.body.text));
    if(mode==='cas')assert.equal(follow.expected_mtime,'r2-mtime');
    assert.equal(follow.text,mode==='create'?'A\nB\n':'\uFEFFA\r\nB\r\n');
    assert.equal(editor.isDirty,false);
    assert.deepEqual(callbacks,[['saved',sent.body.path],['closed']]);
  });
}
test('R42 undo while saving keeps the older body dirty against the successful write',async t=>{
  const first=slowFirst(),{editor,callbacks}=await setup(t,'edit',first);
  editor.input('sent');
  const operation=editor.save();
  await first.entered.promise;
  editor.input('原文\n');
  first.gate.resolve();
  await operation;
  assert.equal(editor.isDirty,true);
  assert.equal(editor.baselineBody,'sent');
  assert.deepEqual(callbacks,[]);
});
test('R42 creating a file while renaming the next one keeps both destinations distinct',async t=>{
  const first=slowFirst(),{editor,writes,callbacks}=await setup(t,'create',first);
  editor.rename('one.txt');editor.input('payload');
  const operation=editor.save();
  await first.entered.promise;
  editor.rename('two.txt');
  first.gate.resolve();
  await operation;
  assert.deepEqual(callbacks,[]);
  assert.equal(editor.isDirty,true);
  await editor.save();
  assert.deepEqual(writes.map(r=>[r.body.path,r.body.create]),[['/repo/one.txt',true],['/repo/two.txt',true]]);
});
test('R42 the first machine preview never replaces text entered while loading',async t=>{
  const gate=Promise.withResolvers();
  const {editor,writes}=await setup(t,'cas',{previewRead:()=>gate.promise});
  assert.equal(editor.loadingCas,true);
  editor.input('早到的修改\n');
  gate.resolve(preview());
  await tick();
  assert.equal(editor.draftText,'早到的修改\n');
  assert.equal(editor.isDirty,true);
  await editor.save();
  assert.equal(writes[0].body.expected_revision,'r1');
  assert.equal(writes[0].body.text,'\uFEFF早到的修改\r\n');
});

test('R42 initial CAS load with concurrent edits refuses unseen remote revision even when normalized text matches, and Keep Editing stays recoverable',async t=>{
  const gate=Promise.withResolvers();
  let calls=0;
  // Remote changed revision & line endings (LF without BOM) while normalized.body ('原文\n') still matches!
  const unseenRemote=preview('原文\n','r2');
  const {editor,writes}=await setup(t,'cas',{previewRead:()=>{ calls++; return calls===1?gate.promise:unseenRemote; }});
  assert.equal(editor.loadingCas,true);
  editor.input('concurrent edit\n');
  gate.resolve(unseenRemote);
  await tick();
  assert.equal(editor.draftText,'concurrent edit\n');
  assert.equal(editor.casRevision,'');
  assert.equal(editor.casMtime,'');
  assert.equal(editor.casSha256,'');
  assert.ok(editor.conflictDetail,'unseen initial CAS revision must surface conflict');
  assert.equal(editor.canSubmit(),false);

  // User clicks Keep Editing (clears conflictDetail), keeps typing, and taps Save:
  // must NOT be permanently unsavable, must NOT silently write, and must re-open conflict resolution.
  editor.conflictDetail=undefined;
  editor.remoteConflictText='';
  editor.input('concurrent edit + more\n');
  assert.equal(editor.canSubmit(),true,'Keep Editing must remain recoverable, not permanently unsavable');
  await editor.save();
  assert.deepEqual(writes,[],'must never silently overwrite unseen remote revision after Keep Editing');
  assert.ok(editor.conflictDetail,'tapping Save after Keep Editing re-opens conflict resolution');

  // User resolves via Save as Copy cleanly.
  await editor.saveAsCopy();
  assert.equal(writes.length,1);
  assert.equal(writes[0].body.path,'/repo/note 1.txt');
  assert.equal(writes[0].body.create,true);
});

test('R42 initial CAS load fails closed on concurrent edit when seed mtime is missing',async t=>{
  const gate=Promise.withResolvers();
  const seedWithoutMtime={...preview(),mtime:''};
  const remoteWithMtime=preview();
  const {editor,writes}=await setup(t,'cas',{
    readFile:()=>seedWithoutMtime,
    previewRead:()=>gate.promise
  });
  assert.equal(editor.loadingCas,true);
  editor.input('concurrent with missing seed mtime\n');
  gate.resolve(remoteWithMtime);
  await tick();
  assert.equal(editor.casRevision,'');
  assert.equal(editor.casMtime,'');
  assert.equal(editor.casSha256,'');
  assert.ok(editor.conflictDetail,'missing seed mtime must fail closed instead of bypassing exact match');
  assert.equal(editor.canSubmit(),false);
  await editor.save();
  assert.deepEqual(writes,[]);
});
for(const mode of ['edit','cas']){
  test('R42 '+mode+' reload with concurrent edits surfaces conflict without adopting unseen remote revision',async t=>{
    let currentGate=Promise.withResolvers();
    let pause=false;
    const read=()=>pause?currentGate.promise:preview();
    const {editor,writes}=await setup(t,mode,{previewRead:read,readFile:read});
    editor.input('local');
    pause=true;
    const load=editor.reloadRemote();
    await tick();
    editor.input('newer local');
    currentGate.resolve(preview('remote','r9'));
    await load;
    assert.equal(editor.draftText,'newer local');
    assert.equal(editor.baselineBody,'原文\n');
    assert.equal(editor.casRevision,'r1');
    assert.equal(editor.isDirty,true);
    assert.ok(editor.conflictDetail,'must retain conflict when remote changed during concurrent typing');
    assert.equal(editor.remoteConflictText,'remote');
    assert.equal(editor.canSubmit(),false);
    await editor.save();
    assert.deepEqual(writes,[]);

    // A second reload while typing concurrently still refuses to adopt r9.
    currentGate=Promise.withResolvers();
    const load2=editor.reloadRemote();
    await tick();
    editor.input('even newer local');
    currentGate.resolve(preview('remote','r9'));
    await load2;
    assert.equal(editor.casRevision,'r1');
    assert.ok(editor.conflictDetail);

    // An explicit reload without concurrent edits adopts r9 cleanly.
    currentGate=Promise.withResolvers();
    const load3=editor.reloadRemote();
    await tick();
    currentGate.resolve(preview('remote','r9'));
    await load3;
    assert.equal(editor.draftText,'remote');
    assert.equal(editor.baselineBody,'remote');
    assert.equal(editor.casRevision,'r9');
    assert.equal(editor.conflictDetail,undefined);
  });
}

test('R42 an existing quick editor keeps its own optimistic guards after another view advances metadata',async t=>{
  const {editor,workspace,writes}=await setup(t);
  workspace.selectedFileRevision='r2';
  workspace.selectedFileSha256=fileEdit.sha256HexUtf8('different body');
  editor.input('A');
  await editor.save();
  assert.equal(writes[0]?.body.revision,'r1');
  assert.equal(writes[0]?.body.sha256,fileEdit.sha256HexUtf8(original));
});

for(const mode of ['edit','cas']) {
  test('R42 '+mode+' opening another file cannot retarget an outstanding editor',async t=>{
    const {editor,workspace,writes}=await setup(t,mode);
    editor.input('old file draft');
    await workspace.openFile('/repo/second.txt','second.txt');
    assert.equal(editor.canSubmit(),false);
    await editor.save();
    assert.deepEqual(writes,[]);
  });
  test('R42 '+mode+' late success after same-path reselect cannot change the next preview or close its sheet',async t=>{
    const first=slowFirst();
    let latest=false;
    const {editor,workspace,callbacks}=await setup(t,mode,{...first,readFile:()=>latest?preview('newer','r8'):preview()});
    editor.input('old write');
    const saving=editor.save();
    await first.entered.promise;
    latest=true;
    workspace.closeFile();
    await workspace.openFile(path,'note.txt');
    first.gate.resolve();
    await saving;
    assert.equal(workspace.selectedFileText,'newer');
    assert.equal(workspace.selectedFileRevision,'r8');
    assert.deepEqual(callbacks,[]);
  });
}
test('R42 an initial CAS load returning after same-name reopen cannot corrupt a successor preview',async t=>{
  let latest=false;
  const gate=Promise.withResolvers();
  const {editor,workspace}=await setup(t,'cas',{previewRead:()=>gate.promise,readFile:()=>latest?preview('newer','r8'):preview()});
  editor.aboutToDisappear();
  workspace.closeFile();latest=true;
  await workspace.openFile(path,'note.txt');
  gate.resolve(preview('stale','r0'));
  await tick();
  assert.equal(workspace.selectedFileText,'newer');
  assert.equal(workspace.selectedFileRevision,'r8');
});
test('R42 a response arriving after a reused sheet appears again cannot consume its newer draft',async t=>{
  const first=slowFirst(),{editor,callbacks}=await setup(t,'edit',first);
  editor.input('first');
  const saving=editor.save();
  await first.entered.promise;
  editor.aboutToDisappear();
  editor.aboutToAppear();
  editor.input('second');
  first.gate.resolve();
  await saving;
  assert.deepEqual(callbacks,[]);
  assert.equal(editor.isDirty,true);
  assert.equal(editor.baselineBody,'原文\n');
});
test('R42 mounting a successor before the old animation ends isolates saves and dismissal',async t=>{
  const first=slowFirst(),{editor,mount,callbacks,swipe,dialogs}=await setup(t,'edit',first);
  editor.input('first');
  const saving=editor.save();
  await first.entered.promise;
  const next=mount();
  next.input('successor');
  first.gate.resolve();
  await saving;
  assert.deepEqual(callbacks,[]);
  editor.aboutToDisappear();
  swipe();
  assert.equal(dialogs.length,1);
  assert.equal(next.draftText,'successor');
});
test('R42 stale overwrite confirmation cannot discard an edit made after the dialog appeared',async t=>{
  const {editor,dialogs,callbacks}=await setup(t);
  editor.input('first');
  editor.confirmClose();
  assert.equal(dialogs.length,1);
  editor.input('next');
  dialogs[0].secondaryButton.action();
  assert.deepEqual(callbacks,[]);
  editor.confirmClose();
  dialogs[1].secondaryButton.action();
  assert.deepEqual(callbacks,[['closed']]);
});
test('R42 native sheet dismiss requests confirm dirty text and do not bypass an active save',async t=>{
  const first=slowFirst(),{editor,dialogs,dismissed,swipe}=await setup(t,'edit',first);
  editor.input('first');
  swipe();
  assert.deepEqual(dismissed,[]);
  dialogs[0].primaryButton.action();
  assert.deepEqual(dismissed,[]);
  const saving=editor.save();
  await first.entered.promise;
  editor.input('new');
  swipe();
  assert.deepEqual(dismissed,[]);
  first.gate.resolve();
  await saving;
  swipe();
  dialogs.at(-1).secondaryButton.action();
  assert.deepEqual(dismissed,['dismissed']);
});
test('R42 an old discard prompt cannot dismiss a new instance even with identical text',async t=>{
  const {editor,mount,swipe,dialogs,dismissed}=await setup(t);
  editor.input('same');
  swipe();
  assert.deepEqual(dismissed,[]);
  const next=mount();
  next.input('same');
  dialogs[0].secondaryButton.action();
  assert.deepEqual(dismissed,[]);
  assert.equal(next.isDirty,true);
});
test('R42 control: ordinary saves close once and a clean keyboard dismissal needs no confirmation',async t=>{
  const {editor,callbacks}=await setup(t);
  editor.input('ordinary');
  await editor.save();
  assert.deepEqual(callbacks,[['saved',path],['closed']]);
  const clean=await setup(t);
  clean.swipe();
  assert.deepEqual(clean.dismissed,['dismissed']);
  assert.equal(clean.dialogs.length,0);
});


for (const mode of ['edit','cas']) {
  test('R42 '+mode+' rechecks the active file and sheet at the delayed write admission boundary',async t=>{
    const {state,editor,mount,writes}=await setup(t,mode);
    const gate=Promise.withResolvers();
    state.beforeDispatch=async()=>gate.promise;
    editor.input('stale');
    const saving=editor.save();
    const next=mount();
    next.input('new draft');
    gate.resolve();
    await saving;
    assert.deepEqual(writes,[]);
    assert.equal(next.draftText,'new draft');
  });
}
test('R42 the workspace cannot apply a machine preview that predates a newer request',async t=>{
  const gate=Promise.withResolvers();
  let n=0;
  const {workspace}=await setup(t,'edit',{previewRead:()=>++n===1?gate.promise:preview('newer','r8')});
  const stale=workspace.loadMachineFilePreview(path);
  await workspace.loadMachineFilePreview(path);
  gate.resolve(preview('older','r7'));
  await stale;
  assert.equal(workspace.selectedFileText,'newer');
  assert.equal(workspace.selectedFileRevision,'r8');
});
test('R42 copying from a conflicting new document derives the copy from the intended path',async t=>{
  const {editor,writes}=await setup(t,'create');
  editor.rename('notes.txt');
  editor.input('save elsewhere');
  await editor.saveAsCopy();
  assert.equal(writes[0]?.body.path,'/repo/notes 1.txt');
  assert.ok(writes[0].body.create);
});
test('R42 a sensitive approval for an older text cannot acknowledge the next revision',async t=>{
  const {editor,writes}=await setup(t,'cas',{write:async (call,n)=>{
    if(n===1)throw new HttpFailure(412,'machine_file_sensitive_confirm');
    return receipt(call);
  }});
  editor.input('A');
  await editor.save();
  assert.equal(editor.sensitivePending,true);
  editor.input('B');
  await editor.save(false,true);
  assert.equal(writes.length,1);
  assert.equal(editor.sensitivePending,false);
  assert.equal(editor.draftText,'B');
});


for(const mode of ['edit','cas','create']) {
  test('R42 '+mode+' cannot consume a draft on an incomplete success receipt',async t=>{
    const {editor,workspace,callbacks,writes}=await setup(t,mode,{write:async call=>{
      const res=receipt(call);
      if (mode==='edit') delete res.revision;
      if (mode==='cas') delete res.sha256;
      if (mode==='create') delete res.path;
      return res;
    }});
    if (mode==='create') editor.rename('pending.txt');
    editor.input('pending body');
    await editor.save();
    assert.equal(writes.length,1);
    assert.deepEqual(callbacks,[]);
    assert.equal(editor.isDirty,true);
    assert.equal(editor.draftText,'pending body');
    assert.equal(workspace.fileWriteState,'unknown');
    assert.ok(editor.errorText);
  });
}
test('R42 a new-file editor retains its original folder instead of dispatching from a superseded directory',async t=>{
  const {editor,workspace,writes}=await setup(t,'create');
  editor.rename('file.txt');editor.input('pending');
  await workspace.openPath('/repo/other');
  assert.equal(workspace.currentPath,'/repo/other');
  await editor.save();
  assert.deepEqual(writes,[]);
  assert.equal(editor.draftText,'pending');
});
test('R42 a stale copy action cannot make a second copy while the accepted copy still has changes',async t=>{
  const first=slowFirst(),{editor,writes}=await setup(t,'edit',first);
  editor.input('A');
  const saving=editor.saveAsCopy();
  await first.entered.promise;
  editor.input('B');
  first.gate.resolve();await saving;
  await editor.saveAsCopy();
  assert.equal(writes.length,1);
  await editor.save();
  assert.equal(writes.length,2);
  assert.equal(writes[0].body.path,writes[1].body.path);
  assert.ok(!writes[1].body.create);
});

for(const mode of ['edit','cas','create']) {
  test('R42 '+mode+' rejects a receipt whose path does not match the submitted destination',async t=>{
    const {editor,workspace,callbacks,writes}=await setup(t,mode,{write:async call=>({
      ...receipt(call),path:'/repo/other.txt',canonical_path:'/repo/other.txt'
    })});
    if (mode==='create') editor.rename('intended.txt');
    editor.input('body');
    await editor.save();
    assert.equal(writes.length,1);
    assert.deepEqual(callbacks,[]);
    assert.equal(editor.isDirty,true);
    assert.equal(workspace.fileWriteState,'unknown');
    assert.ok(editor.errorText);
  });

  test('R42 '+mode+' rejects a receipt with conflicting path vs canonical_path',async t=>{
    for (const mismatch of [
      call=>({...receipt(call),path:call.body.path,canonical_path:'/repo/redirected.txt'}),
      call=>({...receipt(call),path:'/repo/redirected.txt',canonical_path:call.body.path})
    ]) {
      const {editor,workspace,callbacks,writes}=await setup(t,mode,{write:async call=>mismatch(call)});
      if (mode==='create') editor.rename('intended.txt');
      editor.input('body');
      await editor.save();
      assert.equal(writes.length,1);
      assert.deepEqual(callbacks,[]);
      assert.equal(editor.isDirty,true);
      assert.equal(workspace.fileWriteState,'unknown');
      assert.ok(editor.errorText);
    }
  });
}

test('R42 cas machine write receipt without canonical_path is rejected as unknown',async t=>{
  const {editor,workspace,callbacks,writes}=await setup(t,'cas',{write:async call=>{
    const res=receipt(call);
    delete res.canonical_path;
    return res;
  }});
  editor.input('missing canonical');
  await editor.save();
  assert.equal(writes.length,1);
  assert.deepEqual(callbacks,[]);
  assert.equal(editor.isDirty,true);
  assert.equal(workspace.fileWriteState,'unknown');
  assert.ok(editor.errorText);
});

test('R42 same-session reconnect does not permanently wedge a mounted dirty editor',async t=>{
  const {editor,workspace,state,writes,callbacks}=await setup(t,'edit');
  editor.input('edited before reconnect');
  workspace.onDisconnected();
  state.generation++;
  workspace.onConnected();
  assert.equal(editor.canSubmit(),true);
  await editor.save();
  assert.equal(writes.length,1);
  assert.deepEqual(callbacks,[['saved',path],['closed']]);
});

test('R42 directory canonicalization does not wedge a mounted create editor',async t=>{
  const reply=Promise.withResolvers();
  const {workspace,mount,writes}=await setup(t,'create');
  const hubCall=workspace.model.repo().call;
  workspace.model.repo().call=async(url,...rest)=>{
    if (url.includes('/fs?path=subdir')) return reply.promise;
    return hubCall(url,...rest);
  };
  const opening=workspace.openPath('subdir');
  await tick();
  const created=mount();
  created.folderPath='';
  created.rename('fresh.txt');
  created.input('hello');
  reply.resolve({path:'/repo/subdir',entries:[]});
  await opening;
  assert.equal(workspace.currentPath,'/repo/subdir');
  assert.equal(created.canSubmit(),true);
  await created.save();
  assert.equal(writes.length,1);
  assert.equal(writes[0].body.path,'/repo/subdir/fresh.txt');
});
