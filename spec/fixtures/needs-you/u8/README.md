# Needs-you cross-surface conservation fixtures (U8)

Shared cross-client fixtures pinning the U8 needs-you / owner-attention cross-surface conservation contract
(`docs/review/ux-invariants.md`, `docs/operations/dual-track-verification.md`) for the hub, the Web,
Apple, Android and HarmonyOS clients. They are machine-verifiable data only.

The existing Agents Needs-you fixtures in `spec/fixtures/needs-you/cases.json` stay untouched; this
directory is a nested `u8/` subdirectory so the Android `FixtureReader` and the counts readers, which glob
only direct `spec/fixtures/needs-you/*.json` files, keep reading the Agents-only schema unchanged.

## Files

| File | Purpose |
| --- | --- |
| `schema.json` | JSON Schema (draft 2020-12 subset used by `scripts/test/test_extension_schema.py`) for `cases.json`. |
| `cases.json` | `{"version": 1, "cases": [...]}` with the 24 required scenarios. |
| `known_differences_baseline.json` | `{"version": 1, "by_client": {...}}`: the per-client ceiling for `known_differences` marks. The validator requires the corpus counts to equal this baseline and the baseline never to rise against the base commit, so a new mark or an un-lowered baseline fails. |
| `scripts/test/test_needs_you_u8_fixtures.py` | Pure Python standard-library validator: schema check, reference replay of every event sequence, invariant checks, `known_differences` shape, baseline ratchet and tamper self-tests. |

## Contract clauses

The U8 contract has four core mathematical principles: conservation (`>= 1` at convergence), single-ownership
exclusivity (`<= 1` per count scope), one single semantic source, and transient convergence. The fixture
validator enforces them through ten named U8 clauses:

- `U8-CONSERVATION`: at convergence, every server-canonical active owner-visible request is counted on at
  least one surface (`exists s: x[r, s] == 1`); an unknown server count is never treated as a counted zero.
- `U8-EXCLUSIVITY`: across partitioned count surfaces for the same count scope (`main_tray` and
  `main_badge` for `main`; `d1_tree` for `d1`), a request counts on at most one surface always and on
  exactly one at convergence; a suppressed request counts on zero surfaces.
- `U8-SUPPRESSED-ZERO`: `deferred`, `dismissed`, `briefing_held`, `can_wait`, `parked`, `superseded`,
  `supervisor_held` and `resolved` requests count nowhere on owner-attention surfaces.
- `U8-SINGLE-SOURCE`: counts derive from one canonical server projection (owner scope, phase, visibility,
  rollup, pipeline, generation); clients never invent an owner request or let a stale snapshot override a
  newer authoritative state.
- `U8-CONVERGENCE`: a bounded read, push, local action or handoff reconciles to the canonical projection
  with generation fencing; older snapshots never resurrect answered, dismissed, deferred or handed-off
  items.
- `U8-PARENT-CHILD-ONCE`: when a visible waiting parent carries a child action, the parent counts once and
  the child counts nowhere of its own; when the parent is parked, the parent counts nowhere and the child
  action counts once on its own surface; the parent-child pair never counts twice.
- `U8-PIPELINE-ONCE`: a cardless `role_pipeline` `owner_action_required` request is counted once; the
  pipeline dock is either the owning surface (`slot == "dock"`) or a view of the same slot, never an
  additive second count.
- `U8-SCOPE-DISJOINT`: `main` and `d1` owner scopes are disjoint; a request never counts on a surface of
  the other scope.
- `U8-LISTED-NOT-COUNTED`: listing is decoupled from the active phase. Every documented listed-but-uncounted
  reason is explicit via `listed_not_counted == true` with a zero count: a muted row, a quiet task's row, a
  `can_wait` decision folded at the foot of Needs you (`docs/design/DESIGN_SYSTEM.md:1314`,
  `docs/assistant/todo-status-sop.md:424-425`) and a `briefing_held` decision or held question
  (`docs/design/DESIGN_SYSTEM.md:1226`, `spec/fixtures/needs-you/README.md:23`,
  `docs/protocol/counts.md:152`). `deferred`, `dismissed`, `parked`, `superseded`, `supervisor_held` and
  `resolved` rows have no Needs you row; `archived` rows are neither listed nor counted; `overflow` rows are
  not listed and are not counted by the visible section header (they still count on their canonical owner
  surface); `archived` and `overflow` visibility override listing to false for every phase; a carried child
  is not listed on its own; a bot Home Chat is listed and counted once with `bot_homes` reporting it without
  changing the count. The hidden phases have no Needs you row: `deferred`/Later and `dismissed` are hidden by
  `decisionHidden` (`server/internal/assistant/todo/projection/view.go:574`) and `decisionDismissed`
  (`web/src/lib/supervision.ts:223-228`); `superseded` closes as Done
  (`docs/assistant/todo-status-sop.md:53`); `parked` is Waiting (`docs/design/DESIGN_SYSTEM.md:1302`);
  `supervisor_held` is in no row (`spec/fixtures/needs-you/README.md:24`); `resolved` has no Needs you row
  (`docs/design/DESIGN_SYSTEM.md:3618`).
- `U8-UNKNOWN-NOT-ZERO`: an unknown server count is reported as `"unknown"`, never silently collapsed to
  `0`; when an optional counts-view field such as `inbox_unread` is absent, present required counts stay
  available.

## Case shape

- `name`: stable snake_case scenario id; all 24 names are required.
- `description`: what contract rule the case pins.
- `contract`: non-empty list of the U8 clause names above.
- `initial`: `requests` (one or two requests), `rollup`, `generation`, `applied_generation`,
  `client_view`, and optional `pending_reads`, `fenced` and `counts_view`.
- `events`: ordered operations applied to the reference model; an event may carry a `checkpoint` name.
- `expected`: `converged`, `requests`, `surface_totals`, `totals`, `checkpoints` and optional
  `counts_view`.
- `known_differences`: explicit client drift marks (`client`, `decision`, `why`, `source`, `replace`).
- `source`: verified repository `path:line` references for the scenario's motivating code.

### Request records

- `id`: `r1` or `r2` (a scenario has one or two requests).
- `owner`: `main` or `d1`.
- `phase`: `active`, `deferred`, `dismissed`, `briefing_held`, `can_wait`, `parked`, `superseded`,
  `supervisor_held`, `resolved`. `active`, `can_wait` and `briefing_held` rows are listed; the other
  phases have no Needs you row.
- `visibility`: `visible`, `folded`, `overflow`, `archived`, `muted`. `visible`, `folded` and `muted`
  rows are listed; `archived` and `overflow` override listing to false for every phase.
- `slot`: `main_tray`, `main_badge`, `d1_tree`, `dock` (consistent with the owner; `dock` requires
  `cardless == true`).
- `cardless`: the request is a cardless `role_pipeline` `owner_action_required` request.
- `bot_home`: the request is a bot Home Chat (requires `visible` or `folded`).
- `quiet_task`: the request belongs to a quiet task whose owner decision follows its supervisor; a listed
  quiet-task row stays listed and counts nowhere.
- `server_known`: the server count projection is known; `false` makes `reported` `"unknown"`.

`rollup` is `none`, `parent_waiting` (r1 parent active, r2 child active carried under it) or
`parent_parked` (r1 parent parked, r2 child action counted on its own). `cardless` and a non-`none`
rollup are mutually exclusive.

### Counts

Count surfaces are `main_tray`, `main_badge`, `d1_tree` and `dock`.

- A request counts nowhere when `server_known == false`, its visibility is `muted` or `archived`, its phase
  is suppressed, it is a quiet task (`quiet_task == true`), or it is a carried child
  (`rollup == "parent_waiting"` and `id == "r2"`).
- Otherwise a cardless request whose slot is `dock` counts on `dock`; a `main` owner counts on its
  `main_tray` or `main_badge` slot; a `d1` owner counts on `d1_tree`. A cardless request whose slot is a
  scope surface is counted there and the dock is a non-additive view (dock count 0).
- Listing is decoupled from the active phase. A row is listed when its phase is `active`, `can_wait` or
  `briefing_held`, its visibility is `visible`, `folded` or `muted`, and it is not a carried child. A listed
  row has `listed_not_counted == true` exactly when its visibility is `muted`, it is a quiet task, or its
  phase is `can_wait` or `briefing_held`; such a row has zero count and `header_count == 0`. `archived` and
  `overflow` visibility override listing to `false` for every phase; `overflow` requests still count on
  their canonical owner surface but have `header_count == 0`. `deferred`, `dismissed`, `parked`,
  `superseded`, `supervisor_held` and `resolved` rows are not listed and count nowhere. Carried-child rows
  are not listed and count nowhere. `visible` and `folded` active rows have `header_count == total_count`.
- `reported` is the total count, or `"unknown"` when `server_known == false`.
- `surface_totals.section_header` sums `header_count` across requests; `totals.counted`, `totals.listed`,
  `totals.listed_not_counted` and `totals.bot_homes` summarize the listed and counted rows.

### Events

| Event | Meaning |
| --- | --- |
| `server_update {request, field, value}` | A canonical server projection change (`phase`, `visibility`, `slot`, `cardless`, `bot_home`, `quiet_task`, `server_known`); bumps the generation and records a snapshot payload. |
| `local_action {request, action}` | A local owner or supervisor action (`answer`, `dismiss`, `later`, `supervisor_handoff`, `supersede`, `escalate`, `release_briefing`); updates the canonical phase optimistically, sets the client view, fences non-active outcomes, bumps the generation and advances the applied generation. |
| `rollup_action {action}` | Parent-child rollup transition (`attach`, `park_parent`, `escalate_parent`, `detach`). |
| `start_read` | Issues a snapshot read at the current generation; its payload is the current canonical phases. |
| `deliver_snapshot {generation}` | Delivers the in-flight snapshot for that generation. A snapshot older than `applied_generation` is rejected (generation fencing). |
| `push_snapshot {generation}` | Server push of a recorded snapshot generation; a fresh generation-1 push applies, while an older generation is rejected (generation fencing). |

`converged` is true when `applied_generation == generation`, no read is in flight and every client view
equals its canonical phase. Every event is checked against the U8 invariants; every case has at least one
checkpoint whose request and surface expectations are asserted exactly.

### Counts view (P2-5)

A case may carry `initial.counts_view` with `required`, `optional` and `present` count ids. The reference
model reports present ids in `expected.counts_view.available` and absent ids in
`expected.counts_view.unavailable`; an absent optional field never removes a present required count from
`available`.

## The 24 scenarios

| Scenario | Defect class / contract | Expected outcome |
| --- | --- | --- |
| `supervised_failed_start_suppressed` | P1-1, P1-3; suppressed-zero | A supervised failed start counts nowhere; Android's supervised failed-start count is marked as a known difference (Web, Apple and Harmony exclude supervised failed starts). |
| `supervised_interruption_handoff_suppressed` | P1-3; convergence | A supervisor handoff suppresses the request and fences the non-active view. |
| `unsupervised_failed_start_counted` | conservation | An unsupervised failed start counts once on its owning surface. |
| `superseded_replacement_suppressed` | suppressed-zero | A superseded request counts nowhere; the active replacement counts once. |
| `cardless_pipeline_owner_action_dock_view` | P1-2; pipeline-once | The cardless pipeline counts on its owning surface; the dock is a non-additive view. |
| `cardless_pipeline_owns_dock_slot` | pipeline-once | When the dock owns the slot it counts once and scope surfaces add nothing. |
| `parent_waiting_child_action_once` | P1-5; parent-child-once | The waiting parent counts once; the carried child counts nowhere of its own. |
| `parent_parked_child_action_visible` | P1-5; parent-child-once | The parked parent counts nowhere; the child action counts once on its own surface. |
| `briefing_held_suppressed` | P1-4; suppressed-zero; listed-not-counted | A briefing-held decision stays listed in the uncounted Needs you group and counts nowhere. |
| `can_wait_suppressed` | P1-4; suppressed-zero; listed-not-counted | A Can wait decision stays listed at the foot of Needs you and is left out of the owner-attention count. |
| `dismissed_decision_suppressed` | P1-4; convergence | A dismissed decision is suppressed after the local action. |
| `later_deferred_suppressed` | P1-4; convergence | A Later-deferred decision is suppressed and fenced. |
| `stale_snapshot_generation_fenced` | convergence; single-source | A stale generation-0 snapshot delivered after a generation-1 dismiss is rejected and never resurrects the count. |
| `push_snapshot_converges` | convergence; conservation | A fresh generation-1 server push converges the client view to the canonical projection. |
| `stale_push_generation_fenced` | convergence; suppressed-zero | A stale generation-0 server push delivered after a generation-1 dismiss is rejected and never resurrects the active count. |
| `overflow_visibility_header_not_counted` | P2-2; listed-not-counted | Overflow keeps its canonical count but is unlisted and excluded from the section header. |
| `muted_listed_not_counted` | P2-4; listed-not-counted | A muted row is listed with `listed_not_counted` true and counts nowhere. |
| `archived_suppressed_not_listed` | P2-4; suppressed-zero | An archived request is neither listed nor counted. |
| `bot_home_listed_and_counted` | P2-4; conservation | A bot Home Chat is listed and counted once with a `bot_homes` tally. |
| `main_tray_and_badge_scope_partition` | P2-1; exclusivity | Main tray and main badge partition main-scope requests without double counting. |
| `main_and_direction_scope_disjoint` | scope-disjoint | Main-scope and direction-scope counts stay disjoint. |
| `quiet_task_supervisor_routing` | P2-3; suppressed-zero; listed-not-counted | A quiet task's owner request stays listed and uncounted while active, then follows its supervisor and stays suppressed on owner-attention surfaces. |
| `unknown_count_remains_unknown` | unknown-not-zero | An unknown server count is reported as `"unknown"`, never 0. |
| `optional_field_absent_counts_stay_available` | P2-5; single-source | Present required counts stay available when optional `inbox_unread` is absent. |

## Known differences

Each `known_differences` entry marks today's drift for one client (`server`, `web`, `apple`, `android`,
`harmony`). The corpus carries 29 marks across 16 of the 24 scenarios (apple 10, android 10,
harmony 9); the server and Web carry none. `known_differences_baseline.json` pins those per-client
counts as a ceiling that only goes down: a new mark fails until a production fix removes an old one, and
removing a mark requires lowering the baseline in the same change:

- `decision`: the defect-class decision id (`U8-P1-1-STALE-TREE`, `U8-P1-2-*`, `U8-P1-3-*`, `U8-P1-4-*`,
  `U8-P1-5-*`, `U8-P2-1-*` ... `U8-P2-5-*`).
- `why`: one sentence naming the production behavior that drifts.
- `source`: verified repository `path:line` references for the drifting code.
- `replace`: non-empty dotted paths into `expected` with today's value. Every path must exist in `expected`
  and every replacement must differ from the expected value; the validator rejects a vacuous mark.

All 24 scenarios have verified `source` `path:line` references; the validator rejects any reference to a
missing file or an out-of-range line.

## Verification

```sh
python3 -B scripts/test/test_needs_you_u8_fixtures.py -v
```

The validator checks `cases.json` against `schema.json`, requires exactly the 24 scenario names, replays
every event sequence through the reference model, checks every U8 invariant at every event, checkpoint and
final state, compares every expected field and checkpoint, checks `known_differences` shape and non-vacuous
replacements, enforces the `known_differences_baseline.json` only-down ratchet (including against the base
commit), verifies every source `path:line` exists, and asserts that both push scenarios replay real `push_snapshot` events. Negative tamper self-tests prove that a
double-counted expectation, a dropped conservation count, a suppressed non-zero count, a missing field, an
unknown surface, a stale resurrection, a scope leak, a hidden `can_wait` row and a malformed or vacuous known
difference are all deterministically rejected. Unit tests also pin every documented listed-but-uncounted reason
(`muted`, `quiet_task`, `can_wait`, `briefing_held`) and the `archived`/`overflow` listing overrides.
