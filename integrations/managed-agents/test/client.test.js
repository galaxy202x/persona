import assert from 'node:assert/strict'
import { test } from 'node:test'
import { createClient } from '../lib/client.js'
import { parseConfig } from '../lib/config.js'
import { createSecrets } from '../lib/secrets.js'

test('client replaces case-insensitive profile headers for Accept, Content-Type, and model_headers', async () => {
  const { profiles, problems } = parseConfig({
    profiles: [{
      id: 'lab',
      mode: 'self',
      base_url: 'http://127.0.0.1:9999',
      api_key: 'env:MA_KEY',
      headers: {
        accept: 'text/plain',
        'content-type': 'text/plain',
        'x-user-model-header-openai-key': 'stale-placeholder',
      },
      model_headers: {
        'OpenAI-Key': 'env:BYOK_KEY',
      },
    }],
  })
  assert.deepEqual(problems, [])
  const secrets = createSecrets({ env: { MA_KEY: 'ma-secret', BYOK_KEY: 'byok-secret' } })
  const seen = []
  const client = createClient(profiles[0], secrets, {
    fetch: async (url, init) => {
      seen.push({ url: String(url), headers: init.headers })
      if (String(url).includes('/events/stream')) {
        return new Response(new ReadableStream({ start(c) { c.close() } }), { status: 200 })
      }
      return new Response(JSON.stringify({ data: [] }), { status: 200, headers: { 'Content-Type': 'application/json' } })
    },
  })

  await client.sendEvents('s1', [{ type: 'user.message', content: [{ type: 'text', text: 'hi' }] }])
  const postHeaders = seen[0].headers
  assert.equal(Object.keys(postHeaders).filter((k) => k.toLowerCase() === 'content-type').length, 1)
  assert.equal(Object.keys(postHeaders).filter((k) => k.toLowerCase() === 'accept').length, 1)
  assert.equal(Object.keys(postHeaders).filter((k) => k.toLowerCase() === 'x-user-model-header-openai-key').length, 1)
  const postNormalized = new Headers(postHeaders)
  assert.equal(postNormalized.get('content-type'), 'application/json')
  assert.equal(postNormalized.get('accept'), 'application/json')
  assert.equal(postNormalized.get('x-user-model-header-openai-key'), 'byok-secret')

  await client.stream('s1', () => {})
  const streamHeaders = seen[1].headers
  assert.equal(Object.keys(streamHeaders).filter((k) => k.toLowerCase() === 'accept').length, 1)
  assert.equal(new Headers(streamHeaders).get('accept'), 'text/event-stream')
})

test('listAllSessions follows fresh next_page across empty filtered pages and bounds repeating empty cursors', async () => {
  const { profiles } = parseConfig({ profiles: [{ id: 'lab', mode: 'self', base_url: 'http://127.0.0.1:9999', api_key: 'env:K' }] })
  const secrets = createSecrets({ env: { K: 'secret-val' } })

  // 1. An empty filtered page with a fresh next_page cursor must continue to later pages instead of returning complete:true early.
  const pages = [
    { data: [], next_page: 'cursor-2', has_more: true },
    { data: [{ id: 's-page2', status: 'idle', title: 'Older session' }], has_more: false },
  ]
  const requested = []
  const c1 = createClient(profiles[0], secrets, {
    fetch: async (url) => {
      requested.push(new URL(url).searchParams.get('page'))
      return new Response(JSON.stringify(pages.shift()), { status: 200 })
    },
  })
  const r1 = await c1.listAllSessions()
  assert.deepEqual(requested, [null, 'cursor-2'])
  assert.equal(r1.complete, true)
  assert.deepEqual(r1.sessions.map((s) => s.id), ['s-page2'])

  // 2. A repeating cursor on empty pages must stop via seenPages and report complete:false.
  let loopCalls = 0
  const c2 = createClient(profiles[0], secrets, {
    fetch: async () => {
      loopCalls++
      return new Response(JSON.stringify({ data: [], next_page: 'stuck-empty', has_more: true }), { status: 200 })
    },
  })
  const r2 = await c2.listAllSessions({ maxPages: 10 })
  assert.equal(loopCalls, 2)
  assert.equal(r2.complete, false)
  assert.deepEqual(r2.sessions, [])
})

test('listAllSessions and listEvents report complete:false when has_more is true without next_page', async () => {
  const { profiles } = parseConfig({ profiles: [{ id: 'lab', mode: 'self', base_url: 'http://127.0.0.1:9999', api_key: 'env:K' }] })
  const secrets = createSecrets({ env: { K: 'secret-val' } })

  const client = createClient(profiles[0], secrets, {
    fetch: async (url) => {
      if (String(url).includes('/events')) {
        return new Response(JSON.stringify({ data: [{ id: 'ev-1', type: 'agent.message' }], has_more: true }), { status: 200 })
      }
      return new Response(JSON.stringify({ data: [{ id: 's-1', status: 'idle' }], has_more: true }), { status: 200 })
    },
  })

  const sessions = await client.listAllSessions()
  assert.equal(sessions.complete, false)
  assert.deepEqual(sessions.sessions.map((s) => s.id), ['s-1'])

  const events = await client.listEvents('s-1')
  assert.equal(events.complete, false)
  assert.deepEqual(events.events.map((e) => e.id), ['ev-1'])
})
