# ScheduleRuntimeU1 - bounded TLA+ model of the schedule runtime and DST next-fire rules

This directory is the Wave 7 Domain 2 bounded TLA+ module for issue #40625
(Cross-Client Convergence & Rolling Upgrades). It models the scheduled-task
runtime and DST next-fire state machines of
`server/internal/assistant/schedule`:

- `lifecycle` maps `planDue`, `Task.Started`, `DisabledTransition`,
  `Rearm`, `NewScheduledDispatchWait`, durable wait claiming,
  `dispatchKernel.permission`, `DeleteTaskFrom` and `RunTaskNow`: one-shot
  admission consumes `Enabled`, an interval advances `At` past the planned
  clock, claims and fires are deduplicated per occurrence, pause/resume,
  manual run and delete fence stale claims by the occurrence-start anchor and
  mode, stale waits drop without firing, and one-shot re-arm starts a new
  occurrence. Task edits (`editTask`, `CheckTask`) are exercised by the trace
  and rapid suites rather than a separate lifecycle TLA action; the only TLA
  edit transition is the CAS concurrent title edit.
- `retry` maps `schedulebackoff.Apply`/`Active`/`ClampNext` and
  `scheduledrun.RetryCancelled`: deterministic failure backoff grows 5m then
  10m (two 5-minute slots), dispatch requires backoff-deadline admission, success
  resets the backoff, pause/resume and one-shot re-arm reset it, and an
  automatic retry is allowed only when the task is not deleted, its mode
  still accepts the retry, and no proven newer run followed the failure. A
  newer run is proving only when its status is not `skipped` and it has a
  session ID or `DeliveryUnknown`; skipped or unproven newer rows do not
  cancel the retry, and proof is monotonic across repeated newer rows: once a
  proving row is recorded, later skipped/unproven rows cannot overwrite it
  (only a fresh failure or successful settle clears it), matching
  `scheduledrun/retry.go`'s full-history scan.
- `cas` maps `mergeTasksDelta` revision compare-and-swap and
  `verifyDispatch`/`commitDue` stale rejection: a concurrent title edit and a
  stale writer that records a run outcome merge onto the fresh title without
  clobbering it, a direct commit requires a fresh revision, and a stale
  revision is rejected with the schedule marked unloaded until reload.
- `settle` maps `ScheduleRun.settle`, `recordedPhase` and `phaseOvertaken`:
  a run progresses through running and unconfirmed to one terminal outcome,
  and a terminal outcome is never overwritten by late progress.
- `calendar` maps the abstract next-fire shape of `Task.Next`,
  `schedulebackoff.NextDailyRun` and `cronrule.Rule.Next` around spring-forward
  and fall-back transitions: daily and 30-minute cron occurrences move strictly
  forward, a daily rule fires at most once per abstract civil day, and the
  encoded slot policy allows the fourth candidate only in `plain` mode while
  excluding it in `spring`/`fall` mode (abstract gap and repeated-second-pass
  wrong candidates). Exact IANA wall-clock instants, gap shifting and
  first-pass-only repeated-hour selection are validated by the Go rapid oracle
  and trace scenarios, not computed by the TLA slot abstraction.

The model is a bounded specification and trace-refinement harness, not a
replacement for the Go tests. The JSONL traces are produced by real calls to
the production functions and are checked against the TLC transition graph.
The repository keeps Wave 3+ formal modules directly under
`spec/formal/<module>/` (for example `spec/formal/supervisequeue` and
`spec/formal/clientop`), so this module follows that convention.

- Base revision: `origin/main` @ `431394405b8cc61749548bfc9680f9d4e2ef4d81`.
- Checker: TLC `tla2tools.jar` **v1.7.4** (official release), SHA-256
  `936a262061c914694dfd669a543be24573c45d5aa0ff20a8b96b23d01e050e88` on
  OpenJDK 21.0.13.1.
- Lane: local opt-in only, invoked by
  `/bin/bash scripts/ci/verify_formal_schedule.sh`. It is not wired into any
  hosted GitHub Actions workflow, adds no production file, commits no `.jar`
  or other binary, installs no tool, and keeps `.github/workflows/`,
  `scripts/ci/verify_dual_track.sh` and
  `docs/operations/dual-track-verification.md` untouched.

## Files

- `ScheduleRuntimeU1.tla` - the bounded state machine with five disjoint
  components selected in `Init`.
- `cfg/normal.cfg` - happy path (`Init`, `NormalNext`: ticks, plan/claim/fire,
  settle success, pause/resume, one-shot re-arm, failure backoff and retry,
  direct CAS commit, unconfirmed and daily/cron fires; no delete, manual-run,
  stale, reload or failure-settle edges), `AllSafe`, deadlock checked.
- `cfg/fault.cfg` - full graph (`Init`, `Next`) including every failure,
  delete, manual-run, stale drop, retry cancellation, stale CAS and terminal
  settlement edge, `AllSafe`, deadlock checked.
- `cfg/deadlock.cfg` - full graph with no invariant, only TLC's deadlock
  detector.
- `cfg/graph.cfg` - full graph dump for independent reachability and
  refinement.
- `cfg/ablate.cfg` - ablation `Strict = FALSE`; TLC must violate `AllSafe`.
- `cfg/probe_*.cfg` - twenty-seven BFS-minimal reachability probes (negated
  targets).
- `module.json` - shared harness descriptor (configs, invariants, required
  actions, probes, ablation, invariant config template, thirty-four single-line
  mutants and the trace list).
- `traces/` - twenty-seven real Go scenario traces (141 checkpoints),
  regenerated by `TestScheduleRuntimeTraceExport` in
  `server/internal/assistant/schedule/schedule_runtime_trace_test.go`; the
  runner verifies they match a fresh run byte-for-byte.

The shared gates, TLC classifier, graph parser, probe replay and trace
validator live in `spec/formal/harness/` and are reused directly; no harness
code is copied here. The companion pure-Go independent-oracle property tests
live in `server/internal/assistant/schedule/schedule_runtime_rapid_test.go`.

## State abstraction and exact bounds

The model keeps the bounded runtime fields and the outcome of the last
explicit production transition for each component:

| Component | TLA variables | Source in real Go |
| --- | --- | --- |
| `lifecycle` | `lClock` (0..3 slots), `lRepeat` (`once`/`interval`), `lEnabled`, `lDeleted`, `lAt`/`lLastRun` (0..4/0..3 slots), `lPhase` (`idle`/`pending`/`claimed`/`done`/`failed`), `lOccurrence` (0..2), `lClaimedSet`/`lFiredSet`, `lClaimCount`/`lFiredCount` (0..3), `lPlanAnchor`/`lPlanAt` | `planDue`, `Task.Started`/`ended`/`Done`, `DisabledTransition`, `Rearm`, `NewScheduledDispatchWait`, durable wait claim, `dispatchKernel.permission`, `DeleteTaskFrom`, `RunTaskNow` |
| `retry` | `rClock` (0..3 five-minute slots), `rRepeat`, `rEnabled`, `rDeleted`, `rFails` (0..2), `rBackoffUntil` (0..5), `rFailClock`, `rAdmitted`/`rAdmittedAt`, `rRetryState` (`none`/`pending`/`done`/`cancelled`), `rRetries`/`rFailures` (0..2), `rLaterRunAt`, `rLaterEvidence` (`none`/`skipped`/`unproven`/`session`/`delivery_unknown`), `rLaterProven` (monotonic proof flag) | `schedulebackoff.Apply`/`Reset`/`Active`/`ClampNext`/`Delay`, `scheduledrun.RetryCancelled`, `DisabledTransition`, one-shot re-arm via `editTask` |
| `cas` | `cStoreRev`/`cWriterRev`/`cWrites` (0..2), `cStoreTitle`/`cBaseTitle` (`v1`/`v2`), `cStoreStatus`/`cBaseStatus`/`cTargetStatus` (`none`/`ok`/`failed`), `cTitleEdited`, `cStaleMerges` (0..2), `cLoaded`, `cStaleRejects` (0..2) | `mergeTasksDelta`, `Schedule.commitDue`, `Schedule.verifyDispatch`, `settingRevisionCAS` conflict/reload contract |
| `settle` | `sPhase` (`accepted`/`running`/`unconfirmed`/`succeeded`/`failed`/`skipped`), `sSeen` subset of terminal outcomes | `ScheduleRun.settle`, `recordedPhase`, `phaseOvertaken`, `mergeRunsDelta` |
| `calendar` | `kZone` (five IANA names), `kMode` (`plain`/`spring`/`fall`), `kRule` (`daily`/`cron30`), `kLastFire`/`kNextFire` (0..4 slots), `kFireCount` (0..4), `kFiredSlots` subset 1..4, `kFiredDays` subset 0..3 | `Task.Next`, `schedulebackoff.NextDailyRun`, `cronrule.Rule.Next`/`WallInstant`, `cronrule` gap/repeated-hour policy |

Bounds:

- Five active components selected in `Init`: 2 lifecycle initial states (once
  or interval), 2 retry initial states, 1 CAS, 1 settle, and 22 calendar
  initial states (11 valid zone/mode combinations times two rules), for 28
  initial states total.
- Lifecycle is bounded at two occurrences and two clock steps after the
  initial slot; interval width is one slot (the trace scenario uses
  `every_minutes = 60`), and once re-arm starts a second occurrence at
  `clock + 1`.
- Retry is bounded at two consecutive deterministic failures (5m then 10m,
  the exact `schedulebackoff.Delay(1)` and `Delay(2)` values), two retry
  attempts in the counter domain, and the five newer-run evidence kinds
  (`none`, `skipped`, `unproven`, `session`, `delivery_unknown`) with a
  monotonic `rLaterProven` proof bit; only `session` and `delivery_unknown`
  set proof, and a later `skipped`/`unproven` row cannot clear it. Proof is
  reset only by a fresh failure or successful settle. Later failures and the
  long-horizon cap are covered by the Go rapid tests and the existing
  `schedulebackoff` tests.
- CAS is bounded at two row revisions and one conflicting concurrent edit.
- Calendar uses four abstract occurrence slots per zone/mode/rule. Slot 4 is
  a valid fourth fire for `plain` mode and is forbidden by `KSlotValid` in
  `spring`/`fall` mode, where it represents the abstract gap or repeated
  second-pass wrong candidate; `spring`/`fall` progress `1->2->3->0` and
  `plain` progresses `1->2->3->4->0`. The real UTC instants and exact IANA
  transition dates are validated by the rapid oracle and trace scenarios, not
  encoded as a large date table in TLA.
- Time is abstracted to bounded integer slots; exact wall-clock values,
  `time.Sleep`, SQL transaction isolation and goroutine interleaving are not
  modeled.

The full graph has 7260 distinct states, 37073 edges and 28 initial states.
The normal graph has 419 distinct states (1075 generated).

## Safety invariants (`AllSafe`)

| Invariant | Meaning |
| --- | --- |
| `TypeOK` | every variable stays in its closed bounded domain |
| `FireSafe` | claim/fire counts equal their distinct sets; fired occurrences are claimed; claimed occurrences are within the planned occurrence bound; one fire per claimed occurrence |
| `ProgressSafe` | an interval task with a planned occurrence keeps `At > LastRun`; only a fired occurrence can reach done/failed |
| `OneShotSafe` | a one-shot occurrence in pending, claimed, done or failed keeps `Enabled = FALSE` until explicit re-arm returns it to idle |
| `FenceSafe` | an executing occurrence matches the occurrence-start anchor, live mode, delete state and one-shot schedule time; a deleted task stays disabled and idle |
| `BackoffSafe` | failure counters and deadline obey the 5m/10m schedule; admission never precedes the backoff deadline; success/resume clears failures and deadline |
| `RetryDoneSafe` | a dispatched retry is not deleted, was admitted (`rAdmitted`) and reached the backoff deadline (`rClock >= rBackoffUntil`; `BackoffSafe` bounds `rAdmittedAt`), has no proving newer row anywhere in the post-failure history (monotonic `rLaterProven`; a later skipped/unproven row cannot overwrite an earlier proof), and matches the live once/interval mode |
| `RetryCancelledSafe` | a cancelled retry satisfies deleted, monotonic proven newer-run evidence (any session or delivery-unknown row after the failure) or wrong-mode evidence |
| `RetryCountSafe` | retries never exceed failures and bounded counters stay in domain |
| `RevisionSafe` | store revision equals accepted writes and no writer snapshot is ahead of the store |
| `MergeSafe` | a concurrent title edit is preserved on replay and a stale replay records a non-empty status |
| `StaleTickSafe` | a stale verify unloads the schedule with a stale snapshot and rejection count; reload restores a fresh snapshot |
| `TerminalSafe` | at most one terminal outcome is ever recorded and matches the current terminal phase; nonterminal phases have no recorded outcome |
| `CalendarSafe` | next fire advances strictly, fire count equals distinct slots, daily fires equal distinct civil days, and every next or fired slot is valid for the mode (`KSlotValid`: slot 4 only in `plain`, never in `spring`/`fall`) |

No invariant is tautological or lockstep-only: each relates state variables
that are updated by different transitions, and the Gate 4 matrix proves each
one can be violated by a one-line mutation in a real transition action.

## Source anchors

Symbol names are the durable anchors; line numbers move as `main` advances.

| Area | Production anchor in `server/internal/assistant/schedule` |
| --- | --- |
| due planning, one-shot/interval progress, until and skip | `kernel_due.go` - `Task.Next`, `NextRunActive`, `CalendarDue`, `advanceInterval`, `Schedule.planDue` |
| started/ended state and backoff | `kernel_state.go` - `Task.Started`, `ended`, `recordedPhase`, `phaseOvertaken`, `ScheduleRun.settle`; `kernel_retry.go` - `RetryCancelled`; `schedulebackoff` package |
| dispatch wait identity, claim and permission fence | `schedule_dispatch.go` - `NewScheduledDispatchWait`, `newOccurrenceWait`, `scheduledDispatchDecision`; `kernel_dispatch.go` - `dispatchKernel.permission`, `transientPreDeliveryStillDue`; `execution_mode.go` - `occurrenceStart`, `dispatchDefinition`; `delayed_waits.go` - `ClaimDelayedWait`, `CompleteDelayedWait` |
| lifecycle edits | `schedule.go` - `DisabledTransition`, `Rearm`, `editTask`, `DeleteTaskFrom`, `RunTaskNow`; `schedule_skip_next.go` - `keepSkipFrom`, `skipMatches`, `ConsumeOwnerSkip` |
| CAS revision and replay | `schedule_cas.go` - `mergeTasksDelta`, `mergeRunsDelta`, `saveTasksAndRunsCASLocked`, `saveRunsCandidateReplayLocked`; `kernel_admission.go` - `commitDue`, `verifyDispatch` |
| DST next-fire rules | `schedule_cron.go` - `ParseCron`, `cronNext`; `schedulebackoff/cadence.go` - `NextDailyRun`; `cronrule/cronrule.go` - `Rule.Next`, `WallInstant` |

## Four anti-vacuity gates

### Gate 1 - base TLC runs (normal / fault / deadlock)

- `normal`: `AllSafe`, 0 errors, 0 deadlocks, 419 distinct states (1075
  generated).
- `fault`: full graph, `AllSafe`, 0 errors, 0 deadlocks, 7260 distinct states
  (37101 generated).
- `deadlock`: full graph, no invariant, 0 errors, 0 deadlocks, 7260 distinct
  states (37101 generated).

### Gate 2 - reachability probes and independent graph check

The shared harness parses the exported DOT graph itself, checks that every
required action has edges and every state is reachable, BFS-computes the
shortest witness for each probe, and replays each TLC counterexample over the
parsed graph. Every probe must land on its target and be BFS-minimal. The BFS
path and TLC witness are both shown because equal-length BFS ties are
resolved independently by the harness and by TLC:

| Probe | Target | BFS min | BFS path | TLC witness |
| --- | --- | ---: | --- | --- |
| `OncePlanned` | once task planned pending at slot 1 | 2 | `LTick, LPlanDue` | `LTick, LPlanDue` |
| `OnceFired` | once occurrence claimed and fired | 4 | `LTick, LPlanDue, LClaimOccurrence, LFireOccurrence` | `LTick, LPlanDue, LClaimOccurrence, LFireOccurrence` |
| `OnceCompleted` | once occurrence settled done | 5 | `LTick, LPlanDue, LClaimOccurrence, LFireOccurrence, LSettleOK` | `LTick, LPlanDue, LClaimOccurrence, LFireOccurrence, LSettleOK` |
| `OnceRearmed` | once done task re-armed idle at slot 2 | 6 | `LTick, LPlanDue, LClaimOccurrence, LFireOccurrence, LSettleFail, LReArmOnce` | `LTick, LPlanDue, LClaimOccurrence, LFireOccurrence, LSettleOK, LReArmOnce` |
| `IntervalReplanned` | interval second occurrence planned at slot 3 | 7 | `LTick, LPlanDue, LClaimOccurrence, LFireOccurrence, LSettleFail, LTick, LPlanDue` | `LTick, LPlanDue, LTick, LClaimOccurrence, LFireOccurrence, LSettleOK, LPlanDue` |
| `IntervalPaused` | interval planned occurrence paused pending | 3 | `LTick, LPlanDue, LPause` | `LTick, LPlanDue, LPause` |
| `ManualRunFenced` | manual run moved anchor before stale fire | 5 | `LTick, LPlanDue, LClaimOccurrence, LTick, LManualRun` | `LTick, LPlanDue, LTick, LClaimOccurrence, LManualRun` |
| `StaleDropped` | paused pending occurrence dropped to idle | 4 | `LTick, LPlanDue, LPause, LDropStale` | `LTick, LPlanDue, LPause, LDropStale` |
| `TaskDeleted` | planned task deleted and idle | 3 | `LTick, LPlanDue, LDelete` | `LTick, LPlanDue, LDelete` |
| `RetryBackedOff` | first deterministic failure arms 5m backoff | 1 | `RFailRun` | `RFailRun` |
| `RetryAdmitted` | backoff elapsed and occurrence admitted | 3 | `RFailRun, RTick, RAdmitAfterBackoff` | `RFailRun, RTick, RAdmitAfterBackoff` |
| `RetryDone` | interval retry admitted after the 5m backoff deadline | 4 | `RFailRun, RTick, RAdmitAfterBackoff, RRetryAttempt` | `RFailRun, RTick, RAdmitAfterBackoff, RRetryAttempt` |
| `RetryCancelledDeleted` | deleted task cancels its retry | 3 | `RFailRun, RDelete, RCancelRetry` | `RFailRun, RDelete, RCancelRetry` |
| `RetryCancelledRearmed` | re-armed one-shot cancels its retry | 3 | `RFailRun, RReArmOnce, RCancelRetry` | `RFailRun, RReArmOnce, RCancelRetry` |
| `RetryResetResumed` | paused interval resumed with backoff reset | 3 | `RFailRun, RPause, RResume` | `RFailRun, RPause, RResume` |
| `FreshCommitted` | fresh revision CAS commits status ok | 2 | `CStageStatus, CDirectCommit` | `CStageStatus, CDirectCommit` |
| `StaleMerged` | stale writer replays onto concurrent title edit | 3 | `CConcurrentTitleEdit, CStageStatus, CStaleReplay` | `CConcurrentTitleEdit, CStageStatus, CStaleReplay` |
| `StaleVerified` | stale revision verify marks unloaded | 2 | `CConcurrentTitleEdit, CVerifyStale` | `CConcurrentTitleEdit, CVerifyStale` |
| `StaleReloaded` | unloaded schedule reloads fresh snapshot | 3 | `CConcurrentTitleEdit, CVerifyStale, CReload` | `CConcurrentTitleEdit, CVerifyStale, CReload` |
| `SettleRunning` | run settled accepted to running | 1 | `SProgressRunning` | `SProgressRunning` |
| `SettleSucceeded` | run settled to confirmed success | 1 | `SFinishSuccess` | `SFinishSuccess` |
| `SpringGapFired` | New York spring daily slot 1 fired, next slot 2 | 1 | `KFireDaily` | `KFireDaily` |
| `FallCronStarted` | New York fall cron slot 1 fired, next slot 2 | 1 | `KFireCron30` | `KFireCron30` |
| `DailyThreeFiresDone` | UTC plain daily three civil days fired, next slot 4 | 3 | `KFireDaily, KFireDaily, KFireDaily` | `KFireDaily, KFireDaily, KFireDaily` |
| `RetryLaterSkipped` | skipped newer run recorded as non-proving evidence | 3 | `RFailRun, RTick, RLaterRun` | `RFailRun, RTick, RLaterRun` |
| `RetryLaterOverwrite` | session proof followed by skipped row still cancels retry | 5 | `RFailRun, RTick, RLaterRun, RLaterRun, RCancelRetry` | `RFailRun, RTick, RLaterRun, RLaterRun, RCancelRetry` |
| `DailyFourthFiresDone` | UTC plain daily fourth slot fired, next cleared | 4 | `KFireDaily, KFireDaily, KFireDaily, KFireDaily` | `KFireDaily, KFireDaily, KFireDaily, KFireDaily` |

### Gate 3 - ablation

`cfg/ablate.cfg` sets `Strict = FALSE`, which lets `LFireOccurrence` skip the
occurrence-start anchor fence and fire a stale claimed occurrence after a
manual run moved `LastRun`. TLC must fail and does: `AllSafe` is violated
with TLC exit code 12 after 920 distinct states, and the strict graph proves
the same trajectory cannot fire (the stale claim only reaches `DropStale`).
The violation is through `FenceSafe`.

### Gate 4 - orthogonal single-line mutant kill matrix

Each mutant changes exactly one line of `ScheduleRuntimeU1.tla`
(`single_line_diff=True`), mutates a real transition action line, kills
exactly its directed invariant, and kills no other declared invariant:

| Mutant | Perturbation | Killed invariant |
| --- | --- | --- |
| `M1_claim_twice` | `LClaimOccurrence` accepts an already claimed occurrence | `FireSafe` only |
| `M2_fire_twice` | `LFireOccurrence` drops the not-yet-fired guard | `FireSafe` only |
| `M3_plan_once_enabled` | `LPlanDue` leaves a one-shot enabled after admission | `OneShotSafe` only |
| `M4_plan_interval_at` | `LPlanDue` does not advance an interval's next `At` | `ProgressSafe` only |
| `M5_settle_without_fire` | `LSettleOK` settles an unfired occurrence | `ProgressSafe` only |
| `M6_fire_ignores_mode` | `LFireOccurrence` ignores the enabled/once mode fence | `FenceSafe` only |
| `M7_fire_ignores_anchor` | `LFireOccurrence` ignores the occurrence-start anchor | `FenceSafe` only |
| `M8_delete_keeps_phase` | `LDelete` leaves the pending phase in place | `FenceSafe` only |
| `M9_manual_keeps_at` | `LManualRun` does not advance a due interval | `ProgressSafe` only |
| `M10_backoff_zero_delay` | `RFailRun` arms a zero backoff delay | `BackoffSafe` only |
| `M11_fails_not_counted` | `RFailRun` does not increment the failure streak | `BackoffSafe` only |
| `M12_admit_before_backoff` | `RAdmitAfterBackoff` skips the deadline guard | `BackoffSafe` only |
| `M13_retry_after_delete` | `RRetryAttempt` ignores deletion | `RetryDoneSafe` only |
| `M14_retry_ignores_later_run` | `RetryLaterBlocks` ignores a proven newer run | `RetryDoneSafe` only |
| `M15_retry_once_rearmed` | `RRetryAttempt` ignores live once/interval mode | `RetryDoneSafe` only |
| `M16_retry_twice` | `RRetryAttempt` allows a second retry from done | `RetryCountSafe` only |
| `M17_cancel_when_permitted` | `RCancelRetry` cancels even when retry is permitted | `RetryCancelledSafe` only |
| `M18_concurrent_edit_no_rev` | `CConcurrentTitleEdit` does not count its accepted write | `RevisionSafe` only |
| `M19_stale_replay_drops_write_count` | `CStaleReplay` does not count its accepted write | `RevisionSafe` only |
| `M20_direct_commit_ignores_rev` | `CDirectCommit` accepts a stale writer revision | `MergeSafe` only |
| `M21_stale_replay_clobbers_title` | `CStaleReplay` overwrites fresh title with stale base | `MergeSafe` only |
| `M22_stale_verify_ignores_rev` | `CVerifyStale` accepts a fresh snapshot as stale | `StaleTickSafe` only |
| `M23_stale_verify_keeps_loaded` | `CVerifyStale` leaves the schedule loaded | `StaleTickSafe` only |
| `M24_terminal_overflow` | `SFinishFailure` overwrites a confirmed success | `TerminalSafe` only |
| `M25_success_not_recorded` | `SFinishSuccess` does not record the terminal outcome | `TerminalSafe` only |
| `M26_progress_from_terminal` | `SProgressRunning` regresses a confirmed success | `TerminalSafe` only |
| `M27_daily_next_same_slot` | `KFireDaily` keeps the same next slot | `CalendarSafe` only |
| `M28_daily_spring_gap_unshifted` | `KFireDaily` advances into slot 4 in spring mode | `CalendarSafe` only |
| `M29_daily_fall_second_pass` | `KFireDaily` advances into slot 4 in fall mode | `CalendarSafe` only |
| `M30_daily_days_not_recorded` | `KFireDaily` does not record distinct civil days | `CalendarSafe` only |
| `M31_cron_fall_second_pass` | `KFireCron30` advances into slot 4 in fall mode | `CalendarSafe` only |
| `M32_retry_before_admission` | `RRetryAttempt` ignores the admission/deadline guard | `RetryDoneSafe` only |
| `M33_retry_cancels_unproven_later` | `RCancelRetry` treats any latest evidence row as proof | `RetryCancelledSafe` only |
| `M34_retry_latest_overwrites_proof` | `RRetryAttempt` checks only the latest later evidence, simulating overwrite of an earlier proof | `RetryDoneSafe` only |

## Trace refinement

`server/internal/assistant/schedule/schedule_runtime_trace_test.go` drives
deterministic scenarios through the real `schedule` functions and records one
checkpoint per transition over the closed TLA state vocabulary above:

- lifecycle: `Schedule.planDue`, `NewScheduledDispatchWait`,
  `PersistScheduledDispatches`, `ClaimDelayedWait` (including a rejected
  duplicate claim), `dispatchKernel.permission`, `ScheduleRun.settle`,
  scenario edits via `editTask` + `CheckTask`, `DisabledTransition`,
  `Task.startManual`, `advanceInterval`, `DeleteTask` and
  `findScheduledOccurrenceRun`;
- retry: `schedulebackoff.Apply`, `Active`, `ClampNext`,
  `RetryCancelled` and direct `scheduledrun.RetryCancelled` on the multi-row
  overwrite scenario, `DisabledTransition`, scenario re-arm via `editTask`,
  and the retry-done scenario's real post-deadline `planDue` admission
  followed by `RunTask` dispatch and `RecordRun` settlement;
- CAS: `editTask`, `mergeTasksDelta`, revision-checked `SettingWithRevision` /
  `CompareSettingRevision` writes (including the stale replay store writes)
  and `Schedule.commitDue` fresh-direct and stale-conflict paths;
- settle: `ScheduleRun.settle`, `phaseOvertaken` and `mergeRunsDelta`;
- calendar: `Task.Next` (daily `NextDailyRun`, cron `Rule.Next`),
  `Task.CalendarDue` and `Schedule.planDue` across New York spring/fall,
  spring/fall 30-minute cron and UTC plain daily.

When `PERSONA_SCHEDULE_TRACE_DIR` is set, each scenario writes
`<scenario>.jsonl`; when unset nothing is written and the same assertions
still run. Scenarios cover: once plan/claim/fire/settle/re-arm second cycle,
interval plan/fire/fail/replan/fire, pause/stale drop/resume, pause/resume
then fire, manual-run fencing, delete fencing, retry done, retry admit and
success reset, pause/resume reset, one-shot re-arm cancel, delete cancel,
later-run cancel, later skipped/unproven retry-done, later proven
session/delivery-unknown cancel, multi-row session-then-skipped proof
overwrite cancel, stale CAS replay, fresh load and direct
commit, stale verify and reload, settle progress/unconfirmed/success with
late rejection, failure and skip, and the five calendar DST/plain scenarios.
The exporter asserts that all 37 modeled actions occur in the generated trace
corpus before writing, so an action dropped by a future scenario edit fails
`TestScheduleRuntimeTraceExport`. The committed `traces/` corpus is
twenty-seven files / 141 checkpoints; the runner regenerates it from current
Go code and requires byte-identical output.

The shared `spec/formal/harness/trace_validator.py` replays each checkpoint
existentially over the TLC graph and runs all eight tamper classes
unconditionally: illegal initial action, skipped transition, forged state,
unknown action, seq gap, interleaved scenarios, empty file and tampered second
append segment.

## Rapid independent-oracle property tests

`server/internal/assistant/schedule/schedule_runtime_rapid_test.go` contains
eight `TestRapid*` functions. Each test owns local `witnessHits` and
`genHits` maps; deterministic witnesses run outside `rapid.Check`, and the
generator checks fail-hard in default mode while `-short` returns after the
unconditional witness check covers the exact same required hit-label set. No
`t.Skip`, `time.Sleep` or package-level shared hit state exists. Generators
rotate a randomized deck of all required cases on every example, so every
required case is reached on each example and the hit assertions are
deterministic rather than probabilistic. The 148 required hit entries (127
distinct labels) are test-side coverage labels, not 148 distinct production
branches: they include matrix labels (`zone_*`, `rule_*`), result predicates
and oracle-only state labels alongside transition labels. The assertions
compare production values against independent oracles; the hit labels record
which matrix and result cases ran.

- `TestRapidNextDailyRunDST` compares `schedulebackoff.NextDailyRun` and
  `Task.Next` against an independent wall-clock oracle built from offset
  probes (no production `WallInstant` call) across the five IANA zones,
  spring-forward nonexistent times, fall-back ambiguous times, weekday
  skipping, leap day, month-end, same-day and next-day runs and invalid time
  strings.
- `TestRapidCronNextDST` compares `Task.Next` (the production `cronNext` /
  `ParseCron` path) against an independent `scheduleRapidParseCron` parser,
  matcher and wall oracle (the test never calls production `ParseCron`
  directly) across fixed daily, daily gap/repeated-hour, 30-minute sub-daily
  (fall second pass skipped), weekday, leap-day, month-end and New Year rules
  in the five zones.
- `TestRapidLifecycleSequences` drives randomized and decked
  create/plan/claim/fire/complete/fail/pause/resume/re-arm/delete/manual-run/
  stale-drop sequences across all five zones against an independent lifecycle
  oracle, asserting claim/fire dedup, one-shot consumption, interval progress,
  occurrence-start anchoring and delete fencing.
- `TestRapidRetryBackoffCancellation` drives randomized failure/backoff,
  admission, success reset, pause/resume, one-shot re-arm, delete, newer-run
  evidence and retry/cancel sequences against an independent backoff and
  `RetryCancelled` oracle that retains the full later-run row history and
  calls production `scheduledrun.RetryCancelled` directly. Retry attempts
  require backoff admission and a deadline-passed clock; newer
  skipped/unproven rows still allow the retry, while session/delivery-unknown
  rows cancel it and stay proving even after a later skipped/unproven row
  (explicit `session -> skipped` and `delivery_unknown -> unproven` cases),
  alongside deleted, re-armed and switched-off cancellation branches.
- `TestRapidSettleOracle` drives terminal phase sequences against an
  independent phase oracle, asserting accepted/running/unconfirmed transitions,
  single terminal outcome, late progress rejection, `phaseOvertaken` and
  confirmed `mergeRunsDelta` precedence.
- `TestRapidCASMergeOracle` drives concurrent edit, stage, direct stale and
  fresh commit, stale replay and verify/reload sequences against an
  independent revision/merge oracle, asserting `mergeTasksDelta` preserves the
  fresh title and applies the target status while revisions stay monotonic.
  The fresh direct-commit path calls production `Schedule.commitDue` on a
  real revision-checked admission store and asserts the stored task, revision,
  load flag and save count; the verify path asserts the stale `commitDue`
  conflict and unload.
- `TestRapidSkipNextAndUntil` drives owner-skip marker preservation and
  clearing across title, time, cron, every, At, repeat, enabled, Until and
  zone-change checks plus interval/calendar consumption (including cursor
  preservation) against an independent skip oracle. It also calls real
  `Schedule.planDue` to assert foreign-zone skip clearing and due owner-skip
  consumption. Skip-next decision/marker rules have no TLA component/action;
  this rapid test and the trace/rapid suites are their coverage.
- `TestRapidTaskEditUpdate` drives randomized and decked `editTask` and
  `Rearm` updates against an independent edit oracle: hub fields stay, a
  session can only be cleared, launcher settings clear, interval At keeps or
  resets on rule edits, enabling resets backoff, disabling records time, and
  calendar re-arm stamps ArmedAt only for a real schedule change while
  preserving or clearing the owner-skip marker.

## Running it

```sh
# Full local opt-in lane (needs JDK 17+/21; does not install Java):
/bin/bash scripts/ci/verify_formal_schedule.sh

# Explicit tamper self-test invocation (also the default):
/bin/bash scripts/ci/verify_formal_schedule.sh --tamper-selftest

# Use a preinstalled pinned jar (TLA2TOOLS_JAR wins over TLA_JAR):
TLA2TOOLS_JAR=/path/to/tla2tools.jar /bin/bash scripts/ci/verify_formal_schedule.sh

# Skip the mutant matrix while iterating:
SKIP_MUTANTS=1 /bin/bash scripts/ci/verify_formal_schedule.sh

# Rapid property suite (default, short and race):
cd server && go test -count=1 ./internal/assistant/schedule -run '^TestRapid'
cd server && go test -count=1 -short ./internal/assistant/schedule -run '^TestRapid'
cd server && go test -race -count=1 ./internal/assistant/schedule -run '^TestRapid'
```

The runner canonicalizes `TMPDIR` and `WORK` to absolute physical directories
and rejects a single backslash, double quote, newline, CR or tab. It creates a
private `tlc-tmp` directory inside its `mktemp -d` work directory and appends
a quoted `-Djava.io.tmpdir="$TLC_TMP"` after any caller
`${JAVA_TOOL_OPTIONS:-}` so HotSpot last-wins isolates concurrent TLC JVMs.
All runner output and temporary module copies live outside the repository and
are removed on exit, so ordinary `go test` leaves `git status` clean.

## Explicit non-goals and scope boundaries

- Unbounded proofs, wall-clock timers, Postgres transaction isolation, HTTP
  route wiring and goroutine scheduling are covered by Go tests, not this
  bounded model.
- In-flight runs already dispatched before a pause or delete continue and
  settle in production (`RecordRun` still records history); the TLA lifecycle
  component disallows editing an executing occurrence and models fencing of
  not-yet-fired claims, while the trace and rapid suites cover the real
  permission and deletion functions around those states.
- The TLA retry component models two consecutive deterministic failures (the
  exact 5m/10m steps) and its two bounded retry attempts; long failure streaks
  and the 1h cap stay in the `schedulebackoff` Go tests and rapid coverage.
- The TLA calendar component abstracts four slots per zone/mode/rule with an
  explicit `KSlotValid` mode policy (slot 4 only in `plain`) while the rapid
  and trace tests validate real IANA dates, UTC instants, weekday rules,
  leap-day and month-end boundaries and 30-minute cron spacing. Slot 4 is reachable as a
  valid fourth fire in `plain`; the `KSlotValid` clauses encode the
  wrong-candidate policy that excludes it in `spring`/`fall`, and the mutants
  exercise that excluded candidate. This is an abstract policy, not a TLA
  date computation.
- Busy conversation holds, owner holds, refusal holds and catch-up window
  coalescing inside `planDue` are checked by existing Go tests and the trace
  `calendar_spring_daily` call into `CalendarDue`/`planDue`; they are not
  modeled as separate TLA states.
- `ChangeNextSkip` HTTP route wiring, skip-next decision/marker rules and
  durable wait storage internals are covered by Go tests and the rapid/trace
  suites (including real `planDue` foreign-zone clearing and owner-skip
  consumption); the TLA model has no skip-next variable or action (`SSkipRun`
  is only the settle outcome).
- Empty-answer streak and cooldown (`schedule_streak.go`,
  `schedule_empty_answer.go`, `schedulebackoff/empty.go` and the `planDue`
  gating) are not modeled in TLA; rapid only checks field preservation and
  reset around task edits, and existing Go tests cover the behavior.
- Hosted CI: this lane stays local opt-in and never edits
  `.github/workflows/*`.
