import test from 'node:test';
import assert from 'node:assert/strict';
import {registerHooks,stripTypeScriptTypes} from 'node:module';
import {readFileSync} from 'node:fs';
let sdk;
globalThis.__nativeAsr=()=>sdk;
registerHooks({
 resolve(specifier,context,next){
  if (specifier==='./MeetingAudioNetwork') return {url:'data:text/javascript,export const meetingAudioNetwork = {}',shortCircuit:true};if(specifier.startsWith('@kit.'))return{url:'native-asr:'+specifier,shortCircuit:true};return next(specifier,context);},
 load(url,context,next){if(url.startsWith('native-asr:')){
  const source={
   '@kit.AbilityKit':'export const abilityAccessCtrl={};export const common={};export const Permissions={};',
   '@kit.AudioKit':'export const audio={};',
   '@kit.CoreSpeechKit':'export const speechRecognizer={createEngine: (...args)=>globalThis.__nativeAsr().createEngine(...args)}; export const textToSpeech={createEngine(){throw new Error("unexpected meeting speech output");}};',
   '@kit.CoreFileKit':'export const fileIo={OpenMode:{READ_ONLY:0},stat:async(...args)=>globalThis.__nativeAsr().stat(...args),mkdir:async()=>{},open:async()=>({fd:1}),read:async(_fd,_bytes,options)=>options.length,close:async()=>globalThis.__nativeAsr().closed++};',
   '@kit.ArkTS':'export const util={generateRandomUUID:()=>"00000000-0000-4000-8000-000000000001"};'
  }[url.slice('native-asr:'.length)];return{format:'module',source,shortCircuit:true};}
  if(url.endsWith('NativeRecording.ets'))return{format:'module',source:stripTypeScriptTypes(readFileSync(new URL(url),'utf8')),shortCircuit:true};return next(url,context);
 }
});
const {NativeMeetingSpeech,NativeRecording}=await import('../entry/src/main/ets/platform/NativeRecording.ets');
const id='00000000-0000-4000-8000-000000000001';
async function fixture(mode,size=19200){
 const state={frames:[],frameTimes:[],finishTimes:[],writes:0,closed:0,creating:0,started:0,cancelled:0,shutdown:0,session:'',listener:undefined,
  stat(path){return{size:path.endsWith('.pcm')?size:0};},
  async createEngine(){state.creating++;if(this.creation)await this.creation;return{
   setListener(listener){state.listener=listener;},startListening(options){state.started++;state.session=options.sessionId;state.options=options;if(mode!=='wait_start')queueMicrotask(()=>state.listener.onStart(state.session,''));},
   writeAudio(_session,audio){state.frames.push(audio.length);state.frameTimes.push(Date.now());state.writes++;state.fedMs=(state.fedMs||0)+audio.byteLength/32;if(mode==='limit'&&state.fedMs>=state.options.extraParams.maxAudioDuration)state.listener.onError(state.session,1,'audio duration limit reached');if(mode==='error'&&state.writes===1)state.listener.onError(state.session,1,'sdk detail');if(mode==='early_complete'&&state.writes===1)state.listener.onComplete(state.session,'');},
   finish(){state.finishTimes.push(Date.now());
    if(mode==='end_race' && state.started===1){state.listener.onResult(state.session,{isFinal:false,result:'partial from failed engine'});state.listener.onError(state.session,1002200010,'final PCM still queued');return;}
    state.listener.onResult('different-session',{isFinal:true,result:'foreign'});state.listener.onError('different-session',1,'');state.listener.onResult(state.session,{isFinal:true,result:'你好。'});state.listener.onResult(state.session,{isFinal:true,result:'你好。'});state.listener.onComplete(state.session,'');},
   cancel(){state.cancelled++;state.listener.onError(state.session,1,'cancel');},shutdown(){state.shutdown++;}
  };}};
 sdk=state;const platform=new NativeRecording();
 test.after(() => platform.cancelTranscription());
 await platform.initialize({filesDir:'/private'});return{platform,state};
}
async function waitFor(predicate){for(let i=0;i<100;i++){if(predicate())return;await new Promise(r=>setTimeout(r,1));}assert.fail('SDK boundary not reached');}

test('cancel during the paced native feed settles without rejection leaks or extra writes',async()=>{
 const {platform,state}=await fixture('cancel',115200000),pending=platform.transcribe(id,'zh-CN');await waitFor(()=>state.writes===1);
 const rejected=assert.rejects(pending,/transcription_cancelled/);await platform.cancelTranscription();await rejected;assert.equal(state.writes,1);assert.equal(state.closed,1);assert.equal(state.shutdown,1);
});
test('an early SDK terminal error stops a long file before a second write',async()=>{
 const {platform,state}=await fixture('error',115200000);await assert.rejects(platform.transcribe(id,'zh-CN'),/knowledge_recording_transcribe_failed/);assert.equal(state.writes,1);assert.equal(state.shutdown,1);assert.equal(state.closed,1);assert.deepEqual(state.options.extraParams,{recognitionMode:1,maxAudioDuration:3600040});
});
test('completion before all PCM frames cannot publish a truncated recording',async()=>{
 const {platform,state}=await fixture('early_complete',115200000);await assert.rejects(platform.transcribe(id,'zh-CN'),/knowledge_recording_transcribe_failed/);assert.equal(state.writes,1);assert.equal(state.shutdown,1);
});
test('two identical final clauses remain in order and foreign session callbacks are ignored',async()=>{
 const {platform,state}=await fixture('repeat');assert.equal(await platform.transcribe(id,'zh-CN'),'你好。你好。');assert.equal(state.writes,15);assert.equal(state.closed,1);assert.equal(state.shutdown,1);
});
test('cancellation while the native engine is being created cannot start listening later',async()=>{
 const {platform,state}=await fixture('cancel');let release;state.creation=new Promise(r=>{release=r;});const pending=platform.transcribe(id,'zh-CN');const rejected=assert.rejects(pending,/transcription_cancelled/);await waitFor(()=>state.creating===1);await platform.cancelTranscription();assert.equal(state.started,0);release();await rejected;assert.equal(state.started,0);assert.equal(state.writes,0);assert.equal(state.shutdown,1);
});

test('PCM waits for the matching native onStart callback',async()=>{
 const {platform,state}=await fixture('wait_start'),pending=platform.transcribe(id,'zh-CN');await waitFor(()=>state.started===1);
 assert.equal(state.writes,0);state.listener.onStart('foreign-session','');await new Promise(r=>setTimeout(r,5));assert.equal(state.writes,0);
 state.listener.onStart(state.session,'');assert.equal(await pending,'你好。你好。');assert.equal(state.writes,15);
});
test('cancel before native onStart settles immediately without opening or feeding PCM',async()=>{
 const {platform,state}=await fixture('wait_start'),pending=platform.transcribe(id,'zh-CN');await waitFor(()=>state.started===1);
 const rejected=assert.rejects(pending,/transcription_cancelled/);await platform.cancelTranscription();await rejected;state.listener.onStart(state.session,'late');assert.equal(state.writes,0);assert.equal(state.closed,0);assert.equal(state.shutdown,1);
});

test('a long file and its padded last frame finish before the native audio limit',async()=>{
 const timer=globalThis.setTimeout;globalThis.setTimeout=(callback,delay,...args)=>timer(callback,delay===20||delay===40?0:delay,...args);
 try{for(const size of [2240000,2240320]){const {platform,state}=await fixture('limit',size);assert.equal(await platform.transcribe(id,'zh-CN'),'你好。你好。');assert.ok(state.fedMs<state.options.extraParams.maxAudioDuration);assert.equal(state.writes,Math.ceil(size/1280));assert.equal(state.shutdown,1);}}
 finally{globalThis.setTimeout=timer;}
});

test('retained listeners from a retired engine cannot settle or fail the next transcription',async()=>{
 const {platform,state}=await fixture('error');await assert.rejects(platform.transcribe(id,'zh-CN'),/knowledge_recording_transcribe_failed/);
 const old=state.listener,oldSession=state.session,pending=platform.transcribe(id,'zh-CN');await waitFor(()=>state.writes===2);
 old.onComplete(oldSession,'late completion');old.onError(oldSession,1,'late error');old.onResult(oldSession,{isFinal:true,result:'late text'});
 assert.equal(await pending,'你好。你好。');assert.equal(state.writes,16);assert.equal(state.shutdown,2);
});

test('finishing waits for the last PCM frame; a late SDK 1002200010 starts one new session and discards the failed transcript',async()=>{
 const {platform,state}=await fixture('end_race');
 assert.equal(await platform.transcribe(id,'zh-CN'),'你好。你好。');
 assert.equal(state.started,2);
 assert.deepEqual(state.frames.slice(0,15),Array(15).fill(1280));
 assert.deepEqual(state.frames.slice(15),Array(30).fill(640));
 assert.ok(state.finishTimes[0]-state.frameTimes[14]>=37);
 assert.ok(state.finishTimes[1]-state.frameTimes.at(-1)>=17);
 assert.equal(state.closed,2);
});

test('room speech spaces frames from a single microphone callback and drains the last frame before finish',async()=>{
 const {state}=await fixture('repeat');
 const stream=new NativeMeetingSpeech(),lines=[];
 await stream.open((from,to,text)=>lines.push({from,to,text}),()=>assert.fail('unexpected native error'));
 stream.feed(new ArrayBuffer(1920));
 await stream.finish();
 assert.deepEqual(state.frames,[640,640,640]);
 assert.ok(state.frameTimes[1]-state.frameTimes[0]>=17);
 assert.ok(state.frameTimes[2]-state.frameTimes[1]>=17);
 assert.ok(state.finishTimes[0]-state.frameTimes[2]>=17);
 assert.deepEqual(lines.map(line=>line.text),['你好。','你好。']);
});
