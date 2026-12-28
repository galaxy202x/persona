# D4 UX state machines - bounded TLA+ models and U7/U8 contracts

This directory holds the bounded L1 TLA+ models for the cross-client UX state machines of
`docs/review/ux-invariants.md` (issue #40625):

| Model | Invariant | Production source |
| --- | --- | --- |
| `spec/formal/ux/chat-scroll/ChatScrollU4.tla` | **U4 [P1] History scroll, send and undo** | `web/src/lib/chat-scroll-fsm.ts` and the scroll mode transitions in `web/src/views/shell/chat/ChatView.tsx` |
| `spec/formal/ux/approval-wait/ApprovalWaitU2.tla` | **U2 [P0] Native approval cards and terminal screen cards are mutually exclusive** | `web/src/lib/approval-wait.ts` |
| `spec/formal/ux/chat-timeline/ChatTimelineU7.tla` | **U7 [P1] Chat timeline causal ordering and convergence** | Wave 5 PR 1 specification and shared contract data (`spec/fixtures/chat-timeline/`); Wave 5 PR 2 adds the server causal-anchor helpers and real-code Go trace emitter (`server/internal/assistant/feedwindow/causal.go`, `formal_trace_test.go`). Four-client adoption follows in Wave 5 PR 3-6. |
| `spec/formal/ux/needs-you/NeedsYouU8.tla` | **U8 [P1] Needs-you / owner-attention cross-surface conservation** | Wave U8 PR 1 specification and shared contract data (`spec/fixtures/needs-you/u8/`); production Server and client fixes follow in later U8 waves. |

All modules reuse the shared L1 harness under `spec/formal/harness/` directly: no Python or shell helper
is copied. The harness supplies the four anti-vacuity gates (`spec/formal/harness/anti_vacuity.py`), the
strict TLC runner (`spec/formal/harness/tlc.py`), the JSONL trace validator and tamper self-test
(`spec/formal/harness/trace_validator.py`), and the Bash 3.2 helpers (`spec/formal/harness/common.sh`).

The lane is a standalone local opt-in runner: `scripts/ci/verify_formal_ux.sh` is not an option of
`scripts/ci/verify_dual_track.sh` and is not wired into any hosted GitHub Actions workflow. It commits no
`.jar` or image and changes no production TypeScript. The Wave 5 U7 foundation also owns
`spec/fixtures/chat-timeline/` and `scripts/test/test_chat_timeline_fixtures.py`; production Server and
client adoption remains in Wave 5 PR 2-6.

## Files

- `spec/formal/ux/chat-scroll/ChatScrollU4.tla` - scroll modes, scroll-anchor preservation, user-scroll
  override, layout pin, automatic older-history paging and scrollbar track-press classification.
- `spec/formal/ux/chat-scroll/module.json` - descriptor for the shared harness.
- `spec/formal/ux/chat-scroll/cfg/` - `normal.cfg`, `reset.cfg`, `deadlock.cfg`, `graph.cfg`,
  `ablate.cfg`, and one `probe_<Name>.cfg` per reachability probe.
- `spec/formal/ux/approval-wait/ApprovalWaitU2.tla` - pending/settled card lifecycle, one-to-one step
  assignment, scope fencing, finished-call pinning and denial-result classification.
- `spec/formal/ux/approval-wait/module.json` - descriptor for the shared harness.
- `spec/formal/ux/approval-wait/cfg/` - `normal.cfg`, `reset.cfg`, `deadlock.cfg`, `graph.cfg`,
  `ablate.cfg`, and one `probe_<Name>.cfg` per reachability probe.
- `spec/formal/ux/chat-timeline/ChatTimelineU7.tla` - bounded dual-stream chat timeline: causal
  anchors, bidirectional clock skew, out-of-order WebSocket delivery, reconnect catch-up, history
  pagination, optimistic send and echo, settled fallback, clear floor, branch rewind with
  unknown-anchor defer/promote and scope/before-clear reconciliation, chained-rewrite surviving-proof
  invalidation, bounded-retraction truncation
  with fail-closed non-resurrection of unproven/retracted turn-only cards, and the single ordering key. The key is lexicographic: causal entries use `(causal_seq, role_rank, time_bucket,
  time_value_ns, id)` and legacy/ablation entries use `(time_bucket, time_value_ns, id)`, with
  `time_value_ns` on one nanosecond scale (`NsPerMs = 1_000_000`, max `5_000_000` ns) and
  `time_bucket = 1` for Unknown rather than Epoch `0`.
- `spec/formal/ux/chat-timeline/module.json` - descriptor for the shared harness.
- `spec/formal/ux/chat-timeline/cfg/` - `normal.cfg`, `fault.cfg`, `deadlock.cfg`, `graph.cfg`,
  `ablate.cfg`, `ablate_causal.cfg`, `ablate_unanchored.cfg`, and one `probe_<Name>.cfg` per
  reachability probe.
- `spec/formal/ux/chat-timeline/traces/` - eight reference JSONL traces (75 checkpoints) replayed over
  the exported TLC graph. Wave 5 PR 2 adds the server-side real-code Go emitter
  (`server/internal/assistant/feedwindow/formal_trace_test.go`); client emitters follow in Wave 5 PR 3-6.
- `spec/fixtures/chat-timeline/` - shared cross-client contract fixtures (`README.md`, `schema.json`,
  `cases.json`, 20 scenarios) and `scripts/test/test_chat_timeline_fixtures.py`.
- `spec/formal/ux/needs-you/NeedsYouU8.tla` - bounded needs-you lifecycle and cross-surface count policy:
  two requests, partitioned scope surfaces (`mainTray`/`mainBadge`/`d1Tree`) and a non-additive pipeline
  dock, parent-child rollup, visibility and listing policy (`listed` vs `listed_not_counted` across muted,
  `canWait` and `briefingHeld` rows), distinct strictly increasing server revisions, generation-fenced
  snapshot reads that capture the actual payload and pushes, unknown-not-zero reporting and single-source
  projection reconciliation.
- `spec/formal/ux/needs-you/module.json` - descriptor for the shared harness.
- `spec/formal/ux/needs-you/cfg/` - `normal.cfg`, `fault.cfg`, `deadlock.cfg`, `graph.cfg`, `ablate.cfg`,
  and one `probe_<Name>.cfg` per reachability probe.
- `spec/fixtures/needs-you/u8/` - shared cross-client contract fixtures (`README.md`, `schema.json`,
  `cases.json`, 24 scenarios) and `scripts/test/test_needs_you_u8_fixtures.py`.
- `web/src/lib/ux-formal-trace.test.ts` - real-code JSONL trace emitter. It drives the production
  functions with deterministic targeted scenarios and a seeded Mulberry32 PRNG (no `Math.random`, no
  stubs, no production edits) and writes traces only when `PERSONA_UX_TRACE_DIR` is set.
- `server/internal/assistant/feedwindow/causal.go` and `formal_trace_test.go` - server-side U7 causal
  anchor helpers and the real-code Go JSONL trace emitter. The test drives the production helpers,
  writes traces only when `PERSONA_CHAT_TIMELINE_TRACE_DIR` is set and validates them with
  `spec/formal/harness/trace_validator.py --tamper-selftest` when `PERSONA_CHAT_TIMELINE_GRAPH_DOT`
  names a fresh TLC graph.
- `scripts/ci/verify_formal_ux.sh` - local opt-in runner for all four modules: Gates 1-4, real
  TypeScript trace export for the Wave 3 models, trace refinement and `--tamper-selftest`.

## ChatScrollU4

### State abstraction and invariants

The bounded state has `mode` in `following`, `reading`, `jumping_to_end`, `landing_target` and
`disclosure_anchored`; a bounded `scrollTop` in `{0, 1, 2}` (top, middle, end); anchor, landing, reader
ownership and pinning flags; the last layout-pin and auto-load modes; and the last pointer press
classification (`pressOnView`, `pressInGutter`, `trackPressed`, `dragging`). `Strict = TRUE` models the
current guards; `Strict = FALSE` is the ablation.

| Invariant | Meaning |
| --- | --- |
| `I1_LayoutPinOnlyFollowing` | `canPinEndInLayout` allows a layout pin only in `following` |
| `I2_AutoLoadOnlyWhenAllowed` | `canAutoLoadEarlier` never fires during `jumping_to_end` or `disclosure_anchored` |
| `I3_ReadingNeverAtEnd` | reading is away from the end and never jumps to the end on content arrival |
| `I4_UserScrollNeverStolen` | a reader scroll up never leaves the viewport in `following` |
| `I5_TrackPressSafety` | `isScrollbarTrackPress` requires both the view target and gutter geometry, and a drag starts only from a track press |

### Probes, ablation and mutants

Gate 2 probes cover every modeled mode and action family: `Reading` (BFS min 1), `LandingTarget` (1),
`DisclosureAnchor` (1), `JumpingToEnd` (1), `LayoutPinned` (1), `AutoLoaded` (2) and `DragLeftEnd` (2).
The full graph is 240 states / 2452 edges / 1 initial state.

`cfg/ablate.cfg` sets `Strict = FALSE`, which lets a layout pin fire outside `following`; TLC must
violate `AllSafe` and does. Gate 4 runs six single-line mutants, each killing exactly its directed
invariant:

| Mutant | Perturbation | Killed invariant |
| --- | --- | --- |
| `M1_pin_outside_following` | allow a layout pin in `landing_target` | `I1_LayoutPinOnlyFollowing` |
| `M2_autoload_during_jump` | drop the `jumping_to_end` guard from `CanAutoLoadEarlier` | `I2_AutoLoadOnlyWhenAllowed` |
| `M3_content_pins_in_reading` | content arrival snaps to the end outside `following` | `I3_ReadingNeverAtEnd` |
| `M4_scroll_up_stays_following` | `UserScrollUp` stays in `following` | `I4_UserScrollNeverStolen` |
| `M5_track_press_ignores_target` | `IsTrackPress` drops the view target check | `I5_TrackPressSafety` |
| `M6_drag_without_track_press` | `PointerDown` starts dragging unconditionally | `I5_TrackPressSafety` |

## ApprovalWaitU2

### State abstraction and invariants

The bounded model has one permission card, two identical tool steps (`old` and `new`), a card lifecycle
state (`pending`, `approved`, `denied`, `expired`, `superseded`), a scope (`in_scope`, `other_session`,
`other_machine`), a card kind (`command_only`, `id_old`, `id_new`), call-finished flags, the assigned
step and waiting flags, an `everSettled` marker, and the normalized result-classification input and
denial result. `Strict = TRUE` models the current scope guard; `Strict = FALSE` is the ablation.

| Invariant | Meaning |
| --- | --- |
| `I1_AssignmentSafety` | a finished call never shows waiting and one card lights at most one step |
| `I2_ScopeFenced` | an out-of-scope card claims no step and lights no step |
| `I3_SettledNeverResurrects` | a settled card never returns to `pending` and is never waiting |
| `I4_DenialInputValid` | `resultIsApprovalDenied` fires only from the structured outcome or an error prefix |

### Probes, ablation and mutants

Gate 2 probes cover the assignment, scope, settlement, pinning and denial states: `CommandWaiting`
(BFS min 1), `IdOldWaiting` (2), `OutOfScope` (1), `Settled` (1), `FinishedPinned` (2) and
`DeniedOutcome` (1). The full graph is 1152 states / 23076 edges / 1 initial state.

`cfg/ablate.cfg` sets `Strict = FALSE`, which removes the scope fence; TLC must violate `AllSafe` and
does. Gate 4 runs five single-line mutants, each killing exactly its directed invariant:

| Mutant | Perturbation | Killed invariant |
| --- | --- | --- |
| `M1_finished_call_waits` | `RecomputeCore` drops the `~newFinished` guard | `I1_AssignmentSafety` |
| `M2_drop_scope_fence` | `InScope` is always true | `I2_ScopeFenced` |
| `M3_both_steps_wait` | `waitingNew` also accepts the `old` step | `I1_AssignmentSafety` |
| `M4_reconnect_resurrects` | `Reconnect` resets the card to `pending` | `I3_SettledNeverResurrects` |
| `M5_denial_on_success` | `IsDenied` also matches a successful result quoting the prefix | `I4_DenialInputValid` |

## ChatTimelineU7

### State abstraction and invariants

The bounded model has two feed cards (`f1` anchored after turn 1, `f2` unanchored/retracted), two user
items (`u1` turn 1, `u2` turn 2 through the optimistic echo path), one assistant item (`a1` turn 1), one
optimistic bubble (`opt`), clock skew in `{-1, 0, +1}`, inbox/missed/received feed sets,
inbox/missed/visible item sets, resolved/settled card sets, a clear floor in `{0, 2}`, optimistic,
accepted, rewritten, scope-paused (`scopePaused`, before-clear/pending reconciliation) and
bounded-retraction-truncated (`retractionTruncated`) flags, the chained-rewrite proof variables
(`chainedRewind`, `survivingProof`, `turnCardVerdict`), and the rendered projection.
`CausalAware = TRUE` models the U7 causal-aware client; `CausalAware = FALSE` is the wall-clock-only
ablation.

| Invariant | Meaning |
| --- | --- |
| `NoCardBeforeCausalTurn` | A resolved anchored card renders after its anchor user item and before the next user item when that turn is visible |
| `NoUnanchoredCardFlash` | An unresolved card is never rendered inline |
| `MonotonicPlacement` | State-level invariant for settled fallback cards: `CardCausalSeqV` dynamically takes `MaxUserTurn(vis)`, so a settled card follows new user items and never jumps before a known user item; resolved anchored cards are covered by `NoCardBeforeCausalTurn` |
| `UniqueInlineIds` | Every inline id occupies at most one position and the optimistic bubble never renders with its echo |
| `ClearFloorHonored` | No rendered entry, visible item or received card is below the clear floor |
| `NoRetractedResurrection` | After `rewritten`, retracted `f2` is absent from received/resolved/settled/inbox/missed/rendered state, including a stale unproven-card replay after `retractionTruncated` |
| `RewindDeferredConverges` | After `rewritten` with `scopePaused` false and `u1` visible, deferred `f1` is never left received-unresolved |
| `IndependentRewriteCoordinates` | With `rewritten` and `floor = 0`, `f1` stays in received state, so rewind never drops it by comparing feed `causal_seq` 50 with transcript `to_turn` 1 |
| `NoChainedStaleProofResurrection` | After `chainedRewind`, the previously proven surviving turn is absent from the rebuilt proof (`~survivingProof`) and the delayed pre-rewrite turn-only card is never kept (`turnCardVerdict /= "kept"`) |
| `TypeOK` | Bounded domains, rendered projection consistency, no Epoch 0 time, disjoint resolved/settled, boolean `scopePaused`/`retractionTruncated`/`chainedRewind`/`survivingProof` and bounded `turnCardVerdict` |

### Probes, ablation and mutants

Gate 2 probes cover the held, resolved, settled, paginated, optimistic, echoed, out-of-order,
reconnect catch-up, clear-floor, branch-rewind, deferred-promotion, paused-scope, truncated-retraction
fail-closed and chained-rewrite proof-invalidation states: `FeedHeld` (BFS min 2), `UnanchoredHeld` (2),
`AnchorResolved` (5), `AssistantDelivered` (3), `SettledFallback` (6), `HistoryPrepended` (7),
`PrependFeedPageReached` (3), `OptimisticShown` (2), `SendAccepted` (3), `EchoReconciled` (4),
`OutOfOrderConverged` (5), `CatchUpFeedReached` (4), `CatchUpItemsReached` (4),
`ClearFloorDropsOlder` (5), `BranchRewindReached` (4), `BranchRewindAtomic` (6),
`DeferredOlderPromoted` (5), `RewindScopePaused` (6), `TruncatedRetractionFailsClosed` (5) and
`ChainedRewriteProofInvalidated` (5). The full
graph is 53514 states / 327873 edges / 3 initial states.

Gate 3 automatically runs `cfg/ablate.cfg`, which sets `CausalAware = FALSE` (the deliberately buggy
wall-clock-only ablation mode) and must violate `AllSafe`. `cfg/ablate_causal.cfg` and
`cfg/ablate_unanchored.cfg` are independent manual directed ablation witnesses, not invoked
automatically by the runner: run `java -jar "$TLA_JAR" -config cfg/ablate_causal.cfg
ChatTimelineU7.tla` and `java -jar "$TLA_JAR" -config cfg/ablate_unanchored.cfg
ChatTimelineU7.tla` from `spec/formal/ux/chat-timeline/`; they must exit 12 naming
`NoCardBeforeCausalTurn` and `NoUnanchoredCardFlash`. The safe legacy-hub fallback
(`hub.causal_fields = false`) is verified by the shared fixtures. Gate 4 runs eleven single-line
mutants, each killing exactly its directed invariant:

| Mutant | Perturbation | Killed invariant |
| --- | --- | --- |
| `M1_causal_anchor_ignored` | resolved card causal sequence becomes 0 | `NoCardBeforeCausalTurn` |
| `M2_unanchored_card_flashes` | unresolved `f2` is rendered inline | `NoUnanchoredCardFlash` |
| `M3_fallback_before_known_user` | settled fallback causal sequence becomes 0 | `MonotonicPlacement` |
| `M4_echo_keeps_optimistic_bubble` | echo leaves `optimistic` true | `UniqueInlineIds` |
| `M5_clear_floor_keeps_old_visible` | clear floor leaves `visibleItems` unchanged | `ClearFloorHonored` |
| `M6_resolved_out_of_domain` | `ResolveAnchor` adds an out-of-domain id to `resolved` | `TypeOK` |
| `M7_skip_scope_reconciliation` | `PromoteRewind` skips resolving deferred `f1` on scope/before-clear reconciliation | `RewindDeferredConverges` |
| `M8_drop_older_history_feed_coord` | `BranchRewind` drops `f1` when feed `causal_seq` 50 exceeds transcript `to_turn` 1 | `IndependentRewriteCoordinates` |
| `M9_resurrect_retracted_tail` | `BranchRewind` leaves retracted `f2` in received state | `NoRetractedResurrection` |
| `M10_truncated_fallback_keeps_unproven` | `ReplayFallback` defaults truncated unproven replay to `keep` (`recv \cup {"f2"}`) instead of dropping it | `NoRetractedResurrection` |
| `M11_chained_proof_carried_forward` | `ChainedBranchRewind` keeps `survivingProof` instead of rebuilding it fresh (`survivingProof' = survivingProof`) | `NoChainedStaleProofResurrection` |

## NeedsYouU8

### State abstraction and invariants

The bounded model has two owner requests (`r1` owned by the main scope, `r2` owned by direction `d1`),
the nine lifecycle phases for `r1` (`r2` bounded to `active` and `canWait`), the `r1` visibility
classes (`visible`, `folded`, `overflow`, `archived`, `muted`), `r1`'s slot (`mainTray`, `mainBadge` or
`dock`) with the cardless `pipeline` flag, the parent-child `rollup`
(`none`/`parentWaiting`/`parentParked`), server and applied generations in `0..3` (`MaxGen = 3`; every
server revision strictly advances `gen` so no two revisions share a generation), at most one in-flight
snapshot read (`{}` or `{g}`) with its captured actual phase payload (`readPhase`, `"none"` when no read
is pending), the bounded push outcome (`lastPush`), the last snapshot apply outcome and generation
(`lastSnapshot`), the client view abstraction (`viewActive1`, `viewSynced1`), the fence bit (`fenced1`),
`serverKnown` and the independent client report state (`reported`), and the single-source projection
variables (`clientRows`, `coreSummary`, `legacyTree`). `StartRead` captures `<<gen, phase1>>` and
`ApplySnapshot` applies only that captured payload, never the live phase; listing is decoupled from the
active phase so `canWait` and `briefingHeld` rows stay listed while counting nowhere. `clientRows` is
refreshed dynamically from the listed rows (values `0..2`); `coreSummary` follows the canonical total
eagerly while phase/rollup transitions in a non-converged state leave `legacyTree` lagging, making
transient `coreSummary /= legacyTree` drift reachable; every next transition and convergence
(`ApplySnapshot`, `PushSnapshot`, `ReadTimeout`) plus the always-enabled client-only
`ReconcileProjections` synchronize the summaries. Setup transitions (`SetVisibility`, `SetMainSlot`,
`SetPipeline`) are bounded to `gen = 0`, and `StartRead` is bounded to `phase1` in `active` and
`briefingHeld`. `Strict = TRUE` models the current guards; `Strict = FALSE` is the ablation. The full
graph has 9007 states / 44814 edges / 1 initial state; the `normal`, `fault`, `deadlock` and `graph`
configs each find 9007 distinct states.

| Invariant | Meaning |
| --- | --- |
| `TypeOK` | Bounded domains and slot/owner/pipeline/rollup/projection consistency (type invariant, not a U8 clause) |
| `NoDoubleCount` | Partitioned scope surfaces sum to at most one per request and scope |
| `ConservationAtConvergence` | At convergence every countable active request is counted on at least one surface |
| `SuppressedZero` | Suppressed phases count zero on every surface |
| `ParentChildOnce` | Carried child zero, parked parent zero, parent-child pair at most one |
| `PipelineOnce` | The pipeline dock is the owning surface or a non-additive view, never a second count |
| `ScopeDisjoint` | A request never counts on a surface outside its owner scope |
| `NoStaleResurrection` | A fenced client view is never active after a stale snapshot or push |
| `VisibilityPolicy` | Listing is decoupled from the active phase: muted, `canWait` and `briefingHeld` rows stay listed and listed-not-counted with zero count; archived is unlisted and uncounted; overflow is unlisted with header count zero; visible/folded active rows are listed; hidden phases are unlisted; `r2` `canWait` stays listed and uncounted |
| `UnknownNotZero` | Unknown server counts keep the independent client `reported` state at `unknown` |
| `SingleSource` | `clientRows <= 2` and at convergence `coreSummary = legacyTree` (no invented requests, no summary/tree drift at convergence; transient drift is reachable before reconciliation) |

### Probes, ablation and mutants

Gate 2 probes cover the supervised and unsupervised failed-start paths, supersession, the cardless
pipeline dock view and dock-owning slot, parent-parked child action, briefing-held and Can wait
suppression (both listed), dismissal and Later deferral, stale snapshot and push fencing, stale-read
fencing across distinct generations, overflow/muted/archived visibility, quiet supervisor handoff,
unknown count reporting, snapshot convergence, fresh push convergence, stale push fencing, single-source
projection reconciliation and reachable transient projection drift: `SupervisedFailedStart` (1),
`UnsupervisedFailedStartCounted` (1), `SupersededFenced` (1), `CardlessPipelineOwnerAction` (1),
`PipelineDockOwnsSlot` (2), `ParentParkedChildAction` (2), `BriefingHeldSuppressed` (1),
`CanWaitSuppressed` (1), `DismissedSuppressed` (1), `LaterDeferred` (1), `StaleSnapshotFenced` (2),
`StaleReadDistinctGenerations` (4), `OverflowVisibility` (1), `MutedListedNotCounted` (1),
`ArchivedSuppressed` (1), `QuietSupervisorHandoff` (1), `UnknownCountReported` (1),
`ConvergedAfterSnapshot` (3), `PushSnapshotConverged` (2), `StalePushFenced` (2),
`SingleSourceReconciled` (2) and `ProjectionDriftObserved` (1). `cfg/ablate.cfg` sets `Strict = FALSE`, which disables the suppression,
visibility, rollup carrying, scope fencing, dock view ownership and snapshot fencing guards after a
transition; TLC must violate `AllSafe` and does. Gate 4 runs eleven single-line mutants, each killing
exactly its directed invariant:

| Mutant | Perturbation | Killed invariant |
| --- | --- | --- |
| `M1_type_out_of_domain` | `SetCanWait` writes phase `"bogus"` for `r1` | `TypeOK` |
| `M2_double_count_main_badge` | main badge also counts a main request when rollup is none | `NoDoubleCount` |
| `M3_conservation_drops_overflow` | counted visibility drops `overflow` | `ConservationAtConvergence` |
| `M4_suppressed_dismissed_counts` | suppression set drops `dismissed` | `SuppressedZero` |
| `M5_parent_child_double_count` | carried child is never suppressed | `ParentChildOnce` |
| `M6_pipeline_dock_additive` | the dock counts whenever a pipeline is present | `PipelineOnce` |
| `M7_scope_leak_to_direction` | `InScope` ignores owner scope after the generation advances | `ScopeDisjoint` |
| `M8_stale_snapshot_resurrects` | `ApplySnapshot` drops the `g >= appliedGen` fence and replays a captured stale active payload after Dismiss | `NoStaleResurrection` |
| `M9_header_counts_overflow` | the section header count includes overflow rows | `VisibilityPolicy` |
| `M10_unknown_collapses_zero` | `ServerCountUnknown` writes `reported' = "zero"` | `UnknownNotZero` |
| `M11_single_source_drift` | `PushSnapshot` keeps the stale `legacyTree` on convergence | `SingleSource` |

## Real TypeScript JSONL trace refinement

`web/src/lib/ux-formal-trace.test.ts` imports the production functions from `web/src/lib/chat-scroll-fsm.ts`
(`canPinEndInLayout`, `canAutoLoadEarlier`, `decideToEndStrategy`, `isScrollbarTrackPress`,
`createScrollWriterState`, `writeScrollTop`), `web/src/lib/approval-wait.ts`
(`assignAwaitingSteps`, `candidatesFromToolSteps`, `commandFromToolInput`, `interactionAwaitsCall`,
`resolveAwaitingCall`) and `web/src/lib/approval-denied.ts` (`resultIsApprovalDenied`). The exact production boundary is:

- **ChatScrollU4:** 5 of the 14 modeled actions invoke exported functions from `web/src/lib/chat-scroll-fsm.ts`
  directly: `ContentArrives` and `LayoutPin` call `canPinEndInLayout` and `writeScrollTop`; `StartJumpToEnd`
  calls `decideToEndStrategy`; `AutoLoadEarlier` calls `canAutoLoadEarlier`; and `PointerDown` calls
  `isScrollbarTrackPress` (`createScrollWriterState` builds the test writer environment). The remaining 9 of
  14 mode transitions (`UserScrollUp`, `RepinNearEnd`, `FinishJump`, `LandTarget`, `ReleaseLanding`,
  `AnchorDisclosure`, `ClearDisclosureAnchor`, `TrackDragLeavesEnd`, `Reset`) mirror the scroll-mode logic
  in `web/src/views/shell/chat/ChatView.tsx` inside the trace harness; they do not call production code.
  Trace refinement therefore exercises the exported guard and scroll-writer helpers directly and models the
  other transitions from `ChatView.tsx`.
- **ApprovalWaitU2:** `Assign`, `Recompute` and `Reconnect` call `candidatesFromToolSteps`,
  `assignAwaitingSteps` and `resolveAwaitingCall`; `ClassifyResult` calls `resultIsApprovalDenied`; the
  direct self-checks also exercise `commandFromToolInput` and `interactionAwaitsCall`. The scope, card-kind,
  finish, settle and reset transitions mirror `ApprovalWaitU2.tla` and cross-check the production assignment
  helpers where representable.

It runs:

- targeted scenarios for every modeled mode, action and edge case;
- seeded randomized scenarios using a local Mulberry32 PRNG (seeds 40625-40630 for scroll, 40625-40629
  for approval-wait);
- deterministic self-checks of the production helpers that run even when `PERSONA_UX_TRACE_DIR` is unset.

With `PERSONA_UX_TRACE_DIR` set, the test writes one JSONL stream per scenario under
`chat-scroll/` and `approval-wait/` in that directory. Without it, the test writes no files. The runner
regenerates traces from the current TypeScript on every run and validates each model's directory against
its fresh `graph.dot` with `spec/formal/harness/trace_validator.py --tamper-selftest`, which rejects all
eight tamper classes (illegal initial action, skipped transition, forged state, unknown action, seq gap,
interleaved scenarios, empty file and tampered second append segment). `ChatTimelineU7`'s Wave 5 PR 2 server trace emitter lives in
`server/internal/assistant/feedwindow/formal_trace_test.go` and writes JSONL scenarios that exercise the
production server causal-anchor helpers; `scripts/ci/verify_formal_ux.sh` also runs it and validates its
traces against the fresh graph alongside the committed reference traces. Wave 5 PR 3-6 add the client
emitters.

## Running it

```sh
# Full local opt-in lane for all four models (JDK 17+/21 required; never installs Java):
/bin/bash scripts/ci/verify_formal_ux.sh

# Use a preinstalled pinned tla2tools.jar (TLA2TOOLS_JAR wins over TLA_JAR):
TLA2TOOLS_JAR=/path/to/tla2tools.jar /bin/bash scripts/ci/verify_formal_ux.sh
TLA_JAR=/path/to/tla2tools.jar /bin/bash scripts/ci/verify_formal_ux.sh

# Skip the mutant matrix while iterating:
SKIP_MUTANTS=1 /bin/bash scripts/ci/verify_formal_ux.sh

# Run the real TypeScript trace test alone (writes nothing when the env var is unset):
cd web && npx vitest run src/lib/ux-formal-trace.test.ts
```

The runner creates its own temporary work directory, copies the module inputs there, terminates any
tracked background child processes first and then removes all TLC `states/`, `*_TTrace_*` and trace
outputs on exit, so the worktree stays clean.

## Explicit non-goals

- Unbounded proofs, React rendering internals, layout pixel arithmetic and DOM event plumbing are
  covered by the Web tests, not this bounded model.
- The model covers the cross-client U2/U4/U7 guards anchored above, not every card kind or every
  chat surface (for example other clients and server projections). U7 production Server and client
  adoption and trace emitters follow in Wave 5 PR 2-6; PR 1 delivers only the specification, model,
  reference traces and shared contract fixtures.
- Lean 4 remains deferred; this lane is L1 bounded TLA+ plus trace refinement only.
- Hosted CI: the lane stays local opt-in and never edits `.github/workflows/*`.
