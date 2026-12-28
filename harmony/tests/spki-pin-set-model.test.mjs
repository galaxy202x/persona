import assert from 'node:assert/strict';
import { createHash } from 'node:crypto';
import { registerHooks } from 'node:module';
import test from 'node:test';

registerHooks({
  resolve(specifier, context, next) {
    if (specifier.startsWith('./') && !specifier.endsWith('.ts') && !specifier.endsWith('.ets') && !specifier.endsWith('.mjs') && context.parentURL?.endsWith('.ts')) {
      return { url: new URL(specifier + '.ts', context.parentURL).href, shortCircuit: true };
    }
    return next(specifier, context);
  }
});

const {
  applyPinAnnouncement,
  buildMeshRouteCandidates,
  isValidSpkiPin,
  normalizePinSet,
  parsePairingLink,
  pinSetMatches
} = await import('../entry/src/main/ets/core/MeshPairing.ts');

/** Deterministic Mulberry32 PRNG for reproducible bounded model checks (REVIEW.md:56-61). */
function createRng(seed) {
  let state = seed >>> 0;
  return {
    nextU32() {
      state = (state + 0x6d2b79f5) >>> 0;
      let t = Math.imul(state ^ (state >>> 15), 1 | state);
      t = (t + Math.imul(t ^ (t >>> 7), 61 | t)) ^ t;
      return ((t ^ (t >>> 14)) >>> 0);
    },
    int(maxExclusive) {
      return this.nextU32() % maxExclusive;
    },
    bool(probability = 0.5) {
      return (this.nextU32() / 0x100000000) < probability;
    },
    pick(items) {
      return items[this.int(items.length)];
    },
    pin(tag) {
      const bytes = Buffer.alloc(32);
      for (let i = 0; i < 32; i += 4) {
        bytes.writeUInt32BE(this.nextU32(), i);
      }
      if (tag) {
        return createHash('sha256').update(bytes).update(String(tag)).digest('base64url');
      }
      return bytes.toString('base64url');
    }
  };
}

/**
 * Independent reference oracle for canonical 32-byte raw base64url SPKI pins.
 * Uses Node's Buffer base64url round-trip instead of MeshPairing's regex so
 * any trailing-bit or alphabet discrepancy is caught directly.
 */
function refIsCanonicalPin(raw) {
  if (typeof raw !== 'string' || raw.length !== 43) return false;
  if (!/^[A-Za-z0-9_-]{43}$/.test(raw)) return false;
  const decoded = Buffer.from(raw, 'base64url');
  return decoded.length === 32 && decoded.toString('base64url') === raw;
}

/** Independent reference oracle for SpkiPinSet normalization. */
function refNormalizePinSet(primary, next = '') {
  const p = typeof primary === 'string' ? primary.trim() : '';
  const n = typeof next === 'string' ? next.trim() : '';
  if (!p) return { primary: '', next: '' };
  if (!n || n === p) return { primary: p, next: '' };
  return { primary: p, next: n };
}

/** Independent reference oracle for dual-pin matching. */
function refPinSetMatches(actual, primary, next = '') {
  const cand = typeof actual === 'string' ? actual.trim() : '';
  const set = refNormalizePinSet(primary, next);
  if (!cand || !set.primary) return false;
  return cand === set.primary || (set.next !== '' && cand === set.next);
}

/** Independent reference oracle for Apple-parity SPKIPinSet.applyingAnnouncement(fp:fpNext:). */
function refApplyPinAnnouncement(primary, next, announcedFp, announcedFpNext) {
  const cur = refNormalizePinSet(primary, next);
  if (!cur.primary) return cur;
  if (typeof announcedFp !== 'string') return cur;
  const fp = announcedFp.trim();
  if (!refIsCanonicalPin(fp)) return cur;

  let fpNext = '';
  if (announcedFpNext !== undefined && announcedFpNext !== null) {
    if (typeof announcedFpNext !== 'string') return cur;
    const trimmed = announcedFpNext.trim();
    if (trimmed !== '') {
      if (!refIsCanonicalPin(trimmed)) return cur;
      fpNext = trimmed;
    }
  }

  if (fp === cur.primary) {
    return refNormalizePinSet(cur.primary, fpNext);
  }
  if (cur.next !== '' && fp === cur.next) {
    return refNormalizePinSet(cur.next, fpNext);
  }
  // Unknown primary pin -> refuse to prevent MITM pin takeover.
  return cur;
}

function refIsIpHost(hostname) {
  const bare = hostname.replace(/^\[|\]$/g, '');
  if (/^\d{1,3}(\.\d{1,3}){3}$/.test(bare)) return true;
  return bare.includes(':');
}

function refPinAppliesDirect(urlText, tlsPort) {
  const parsed = new URL(urlText);
  if (parsed.protocol !== 'https:') return false;
  if (tlsPort > 0) {
    const port = parsed.port ? Number(parsed.port) : 443;
    return refIsIpHost(parsed.hostname) || port === tlsPort;
  }
  return true;
}

/** Independent canonical URL key oracle (does not reuse production canonicalUrlKey). */
function refCanonicalUrlKey(rawUrl) {
  const u = new URL(rawUrl.trim());
  const scheme = u.protocol.toLowerCase();
  const host = u.hostname.toLowerCase();
  const defaultPort = scheme === 'https:' ? '443' : '80';
  const port = u.port && u.port !== defaultPort ? `:${u.port}` : '';
  const path = u.pathname.replace(/\/+$/, '');
  return `${scheme}//${host}${port}${path}/`;
}

/** Independent reference oracle for candidate pin/pinNext assignment & relay isolation. */
function refExpectedCandidatePins(candidateUrl, expectedIsVia, primaryPin, primaryPinNext, tlsPort, viaPins, viaPinNexts) {
  const key = refCanonicalUrlKey(candidateUrl);
  if (expectedIsVia) {
    const parsed = new URL(candidateUrl);
    if (parsed.protocol !== 'https:') return { pin: '', pinNext: '' };
    const vp = (viaPins && viaPins[key]) ? viaPins[key] : '';
    if (!vp) return { pin: '', pinNext: '' };
    const vn = (viaPinNexts && viaPinNexts[key]) ? viaPinNexts[key] : '';
    const norm = refNormalizePinSet(vp, vn);
    return { pin: norm.primary, pinNext: norm.next };
  }
  if (!primaryPin || !refPinAppliesDirect(candidateUrl, tlsPort)) {
    return { pin: '', pinNext: '' };
  }
  const norm = refNormalizePinSet(primaryPin, primaryPinNext);
  return { pin: norm.primary, pinNext: norm.next };
}

function makeMalformedPin(rng, validBase) {
  const kind = rng.int(10);
  switch (kind) {
    case 0: return '';
    case 1: return '   ';
    case 2: return validBase.slice(0, 42); // too short
    case 3: return validBase + 'A'; // too long
    case 4: return validBase.slice(0, 42) + '='; // padded
    case 5: return validBase.slice(0, 10) + '+' + validBase.slice(11); // non-url base64
    case 6: return validBase.slice(0, 10) + '/' + validBase.slice(11); // non-url base64
    case 7: {
      // Non-canonical trailing 2 bits (43rd char not in [AEIMQUYcgkosw048]).
      const nonCanonicalTail = ['B', 'C', 'D', 'F', 'G', 'H', 'J', 'K', 'L', '9', '-', '_'];
      return validBase.slice(0, 42) + rng.pick(nonCanonicalTail);
    }
    case 8: return 12345; // non-string number
    default: return { fp: validBase }; // non-string object
  }
}

function assertPinSetInvariants(state, label) {
  assert.equal(typeof state.primary, 'string', `${label}: primary must be string`);
  assert.equal(typeof state.next, 'string', `${label}: next must be string`);
  if (!state.primary) {
    assert.equal(state.next, '', `${label}: empty primary must not carry next`);
  } else {
    assert.notEqual(state.next, state.primary, `${label}: next must never equal primary`);
  }
  assert.deepEqual(normalizePinSet(state.primary, state.next), state, `${label}: normalizePinSet idempotence`);
}

test('seeded canonical pin validation and normalizePinSet/pinSetMatches parity across 600 samples', () => {
  const rng = createRng(0x50494e31);
  let validCount = 0;
  let invalidTailCount = 0;
  let selfEqualCount = 0;

  for (let i = 0; i < 600; i++) {
    const p1 = rng.pin();
    const p2 = rng.pin();
    assert.equal(isValidSpkiPin(p1), true, `sample ${i}: valid pin rejected`);
    assert.equal(refIsCanonicalPin(p1), true, `sample ${i}: reference rejected valid pin`);
    validCount++;

    // Flip trailing char across all 64 base64url chars periodically.
    const alphabet = 'ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_';
    const tail = alphabet[i % alphabet.length];
    const candidate = p1.slice(0, 42) + tail;
    assert.equal(isValidSpkiPin(candidate), refIsCanonicalPin(candidate), `sample ${i}: tail=${tail}`);
    if (!refIsCanonicalPin(candidate)) invalidTailCount++;

    const rawPrimary = rng.bool(0.15) ? '' : (rng.bool(0.2) ? `  ${p1}  ` : p1);
    let rawNext;
    const mode = rng.int(4);
    if (mode === 0) rawNext = '';
    else if (mode === 1) { rawNext = p1; selfEqualCount++; }
    else if (mode === 2) rawNext = ` ${p2} `;
    else rawNext = p2;

    const got = normalizePinSet(rawPrimary, rawNext);
    const expected = refNormalizePinSet(rawPrimary, rawNext);
    assert.deepEqual(got, expected, `sample ${i}: normalizePinSet mismatch`);
    assertPinSetInvariants(got, `sample ${i}`);

    const attacker = rng.pin();
    for (const probe of [p1, p2, attacker, '', '   ', ` ${p1} `, ` ${p2} `]) {
      assert.equal(
        pinSetMatches(probe, rawPrimary, rawNext),
        refPinSetMatches(probe, rawPrimary, rawNext),
        `sample ${i}: pinSetMatches mismatch for probe=${probe}`
      );
    }
  }

  assert.ok(validCount === 600);
  assert.ok(invalidTailCount >= 400, 'anti-vacuity: non-canonical tails exercised');
  assert.ok(selfEqualCount >= 100, 'anti-vacuity: self-equal pin pairs exercised');
});

test('bounded seeded FSM model: 600 random rotation/soak/cutover/MITM/malformed traces match independent oracle', () => {
  const rng = createRng(0x50494e53);
  const stats = {
    traces: 0,
    steps: 0,
    soaks: 0,
    reStages: 0,
    aborts: 0,
    cutovers: 0,
    chainedCutovers: 0,
    selfEqualCutovers: 0,
    mitmRejected: 0,
    malformedFpRejected: 0,
    malformedFpNextPreservedStaged: 0,
    unpinnedStaysUnpinned: 0
  };

  for (let trace = 0; trace < 600; trace++) {
    stats.traces++;
    const unpinnedStart = trace % 25 === 0;
    const initPrimary = unpinnedStart ? '' : rng.pin();
    const initNext = (!unpinnedStart && rng.bool(0.35))
      ? (rng.bool(0.2) ? initPrimary : rng.pin())
      : '';

    let impl = normalizePinSet(initPrimary, initNext);
    let ref = refNormalizePinSet(initPrimary, initNext);
    assert.deepEqual(impl, ref, `trace ${trace} init`);
    assertPinSetInvariants(impl, `trace ${trace} init`);

    let previousPrimary = impl.primary;
    const stepCount = 14 + rng.int(12); // 14..25 steps per trace (~11,500 transitions total)

    for (let step = 0; step < stepCount; step++) {
      stats.steps++;
      const prevImpl = impl;
      const freshA = rng.pin();
      const freshB = rng.pin();
      const attacker = rng.pin();
      const action = rng.int(10);

      let announcedFp;
      let announcedFpNext;

      if (action === 0) {
        // Soak: stage fresh next pin against current primary.
        announcedFp = prevImpl.primary || freshA;
        announcedFpNext = freshB;
        if (prevImpl.primary) {
          if (prevImpl.next) stats.reStages++;
          else stats.soaks++;
        }
      } else if (action === 1) {
        // Abort / clear staged next pin (empty, null, undefined, or self-equal).
        announcedFp = prevImpl.primary || freshA;
        announcedFpNext = rng.pick(['', null, undefined, prevImpl.primary]);
        if (prevImpl.primary && prevImpl.next) stats.aborts++;
      } else if (action === 2) {
        // Cutover: Hub switches TLS cert to staged fp_next and clears fp_next.
        announcedFp = prevImpl.next || prevImpl.primary || freshA;
        announcedFpNext = rng.pick(['', undefined, null]);
        if (prevImpl.primary && prevImpl.next) stats.cutovers++;
      } else if (action === 3) {
        // Chained cutover: promote staged fp_next -> primary AND immediately stage a fresh fp_next.
        announcedFp = prevImpl.next || prevImpl.primary || freshA;
        announcedFpNext = freshB;
        if (prevImpl.primary && prevImpl.next) stats.chainedCutovers++;
      } else if (action === 4) {
        // Self-equal cutover: fp === next && fp_next === next -> next must normalize to ''.
        announcedFp = prevImpl.next || prevImpl.primary || freshA;
        announcedFpNext = announcedFp;
        if (prevImpl.primary && prevImpl.next) stats.selfEqualCutovers++;
      } else if (action === 5 || action === 6) {
        // MITM: unknown third pin attempts takeover (with empty or attacker next pin).
        announcedFp = attacker;
        announcedFpNext = rng.bool(0.5) ? '' : freshB;
        if (prevImpl.primary) stats.mitmRejected++;
      } else if (action === 7) {
        // Malformed fp (length, bad alphabet, non-canonical trailing bits, non-string).
        announcedFp = makeMalformedPin(rng, freshA);
        announcedFpNext = rng.bool(0.5) ? freshB : '';
        if (prevImpl.primary) stats.malformedFpRejected++;
      } else if (action === 8) {
        // Valid fp, malformed non-empty fp_next -> MUST preserve staged pin without wiping.
        announcedFp = rng.bool(0.5) && prevImpl.next ? prevImpl.next : (prevImpl.primary || freshA);
        announcedFpNext = makeMalformedPin(rng, freshB);
        // Ensure non-empty malformed value so we specifically test non-wiping.
        if (announcedFpNext === '' || announcedFpNext === '   ') {
          announcedFpNext = freshB.slice(0, 42) + 'B';
        }
        if (prevImpl.primary && prevImpl.next) stats.malformedFpNextPreservedStaged++;
      } else {
        // Whitespace-padded valid announcement (trim tolerance).
        const chosenPrimary = rng.bool(0.4) && prevImpl.next ? prevImpl.next : (prevImpl.primary || freshA);
        announcedFp = `  ${chosenPrimary} `;
        announcedFpNext = rng.bool(0.5) ? ` ${freshB}  ` : '   ';
      }

      impl = applyPinAnnouncement(prevImpl.primary, prevImpl.next, announcedFp, announcedFpNext);
      ref = refApplyPinAnnouncement(ref.primary, ref.next, announcedFp, announcedFpNext);

      const ctx = `trace=${trace} step=${step} action=${action}`;
      assert.deepEqual(impl, ref, `${ctx}: implementation diverged from reference model`);
      assertPinSetInvariants(impl, ctx);

      // Hard security invariant: primary can ONLY stay prevImpl.primary or promote prevImpl.next.
      if (!prevImpl.primary) {
        assert.equal(impl.primary, '', `${ctx}: unpinned profile must never adopt pin from hello`);
        assert.equal(impl.next, '', `${ctx}: unpinned profile must never adopt pinNext from hello`);
        stats.unpinnedStaysUnpinned++;
      } else {
        const allowedPrimaries = prevImpl.next ? [prevImpl.primary, prevImpl.next] : [prevImpl.primary];
        assert.ok(
          allowedPrimaries.includes(impl.primary),
          `${ctx}: untrusted primary pin injection (${impl.primary})`
        );
      }

      // Hard security invariant: unknown attacker pin NEVER matches pinSetMatches.
      assert.equal(pinSetMatches(attacker, impl.primary, impl.next), false, `${ctx}: attacker pin matched`);
      if (impl.primary) {
        assert.equal(pinSetMatches(impl.primary, impl.primary, impl.next), true, `${ctx}: primary must match`);
        if (impl.next) {
          assert.equal(pinSetMatches(impl.next, impl.primary, impl.next), true, `${ctx}: next must match`);
        }
      }
      // After cutover from previousPrimary -> new primary without re-staging previousPrimary, old primary stops matching.
      if (previousPrimary && previousPrimary !== impl.primary && previousPrimary !== impl.next) {
        assert.equal(pinSetMatches(previousPrimary, impl.primary, impl.next), false, `${ctx}: retired pin still matched`);
      }
      if (impl.primary !== prevImpl.primary) {
        previousPrimary = prevImpl.primary;
      }
    }
  }

  // Anti-vacuity reachability gates: every modeled transition class must actually execute.
  assert.equal(stats.traces, 600);
  assert.ok(stats.steps >= 8000, `expected >= 8000 steps, got ${stats.steps}`);
  assert.ok(stats.soaks >= 500, `anti-vacuity soaks=${stats.soaks}`);
  assert.ok(stats.reStages >= 200, `anti-vacuity reStages=${stats.reStages}`);
  assert.ok(stats.aborts >= 200, `anti-vacuity aborts=${stats.aborts}`);
  assert.ok(stats.cutovers >= 200, `anti-vacuity cutovers=${stats.cutovers}`);
  assert.ok(stats.chainedCutovers >= 200, `anti-vacuity chainedCutovers=${stats.chainedCutovers}`);
  assert.ok(stats.selfEqualCutovers >= 200, `anti-vacuity selfEqualCutovers=${stats.selfEqualCutovers}`);
  assert.ok(stats.mitmRejected >= 1000, `anti-vacuity mitmRejected=${stats.mitmRejected}`);
  assert.ok(stats.malformedFpRejected >= 500, `anti-vacuity malformedFpRejected=${stats.malformedFpRejected}`);
  assert.ok(stats.malformedFpNextPreservedStaged >= 200, `anti-vacuity malformedFpNextPreservedStaged=${stats.malformedFpNextPreservedStaged}`);
  assert.ok(stats.unpinnedStaysUnpinned >= 200, `anti-vacuity unpinnedStaysUnpinned=${stats.unpinnedStaysUnpinned}`);
});

test('bounded seeded mesh route & relay-isolation model across 550 randomized topologies and 200 link round-trips', () => {
  const rng = createRng(0x4d455348);
  let reverseProxyStripped = 0;
  let directDualPinned = 0;
  let viaDualPinned = 0;
  let viaUnpinnedIsolated = 0;
  let orphanViaNextDropped = 0;

  const primaryPool = [
    'https://hub.example.com/',
    'https://hub.example.com:18662/',
    'https://192.168.10.20:18662/',
    'https://[fd00::20]:18662/',
    'http://192.168.10.20:18660/'
  ];
  const altPool = [
    'https://192.168.10.21:18662/',
    'https://10.0.0.8:18662/',
    'https://alt-proxy.example.com/',
    'https://alt-direct.example.com:18662/',
    'http://192.168.10.21:18660/',
    'https://hub.example.com/'
  ];
  const viaPool = [
    'https://relay-proxy.example.com/',
    'https://203.0.113.10:18662/',
    'https://198.51.100.7:18662/',
    'https://relay-direct.example.com:18662/'
  ];

  for (let i = 0; i < 550; i++) {
    const primaryUrl = rng.pick(primaryPool);
    const tlsPort = rng.pick([0, 18662, 443, 8443]);
    const preserveAltOrder = rng.bool(0.5);

    const primaryPin = rng.bool(0.85) ? rng.pin() : '';
    let primaryPinNext = '';
    if (rng.bool(0.6)) {
      primaryPinNext = rng.bool(0.2) ? primaryPin : rng.pin();
    }

    const altCount = rng.int(4);
    const alts = [];
    for (let a = 0; a < altCount; a++) alts.push(rng.pick(altPool));

    const viaCount = rng.int(4);
    const vias = [];
    const viaPins = {};
    const viaPinNexts = {};
    const orphanViaKeys = new Set();
    for (let v = 0; v < viaCount; v++) {
      const viaUrl = rng.pick(viaPool);
      vias.push(viaUrl);
      const key = refCanonicalUrlKey(viaUrl);
      if (Object.hasOwn(viaPins, key) || Object.hasOwn(viaPinNexts, key)) continue;
      const viaMode = rng.int(5);
      if (viaMode === 0) {
        // Reverse-proxied relay: no via_fp, no via_fp_next.
      } else if (viaMode === 1) {
        // Direct relay with primary via_fp only.
        viaPins[key] = rng.pin();
      } else if (viaMode === 2) {
        // Direct relay with distinct via_fp + via_fp_next.
        viaPins[key] = rng.pin();
        viaPinNexts[key] = rng.pin();
      } else if (viaMode === 3) {
        // Self-equal via_fp_next === via_fp -> pinNext must normalize to ''.
        const vp = rng.pin();
        viaPins[key] = vp;
        viaPinNexts[key] = vp;
      } else {
        // Orphan via_fp_next without via_fp -> must be dropped cleanly.
        viaPinNexts[key] = rng.pin();
        orphanViaKeys.add(key);
      }
    }

    // Independently derive expected direct vs via route classification from inputs (not from c.isVia).
    const expectedDirectKeys = new Set([refCanonicalUrlKey(primaryUrl)]);
    for (const alt of alts) expectedDirectKeys.add(refCanonicalUrlKey(alt));
    const expectedViaKeys = new Set();
    for (const via of vias) {
      const key = refCanonicalUrlKey(via);
      if (!expectedDirectKeys.has(key)) expectedViaKeys.add(key);
    }

    const candidates = buildMeshRouteCandidates(
      primaryUrl, alts, vias, primaryPin, preserveAltOrder, tlsPort, viaPins, primaryPinNext, viaPinNexts
    );

    const seenKeys = new Set();
    let sawVia = false;
    for (const c of candidates) {
      const key = refCanonicalUrlKey(c.url);
      assert.equal(seenKeys.has(key), false, `topology ${i}: duplicate candidate ${key}`);
      seenKeys.add(key);

      const expectedIsVia = expectedViaKeys.has(key);
      assert.ok(
        expectedDirectKeys.has(key) || expectedIsVia,
        `topology ${i}: unexpected candidate URL ${key}`
      );
      assert.equal(c.isVia, expectedIsVia, `topology ${i} url=${c.url}: isVia classification mismatch`);

      if (expectedIsVia) sawVia = true;
      else assert.equal(sawVia, false, `topology ${i}: direct/alt candidate appeared after via candidate`);

      const expected = refExpectedCandidatePins(
        c.url, expectedIsVia, primaryPin, primaryPinNext, tlsPort, viaPins, viaPinNexts
      );
      assert.equal(c.pin, expected.pin, `topology ${i} url=${c.url} isVia=${expectedIsVia}: pin mismatch`);
      assert.equal(c.pinNext, expected.pinNext, `topology ${i} url=${c.url} isVia=${expectedIsVia}: pinNext mismatch`);

      // Universal invariants on every candidate.
      if (!c.pin) {
        assert.equal(c.pinNext, '', `topology ${i} url=${c.url}: pinNext must be empty when pin is empty`);
      } else {
        assert.notEqual(c.pinNext, c.pin, `topology ${i} url=${c.url}: pinNext must differ from pin`);
      }

      // Count actually observed dropped orphan via_fp_next entries.
      if (expectedIsVia && orphanViaKeys.has(key) && c.pin === '' && c.pinNext === '') {
        orphanViaNextDropped++;
      }

      // Strict relay isolation: primary pin/pinNext must NEVER leak onto a via relay.
      if (expectedIsVia && primaryPin) {
        assert.notEqual(c.pin, primaryPin, `topology ${i}: primary pin leaked onto via relay ${c.url}`);
        if (primaryPinNext) {
          assert.notEqual(c.pinNext, primaryPinNext, `topology ${i}: primary pinNext leaked onto via relay ${c.url}`);
        }
        if (c.pin && c.pinNext) viaDualPinned++;
        if (!c.pin) viaUnpinnedIsolated++;
      } else if (!expectedIsVia) {
        if (primaryPin && !c.pin && c.url.startsWith('https://')) reverseProxyStripped++;
        if (c.pin && c.pinNext) directDualPinned++;
      }
    }
    assert.equal(
      seenKeys.size,
      expectedDirectKeys.size + expectedViaKeys.size,
      `topology ${i}: candidate count must match independent direct + via sets`
    );
  }

  assert.ok(reverseProxyStripped >= 100, `anti-vacuity reverseProxyStripped=${reverseProxyStripped}`);
  assert.ok(directDualPinned >= 150, `anti-vacuity directDualPinned=${directDualPinned}`);
  assert.ok(viaDualPinned >= 100, `anti-vacuity viaDualPinned=${viaDualPinned}`);
  assert.ok(viaUnpinnedIsolated >= 150, `anti-vacuity viaUnpinnedIsolated=${viaUnpinnedIsolated}`);
  assert.ok(orphanViaNextDropped >= 100, `anti-vacuity orphanViaNextDropped=${orphanViaNextDropped}`);

  // 200 seeded parsePairingLink -> buildMeshRouteCandidates end-to-end round-trips.
  const hubId = 'b1a33139-db23-4902-b637-76dca6abd714';
  for (let i = 0; i < 200; i++) {
    const fp = rng.pin();
    const hasFpNext = rng.bool(0.7);
    const fpNext = hasFpNext ? (rng.bool(0.2) ? fp : rng.pin()) : '';
    const useProxyPrimary = rng.bool(0.5);
    const primaryUrl = useProxyPrimary ? 'https://hub.example.com' : 'https://192.168.1.40:18662';
    const relayA = 'https://relay-proxy.example.com';
    const relayB = 'https://203.0.113.55:18662';
    const viaFpB = rng.pin();
    const viaFpNextB = rng.bool(0.65) ? (rng.bool(0.2) ? viaFpB : rng.pin()) : '';

    let link = `persona://pair?hub=${hubId}&token=jp_tok_${i}&tls=18662&fp=${fp}` +
      (fpNext ? `&fp_next=${fpNext}` : '') +
      `&url=${encodeURIComponent(primaryUrl)}` +
      `&via=${encodeURIComponent(relayA)}&via=${encodeURIComponent(relayB)}` +
      `&via_fp=&via_fp=${viaFpB}` +
      (viaFpNextB ? `&via_fp_next=&via_fp_next=${viaFpNextB}` : '');

    const parsed = parsePairingLink(link);
    assert.equal(parsed.pin, fp);
    assert.equal(parsed.pinNext, fpNext === fp ? '' : fpNext);
    assert.equal(parsed.viaPins[refCanonicalUrlKey(relayA)], undefined);
    assert.equal(parsed.viaPinNexts[refCanonicalUrlKey(relayA)], undefined);
    assert.equal(parsed.viaPins[refCanonicalUrlKey(relayB)], viaFpB);
    assert.equal(
      parsed.viaPinNexts[refCanonicalUrlKey(relayB)],
      (viaFpNextB && viaFpNextB !== viaFpB) ? viaFpNextB : undefined
    );

    const routes = buildMeshRouteCandidates(
      parsed.baseUrl, parsed.alt, parsed.via, parsed.pin, false, parsed.tlsPort,
      parsed.viaPins, parsed.pinNext, parsed.viaPinNexts
    );
    assert.equal(routes.length, 3);
    assert.equal(routes[0].pin, useProxyPrimary ? '' : fp);
    assert.equal(routes[0].pinNext, useProxyPrimary ? '' : (fpNext === fp ? '' : fpNext));
    assert.equal(routes[1].pin, '');
    assert.equal(routes[1].pinNext, '');
    assert.equal(routes[2].pin, viaFpB);
    assert.equal(routes[2].pinNext, viaFpNextB === viaFpB ? '' : viaFpNextB);
  }
});

test('anti-vacuity mutant selftest: oracle catches MITM acceptance, staged-pin wipe, self-equal leak, and relay pin bleed', () => {
  const rng = createRng(0xdeadbeef);
  const pinA = rng.pin('a');
  const pinB = rng.pin('b');
  const pinC = rng.pin('c');

  // Mutant 1: buggy announcement accepts unknown attacker pin.
  const buggyMitm = (p, n, fp, fpNext) => refNormalizePinSet(fp, fpNext);
  assert.notDeepEqual(
    buggyMitm(pinA, pinB, pinC, ''),
    refApplyPinAnnouncement(pinA, pinB, pinC, ''),
    'oracle must reject MITM primary takeover'
  );

  // Mutant 2: buggy announcement wipes staged next pin when fp_next is malformed.
  const buggyMalformedWipe = (p, _n, fp, _fpNext) => refNormalizePinSet(fp, '');
  assert.notDeepEqual(
    buggyMalformedWipe(pinA, pinB, pinA, 'bad-pin'),
    refApplyPinAnnouncement(pinA, pinB, pinA, 'bad-pin'),
    'oracle must catch malformed fp_next wiping staged pin'
  );

  // Mutant 3: buggy normalize fails to collapse self-equal next pin.
  const buggySelfEqual = { primary: pinA, next: pinA };
  assert.throws(() => assertPinSetInvariants(buggySelfEqual, 'mutant-3'));

  // Mutant 4: buggy relay candidate leaks primary pin onto unpinned via relay.
  const expectedVia = refExpectedCandidatePins('https://relay.example.com/', true, pinA, pinB, 18662, {}, {});
  assert.deepEqual(expectedVia, { pin: '', pinNext: '' });
  assert.notEqual(pinA, expectedVia.pin, 'oracle must reject primary pin bleed onto via relay');
});
