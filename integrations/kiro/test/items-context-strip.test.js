import assert from 'node:assert/strict'
import { test } from 'node:test'
import { applyUpdate, flush, transcript } from '../lib/items.js'

const userChunk = (text, extra = {}) => ({
  sessionUpdate: 'user_message_chunk',
  content: { type: 'text', text },
  ...extra,
})

test('replayed multi-chunk assistant user_message_chunk strips split persona-context and preserves whitespace', () => {
  const state = transcript()
  state.stripContext = true
  state.fallbackTs = Date.parse('2025-01-01T00:00:00Z')

  applyUpdate(state, userChunk('<persona-context>\nprivate ', { messageId: 'm1', timestamp: '2025-02-01T10:00:00Z' }), true)
  applyUpdate(state, userChunk('snapshot\n</persona-context>\n\nHello ', { messageId: 'm1', timestamp: '2025-02-01T10:00:01Z' }), true)
  applyUpdate(state, userChunk('world', { messageId: 'm1' }), true)
  applyUpdate(state, userChunk('\n\n', { messageId: 'm1' }), true)
  applyUpdate(state, userChunk('second line', { messageId: 'm1' }), true)
  flush(state)

  assert.equal(state.items.length, 1)
  assert.equal(state.items[0].role, 'user')
  assert.equal(state.items[0].kind, 'text')
  assert.equal(state.items[0].text, 'Hello world\n\nsecond line')
  assert.equal(state.items[0].ts, '2025-02-01T10:00:00.000Z')
})

test('replayed multi-chunk assistant user_message_chunk with only split context blocks is dropped completely', () => {
  const state = transcript()
  state.stripContext = true

  applyUpdate(state, userChunk('<persona-context>\nonly ', { messageId: 'm-empty' }), true)
  applyUpdate(state, userChunk('private state\n</persona-context>\n', { messageId: 'm-empty' }), true)
  applyUpdate(state, userChunk('<persona-view-errors>internal ', { messageId: 'm-empty' }), true)
  applyUpdate(state, userChunk('detail</persona-view-errors>', { messageId: 'm-empty' }), true)
  applyUpdate(state, { sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'Assistant reply' } }, true)
  flush(state)

  assert.equal(state.items.length, 1)
  assert.equal(state.items[0].role, 'assistant')
  assert.equal(state.items[0].text, 'Assistant reply')
})

test('replayed multi-chunk user_message_chunk preserves whitespace when no context tag is present and keeps non-assistant text verbatim', () => {
  const assistant = transcript()
  assistant.stripContext = true
  applyUpdate(assistant, userChunk('Check '), true)
  applyUpdate(assistant, userChunk('the '), true)
  applyUpdate(assistant, userChunk('logs'), true)
  flush(assistant)
  assert.equal(assistant.items.length, 1)
  assert.equal(assistant.items[0].text, 'Check the logs')

  const plain = transcript()
  plain.stripContext = false
  applyUpdate(plain, userChunk('<persona-context>literal '), true)
  applyUpdate(plain, userChunk('user text</persona-context>'), true)
  flush(plain)
  assert.equal(plain.items.length, 1)
  assert.equal(plain.items[0].text, '<persona-context>literal user text</persona-context>')
})
