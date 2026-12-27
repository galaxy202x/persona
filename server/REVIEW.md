# Server review guide

Colocated scoped review guide for `server/**`. Apply it together with the root `REVIEW.md` and any
`REVIEW.md` in the changed package's ancestor chain (for example a package-local guide under
`server/internal/assistant/`); nearest guides add rules and never weaken ancestors. Load every guide
from the pull request's trusted base commit, never from the candidate head. It covers the Go hub,
managers, node and extension host. Read `server/internal/CLAUDE.md` before changing domain packages.

Changes to server-side UI projections also apply the shared UX invariants in
`docs/review/ux-invariants.md` (the canonical block is synced into the projection packages' own
`REVIEW.md` files): cards, placements, navigation preferences, counts and other projected state are
shared product truth and must keep every client deriving the same answer.

## Core domain invariants

- **permconfirm** (`server/internal/assistant/task/permconfirm`): the permission preview revision must equal
  the revision actually applied. Stale, missing, unknown or expired outcomes and ceiling checks fail closed;
  a single decision is recorded once and never silently approved or replayed.
- **rolepipeline** (`server/internal/assistant/rolepipeline`): handoffs and succession carry explicitly
  confirmed capability and mode; stage transitions persist typed outcomes before delivery, concurrent
  review and redelivery stay idempotent, failed stages return to a blocked or recoverable state, and
  cancelled or settled stages never resurrect.
- **extmgr** (`server/internal/extmgr`): extension lifecycle, explicit scopes and permissions, verified
  installation and host policy. `extension.Registry` selects at most one active provider per capability, and
  each dataset has at most one writer at a time, so old and new providers of the same capability never
  coexist as writers or write different datasets concurrently. A stateful-writer handoff or rollback drains
  and stops the old process before starting the next generation, and a quiescent window with no active
  writer during that drain, stop and restore sequence is legitimate; overlapping writers or starting the
  next provider before a verified drain are not. Upgrade or rollback preserve user data when an extension is
  switched off. Extensions never import `server/internal` or sibling extensions.

For new or changed invariants in these packages or in hub/node state machines, require negative
fail-closed and boundary tests, not only happy-path coverage. A new concurrency protocol or critical UX
state machine, or added transitions or invariants on one, also needs a matching executable verification
artifact in the same PR (root `REVIEW.md`, section 1, New-FSM anti-rot); review-rule only, no new hosted CI.

## Extension-First smuggling check

Apply `docs/SUPER_RULES.md` Rule 6 and the extension admission ladder in `docs/extensions/extensions.md`
(also summarized in `.claude/skills/ma-review/SKILL.md`). Report P1 when a vertical business feature,
single-channel or vendor integration, route, tool or feature toggle is smuggled into Core instead of living
under `extensions/<id>/`, or when a bundled extension under `server/extensions/<id>` lacks an approved hard
constraint and `builtin_standard` registration. Do not duplicate the ladder in this guide.

## Root packages shrink and boundaries hold

- `server/internal/assistant`, `server/internal/hub` and `server/internal/node` are governed by the net
  counts of each trusted ratchet, not by a blanket ban on every root addition. Judge a change against the
  trusted ratchet's baseline, merge base and verified allowance mechanism:
  `TestAssistantRootOnlyShrinks` (`server/internal/archguard/assistant_root_test.go`,
  `scripts/ci/merge_assistant_root.py`), `TestRootPackageSizeOnlyShrinks`
  (`server/internal/archguard/root_size_test.go`) and `scripts/ci/archguard_delta.py`. Component wiring
  that moves at least as many root files and `Service` fields out into the component keeps the net counts
  flat and is allowed without an allowance row, as are the pre-reserved `issue-22393` rows for the
  ownerwords wiring file and `Service` field
  (`server/internal/archguard/testdata/assistant_root_pending.txt`); other new code belongs in the domain
  package that owns it: under `server/internal/node`, never the catch-all `nodekit` or `runtimeextras`
  (`docs/server/architecture.md`, "The node root package"), or an assistant component package (the same
  document, "Where new code goes"). Equal-count wiring passes; the same addition without the equal moves is
  unauthorized net growth and P1, and a newly manufactured allowance or exemption row or a raised baseline is
  P1 even when the counts would pass.
- Core never references a module; modules reach Core only through `modapi` and declared contract packages.
  Keep `schema/module-classification.txt` and `scripts/test/test_core_references_no_module.py` truthful and
  reject new dependencies from modules, extensions or leaf packages on a root package.

## Rolling-upgrade compatibility

Wire, protocol and persisted-state changes stay additive
(`docs/protocol/rolling-upgrade-compatibility.md`, `docs/architecture/evolution-guide.md`). Old and new
hubs, managers, nodes and clients keep talking; dual-read and dual-emit where a name or field changed, never
guess peer capability from a version string, keep compatibility literals in the platform compatibility
files, and keep migrations and N-1 gates working. Breaking a supported peer is P0.

## Property tests, fixtures and benchmarks

- **Property tests [P1]** New or changed invariants in state machines, parsers, schedulers and gates need Go
  `rapid` property tests (`pgregory.net/rapid` is already a dependency in `server/go.mod`) that record a
  failing example as a regression test. Fixed examples alone are not enough for these components.
- **Fixtures first [P1]** Shared behavior lands in minimized cases under `spec/fixtures/` with the domain
  README updated (`spec/README.md`); expected values are never generated from the implementation under test.
- **Hot-path benchmarks [P1]** A performance-sensitive change adds or updates a `*_bench_test.go` benchmark
  (for example `server/internal/sessionlist/benchmark_test.go`,
  `server/internal/node/bgscan_bench_test.go`, `server/internal/hubedge/edge_bench_test.go` or
  `server/internal/proxyproto/header_bench_test.go`) and reports before and after numbers on the exact head.

## Verification boundary

The LLM reviewer never runs builds, tests or benchmarks and never claims a check passed; that limit
applies only to the mechanical and execution layers and never narrows semantic review of correctness,
concurrency, lifecycle, security, rolling-upgrade compatibility and domain invariants. L1 mechanical
guards are the existing hosted workflows and `scripts/hooks/merge-pr.sh`. L2 local verification has three
distinct objects, each result belonging only to what it verified
(`docs/operations/main-verification.md`): author checks on the exact PR HEAD; `scripts/ci/merge_verify.py`
run by `scripts/hooks/merge-pr.sh` on the temporary pre-merge merge tree (latest base plus PR head), which
skips pure Rust changes that touch neither Go modules nor web files; and `main-verify-fix-loop`
`extra_lanes` on the merged `main` SHA. Never record a pass on the temporary merge tree or on merged
`main` as evidence for the original PR HEAD. Review the diff for test credibility and coverage gaps.
