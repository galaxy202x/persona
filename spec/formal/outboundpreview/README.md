# OutboundPreviewU1 - bounded TLA+ model of U1 outbound preview visibility

This directory holds the Wave U1 PR 1 L1 bounded TLA+ specification for the U1 outbound preview
full-content visibility contract (`docs/review/ux-invariants.md`, `docs/operations/dual-track-verification.md`,
tracking issue #40625). It models the eight outward channels, fourteen entry surfaces, five clients
plus the legacy client, the canonical preview states `absent`, `full` and `truncated`, explicit
truncation metadata, full-body visibility by in-card view or one explicit expand, explicit
full-body confirmation for direct-send surfaces, entry paths `card`, `quick`, `direct` and `open`,
approval send modes `card`, `no_card` and `autonomous`, edited text and revision binding, single
decision recording and the review floor. The matching cross-client contract data lives in
`spec/fixtures/outbound-preview/u1/`.

**Scope note.** Wave U1 PR 1 delivers the specification, model, configs, tools and fixture-model
reference traces only. No production Server, Web, Apple, Android or HarmonyOS code is changed; the
unified server preview and client adoption follow in later U1 waves. The committed `traces/*.jsonl`
corpus is deterministic fixture-model reference data, not production execution traces; the real Go
server trace export lands in PR 3 alongside the unified server preview.

## Files

- `OutboundPreviewU1.tla` - the bounded state machine with 15 initial profiles, contract guard
  predicates, transitions, eight safety invariants (`I1` through `I8`), `TypeOK`, `AllSafe`, four
  unreachable safety probe predicates and eight reachability probe predicates.
- `module.json` - shared harness descriptor: configs, invariants, required actions, reachable
  probes, ablation, invariant config template and the single-line mutant matrix.
- `cfg/normal.cfg` - normal online graph (`NormalNext`, without `DropPreview`), `AllSafe`, deadlock
  checked.
- `cfg/fault.cfg` - full `Next` graph including `DropPreview`, `AllSafe`, deadlock checked.
- `cfg/deadlock.cfg` - full `Next` graph with only TLC's deadlock detector.
- `cfg/graph.cfg` - full `Next` graph dump for probes and trace refinement.
- `cfg/ablate.cfg` - ablation `Strict = FALSE`; TLC must violate `AllSafe` with exit code 12.
- `cfg/probe_*.cfg` - eight reachable BFS-minimal witness probes and four unreachable safety probes.
- `tools/anchor_check.py`, `tools/anchors.tsv` - module-specific drift gate against server and
  client declarations.
- `tools/emit_traces.py` - module-specific deterministic fixture-model trace emitter
  (`--write`/`--check`).
- `traces/` - eight deterministic fixture-model reference traces, refined by the shared harness
  `spec/formal/harness/trace_validator.py` with its unconditional tamper self-test.
- Shared harness (`spec/formal/harness/anti_vacuity.py` and `trace_validator.py`) - Gates 1-4
  (base TLC, DOT graph/BFS probes, ablation, single-line mutants) and JSONL trace refinement; no
  module-local copy of harness code exists.
- `.gitignore` - ignores local TLC and mutant build output.

## State abstraction and bounds

The production preview surfaces have unbounded text and many card combinations. The bounded model
uses finite domains only; there is no unbounded counter.

| Variable | Domain / meaning |
| --- | --- |
| `channel` | The eight outward channels: `message_send`, `larkx_send`, `larkx_send_dm`, `larkx_edit`, `mail_send`, `collab_send`, `mcp_outward`, `larkcli`. |
| `surface` | The fourteen entry surfaces: `notification`, `lockscreen`, `watch`, `siri`, `tray`, `inbox_draft`, `inbox_suggestion`, `feed_message`, `agents_list`, `glass_needs_you`, `overview`, `spacepro`, `xiaoyi_inline`, `feishu_card`. |
| `client` | `server`, `web`, `apple`, `android`, `harmony`, `legacy`. |
| `bodyLen` | Full outgoing body rune count in `{0, 120, 180, 200, 300, 400, 500, 800, 1200, 2500, 8000, 8001}`. A body is folded when `bodyLen > FoldThreshold` with `FoldThreshold = 200`. |
| `previewState` | `absent`, `full` or `truncated`. |
| `truncationReason` / `originalRunes` | `none` or `transport_cap`, `preview_cap`, `summary_cap`, `card_cap`; original runes equal `bodyLen` when truncated and 0 otherwise. |
| `requiresReview` | Server `requires_review` review floor. |
| `outward` | Outward-write classification. It is modeled independently so the non-outward ordinary profile exercises the safe quick-allow path. |
| `editable` / `senderOptions` | Presence of `editable_text` and non-empty `sender_options`. |
| `shown` / `expanded` / `confirmedFull` | Full body seen; one explicit expand; explicit full-body confirmation dialog. |
| `entry` | `card`, `quick`, `direct` or `open`. |
| `previewSource` | `canonical` when `previewState` is `full` or `truncated`, or `editable` is true; `summary` when `previewState` is `absent` and `editable` is false. Initial profiles and `DropPreview` set it; `ViewBody` and `Expand` leave it unchanged. |
| `sendMode` | `card`, `no_card` or `autonomous`. |
| `edited` / `appliedText` | Edit applied before approval and the applied body source `none`, `original` or `edited`. |
| `rev` / `submittedRev` / `appliedRev` | Current revision (`r1` or `r2`), submitted revision (`missing`, `unknown`, `r1`, `r2`) and applied revision. |
| `decision` / `records` | `none`, `approve` or `deny`; decision record count in `0..2` (the contract keeps it at most 1). |

The full graph has 1057 distinct states, 4628 edges and 15 initial states; every state keeps `Wait`
enabled so the deadlock config finds no terminal state. Under `Strict`, `CanView` requires
`previewState /= "absent"` or `editable`, so a missing preview with no editable text can never set
`shown = TRUE`; `requires_review` is a fail-closed review floor, not a substitute for a body.
`ViewBody` and `Expand` never rewrite `previewSource`, which makes `I4_SinglePreviewSource`'s
`shown => previewSource = "canonical"` genuinely falsifiable by a preview-source drift. `U1-V7` is
bounded through the `legacy` client profile: it models a legacy client ignoring additive fields while
`requires_review` still blocks quick and unviewed approval paths.

## U1 clause to TLA+ invariant mapping

| U1 clause | TLA+ invariant(s) |
| --- | --- |
| `U1-V1` Full-Content Visibility | `I1_FullBodySeenBeforeApprove` |
| `U1-V2` No Unseen Direct Send | `I2_NoQuickAllowWhenOutwardOrTruncated`, `I3_NoDirectSendUnseen` |
| `U1-V3` Single Preview Source of Truth | `I4_SinglePreviewSource` |
| `U1-V4` Edit and Revision Consistency | `I5_EditMatchesApplied`, `I8_RevisionMatchesApplied` |
| `U1-V5` Explicit Truncation Gate | `I6_TruncatedBlocksNoCardAndAuto` |
| `U1-V6` Target / Sender / Attachments Visibility | `I2_NoQuickAllowWhenOutwardOrTruncated` sender-options gate and the fixture model visibility fields |
| `U1-V7` Backward Compatibility | `I7_SingleDecisionRecorded` and the legacy profile in `I4_SinglePreviewSource` |
| (type invariant, not a U1 clause) | `TypeOK` |

`AllSafe` is their conjunction.

## Invariants

| Invariant | Meaning |
| --- | --- |
| `TypeOK` | Bounded domains, truncation metadata consistency and `expanded => shown`. |
| `I1_FullBodySeenBeforeApprove` | An outward in-card or open approval requires `shown = TRUE`. |
| `I2_NoQuickAllowWhenOutwardOrTruncated` | A quick approval requires `~outward`, no `sender_options`, `previewState = "full"`, no `requires_review` and either a shown body or a short unfolded body. |
| `I3_NoDirectSendUnseen` | A direct approval requires the full body shown or explicitly confirmed. |
| `I4_SinglePreviewSource` | A shown body has canonical source; an outward card missing `message_preview` without `editable_text` requires `requires_review = TRUE`. Since `ViewBody`/`Expand` keep `previewSource` unchanged, a mutant or ablation that renders a summary-only body as shown violates this invariant. |
| `I5_EditMatchesApplied` | Approval applies `edited` when edited and `original` otherwise; no approval leaves applied text `none`. |
| `I6_TruncatedBlocksNoCardAndAuto` | A truncated preview carries complete reason/original metadata and allows only in-card/open approval with `sendMode = "card"`, blocking quick, direct, no-card and autonomous approval. |
| `I7_SingleDecisionRecorded` | At most one decision is recorded and decision state and record count agree. |
| `I8_RevisionMatchesApplied` | Approval requires `submittedRev = rev` and `appliedRev = rev`. |

## Action-to-clause mapping

| TLA action | Behavior |
| --- | --- |
| `ViewBody`, `Expand` | Show the canonical full body in-card or with one explicit expand; under `Strict` refused unless `previewState /= "absent"` or `editable`, and they keep `previewSource` unchanged. |
| `ConfirmFull` | Explicit full-body confirmation for direct-send surfaces on a full preview. |
| `EditText` | Owner edits `editable_text` before deciding. |
| `SubmitRevision(t)` | Submit one of `missing`, `unknown`, `r1` or `r2`; only a matching revision passes `RevisionOK`. |
| `ApproveCard` | In-card/open approval after full body visibility, revision match and a single decision record. |
| `QuickAllow` | One-tap approval guarded by `QuickPolicyOK` and revision match. |
| `DirectSend` | Direct send guarded by `DirectSeenOK`, `DirectPolicyOK` and revision match. |
| `NoCardSend`, `AutonomousApprove` | Cardless and autonomous approval guarded by `AutoSendOK` and revision match; both are blocked on truncated previews. |
| `Deny` | Deny once without applying a body. |
| `DropPreview` | Faulty preview degradation to `absent`; sets `previewSource` to `canonical` when `editable` else `summary`, and enforces `requires_review = TRUE` under `Strict` for an outward card without `editable_text`. |
| `Wait` | Stuttering exit action keeping every state deadlock-free. |

## Ablation

Gate 3 runs `cfg/ablate.cfg`, which sets `Strict = FALSE` and disables the full-body, quick-allow,
direct-seen, truncation, revision and review-floor guards. The initial states stay safe; TLC
violates `AllSafe` (exit 12) through an unguarded approval or preview degradation.

## Reachability probes

Gate 2 parses TLC's exported DOT graph with the shared harness and replays every TLC witness and
requires exact BFS-minimal witnesses. Observed BFS lengths and witnesses from the current model:

| Probe | Target milestone | BFS min | Observed witness |
| --- | --- | --- | --- |
| `ShortFullWebApproved` | Short Web full preview reviewed and approved | 3 | `ViewBody, SubmitRevision, ApproveCard` |
| `LongFoldedExpandedApproved` | Long folded preview expanded once and approved | 3 | `Expand, SubmitRevision, ApproveCard` |
| `EditedApplied` | Edited body submitted and applied | 4 | `ViewBody, EditText, SubmitRevision, ApproveCard` |
| `RequiresReviewFloor` | Missing preview stays fail-closed under `requires_review` | 1 | `SubmitRevision` |
| `TruncatedExplicitCardApproved` | Truncated preview metadata intact and approved in card mode | 3 | `ViewBody, SubmitRevision, ApproveCard` |
| `DropPreviewReviewFloor` | Preview drop enforces the review floor | 1 | `DropPreview` |
| `StaleRevisionPending` | Stale submission stays pending | 1 | `SubmitRevision` |
| `SenderOptionsPending` | Sender options shown with full body | 1 | `ViewBody` |

The four unreachable safety probes are checked by the runner in a lightweight shell loop: each
`cfg/probe_Safety*.cfg` runs TLC with its own `-metadir` under the temporary build directory and
`-cleanup`, and must exit 0 with the TLC success line and no `Error:` or `Invariant ... violated`
message:

| Safety probe | Unreachable bad state |
| --- | --- |
| `SafetyNoQuickUnsafe` | Quick approval while outward, truncated, folded unseen, `requires_review` or with sender options. |
| `SafetyNoDirectUnseen` | Direct approval without the body shown or explicitly confirmed. |
| `SafetyNoTruncatedAuto` | Truncated approval from non-card mode or non-card entry. |
| `SafetyNoRevisionMismatch` | Approval whose submitted or applied revision differs from `rev`. |

## Single-line mutant matrix

Each mutant changes exactly one line of `OutboundPreviewU1.tla` and must kill exactly its directed
invariant with zero unintended kills, as checked by the shared harness Gate 4:

| Mutant | Perturbation | Killed invariant |
| --- | --- | --- |
| `M1_full_body_unseen_card_approve` | `ApproveShownOK` always true | `I1_FullBodySeenBeforeApprove` |
| `M2_quick_allow_outward` | `QuickPolicyOK` drops `~outward` | `I2_NoQuickAllowWhenOutwardOrTruncated` |
| `M3_direct_send_unseen` | `DirectSeenOK` always true | `I3_NoDirectSendUnseen` |
| `M4_drop_preview_drops_review_floor` | `DropPreview` keeps the old `requiresReview` | `I4_SinglePreviewSource` |
| `M5_edit_apply_original` | `AppliedFor` always `original` | `I5_EditMatchesApplied` |
| `M6_truncated_no_card_and_auto` | `AutoSendOK` drops the full preview check | `I6_TruncatedBlocksNoCardAndAuto` |
| `M7_record_decision_twice` | `ApproveRecordOK` becomes `records < 2` | `I7_SingleDecisionRecorded` |
| `M8_revision_mismatch_applied` | `RevisionOK` always true | `I8_RevisionMatchesApplied` |

## Fixture-model reference traces

The committed `traces/*.jsonl` files are deterministic fixture-model reference traces produced by
`tools/emit_traces.py` from the bounded model's initial profiles and transition guards. They are
labeled fixture-model traces and are not production Go or client execution traces; they exist so the
shared `spec/formal/harness/trace_validator.py` can refine checkpoints over the exported TLC graph
and prove tamper rejection. The Go server trace export lands in PR 3 alongside the unified server
preview.

The eight traces cover: short Web full preview approval; long folded expand approval; edited
revision apply; truncated quick blocked; truncated no-card and autonomous blocked; stale revision
pending; preview drop review floor; and sender options pending. The shared harness
`trace_validator.py --tamper-selftest` rejects illegal initial actions, skipped transitions, forged
states, unknown actions, sequence gaps, interleaved scenarios, empty files and tampered append
segments while accepting genuine repeated and multi-scenario appends.

## Source anchors

`tools/anchor_check.py` verifies every pattern in `tools/anchors.tsv` against the repository:
`ApprovalMessagePreview` and the Interaction fields in `server/internal/proto/interaction.go`; the
larkgate preview caps and builder in `server/internal/node/larkgate/larkgate_message_preview.go`;
the autonomy sender gates in `sender_guard.go` and `gate.go`; the collab executor preview; the
outward MCP write editable path; the outbound voice gate and message_send card builder; the larkx
summary truncations in `extensions/larkx/src/larkx_persona/connector.py`; the Web preview block and
quick-answer review gate; the Apple interaction and push review gates; and the Android and HarmonyOS
interaction, sender and five-line fold declarations.

## Running it

The harness requires JDK 17+ and a SHA-256-pinned `tla2tools.jar` v1.7.4
(`936a262061c914694dfd669a543be24573c45d5aa0ff20a8b96b23d01e050e88`). It never installs Java and
never commits the jar. The local opt-in runner copies this module into a temporary build directory
outside the repository so TLC states never land here:

```sh
bash scripts/ci/verify_formal_outboundpreview.sh
TLA2TOOLS_JAR=/path/to/tla2tools.jar bash scripts/ci/verify_formal_outboundpreview.sh
SKIP_MUTANTS=1 bash scripts/ci/verify_formal_outboundpreview.sh
```

The runner is local opt-in only and is not wired into any hosted GitHub Actions workflow. It accepts
`TMPDIR` paths containing spaces, rejects unsafe characters, and appends a quoted private
`-Djava.io.tmpdir` after any caller `JAVA_TOOL_OPTIONS` so HotSpot last-wins keeps the private
directory. A pinned jar is passed through `TLA2TOOLS_JAR` or `TLA_JAR` (or found in the documented
harness cache); the runner hardcodes no private temporary jar path.

## Explicit non-goals

- No production code, Server or client, is changed by this module in Wave U1 PR 1.
- Unbounded proofs, real client rendering, real network transport caps and real-clock behavior are
  outside this bounded model.
- Lean 4 remains deferred; this lane is L1 bounded TLA+ only.
- The committed traces are fixture-model reference traces; production Go server traces follow in
  PR 3 with the unified server preview.
- Cross-client fixture scenarios and `known_differences` marks live in
  `spec/fixtures/outbound-preview/u1/`.
