import test from 'node:test';
import assert from 'node:assert/strict';
import {requireManagerList, resolveManagerScope} from '../entry/src/main/ets/core/ScopePolicy.ts';
test('implicit and explicit default picks use one cache and write owner',()=>{
 assert.equal(resolveManagerScope('', 'personal', ['personal','work']), 'personal');
 assert.equal(resolveManagerScope('personal', 'personal', ['personal','work']), 'personal');
});
test('a changed server default does not redirect an explicit assistant',()=>{
 assert.equal(resolveManagerScope('personal','work',['personal','work']),'personal');
 assert.equal(resolveManagerScope('removed','work',['personal','work']),'work');
});
test('an incomplete roster cannot admit manager-owned work',()=>{
 assert.throws(()=>resolveManagerScope('', '', ['personal']));
 assert.throws(()=>resolveManagerScope('', '   ', ['personal']));
 assert.throws(()=>resolveManagerScope('work', 'missing', ['work']));
});
test('an empty roster on a fresh or external-assistant Hub falls back to its advertised default',()=>{
 assert.equal(resolveManagerScope('', 'assistant', []), 'assistant');
 assert.equal(resolveManagerScope('assistant', 'assistant', []), 'assistant');
 assert.equal(resolveManagerScope('', ' assistant ', []), 'assistant');
 assert.throws(()=>resolveManagerScope('', '', []));
 assert.throws(()=>resolveManagerScope('', '   ', []));
});
test('malformed or missing managers roster values are rejected before empty-roster fallback',()=>{
 for (const invalid of [undefined, null, {}, '[]', 42, true]) {
  assert.throws(()=>requireManagerList(invalid), /invalid_manager_roster/);
 }
 assert.deepEqual(requireManagerList([]), []);
 assert.deepEqual(requireManagerList([{id:'assistant'}]), [{id:'assistant'}]);
});
