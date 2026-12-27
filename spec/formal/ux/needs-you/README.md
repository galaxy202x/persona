# NeedsYouU8 - bounded TLA+ model of U8 needs-you cross-surface conservation

This directory holds the Wave U8 PR 1 L1 bounded TLA+ specification for the U8 needs-you /
owner-attention cross-surface conservation contract (`docs/review/ux-invariants.md`,
`docs/operations/dual-track-verification.md`, tracking issue #40625). It models two owner requests
moving through the needs-you lifecycle, the partitioned count surfaces and owner scopes, parent-child
rollup, cardless `role_pipeline` owner actions, visibility and listing policy (listing is decoupled
from the active phase; muted, `canWait` and `briefingHeld` rows stay listed while counting nowhere),
distinct strictly increasing server revisions, generation-fenced snapshot reads that capture the
actual snapshot payload and pushes, single-source projections, count-availability reporting and
unknown count reporting. The matching cross-client data contract lives in
`spec/fixtures/needs-you/u8/`.

**Scope note.** Wave U8 PR 1 delivers the specification, model and configs only. No production Server,
Web, Apple, Android or HarmonyOS code is changed; production fixes follow in later U8 waves.

## Files

- `NeedsYouU8.tla` - the bounded state machine: server lifecycle transitions, local owner and supervisor
  actions, parent-child rollup transitions, cardless pipeline and dock ownership, visibility and slot
  transitions, generation-fenced snapshot reads and pushes, count availability, projection
  reconciliation, the ten U8 clause invariants (including `SingleSource`), `TypeOK`, and twenty-two
  reachability probe predicates.
- `module.json` - harness descriptor: configs, invariants, required actions, probes, ablation, invariant
  config template and the single-line mutant matrix.
- `cfg/normal.cfg` - normal online graph (`NormalNext`, without `ReadTimeout`), `AllSafe`, deadlock
  checked.
- `cfg/fault.cfg` - full `Next` graph including `ReadTimeout`, `AllSafe`, deadlock checked.
- `cfg/deadlock.cfg` - full `Next` graph with only TLC's deadlock detector.
- `cfg/graph.cfg` - full `Next` graph dump for probes.
- `cfg/ablate.cfg` - ablation `Strict = FALSE`; TLC must violate `AllSafe` with exit code 12.
- `cfg/probe_*.cfg` - twenty-two BFS-minimal reachability probes (negated targets).
- `../.gitignore` (`spec/formal/ux/.gitignore`) - shared UX ignore file that ignores local TLC and mutant
  build output.

## State abstraction and bounds

The production needs-you projection has unbounded requests, arbitrary ids and unbounded generations. The
bounded model uses two requests (`r1` owned by the main scope, `r2` owned by direction `d1`), a bounded
server projection generation in `0..3` (`MaxGen = 3`) where every server revision strictly advances the
generation, at most one in-flight snapshot read that captures its generation and actual phase payload, and
a bounded push channel:

| Model item | Bound / abstraction |
| --- | --- |
| `phase1` | `r1` ranges over all nine lifecycle phases: `active`, `deferred`, `dismissed`, `briefingHeld`, `canWait`, `parked`, `superseded`, `supervisorHeld`, `resolved`. |
| `phase2` | `r2` is bounded to `active` and `canWait`, the states the direction-scope and rollup probes need. |
| `visible1` | `r1` ranges over `visible`, `folded`, `overflow`, `archived`, `muted`; `r2` is always visible. |
| `slot1` / `pipeline` | `r1` owns `mainTray`, `mainBadge` or `dock`; `pipeline` marks a cardless `role_pipeline` owner action; `slot1 = "dock"` requires `pipeline` and `rollup = "none"`. |
| `rollup` | `none`, `parentWaiting` (`r1` parent active, `r2` child carried), `parentParked` (`r1` parent parked, `r2` child action counted on its own). Rollup and `pipeline` are mutually exclusive. |
| `gen` / `appliedGen` | Server projection generation and last client-applied snapshot generation in `0..3`. Every server revision requires `gen < MaxGen` and sets `gen' = gen + 1`, so no two revisions share a generation; `MaxGen = 3` is the smallest bound that keeps the three-revision `AttachChild -> ParkParent -> EscalateParent` chain reachable. Setup transitions (`SetVisibility`, `SetMainSlot`, `SetPipeline`) are bounded to the first revision (`gen = 0`). |
| `pendingReads` | At most one in-flight read: `{}` or `{g}` for `g` in `0..3`. `StartRead` requires no pending read and captures the current generation and `phase1` in `pendingReads` and `readPhase`; it is bounded to `phase1` in `active` and `briefingHeld`. A stale read delivered after `appliedGen` advanced past its captured generation must be rejected. |
| `readPhase` | The actual captured snapshot payload: `"none"` whenever `pendingReads = {}`, otherwise the `phase1` captured at `StartRead`. `ApplySnapshot` uses only this captured payload, never the live phase at apply time. |
| `viewActive1` / `viewSynced1` | Client view abstraction for `r1`: whether the view is still the active state and whether it equals the canonical phase (`Converged = appliedGen = gen /\ pendingReads = {} /\ viewSynced1`). |
| `fenced1` | The client applied a non-active local or snapshot outcome; a fenced client view is never active (`NoStaleResurrection`). |
| `lastPush` | Outcome of the last push: `none`, `applied` or `rejected`. `PushSnapshot(g)` is bounded to a fresh current-generation push while `phase1 = "active"` and `gen >= 1`, and a stale generation-0 push carrying the initial active payload after `appliedGen >= 1`; older pushes are rejected and never resurrect a closed or answered item. |
| `lastSnapshot` | Outcome and generation of the last `ApplySnapshot`: `none`, `applied0..3` or `rejected0..3`. Every other action resets it to `none`, so it witnesses a stale-read rejection without multiplying idle states. |
| `serverKnown` / `reported` | Server count projection availability and the independent client report state (`unknown`, `zero` or `counted`). Init sets `counted`; `ServerCountUnknown` sets `unknown`; `ServerCountKnown` sets `counted`. |
| `clientRows` / `coreSummary` / `legacyTree` | `clientRows` is the dynamically refreshed client-visible listed row count (`RowsFor(phase1, phase2, visible1, rollup)`): `active`, `canWait` and `briefingHeld` rows stay listed (r1 with `visible`, `folded` or `muted`; r2 `active` or `canWait`), so `clientRows` takes values `0`, `1` or `2` and never exceeds the two canonical requests. `coreSummary` follows the next canonical total (`TotalFor(...)`) eagerly on every transition. `legacyTree` is the legacy direction-tree count: phase and rollup canonical transitions in a non-converged state update `coreSummary` immediately while `legacyTree` keeps its previous value, creating reachable transient drift (`coreSummary /= legacyTree`); every subsequent transition refreshes `legacyTree`, and `ApplySnapshot`, `PushSnapshot`, `ReadTimeout` and `ReconcileProjections` synchronize both summaries to the canonical total. |

Every variable ranges over a finite set; there is no unbounded counter. `ReconcileProjections` is
client-only and enabled in every state, so the bounded graph has no deadlocks; every server revision
strictly advances `gen`, and no transition mutates the server projection without advancing it. The full
graph has 9007 distinct states and 44814 edges from one initial state; the `normal`, `fault`, `deadlock`
and `graph` configs each find 9007 distinct states.

## U8 clause to TLA+ invariant mapping

`TypeOK` is a separate type invariant (bounded domains and slot/owner/pipeline/rollup consistency), not
one of the ten U8 clauses. The ten clauses map one-to-one onto the other invariants:

| U8 clause | TLA+ invariant(s) |
| --- | --- |
| `U8-CONSERVATION` | `ConservationAtConvergence` |
| `U8-EXCLUSIVITY` | `NoDoubleCount` (with `ConservationAtConvergence` for `== 1` at convergence and `SuppressedZero` for suppressed zero) |
| `U8-SUPPRESSED-ZERO` | `SuppressedZero` |
| `U8-SINGLE-SOURCE` | `SingleSource` (`clientRows <= 2` and `Converged => coreSummary = legacyTree`) |
| `U8-CONVERGENCE` | `NoStaleResurrection` with the `Converged`, `ApplySnapshot` and `PushSnapshot` generation fence |
| `U8-PARENT-CHILD-ONCE` | `ParentChildOnce` |
| `U8-PIPELINE-ONCE` | `PipelineOnce` |
| `U8-SCOPE-DISJOINT` | `ScopeDisjoint` |
| `U8-LISTED-NOT-COUNTED` | `VisibilityPolicy` |
| `U8-UNKNOWN-NOT-ZERO` | `UnknownNotZero` |
| (type invariant, not a U8 clause) | `TypeOK` |

## Action-to-clause mapping

| TLA action | U8 clause / behavior |
| --- | --- |
| `StartRead` / `ApplySnapshot(g)` / `ReadTimeout` | `StartRead` captures the current generation and actual `phase1` payload in `pendingReads` and `readPhase`; `ApplySnapshot` applies only that captured payload, never the live phase, with generation fencing (`g >= appliedGen` applies; an older snapshot is rejected and records `lastSnapshot = "rejected<g>"`), and `ReadTimeout` drops a pending read. |
| `PushSnapshot(g)` | Generation-fenced server push: a fresh current-generation push while `phase1 = "active"` converges the client view and synchronizes `clientRows`, `coreSummary` and `legacyTree`; a stale generation-0 push carrying the initial active payload after `appliedGen >= 1` is rejected and sets `lastPush = "rejected"` without changing the view. |
| `HoldForBriefing`, `SetCanWait`, `Park`, `SupervisedFailure` | Server lifecycle transitions into suppressed states (`briefingHeld`, `canWait`, `parked`, `supervisorHeld`) without a local optimistic view; each strictly advances `gen` (`gen' = gen + 1`). |
| `CardAnswer`, `Dismiss`, `Later`, `SupervisorHandoff`, `Supersede` | Local owner/supervisor actions that move `r1` into `resolved`, `dismissed`, `deferred`, `supervisorHeld` or `superseded`, fence the client view, advance `gen` and `appliedGen` to the same distinct generation. |
| `Escalate`, `BriefingRelease` | Local actions returning a parked/supervisor-held or briefing-held request to `active` and clearing the fence, with a distinct generation. |
| `AttachChild`, `ParkParent`, `EscalateParent`, `DetachChild` | Parent-child rollup: attach the carried child, park the parent (suppressed while the child surfaces), escalate the parent back to `parentWaiting`, detach; each advances `gen`. |
| `SetPipeline`, `PipelineOwnsDock`, `ClearPipeline` | Cardless `role_pipeline` owner action: dock as a view of the same slot, dock as the owning surface, or back to a scope surface; `SetPipeline` is bounded to `gen = 0`, and every step advances `gen`. |
| `SetMainSlot`, `SetVisibility` | Main-scope surface partition and visibility policy transitions, bounded to `gen = 0` and advancing `gen` to `1`. |
| `ServerCountUnknown`, `ServerCountKnown` | Server count availability transitions and the explicit client `reported` state update, each advancing `gen`. |
| `ReconcileProjections` | Client-only projection reconciliation, enabled in every state: refreshes `clientRows` to the canonical listed row count (`RowsNow`) and sets `coreSummary = legacyTree = TotalNow` without changing the server revision. |

Phase and rollup canonical transitions update `coreSummary` eagerly and leave `legacyTree` unchanged
when the next state is not converged, making transient drift reachable in bounded one-step states;
every subsequent transition refreshes `legacyTree`, and the convergence actions (`ApplySnapshot`,
`PushSnapshot`, `ReadTimeout`) plus `ReconcileProjections` synchronize both summaries.

## Invariants

| Invariant | Meaning |
| --- | --- |
| `TypeOK` | Bounded domains, slot/owner/pipeline/rollup consistency and bounded client projection variables. |
| `NoDoubleCount` | For every request and count scope, the partitioned surfaces sum to at most one (`<= 1`). |
| `ConservationAtConvergence` | At convergence every countable active request is counted on at least one surface (`exists s: Count(r, s) = 1`). |
| `SuppressedZero` | Every suppressed phase counts zero on every surface. |
| `ParentChildOnce` | A carried child counts zero; a parked parent is parked and counts zero; the parent-child pair scope total is at most one. |
| `PipelineOnce` | A dock count is never additive; a cardless active pipeline counts once either on the owning dock or on its slot with a non-additive dock view. |
| `ScopeDisjoint` | A request never counts on a surface outside its owner scope (the pipeline dock is the only out-of-scope surface and is governed by `PipelineOnce`). |
| `NoStaleResurrection` | A fenced client view is never active; a stale snapshot (captured older payload) or push cannot resurrect a resolved, dismissed, deferred or handed-off item. |
| `VisibilityPolicy` | Listing is decoupled from the active phase: muted, `canWait` and `briefingHeld` rows stay listed and listed-not-counted with zero count; archived is unlisted and uncounted; overflow is unlisted with header count zero; visible/folded active rows are listed; `deferred`, `dismissed`, `parked`, `superseded`, `supervisorHeld` and `resolved` rows are not listed; `r2` `canWait` stays listed and uncounted. |
| `UnknownNotZero` | When the server count is unknown, the independent client `reported` state stays `unknown` rather than collapsing to `zero`. |
| `SingleSource` | `clientRows <= 2` (clients never invent a non-canonical request) and at convergence `coreSummary = legacyTree` (Core summary and legacy direction tree never drift at convergence). `Converged` does not mention either summary variable, so the implication is non-tautological: transient drift is reachable while not converged. |

`AllSafe` is their conjunction.

`M11_single_source_drift` guards the convergence-reconciliation half of `SingleSource` (`Converged =>
coreSummary = legacyTree`) by keeping a stale `legacyTree` when `PushSnapshot` converges. The
row-invention half (`clientRows <= 2`) is guarded by the dynamic `RowsFor` transitions in the model and
by the shared fixture replay validator in `spec/fixtures/needs-you/u8/`.

## Ablation

Gate 3 automatically runs `cfg/ablate.cfg`, which sets `Strict = FALSE` and disables the suppression,
visibility, rollup carrying, scope fencing, dock view ownership and snapshot fencing guards. The initial
state stays safe; after a transition such as `SetVisibility` or `StartRead` the guards are off and TLC
violates `AllSafe` (exit 12).

## Reachability probes

Gate 2 parses TLC's DOT graph independently, replays each TLC witness and requires the exact BFS
minimum. Observed BFS lengths and witnesses from the current model:

| Probe | Target milestone | BFS min | Observed BFS witness |
| --- | --- | --- | --- |
| `SupervisedFailedStart` | Supervised failure sets `supervisorHeld` without a local fence | 1 | `SupervisedFailure` |
| `UnsupervisedFailedStartCounted` | Active `r1` with `r2` moved to `canWait` | 1 | `SetCanWait` |
| `SupersededFenced` | Superseded request with fenced view | 1 | `Supersede` |
| `CardlessPipelineOwnerAction` | Cardless pipeline as a view of its slot | 1 | `SetPipeline` |
| `PipelineDockOwnsSlot` | Cardless pipeline owning the dock | 2 | `SetPipeline, PipelineOwnsDock` |
| `ParentParkedChildAction` | Parent parked while child stays active | 2 | `AttachChild, ParkParent` |
| `BriefingHeldSuppressed` | Briefing-held suppressed phase stays listed (`clientRows = 2`) | 1 | `HoldForBriefing` |
| `CanWaitSuppressed` | Can wait suppressed phase stays listed (`clientRows = 2`) | 1 | `SetCanWait` |
| `DismissedSuppressed` | Dismissed fenced phase | 1 | `Dismiss` |
| `LaterDeferred` | Later-deferred fenced phase | 1 | `Later` |
| `StaleSnapshotFenced` | Stale generation-0 read still in flight after a generation-1 dismiss | 2 | `StartRead, Dismiss` |
| `StaleReadDistinctGenerations` | Generation-1 read captured as active is fenced after Dismiss moved to generation 2 | 4 | `SetVisibility, StartRead, Dismiss, ApplySnapshot` |
| `OverflowVisibility` | Overflow visibility policy | 1 | `SetVisibility` |
| `MutedListedNotCounted` | Muted listed-not-counted policy stays listed (`clientRows = 2`) | 1 | `SetVisibility` |
| `ArchivedSuppressed` | Archived suppressed policy | 1 | `SetVisibility` |
| `QuietSupervisorHandoff` | Local supervisor handoff with fence | 1 | `SupervisorHandoff` |
| `UnknownCountReported` | Unknown server count keeps the client report at `unknown` | 1 | `ServerCountUnknown` |
| `ConvergedAfterSnapshot` | Server phase change, snapshot read and apply converge the client view | 3 | `HoldForBriefing, StartRead, ApplySnapshot` |
| `PushSnapshotConverged` | Fresh generation-1 push converges the active client view | 2 | `SetVisibility, PushSnapshot` |
| `StalePushFenced` | Stale generation-0 push after a generation-1 dismiss is fenced | 2 | `Dismiss, PushSnapshot` |
| `SingleSourceReconciled` | After a phase transition drifts the summaries, a fresh generation-1 push converges and reconciles both to the canonical total (`clientRows = 2`) | 2 | `SetCanWait, PushSnapshot` |
| `ProjectionDriftObserved` | Reachable transient Core summary vs legacy direction-tree drift | 1 | `HoldForBriefing` |

Every modeled action appears in at least one probe witness or is exercised by the required-action edge
check; there are no vacuous actions and every probe witness has at least one action.

## Single-line mutant matrix

Each mutant changes exactly one line of `NeedsYouU8.tla` and must kill exactly its directed invariant
with zero unintended kills:

| Mutant | Perturbation | Killed invariant |
| --- | --- | --- |
| `M1_type_out_of_domain` | `SetCanWait` writes phase `"bogus"` for `r1` | `TypeOK` |
| `M2_double_count_main_badge` | main badge counts a main request in addition to its slot when rollup is none | `NoDoubleCount` |
| `M3_conservation_drops_overflow` | counted visibility drops `overflow` | `ConservationAtConvergence` |
| `M4_suppressed_dismissed_counts` | suppression set drops `dismissed` | `SuppressedZero` |
| `M5_parent_child_double_count` | carried child is never suppressed | `ParentChildOnce` |
| `M6_pipeline_dock_additive` | the dock counts whenever a pipeline is present, even as a view | `PipelineOnce` |
| `M7_scope_leak_to_direction` | `InScope` ignores the owner scope once the generation advances | `ScopeDisjoint` |
| `M8_stale_snapshot_resurrects` | `ApplySnapshot` drops the `g >= appliedGen` fence and replays a captured stale active payload after Dismiss | `NoStaleResurrection` |
| `M9_header_counts_overflow` | the section header count includes overflow-hidden rows | `VisibilityPolicy` |
| `M10_unknown_collapses_zero` | `ServerCountUnknown` writes `reported' = "zero"` instead of `"unknown"` | `UnknownNotZero` |
| `M11_single_source_drift` | `PushSnapshot` keeps the stale `legacyTree` instead of synchronizing it on convergence | `SingleSource` |

## Running it

The harness requires JDK 17+ (OpenJDK 21 tested) and a SHA-256-pinned `tla2tools.jar` v1.7.4
(`936a2620...050e88`). It never installs Java and never commits the jar. Use a build directory
outside this module directory so the Gate 4 config paths stay absolute:

```sh
export TLA_JAR=/path/to/tla2tools.jar
BUILD="$(mktemp -d "${TMPDIR:-/tmp}/needs-you-tla.XXXXXX")"

python3 -I -B spec/formal/harness/anti_vacuity.py \
  --module spec/formal/ux/needs-you/module.json --jar "$TLA_JAR" \
  --build-dir "$BUILD" --json "$BUILD/anti-vacuity.json"
```

The full local opt-in UX lane `scripts/ci/verify_formal_ux.sh` also runs this module's Gates 1-4
alongside `ChatScrollU4`, `ApprovalWaitU2` and `ChatTimelineU7`.

## Explicit non-goals

- No production code, Server or client, is changed by this module in Wave U8 PR 1.
- Unbounded proofs, real client rendering, network transport details and real-clock drift are outside
  this bounded model.
- Lean 4 remains deferred; this lane is L1 bounded TLA+ only.
- Cross-client fixture scenarios and `known_differences` marks live in `spec/fixtures/needs-you/u8/`;
  this bounded TLA+ model covers the cross-surface count policy, rollup, pipeline, visibility,
  generation fencing, push reconciliation and single-source projection.
- Hosted CI: the lane stays local opt-in and never edits `.github/workflows/*`.
