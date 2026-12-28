import test from 'node:test';
import assert from 'node:assert/strict';
import * as transport from '../entry/src/main/ets/core/TransportPolicy.ts';
const {heldReceipt202, isAgentMessagePost, writeResultUnknown} = transport;

test('only a matching held Agent receipt can acknowledge a 202 session send', () => {
  const path = '/api/v1/sessions/my%20laptop/chat%2Fone/messages';
  const reply = {delivered:'later', undelivered:{id:'operation',state:'waiting',computer:'Desk'}};
  assert.ok(isAgentMessagePost('POST', path));
  assert.ok(!isAgentMessagePost('GET', path));
  assert.ok(!isAgentMessagePost('POST', path + '/retry'));
  assert.equal(heldReceipt202(JSON.stringify(reply),'operation'), 'held');
  for (const value of ['{}','bad',JSON.stringify({...reply,undelivered:{...reply.undelivered,id:'other'}}),JSON.stringify({state:'pending'}),
    JSON.stringify({...reply,undelivered:{...reply.undelivered,computer:''}})]) assert.equal(heldReceipt202(value,'operation'),'pending');
  const assistantHeld = {delivered:'later', undelivered:{id:'operation', state:'waiting', text:'', at:'2026-12-28T07:50:00Z'}};
  assert.equal(heldReceipt202(JSON.stringify(assistantHeld), 'operation', 'agent'), 'pending');
  assert.equal(heldReceipt202(JSON.stringify(assistantHeld), 'operation', 'assistant'), 'held');
  assert.equal(heldReceipt202(JSON.stringify({...assistantHeld, undelivered:{...assistantHeld.undelivered, state:'failed'}}), 'operation', 'assistant'), 'held');
  for (const bad of [
    {...assistantHeld, undelivered:{...assistantHeld.undelivered, computer:''}},
    {...assistantHeld, undelivered:{id:'operation', state:'waiting', at:'2026-12-28T07:50:00Z'}},
    {...assistantHeld, undelivered:{id:'operation', state:'waiting', text:'hi', at:'not-a-date'}},
  ]) assert.equal(heldReceipt202(JSON.stringify(bad), 'operation', 'assistant'), 'pending');
  assert.equal(heldReceipt202('{"state":"unknown"}','operation'),'unknown');
});
test('a lost dispatched write stays unknown even after closing the connection', () => {
 for (const status of [0,202,302,408,429,500,502,503,504]) assert.equal(writeResultUnknown(status),true);
});
test('only explicit refusal evidence permits a new operation', () => {
 for (const status of [400,401,403,404,405,409,410,413,415,422]) assert.equal(writeResultUnknown(status),false);
 assert.equal(writeResultUnknown(503,'{"delivered":"none"}'),false);
});
test('unknown or pending receipt evidence takes precedence over HTTP status', () => {
 for (const status of [200,400,409,503]) {
  assert.equal(writeResultUnknown(status,'{"state":"unknown"}'),true);
  assert.equal(writeResultUnknown(status,'{"state":"pending","delivered":"none"}'),true);
  assert.equal(writeResultUnknown(status,'{"delivered":"unknown"}'),true);
  assert.equal(writeResultUnknown(status,'{"delivered":"yes"}'),true);
 }
});

test('only a typed refusal before a Git pull is definitive on a gateway error',()=>{
  const body=JSON.stringify({code:'uncommitted_changes',error:'Dirty working tree'});
  assert.equal(writeResultUnknown(502,body,true),false);
  assert.equal(writeResultUnknown(502,body),true);
  assert.equal(writeResultUnknown(502,'{"code":"uncommitted_changes","delivered":"unknown"}',true),true);
  assert.equal(writeResultUnknown(502,'{"code":"pull_failed"}',true),true);
  assert.equal(writeResultUnknown(502,'{"error":"upstream timeout"}',true),true);
});

test('only the known mutation routes expose bounded public Hub feedback',()=>{
  const message='Close the approval dialog first.';
  const body=JSON.stringify({error:' '+message+' ',code:'dialog_open',delivered:'none'});
  for(const path of ['/api/v1/todos/a%2Fb/accept','/api/v1/later/a%2Fb/handled?manager=work%2Fa']) {
    assert.equal(transport.publicMutationError('POST',path,423,body),message);
    assert.equal(transport.publicMutationError('GET',path,423,body),'');
    assert.equal(transport.publicMutationError('POST',path,500,body),'');
  }
  for(const path of ['/api/v1/todos/a/accept/extra','/api/v1/later/a/handled?manager=x&other=y','/api/v1/todos/',
    '/api/v1/sessions/m/s/messages','/api/v1/later/a/handled?manager=x#other']) {
    assert.equal(transport.publicMutationError('POST',path,423,body),'');
  }
  const direction='/api/v1/assistant/sessions/m/s/direction';
  assert.equal(transport.publicMutationError('PUT',direction,409,body),message);
  assert.equal(transport.publicMutationError('PUT',direction,502,body),'');
  for(const invalid of ['null','{}','invalid JSON','{"error":{}}',' '.repeat(65536)]) {
    assert.equal(transport.publicMutationError('PUT',direction,409,invalid),'');
  }
  assert.equal(transport.publicMutationError('PUT',direction,409,JSON.stringify({error:'a'.repeat(800)})).length,512);
});

test('hubUserMessage prefers localized hub explanations and attaches HTTP status/request ID on 5xx',()=>{
  const msg='Studio couldn’t complete this request. Check the Agent or terminal on Studio, then try again.';
  assert.equal(
    transport.hubUserMessage(502,JSON.stringify({code:'internal',error:'Request failed',machine_name:'Studio',user_message:' '+msg+' '}),'84907326'),
    `${msg} (HTTP 502, 84907326)`,
  );
  assert.equal(
    transport.hubUserMessage(503,JSON.stringify({code:'node_unreachable',error:'offline',user_message:msg}),''),
    `${msg} (HTTP 503)`,
  );
  const reconnectingBody=JSON.stringify({
    code:'node_reconnecting',
    delivered:'none',
    retryable:true,
    machine_name:'Studio',
    error:'The connection to this computer just dropped and is reconnecting.',
    user_message:'The connection to Studio just dropped and is reconnecting, so this request wasn’t sent. Wait a few seconds and try again.',
  });
  assert.equal(
    transport.hubUserMessage(503,reconnectingBody,'84907326'),
    'The connection to Studio just dropped and is reconnecting, so this request wasn’t sent. Wait a few seconds and try again. (HTTP 503, 84907326)',
  );
  assert.equal(transport.writeResultUnknown(503,reconnectingBody),false);
  assert.equal(
    transport.hubUserMessage(409,JSON.stringify({code:'modes_not_running',error:'not running',user_message:'Studio 上这个 Agent 已退出，请先恢复后再切换。'}),'req-9'),
    'Studio 上这个 Agent 已退出，请先恢复后再切换。',
  );
  for(const invalid of ['','not json','{}','{"user_message":"   "}','{"user_message":42}',' '.repeat(65536)]) {
    assert.equal(transport.hubUserMessage(502,invalid,'req-1'),'');
  }
  assert.equal(transport.hubUserMessage(200,JSON.stringify({user_message:'ignored'}),'req-1'),'');
});

test('plan start 409 plan_overlap exposes user message and existing to-do link metadata', () => {
  const path = '/api/v1/task-plans/plan_1/start';
  const msg = 'This work is already covered by “Fix parser edge cases”.';
  const body = JSON.stringify({
    code: 'plan_overlap',
    error: msg,
    retryable: false,
    todo_id: 'todo_existing_1',
    todo_title: 'Fix parser edge cases',
    todo_url: 'https://hub.example.com/todos/todo_existing_1',
  });
  assert.equal(transport.publicMutationError('POST', path, 409, body), msg);
  assert.deepEqual(transport.planOverlapRef('POST', path, 409, body), {
    todoId: 'todo_existing_1',
    todoTitle: 'Fix parser edge cases',
    todoUrl: 'https://hub.example.com/todos/todo_existing_1',
  });
  assert.equal(transport.publicMutationError('POST', path, 409, JSON.stringify({ code: 'conflict', error: 'internal' })), '');
  assert.equal(transport.planOverlapRef('POST', path, 400, body), undefined);
  assert.equal(transport.planOverlapRef('GET', path, 409, body), undefined);
});
