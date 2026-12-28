import assert from 'node:assert/strict'
import { test } from 'node:test'
import { createClient } from '../lib/client.js'
import { createSecrets } from '../lib/secrets.js'

function seeded(seed) {
  let state = seed | 0
  return (bound) => {
    state ^= state << 13
    state ^= state >>> 17
    state ^= state << 5
    return (state >>> 0) % bound
  }
}

test('forget() during an in-flight resolve() prevents the pre-rotation secret from re-populating the cache', async () => {
  const firstRead = Promise.withResolvers()
  let readCalls = 0
  let currentKey = 'old-revoked-secret-0001'

  const secrets = createSecrets({
    platform: 'darwin',
    run: async () => {
      readCalls++
      if (readCalls === 1) return firstRead.promise
      return `${currentKey}\n`
    },
    now: () => 1_000,
  })

  // Start an async keychain resolve before rotation / 401 forget().
  const inFlight = secrets.resolve('keychain:api')
  assert.equal(readCalls, 1)

  // Key is rotated and another request's 401/403 calls forget().
  currentKey = 'new-rotated-secret-0002'
  secrets.forget()

  // The pre-forget read now finishes with the old secret.
  firstRead.resolve('old-revoked-secret-0001\n')
  const staleValue = await inFlight
  assert.equal(staleValue, 'old-revoked-secret-0001')

  // The old secret must still be tracked for redaction.
  assert.equal(secrets.redact('leaked old-revoked-secret-0001 here'), 'leaked <redacted> here')

  // Next resolve MUST NOT receive the stale pre-forget value from cache.
  const freshValue = await secrets.resolve('keychain:api')
  assert.equal(readCalls, 2, 'must re-read keychain instead of serving stale cached pre-forget value')
  assert.equal(freshValue, 'new-rotated-secret-0002')
})

test('concurrent client 401 forget() while another request resolves a keychain key does not cache the dead key', async () => {
  const profile = {
    id: 'cloud',
    base: 'https://api.example.com',
    prefix: '/v1',
    listPath: '/sessions',
    listLimit: 20,
    auth: 'bearer',
    apiKey: 'keychain:cloud-key',
    headers: {},
    modelHeaders: {},
    modelHeaderPrefix: '',
  }

  let raceCalls = 0
  const staleRead = Promise.withResolvers()
  const reqBResponse = Promise.withResolvers()
  let liveKey = 'secret-live-v1-0000'
  const raceSecrets = createSecrets({
    platform: 'darwin',
    run: async () => {
      raceCalls++
      if (raceCalls === 2) return staleRead.promise
      return `${liveKey}\n`
    },
    now: () => 10_000,
  })
  const raceSent = []
  let fetchCount = 0
  const raceClient = createClient(profile, raceSecrets, {
    fetch: async (_url, init) => {
      fetchCount++
      raceSent.push(init.headers.Authorization)
      if (fetchCount === 1) return reqBResponse.promise
      if (init.headers.Authorization !== 'Bearer secret-live-v2-0000') {
        return new Response(JSON.stringify({ error: { message: 'revoked' } }), { status: 401 })
      }
      return new Response(JSON.stringify({ data: [] }), { status: 200 })
    },
  })

  // reqB reads v1 (call #1) and is in flight on HTTP.
  const reqB = raceClient.listSessions()
  await Promise.resolve()
  await Promise.resolve()

  // Another concurrent resolve starts reading v1 (call #2) before rotation completes.
  raceSecrets.forget()
  const reqA = raceSecrets.resolve('keychain:cloud-key')
  assert.equal(raceCalls, 2)

  // Key rotates to v2 and reqB returns 401 -> calls raceSecrets.forget().
  liveKey = 'secret-live-v2-0000'
  reqBResponse.resolve(new Response(JSON.stringify({ error: { message: 'expired' } }), { status: 401 }))
  await assert.rejects(reqB, /401/)

  // Now reqA's stale pre-rotation read completes with v1.
  staleRead.resolve('secret-live-v1-0000\n')
  assert.equal(await reqA, 'secret-live-v1-0000')

  // reqC runs right after and must pick up v2, NOT cached stale v1.
  const sessions = await raceClient.listSessions()
  assert.deepEqual(sessions, [])
  assert.equal(raceSent.at(-1), 'Bearer secret-live-v2-0000')
})

test('seeded interleaving: arbitrary resolve/forget/rotation completions never poison cache with pre-forget secrets', async () => {
  for (let seed = 1; seed <= 40; seed++) {
    const nextInt = seeded(seed * 8191 + 7)
    let clock = 1_000
    let currentVersion = 1
    const inFlight = []

    const secrets = createSecrets({
      platform: 'darwin',
      now: () => clock,
      run: () => {
        const snapVersion = currentVersion
        const d = Promise.withResolvers()
        inFlight.push({ d, snapVersion })
        return d.promise
      },
    })

    const resolvedPromises = []
    let minAllowedCachedVersion = 1

    for (let step = 0; step < 30; step++) {
      const op = nextInt(5)
      if (op === 0) {
        // Start a resolve.
        resolvedPromises.push(secrets.resolve('keychain:acct'))
      } else if (op === 1 && inFlight.length > 0) {
        // Complete a random in-flight keychain read with the version it observed when started.
        const idx = nextInt(inFlight.length)
        const [{ d, snapVersion }] = inFlight.splice(idx, 1)
        d.resolve(`sec-seed${seed}-v${snapVersion}\n`)
      } else if (op === 2) {
        // Rotate key and forget().
        currentVersion++
        minAllowedCachedVersion = currentVersion
        secrets.forget()
      } else if (op === 3) {
        // Advance clock (sometimes past TTL).
        clock += nextInt(2) === 0 ? 5_000 : 70_000
      } else {
        await Promise.resolve()
      }
      await Promise.resolve()
    }

    // Drain all pre-existing in-flight reads, then verify a fresh resolve after a rotation/forget never sees an older version.
    while (inFlight.length > 0) {
      const { d, snapVersion } = inFlight.shift()
      d.resolve(`sec-seed${seed}-v${snapVersion}\n`)
    }
    await Promise.all(resolvedPromises)

    // Probe: resolve must return a version >= minAllowedCachedVersion (never a pre-forget stale secret).
    const probePromise = secrets.resolve('keychain:acct')
    await Promise.resolve()
    while (inFlight.length > 0) {
      const { d, snapVersion } = inFlight.shift()
      d.resolve(`sec-seed${seed}-v${snapVersion}\n`)
    }
    const probeVal = await probePromise
    const m = /^sec-seed\d+-v(\d+)$/.exec(probeVal)
    assert.ok(m, `seed=${seed}: unexpected value ${probeVal}`)
    const gotVersion = Number(m[1])
    assert.ok(
      gotVersion >= minAllowedCachedVersion,
      `seed=${seed}: cache poisoned with stale pre-forget version v${gotVersion} < v${minAllowedCachedVersion}`,
    )
    assert.equal(secrets.redact(`err: ${probeVal}`), 'err: <redacted>')
  }
})
