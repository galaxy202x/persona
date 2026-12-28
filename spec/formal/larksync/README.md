# LarkSyncU1 - bounded TLA+ model of larksync tenure, runtime and auth boundaries

This directory is the Wave 7 PR 6 bounded TLA+ module for issue #40625
(Cross-Client Convergence & Rolling Upgrades). It models the stateful
boundaries of `server/internal/modules/lark/larksync`:

- `service_switch.go` and `service_store.go`: `HandOver` admission guards
  (member, separate sync app, unmigrated primary tokens, running run,
  storage size, digest verification), pre-tenure failure rollback with the
  extension restarted and `OwnerBuiltin` intact, interrupted post-tenure
  `HandOver` resume, concurrent `HandOverLostTenure` where the winning hub
  already moved the persisted owner to the extension and advanced the
  generation while the local `HandOver` refuses with zero local writes,
  `TakeBack` stop -> follow + tell -> clear accounts -> digest -> atomic
  `TakeBackLarkSync` -> token-only restart, `attend` with empty accounts
  never restarting the extension, `accountsFor` removed account
  propagation, the monotonic `told{generation, seq}` cursor without
  double-emit, `follow` preserving host `HealthNeedsReauth` and
  chronological chat/full ordering, and `runStore.Commit` refusing late
  commits as `syncrun.ErrRefused`.
- `lark_sync_switch.go` sequence boundary: the PostgreSQL outbox sequence
  starts unused at `last_value=1, is_called=FALSE`, which `readLarkSync`
  reads as `0`. When the extension writes the first row (`theirs=1`), the
  SQL `setval ... WHERE last_value < $1 OR last_value = $1 AND NOT
  is_called` must advance the sequence to `called=TRUE` so the readback is
  `1 == theirs`; otherwise `TakeBack` fails with a digest mismatch. The
  SQL clause sits below the `SwitchStore` interface; the model guards this
  boundary directly through `tnSeqVal`/`tnSeqCalled`/`tnTheirsSeq`,
  `TenureSafe` on `taken_back`, an exact probe, a single-line mutant that
  drops the `OR last_value = $1 AND NOT is_called` branch to reproduce the
  pre-fix failure, and a real-Go `ours=0, theirs=1` trace.
- `service_run.go` and `service_routes.go`: per-binding runtime claim and
  release (`s.held` blocks runs, `ModeFull` and `ModeIM` share `rt.running`),
  `beginRun`/`markRevoked`/`isRevoked` generation fencing, `commitMu`
  serialization against `DeleteLarkSyncCursors` (revoked runs never write
  stale cursors, removed-during-run cleanup never wipes a re-authorized
  binding's cursors, delete-while-running interleavings where an in-flight
  revoked commit writes zero cursors and `tryDropRuntime` waits for both
  `rtActiveRuns == 0` and `~rtPendingDelete`), `flushPendingCursorDelete`
  two-phase semantics (the pending flag blocks runtime drop while
  `DeleteLarkSyncCursors` runs and is then cleared unconditionally on both
  success and error, with failures only logged and never retried, after
  which the runtime may drop or be re-adopted), and the `finishRun` stale
  `AuthorizedAt` guard.
- `service_run.go` token and reminder paths: single-flight `accessToken`
  refresh, `rt.unsaved` flush-first and discard-only-on-`errNoBinding`,
  zero-expiry refresh-only-when-refused, `ErrKindInvalidGrant` fail-closed
  to `HealthNeedsReauth`, `keepGrants` 5-minute retry backoff, `remind`
  14/7/1-day dedup keyed by `RemindedFor` and expiry (`days <= 0`) ->
  `HealthNeedsReauth`. Stale pending authorization cleanup is modelled in
  the `auth` component (`PendingPrunedExpired`), not as a dead token
  variable.
- `service_run.go`, `service_connector.go` and `service.go`: `tickOnce`
  member and extension gates, periodic outbox pruning (skipped or failed
  pruning does not stop the due scan; full-before-IM priority continues
  into clean/failed run outcomes), `KBKick` only after a clean run and
  commit, `Changes` monotonic outbox cursor pagination, `Status` rollup
  (`StateNotConfigured`/`StateNotSignedIn`/`StateOK`),
  `bindingSyncHealth`/`bindingHealth` reconnect and disabled projection,
  `observe`/`endFailure`/`failedSteps` partial-run recovery with
  `stepUnknown="*"` overflow, and `botScopesVerified`/
  `clearDegradedIfVerified` (including `degraded_noauth` keeping
  `scScopesOK=FALSE`).
- `service_auth.go`, `service_register.go` and `meeting_grant.go`: pending
  auth expiry cleanup, browser callback state and owner checks (the
  wrong-owner drop requires `auScopedGrant=TRUE`), ordinary OAuth/device
  adopt enabling new or never-run bindings while a disabled binding with
  `LastRunAt` set (`auHasRun=TRUE`) is not automatically re-enabled,
  device poll terminal outcomes, `OwnerToken` scope checks, `AskOwner`
  connected join -> replace -> last-waiter stop sequence, forwarded-page
  owner rejection, meeting grants not enabling daily sync, and
  registration begin/poll terminal states.

The model selects one of five disjoint components (`tenure`, `runtime`,
`token`, `sched`, `auth`) in `Init`, so the reachable state space is the
sum of the component machines (2114 distinct states in the full graph,
well below 15,000). `Strict = TRUE` models the current Go guards;
`Strict = FALSE` is the Gate 3 ablation that lets `HandOver` commit despite
a digest mismatch and is rejected by TLC through `TenureSafe`.

## Invariants

- `TypeOK`: closed domains for every variable.
- `TenureSafe`: ownership, tenure generation, digest gate, concurrent
  lost-tenure winner state, told cursor accounting (`toldSeq = baseSeq +
  emitted`), follow health/order preservation, takeback/attend restart
  rules, late-commit refusal and the unused-sequence `setval` readback
  equality.
- `RuntimeSafe`: single active run, holdRuns claim refusal, generation
  fencing, stale cursor prohibition, reauthorized cursor preservation,
  cursor-delete and refresh pins, unconditional pending-flag clear on
  delete error, delete-while-running `commitMu` interleaving and active-run
  drop pinning, and stale finish health preservation.
- `TokenSafe`: single-flight refresh attempts, persisted rotated token,
  unsaved token retention/discard rules, zero-expiry behavior, invalid
  grant fail-closed, grant backoff and reminder dedup/expiry. Every
  remaining conjunct is non-tautological and has a directed single-line
  mutant that kills `TokenSafe`.
- `SchedSafe`: tick gates, prune-skip/prune-error due continuation, due
  priority, KB kick gating, outbox cursor monotonicity, status rollup,
  health projection, partial failure recovery, unknown-step overflow and
  approval promotion rules.
- `AuthSafe`: pending auth lifetime, scoped callback guard, adopt enable
  rules, callback and poll outcomes, owner token scope checks, owner-ask
  connected join/replace/stop rules, and registration terminal retention.

`AllSafe` is the conjunction of `TypeOK` and the five component safety
invariants.

## Files

- `LarkSyncU1.tla`: the bounded TLA+ specification.
- `module.json`: harness descriptor (base configs, 64 exact BFS-minimal
  reachability probes, Gate 3 ablation, 66 single-line directed mutants,
  trace list).
- `cfg/`: base configs (`normal`, `fault`, `deadlock`, `graph`, `ablate`)
  and one `probe_*.cfg` per reachability probe.
- `traces/`: 45 real Go JSONL trace files (113 full-state checkpoints)
  exported by `TestLarkSyncTraceExport` in
  `server/internal/modules/lark/larksync/larksync_formal_trace_test.go`.

## Intentional finite abstractions and interface boundaries

- Polling intervals are abstracted to the finite set `{0, 5, 10}` in the
  TLA+ model. The real `+5` accumulation (5 -> 10 -> 15) and registration
  region-switch continuation are exercised by the Go Rapid suite.
- `checkWriter` route authorization and the global `holdRuns` lock outside
  a single runtime are covered by the Go tests rather than separate TLA+
  components.
- The PostgreSQL SQL sequence clause in `lark_sync_switch.go` lives below
  the `SwitchStore` interface; TLA+ and its directed mutant guard the
  boundary contract, while the real-Go trace exercises the production
  `TakeBackLarkSync` flow through the in-memory store.

## Running

The lane is local opt-in and is not wired into hosted CI. It requires
JDK 17+ and the pinned `tla2tools.jar` v1.7.4 (SHA-256
`936a262061c914694dfd669a543be24573c45d5aa0ff20a8b96b23d01e050e88`):

```sh
TLA2TOOLS_JAR=/path/to/tla2tools.jar bash scripts/ci/verify_formal_larksync.sh
```

Useful flags: `--tamper-selftest`, `--no-tamper-selftest`,
`--skip-mutants`. `TLA_JAR` is accepted as a fallback jar path; `TMPDIR`
and `WORK` are canonicalized and unsafe characters are rejected;
`JAVA_TOOL_OPTIONS` gets a last-wins private `java.io.tmpdir`.

The Rapid property suite lives in
`server/internal/modules/lark/larksync/larksync_formal_rapid_test.go` and
runs through `go test ./internal/modules/lark/larksync -run '^TestRapid'`
(also exercised with `-short` and explicit `-rapid.seed` values).

Base revision: `f67eb0f62a734dbbab95733cbd21046b28a7f09b`.
