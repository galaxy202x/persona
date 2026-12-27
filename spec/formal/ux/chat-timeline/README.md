# ChatTimelineU7 - bounded TLA+ model of U7 chat timeline causal ordering

This directory holds the Wave 5 PR 1 L1 bounded TLA+ specification for the U7 chat timeline causal
ordering and convergence contract (`docs/review/ux-invariants.md`,
`docs/operations/dual-track-verification.md`, tracking issue #40625). It models the bounded
interaction of the two streams a client merges into one inline chat timeline, the optimistic send
lifecycle, history pagination, reconnect catch-up, the clear floor, branch rewind with unknown-anchor
defer/promote, scope/before-clear reconciliation, bounded-retraction evidence truncation with fail-closed
non-resurrection of unproven/retracted turn-only cards and the single ordering key. The matching
cross-client data contract lives in `spec/fixtures/chat-timeline/`.

**Scope note.** Wave 5 PR 1 delivered the specification, model, configs and reference traces. Wave 5
PR 2 (this change) adds the server-side causal-anchor helpers in
`server/internal/assistant/feedwindow/causal.go` and its real-code Go JSONL trace emitter in
`server/internal/assistant/feedwindow/formal_trace_test.go`; the four client emitters/implementations
follow in Wave 5 PR 3-6. The traces under `traces/` remain reference traces derived by replaying the
modeled action sequences against the TLC graph; the Go emitter generates separate production traces
under `PERSONA_CHAT_TIMELINE_TRACE_DIR` and validates them with `spec/formal/harness/trace_validator.py`.

## Files

- `ChatTimelineU7.tla` - the bounded state machine: connection, emission and out-of-order delivery,
  history pagination, non-resume catch-up, optimistic send, anchor resolution, deterministic settled
  fallback, clear floor, branch rewind, unknown-anchor defer/promote (`PrependOlderHistoryPage`),
  scope/before-clear reconciliation (`EnterBeforeClear`, `ReconcileScope`), bounded-retraction truncation
  with fail-closed stale replay (`OverflowRetraction`) and `RenderTimeline`, plus the ten safety
  invariants and twenty reachability probe predicates.
- `module.json` - harness descriptor: configs, invariants, required actions, probes, ablation,
  invariant config template, the single-line mutant matrix and the reference trace list.
- `cfg/normal.cfg` - normal online graph (`NormalNext`, without `Disconnect`), `AllSafe`, deadlock
  checked.
- `cfg/fault.cfg` - full `Next` graph including `Disconnect`, `AllSafe`, deadlock checked.
- `cfg/deadlock.cfg` - full `Next` graph with only TLC's deadlock detector.
- `cfg/graph.cfg` - full `Next` graph dump for probes and trace refinement.
- `cfg/ablate.cfg` - ablation `CausalAware = FALSE` (wall-clock-only mode); TLC must violate
  `AllSafe` with exit code 12.
- `cfg/ablate_causal.cfg` - direct ablation witness: `CausalAware = FALSE` must violate
  `NoCardBeforeCausalTurn`.
- `cfg/ablate_unanchored.cfg` - direct ablation witness: `CausalAware = FALSE` must violate
  `NoUnanchoredCardFlash`.
- `cfg/probe_*.cfg` - twenty BFS-minimal reachability probes (negated targets), including the deferred
  older-history promotion, paused-scope reconciliation, truncated-retraction fail-closed and chained-rewrite proof
  invalidation probes.
- `traces/*.jsonl` - eight reference scenario traces (75 checkpoints) replayed over the exported TLC
  graph; validated with `trace_validator.py --tamper-selftest`.
- `server/internal/assistant/feedwindow/causal.go` - production server causal anchor helpers
  (`turn_id`, `after_item_id`, `causal_seq`, `causal_epoch`, persisted epoch clear fence and
  retraction). The reference timeline model used by the trace emitter lives in
  `server/internal/assistant/feedwindow/causal_model_test.go`.
- `server/internal/assistant/feedwindow/formal_trace_test.go` - real-code Go JSONL trace emitter for
  the server causal-anchor paths; writes traces when `PERSONA_CHAT_TIMELINE_TRACE_DIR` is set and
  validates them against a fresh graph when `PERSONA_CHAT_TIMELINE_GRAPH_DOT` is set.
- `../.gitignore` (`spec/formal/ux/.gitignore`) - shared UX ignore file that ignores local TLC and mutant build output.

## State abstraction and bounds

The production timeline has unbounded history, arbitrary IDs and unbounded clocks. The bounded model
uses two feed cards, two user items, one assistant item, one optimistic bubble and three clock skew
values:

| Model item | Bound / abstraction |
| --- | --- |
| `Cards` | `f1` anchored after turn 1 (`after_item_id = "u1"`, `causal_seq = 1`, hub ns `2_000_000`), `f2` unanchored (no anchor, no ns; ms 3, i.e. `3_000_000` ns fallback). |
| `Users` / `NodeUserItems` | `u1` (turn 1) is the node-emitted user item; `u2` (turn 2) arrives through the optimistic echo path (`opt` represents the optimistic bubble and `u2` the authoritative echo). |
| `Assistants` | `a1` (turn 1). |
| `skew` | `{-1, 0, +1}`; node base milliseconds are `2`, `3`, `4` and node timestamps are `(NodeBaseMs(e) + skew) * NsPerMs` nanoseconds, so either clock can be ahead. Hub `f1` ns is fixed at `2_000_000` (`2 * NsPerMs`). |
| `origin` | Ghost probe tag: `fresh`, `offline` after `Disconnect`, `reconnected` after `Reconnect`, `caught_up_feed` / `caught_up_items` after catch-up. It makes catch-up states reachable and probe-visible. |
| sets | `inboxFeed`, `missedFeed`, `receivedFeed`, `inboxItems`, `missedItems`, `visibleItems`, `resolved`, `settled`; all are finite subsets of the bounded ids. |
| `rendered` | Either `<<>>` (no render materialized since the last model change) or the exact projection `RenderedNow`. `RenderTimeline` materializes `RenderedNow`; every other state change resets it to `<<>>`, so the projection cannot drift. |
| `floor` | `0` or `2` reachable; `ClearFloor` advances `0` to `2` and drops older entries. |
| `BranchRewind` | Abstracted as atomic tail removal of `u2` and `f2` with `rewritten = TRUE`; it requires the older-history card `f1` to be received and keeps it deferred when `u1` is outside the loaded window (replacement entries are pinned by fixture `branch_rewind_atomic_replacement`). It also marks a surviving turn identity proven (`survivingProof = TRUE`). |
| `ChainedBranchRewind` | Post-rewrite chained rewrite proof invalidation: retracts the previously proven surviving turn, rebuilds `survivingProof` fresh (`FALSE`), and classifies the delayed pre-rewrite turn-only card as `deferred` (`turnCardVerdict`) from the new proof only. Carrying the previous proof forward would keep it (`"kept"`) and violate `NoChainedStaleProofResurrection`. |
| `scopePaused` | Boolean paused reconciliation window (pre-clear history view or pending scope snapshot). `EnterBeforeClear` sets it; `ReconcileScope` clears it and reconciles deferred `f1` against the loaded `u1`. |
| `FeedCausalSeq` / `RewindToTurn` | Independent Hub feed counter (`f1 = 50`, `f2 = 1`) versus transcript boundary (`1`), proving branch rewind never compares a card's feed `causal_seq` with transcript `to_turn`. |
| `PromoteRewind` | Single helper resolving deferred `f1` when its anchor `u1` is loaded and reconciliation is not blocked; shared by `BranchRewind`, `DeliverWsItem` (post-rewrite), `PrependOlderHistoryPage` and `ReconcileScope`. |
| catch-up and duplicates | `CatchUpFeed` / `CatchUpItems` move `missedFeed` / `missedItems` into the inbox; non-resume resend of already-known entries and duplicate WebSocket frames are deduplicated by set membership and pinned by the shared fixtures. |

`RenderedNow` is the single derived timeline projection used by the invariants: visible transcript
items, optimistic bubble, and cards that are anchor-resolved or settled fallback (or, in the
ablation, received cards). It sorts by lexicographic tuple comparison (`KeyLessV`), never by a
packed integer that could overflow or band raw ns ahead of raw ms:

- `NsPerMs = 1_000_000`. `AtNs("f1") = 2 * NsPerMs`; `AtNs` for node entries is
  `NodeBaseNs(e) + skew * NsPerMs` where `NodeBaseNs(e) = NodeBaseMs(e) * NsPerMs`; `AtNs("f2") =
  TimeUnknown` and `AtMs("f2") = 3`.
- `TimeBucket(e)` is `0` when `AtNs(e) > 0` or `AtMs(e) > 0`, else `1` (Unknown: missing, null,
  `<= 0` or invalid, never Epoch `0`). `TimeValueNs(e)` is `AtNs(e)` when positive, else
  `AtMs(e) * NsPerMs` when `AtMs(e) > 0`, else `0` (with bucket `1` it sorts after every known
  time). The maximum value is `5_000_000` ns, far below TLC's 32-bit integer limit.
- In causal mode (`CausalAware = TRUE`) every rendered entry has a causal sequence, so the tuple is
  `(causal_seq, role_rank, time_bucket, time_value_ns, id_rank)` with `role_rank` user `0`,
  assistant `1`, card `2`. A resolved card uses its anchor turn; a settled fallback uses the
  highest visible user turn (`0` when none), so it never sorts before a known user item; items use
  their turn and `opt` uses turn 2.
- Legacy hubs and the wall-clock ablation (`CausalAware = FALSE`) use the fallback tuple
  `(time_bucket, time_value_ns, id_rank)` only. Nanoseconds are never banded ahead of
  millisecond-only values; both use the same nanosecond scale.
- `TypeOK` requires every entry's `AtNs` and `AtMs` to be non-zero, `TimeBucket` in `0..1` and
  `TimeValueNs <= 5 * NsPerMs`.

## Action-to-clause mapping

| TLA action | U7 clause / behavior |
| --- | --- |
| `Disconnect` / `Reconnect` | Connection drop and return; `Reconnect` marks the reconnect epoch; only reachable offline with no in-flight frames. |
| `HubEmitsFeed` | Hub emits `f1` (anchored) or `f2` (unanchored), queued to `inboxFeed` while connected or `missedFeed` while offline. |
| `NodeEmitsUserItem` / `NodeEmitsAssistantItem` | Node emits `u1` or `a1`, queued to `inboxItems` / `missedItems`. |
| `DeliverWsFeed` / `DeliverWsItem` | Out-of-order WebSocket delivery from an inbox; deduplicated by set membership; entries below the clear floor are dropped. |
| `CatchUpFeed` / `CatchUpItems` | Non-resume catch-up after reconnect: moves `missedFeed` / `missedItems` into the inbox. |
| `PrependTranscriptPage` / `PrependFeedPage` | Older history page before a rewrite: transcript page brings `u1` and `a1` once the `u2` tail is visible; feed page brings `f1` once a transcript exists. |
| `PrependOlderHistoryPage` | Post-rewrite older history page: loads `u1` into the visible window and promotes deferred `f1` through `PromoteRewind` unless reconciliation is paused (`scopePaused`). |
| `EnterBeforeClear` / `ReconcileScope` | Enter the paused reconciliation view (pre-clear history or pending scope snapshot), then reconcile: clear `scopePaused` and promote deferred `f1` against the already-loaded transcript snapshot (leaving before-clear, mount/remount/conversation switch). |
| `DeliverOptimisticBubble` / `UserSendAccepted` / `EchoUserItem` | Local optimistic bubble, server acceptance and authoritative echo; the echo clears the bubble and adds `u2` once. |
| `ResolveAnchor` | Resolves `f1` only when its anchor item `u1` is visible; `f2` has no causal anchor and never resolves. |
| `SettleFallback` | Deterministic settled fallback for any held card; placement is after all known user items. |
| `ClearFloor` | Advances the floor to 2 and drops older visible items and cards; unsettled cards are filtered by `anchor_turn < floor`, consistent with the fixture reference engine. |
| `BranchRewind` | Authoritative atomic tail replacement: removes `u2` and `f2` from visible/received/inbox/missed/resolved/settled state, requires and keeps received older-history card `f1` without comparing its independent `FeedCausalSeq` with `RewindToTurn`, sets `rewritten`, resets `scopePaused` to false, records the surviving-turn proof and promotes `f1` only when its anchor `u1` is visible; replacement entries are covered by the shared fixture contract. |
| `ChainedBranchRewind` | Chained rewrite proof invalidation: after `BranchRewind`, retracts the previously proven surviving turn, rebuilds `survivingProof` fresh (`FALSE`) instead of carrying the stale proof forward, and classifies the delayed pre-rewrite turn-only card from the rebuilt proof (`turnCardVerdict = "deferred"`). Mutating the proof rebuild to keep the previous value resurrects the stale proof and violates `NoChainedStaleProofResurrection`. |
| `OverflowRetraction` | Post-rewrite bounded-retraction truncation: marks `retractionTruncated = TRUE` (floor 0) and feeds a stale replay of the unproven retracted card through `ReplayFallback`. The fail-closed fallback drops the replay when evidence is truncated; mutating it to default to `keep` resurrects `f2` and violates `NoRetractedResurrection`. |
| `RenderTimeline` | Materializes `RenderedNow` into `rendered`; single ordering key and clip. |

## Invariants

| Invariant | Meaning |
| --- | --- |
| `NoCardBeforeCausalTurn` | A resolved causally anchored card is rendered after its anchor user item and before the next user item whenever that turn exists in the visible transcript. |
| `NoUnanchoredCardFlash` | An unresolved card (not resolved and not settled) is never rendered inline; it is held. |
| `MonotonicPlacement` | State-level invariant for settled fallback cards: `CardCausalSeqV` dynamically takes `MaxUserTurn(vis)`, so a settled card follows every newly visible user item and never jumps before a known user item. Resolved anchored cards are covered by `NoCardBeforeCausalTurn`. |
| `UniqueInlineIds` | Every inline id occupies at most one position, and the optimistic bubble is never rendered alongside its authoritative echo `u2`. |
| `ClearFloorHonored` | No rendered entry, visible item or received card is below the clear floor. |
| `NoRetractedResurrection` | After `rewritten`, the retracted tail card `f2` is absent from received, resolved, settled, inbox/missed feed and rendered state, including a stale unproven-card replay after bounded-retraction evidence truncation (`retractionTruncated`). |
| `RewindDeferredConverges` | After `rewritten` with `scopePaused` false and anchor `u1` visible, older-history card `f1` is never left received-unresolved: it is resolved/settled (or not received). |
| `IndependentRewriteCoordinates` | With `rewritten` and `floor = 0`, `f1` stays in received state, proving the branch rewind never dropped it by comparing feed `causal_seq` 50 with transcript `to_turn` 1. |
| `NoChainedStaleProofResurrection` | After `chainedRewind`, the previously proven surviving turn is absent from the rebuilt proof (`~survivingProof`) and the delayed pre-rewrite turn-only card is never kept (`turnCardVerdict /= "kept"`). |
| `TypeOK` | Bounded domains, rendered projection consistency, no Epoch `0` time, disjoint resolved/settled sets and boolean `scopePaused`/`retractionTruncated`/`chainedRewind`/`survivingProof` plus bounded `turnCardVerdict`. |

`AllSafe` is their conjunction.

## Ablation

Gate 3 automatically runs `cfg/ablate.cfg`, which sets `CausalAware = FALSE` (the deliberately
buggy wall-clock-only ablation mode, not the safe legacy-hub fallback): cards render immediately by
timestamp and unresolved cards flash inline, so TLC violates `AllSafe` (exit 12). The two directed
witness configs isolate the exact production bugs and are independent manual witnesses (the runner
does not invoke them automatically):

- `cfg/ablate_causal.cfg` -> `Error: Invariant NoCardBeforeCausalTurn is violated.` (at `skew = +1`,
  hub card `f1` at `2_000_000` ns sorts before node user `u1` at `3_000_000` ns). Run from this
  module directory: `java -jar "$TLA_JAR" -config cfg/ablate_causal.cfg ChatTimelineU7.tla`.
- `cfg/ablate_unanchored.cfg` -> `Error: Invariant NoUnanchoredCardFlash is violated.` (a received
  unresolved card renders inline). Run from this module directory: `java -jar "$TLA_JAR" -config
  cfg/ablate_unanchored.cfg ChatTimelineU7.tla`.

The safe legacy-hub fallback (`hub.causal_fields = false`) is a different path from the L1
ablation: it is verified by the shared contract fixtures in `spec/fixtures/chat-timeline/`.


## Reachability probes

Gate 2 parses TLC's DOT graph independently, replays each TLC witness and requires the exact BFS
minimum. Observed BFS lengths and witnesses from the current model:

| Probe | Target milestone | BFS min | Observed BFS witness |
| --- | --- | --- | --- |
| `FeedHeld` | Anchored card received and held before any user item | 2 | `HubEmitsFeed, DeliverWsFeed` |
| `UnanchoredHeld` | Unanchored card received and held | 2 | `HubEmitsFeed, DeliverWsFeed` |
| `AnchorResolved` | `u1` visible, `f1` resolved and rendered after it | 5 | `NodeEmitsUserItem, DeliverWsItem, PrependFeedPage, ResolveAnchor, RenderTimeline` |
| `AssistantDelivered` | Assistant item `a1` delivered and rendered | 3 | `NodeEmitsAssistantItem, DeliverWsItem, RenderTimeline` |
| `SettledFallback` | Unanchored `f2` settled after known user `u1` | 6 | `HubEmitsFeed, DeliverWsFeed, NodeEmitsUserItem, DeliverWsItem, SettleFallback, RenderTimeline` |
| `HistoryPrepended` | Anchor out of window, history page prepended, `f1` resolved before `u2` | 7 | `DeliverOptimisticBubble, UserSendAccepted, EchoUserItem, PrependTranscriptPage, PrependFeedPage, ResolveAnchor, RenderTimeline` |
| `PrependFeedPageReached` | Older feed page adds `f1` | 3 | `NodeEmitsUserItem, DeliverWsItem, PrependFeedPage` |
| `OptimisticShown` | Local optimistic bubble rendered | 2 | `DeliverOptimisticBubble, RenderTimeline` |
| `SendAccepted` | Optimistic send accepted | 3 | `DeliverOptimisticBubble, UserSendAccepted, RenderTimeline` |
| `EchoReconciled` | Echo replaces optimistic bubble 1:1 | 4 | `DeliverOptimisticBubble, UserSendAccepted, EchoUserItem, RenderTimeline` |
| `OutOfOrderConverged` | Out-of-order WS delivery converges to `u1, a1` | 5 | `NodeEmitsUserItem, NodeEmitsAssistantItem, DeliverWsItem, DeliverWsItem, RenderTimeline` |
| `CatchUpFeedReached` | Disconnect, missed feed, reconnect and catch-up | 4 | `Disconnect, HubEmitsFeed, Reconnect, CatchUpFeed` |
| `CatchUpItemsReached` | Disconnect, missed item, reconnect and catch-up | 4 | `Disconnect, NodeEmitsUserItem, Reconnect, CatchUpItems` |
| `ClearFloorDropsOlder` | Clear floor 2 keeps `u2` only | 5 | `DeliverOptimisticBubble, UserSendAccepted, EchoUserItem, ClearFloor, RenderTimeline` |
| `BranchRewindReached` | Branch rewind clears the optimistic bubble with `f1` received | 4 | `HubEmitsFeed, DeliverWsFeed, DeliverOptimisticBubble, BranchRewind` |
| `BranchRewindAtomic` | Rewind keeps older-history `f1` and resolves it when `u1` loads | 6 | `HubEmitsFeed, DeliverWsFeed, DeliverOptimisticBubble, BranchRewind, PrependOlderHistoryPage, RenderTimeline` |
| `DeferredOlderPromoted` | Deferred `f1` promotes after `PrependOlderHistoryPage` loads `u1` | 5 | `HubEmitsFeed, DeliverWsFeed, DeliverOptimisticBubble, BranchRewind, PrependOlderHistoryPage` |
| `RewindScopePaused` | Paused scope keeps `f1` deferred with `u1` loaded until reconciliation | 6 | `HubEmitsFeed, DeliverWsFeed, DeliverOptimisticBubble, BranchRewind, EnterBeforeClear, PrependOlderHistoryPage` |
| `TruncatedRetractionFailsClosed` | After truncated retraction evidence, the stale unproven-card replay neither enters received state nor resurrects into the timeline | 5 | `HubEmitsFeed, DeliverWsFeed, DeliverOptimisticBubble, BranchRewind, OverflowRetraction` |
| `ChainedRewriteProofInvalidated` | After a chained rewrite retracts a previously proven surviving turn, the proof is rebuilt fresh and the delayed turn-only card is deferred rather than kept | 5 | `HubEmitsFeed, DeliverWsFeed, DeliverOptimisticBubble, BranchRewind, ChainedBranchRewind` |

Every modeled action appears in at least one probe witness or is exercised by the required-action
edge check; there are no vacuous actions.

## Single-line mutant matrix

Each mutant changes exactly one line of `ChatTimelineU7.tla` and must kill exactly its directed
invariant with zero unintended kills. `M7` covers skipping reconciliation on scope/beforeClear
transitions (the shared `PromoteRewind` helper used by `ReconcileScope` and `PrependOlderHistoryPage`),
`M8` covers dropping older-history cards by comparing feed `causal_seq > to_turn`, `M10` flips the
fail-closed truncated-retraction fallback back to `keep`, and `M11` carries the stale surviving-turn proof across a
chained rewrite:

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
| `M10_truncated_fallback_keeps_unproven` | `ReplayFallback` defaults a truncated unproven replay to `keep` (`recv \cup {"f2"}`) instead of dropping it | `NoRetractedResurrection` |
| `M11_chained_proof_carried_forward` | `ChainedBranchRewind` keeps `survivingProof` instead of rebuilding it fresh (`survivingProof' = survivingProof`) | `NoChainedStaleProofResurrection` |

## Reference traces

`traces/*.jsonl` are reference traces for the eight scenarios: `causal_precedence_hub_skew`,
`anchor_out_of_window_history_prepend`, `unanchored_hold_then_settle_fallback`,
`optimistic_send_echo_reconcile`, `reconnect_catchup_convergence`, `clear_floor_drops_older`,
`branch_rewind_atomic` and `ws_out_of_order_converged`. Each checkpoint carries the full modeled
state and was derived by replaying the scenario's modeled action sequence over the exported TLC
graph. `spec/formal/harness/trace_validator.py` checks every trace against a fresh graph and rejects
all eight tamper classes. Wave 5 PR 2 adds the server trace emitter in
`server/internal/assistant/feedwindow/formal_trace_test.go`; its emitted traces are validated against
the same fresh graph by `scripts/ci/verify_formal_ux.sh` (or directly with
`PERSONA_CHAT_TIMELINE_GRAPH_DOT=/path/to/graph.dot go -C server test -run TestFormalTraceChatTimelineU7Validator ./internal/assistant/feedwindow`).
Client trace emitters follow in Wave 5 PR 3-6.

## Running it

The harness requires JDK 17+ (OpenJDK 21 tested) and a SHA-256-pinned `tla2tools.jar` v1.7.4
(`936a2620...050e88`). It never installs Java and never commits the jar. Use a build directory
outside this module directory so the Gate 4 config paths stay absolute:

```sh
export TLA_JAR=/path/to/tla2tools.jar
BUILD="$(mktemp -d "${TMPDIR:-/tmp}/chat-timeline-tla.XXXXXX")"

python3 -I -B spec/formal/harness/anti_vacuity.py \
  --module spec/formal/ux/chat-timeline/module.json --jar "$TLA_JAR" \
  --build-dir "$BUILD" --json "$BUILD/anti-vacuity.json"

python3 -I -B spec/formal/harness/trace_validator.py "$BUILD/graph.dot" \
  --trace-dir spec/formal/ux/chat-timeline/traces --tamper-selftest \
  --json "$BUILD/trace-report.json"
```

The full local opt-in UX lane `scripts/ci/verify_formal_ux.sh` also runs this module's Gates 1-3,
Gate 4 and reference trace validation alongside `ChatScrollU4` and `ApprovalWaitU2`.

## Explicit non-goals

- No production code, Server or client, is changed by this module in Wave 5 PR 1.
- Unbounded proofs, real client rendering, network transport details and real-clock drift are
  outside this bounded model.
- Lean 4 remains deferred; this lane is L1 bounded TLA+ only.
- Out-of-band Dock, Tray, Decision and fixed Plan surfaces and the legacy-hub wall-clock fallback
  are pinned by the shared contract fixtures in `spec/fixtures/chat-timeline/`; this bounded TLA+
  model covers the inline causal timeline, the wall-clock ablation and the monotonic settled
  fallback.
- Hosted CI: the lane stays local opt-in and never edits `.github/workflows/*`.
