import assert from 'node:assert/strict'
import { test } from 'node:test'
import { desktopErrorReader, desktopInputTail } from '../lib/desktop-errors.js'

const at = '2026-01-01T00:00:01Z'
const input = { type: 'USER_INPUT', status: 'DONE', step_index: 4, created_at: at }
const tail = desktopInputTail(input)
const trajectory = { status: 'CASCADE_RUN_STATUS_IDLE', trajectoryId: 'branch-1', stepCount: 6, lastModifiedTime: at }
const error = { type: 'CORTEX_STEP_TYPE_ERROR_MESSAGE', status: 'CORTEX_STEP_STATUS_DONE', stepIndex: 5,
  metadata: { createdAt: at }, errorMessage: { error: { shortError: 'No capacity available', errorCode: 503 } } }

test('Desktop only probes one missing idle step immediately after the exported input', async () => {
  let calls = 0
  const reader = desktopErrorReader(() => assert.fail('no error expected'))
  const fetch = async () => { calls++; return [error] }
  assert.equal(desktopInputTail(), undefined)
  for (const change of [{ type: 'PLANNER_RESPONSE' }, { status: 'CANCELED' }, { step_index: -1 }, { step_index: 1.5 }]) {
    assert.equal(desktopInputTail({ ...input, ...change }), undefined)
  }
  for (const change of [{ stepCount: 7 }, { stepCount: 5 }, { stepCount: null }, { lastUserInputStepIndex: 5 },
    { status: 'CASCADE_RUN_STATUS_RUNNING' }, { status: undefined }]) {
    assert.equal(reader.read('id', true, tail, 'v', { ...trajectory, ...change }, fetch), undefined)
  }
  reader.read('id', false, tail, 'v', trajectory, fetch)
  reader.read('id', true, undefined, 'v', trajectory, fetch)
  assert.equal(calls, 0)
})

test('Desktop ignores mismatched, cancelled, non-error and unconfirmed native tails', async () => {
  for (const response of [undefined, [], [null], [error, error], [{...error, stepIndex: 6}],
    [{ ...error, status: 'CORTEX_STEP_STATUS_CANCELLED' }], [{ ...error, type: 'CORTEX_STEP_TYPE_PLANNER_RESPONSE' }],
    [{ ...error, metadata: { createdAt: '2026-01-01T00:00:00Z' } }], new Error('offline')]) {
    let changed = 0, calls = 0
    const reader = desktopErrorReader(() => changed++)
    const check = () => reader.read('id', true, tail, 'v', trajectory, async () => {
      calls++
      if (response instanceof Error) throw response
      return response
    })
    assert.equal(check(), undefined)
    await Promise.resolve()
    assert.equal(check(), undefined)
    assert.equal(changed, 0)
    assert.equal(calls, 1)
  }
})

test('Desktop invalidates a pending failure when the input, branch, status or connection changes', async () => {
  for (const reset of ['export', 'branch', 'busy', 'offline']) {
    const pending = Promise.withResolvers()
    let changed = 0, calls = 0
    const reader = desktopErrorReader(() => changed++)
    const probe = () => reader.read('id', true, tail, 'v', trajectory, () => { calls++; return pending.promise })
    probe()
    probe()
    assert.equal(calls, 1)
    if (reset === 'offline') reader.clear()
    else reader.read('id', reset !== 'busy', tail, reset === 'export' ? 'new' : 'v',
      reset === 'branch' ? { ...trajectory, trajectoryId: 'branch-2' } : trajectory, async () => [])
    pending.resolve([error])
    await pending.promise
    assert.equal(changed, 0)
  }
})

test('Desktop bounds concurrent history reads and caches an outcome only for the same generation', async () => {
  let changed = 0, calls = 0
  const reader = desktopErrorReader(() => changed++)
  const pending = Promise.withResolvers()
  const probe = (id, version = 'v') => reader.read(id, true, tail, version, trajectory, () => { calls++; return pending.promise })
  for (let i = 0; i < 10; i++) probe(String(i))
  assert.equal(calls, 2)
  pending.resolve([error])
  await pending.promise
  assert.equal(changed, 2)
  assert.equal(probe('0').turn_error_code, 'capacity_unavailable')
  assert.equal(calls, 2)
  assert.equal(probe('0', 'new'), undefined)
  assert.equal(calls, 3)
})

test('Desktop accepts null and proto3 string step indices while rejecting malformed values', async () => {
  for (const [label, trajOverride, stepOverride] of [
    ['null lastUserInputStepIndex', { lastUserInputStepIndex: null }, {}],
    ['string lastUserInputStepIndex and stepCount', { stepCount: '6', lastUserInputStepIndex: '4' }, {}],
    ['string stepIndex on native error', {}, { stepIndex: '5' }],
    ['null stepIndex on native error', {}, { stepIndex: null }],
    ['negative string lastUserInputStepIndex sentinel', { lastUserInputStepIndex: '-1' }, {}],
  ]) {
    let changed = 0, calls = 0
    const reader = desktopErrorReader(() => changed++)
    const t = { ...trajectory, ...trajOverride }
    const s = { ...error, ...stepOverride }
    assert.equal(reader.read('id', true, tail, 'v', t, async () => { calls++; return [s] }), undefined, label)
    await Promise.resolve()
    assert.equal(calls, 1, `${label}: expected fetch call`)
    assert.equal(changed, 1, `${label}: expected changed notification`)
    assert.equal(reader.read('id', true, tail, 'v', t, async () => { calls++; return [s] })?.turn_error_code, 'capacity_unavailable', label)
  }

  // Malformed or mismatched string/boolean indices must still be rejected.
  for (const badTraj of [
    { lastUserInputStepIndex: '5' },
    { lastUserInputStepIndex: 'bad' },
    { lastUserInputStepIndex: '' },
    { lastUserInputStepIndex: true },
  ]) {
    let calls = 0
    const reader = desktopErrorReader(() => assert.fail('unexpected change'))
    assert.equal(reader.read('id', true, tail, 'v', { ...trajectory, ...badTraj }, async () => { calls++; return [error] }), undefined)
    assert.equal(calls, 0, JSON.stringify(badTraj))
  }
  for (const badStep of [{ stepIndex: '6' }, { stepIndex: 'bad' }, { stepIndex: '' }, { stepIndex: true }]) {
    let changed = 0
    const reader = desktopErrorReader(() => changed++)
    reader.read('id', true, tail, 'v', trajectory, async () => [{ ...error, ...badStep }])
    await Promise.resolve()
    assert.equal(changed, 0, JSON.stringify(badStep))
  }
})

test('Desktop releases inflight slot before invoking changed() callback', async () => {
  const first = Promise.withResolvers()
  const second = Promise.withResolvers()
  let thirdStarted = false
  const reader = desktopErrorReader(() => {
    // Synchronous re-list inside changed() must see the freed inflight slot for conversation '2'.
    reader.read('2', true, tail, 'v', trajectory, async () => {
      thirdStarted = true
      return [error]
    })
  })
  reader.read('0', true, tail, 'v', trajectory, () => first.promise)
  reader.read('1', true, tail, 'v', trajectory, () => second.promise)
  first.resolve([error])
  await first.promise
  await Promise.resolve()
  assert.equal(thirdStarted, true)
  second.resolve([])
  await second.promise
})
