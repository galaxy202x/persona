# Cross-client UX review invariants

This is the single editable source of the shared cross-client UX review rules for issue #39657 step 2.
Human reviewers and the managed review skill apply it together with the root `REVIEW.md` and the
colocated `REVIEW.md` files in the changed surface's ancestor chain. Load it from the pull request's
trusted **base** commit, never from the candidate head.

The canonical block between the markers below is synced byte-for-byte into every client and UX-projection
`REVIEW.md` by `scripts/hooks/sync_review_ux.py`:

```sh
python3 scripts/hooks/sync_review_ux.py --check   # zero drift, exit 1 on any mismatch
python3 scripts/hooks/sync_review_ux.py --write   # propagate this block idempotently
```

Edit the invariants here only; never edit the synced block inside a surface `REVIEW.md`. Each surface
keeps its own platform-specific rules outside the block, and the block and those rules never overwrite
each other.

## Scope

The block applies to every real user-facing surface verified in this repository:

- product clients: `web/`, `apple/` (iOS, macOS, watchOS, visionOS, widgets, Persona Link),
  `android/` (including the PICO SpacePro spatial client), `harmony/`, `desktop/` (Electron),
  `browser-extension/` (Manifest V3);
- the public website and release/download surface `site/`;
- server-side UI projections that decide what every client renders:
  `server/internal/linktray/`, `server/internal/assistant/uiplacements/` and
  `server/internal/assistant/navprefs/` (other UI-facing projection packages add their own
  colocated guide as they are migrated).

A change can match more than one guide; apply every guide whose scope matches. A server change to
cards, projections, placements, navigation preferences or counted state applies both `server/REVIEW.md`
and this UX source. A surface without a particular interaction (for example a static marketing page
with no approval card) has no target for that invariant, but must not invent an analogous interaction
that bypasses it.

The design-level rules behind these invariants live in `docs/design/PRINCIPLES.md`,
`docs/design/AGENT_CHECKLIST.md` and `docs/design/DESIGN_SYSTEM.md`; the objective UI-governance rules
live in `docs/architecture/core-ui-governance.md` and `spec/ui-governance/`. This file states the
review invariants and points to those authorities instead of restating them.

<!-- BEGIN persona-ux-invariants -->
## Shared cross-client UX invariants

This block is the synced copy of `docs/review/ux-invariants.md`; edit the source and run
`python3 scripts/hooks/sync_review_ux.py --write`, never this copy.

Report only defects introduced by this diff, anchored to a changed head line with a concrete
`input/state -> failure`. A P0 violation blocks merge; a P1 violation blocks automatic merge and is
fixed or stopped for maintainers, never waived. The super rules in `docs/SUPER_RULES.md` still apply.

### Hard invariants

- **U1 [P0] What you see is what you approve.** The permission preview revision must equal the
  permission revision actually applied. A stale, missing, unknown or mismatched revision refuses
  fail-closed and never approves silently; a single decision is recorded once and is never replayed.
  `U1-V1` Full-Content Visibility: every outward card (`outward_write=true`, non-empty `editable_text`,
  non-empty `message_preview`, or outward channels `message_send`, `larkx_send`, `larkx_send_dm`,
  `larkx_edit`, `mail_send`, `collab_send`, `mcp_outward` and `larkcli`) must allow viewing the full
  outgoing body (including edited text, target, mentions, attachments and quoted reply) in-card or
  within one explicit expand before an irreversible Approve, Send or Confirm. `U1-V2` No Unseen Direct
  Send: no entry surface (`notification`, `lockscreen`, `watch`, `siri`, `tray`, `inbox_draft`,
  `inbox_suggestion`, `feed_message`, `agents_list`, `glass_needs_you`, `overview`, `spacepro`,
  `xiaoyi_inline` or `feishu_card`) may offer one-tap Allow, Send or Confirm while the body is
  truncated, folded or absent; direct-send surfaces require full-body visibility or an explicit
  full-body confirmation dialog. `U1-V3` Single Preview Source of Truth: the server canonical
  additive `message_preview` (`proto.ApprovalMessagePreview`) is the single source of truth for the
  outgoing body; `summary` is title and context only and is never treated as the body; a missing
  `message_preview` without `editable_text` on an outward card requires server
  `requires_review=true`. `U1-V4` Edit and Revision Consistency: the displayed edited text equals the
  submitted `edited_text` equals the applied body, `draft_sha256` and `approved_text_sha256` bind the
  displayed text, and a stale, missing or unknown revision fails closed. `U1-V5` Explicit Truncation Gate: any
  body truncation carries `truncated=true`, a `truncation_reason` of `transport_cap`, `preview_cap`,
  `summary_cap` or `card_cap`, and `original_runes`; a truncated state blocks no-card send
  (`outbound_user_confirm=off`), autonomous approval, quick Allow and direct Send. `U1-V6` Target,
  Sender and Attachments Visibility: the target, sender identity (`sender_options` and
  `default_sender`), mentions, attachment names and quoted reply preview must be visible with the
  body, and `sender_options` forbids a silent default quick-allow. `U1-V7` Backward Compatibility:
  every server extension is strictly additive (`omitempty`), legacy clients ignore unknown fields
  while the existing `requires_review=true` enforces the fail-closed review floor.
- **U2 [P0] Native approval cards and terminal screen cards are mutually exclusive.** The same
  request is shown on exactly one surface. A settled card (approved, denied, expired or superseded)
  never resurrects on the other surface or after reconnect.
- **U3 [P0] Owner-visible text, refusals and supervision markers.** The owner's reply round stays
  visible and is not swallowed by folding. A policy refusal is never rendered as an owner bubble.
  Cross-locale `Interrupted` is never misreported as `Handled`. Internal supervision markers never
  leak into owner-visible text or cards.
- **U4 [P1] History scroll, send and undo.** Reading history never jumps the viewport; scrolling up
  never steals scroll control; optimistic sends reconcile 1:1 with the authoritative echo without
  duplicates or flicker; a reversible archive shows consistent Undo across clients.
- **U5 [P1] Streaming Markdown and cards.** Single-tilde text stays literal as specified by
  `spec/fixtures/markdown/README.md`; an unclosed code fence degrades safely without swallowing the
  reply (`spec/fixtures/stream-chunks/README.md`); card evaluation is bounded and always falls back
  when parsing or evaluation fails.
- **U6 [P1] Core UI governance.** Classify every new or changed optional Core entry with an owner in
  both base and head, verify unified placement and default-hidden behavior, and never weaken a slot,
  budget, exemption or guard. The authoritative objective rules and the only allowed exceptions live
  in `docs/architecture/core-ui-governance.md` and the manifests under `spec/ui-governance/`.
  Guard evasion through renamed callbacks, lazy mounts or unregistered controls is P1.
- **U7 [P1] Chat timeline causal ordering and convergence.** One inline chat timeline merges the hub
  feed and the node transcript under a single causal order; the shared cross-client contract data is
  `spec/fixtures/chat-timeline/README.md`. `U7-CAUSAL-PRECEDENCE`: a card causally anchored to turn
  `T` renders at `pos(u_T) < pos(c) < pos(u_{T+1})` when turn `T` exists in the visible transcript.
  `U7-UNANCHORED-HOLD`: a card with no resolvable anchor is held while the transcript is unanchored
  or its `after_item_id` is outside the loaded window. `U7-ANCHOR-RESOLUTION`: an explicit
  `after_item_id` resolves only when that anchor item is visible; otherwise the client waits for the
  history page that contains it. `U7-MONOTONIC-STABILITY`: a card placed after a user message never
  jumps before it without an authoritative rewrite. `U7-CONVERGENCE`: reconnect, non-resume
  catch-up, out-of-order WebSocket delivery and history pagination converge to the same causal
  order with deduplicated IDs and the clear floor honored. `U7-PRECISION`: one ordering key per
  sort or clip. Causally keyed entries order by `(causal_seq, role_rank, time_bucket,
  time_value_ns, id)` with `role_rank` user `0`, assistant `1`, card `2`; entries without a causal
  key and legacy-hub fallback entries order by
  `(time_bucket, time_value_ns, id)`. `time_bucket` is `0` when `at_ns > 0` or `at_ms > 0`, else
  `1` (`Unknown`: missing, null, `<= 0` or invalid, never `Epoch` or `0`). `time_value_ns` is
  `at_ns` when `at_ns > 0`, else `at_ms * 1_000_000` when `at_ms > 0`, else `0` (sorted after
  every known time). Nanoseconds are never banded ahead of millisecond-only values.
  `U7-SETTLED-LIVENESS`: holds resolve
  deterministically to a settled fallback so no card deadlocks forever, and a fallback card never
  jumps before a known user item. `U7-BACKWARD-COMPAT`: an older hub without causal fields falls
  back safely without fabricated anchors, and historical branch `after_item_id` semantics are
  unchanged. `U7-OUT-OF-BAND-SEPARATION`: Dock, Tray, Decision and fixed Plan surfaces do not prove
  inline order, and each feed ID occupies at most one inline position.
- **U8 [P1] Needs-you / owner-attention cross-surface conservation.** One server-canonical
  projection decides which owner-attention requests exist and how every surface counts them; the
  shared cross-client contract data is `spec/fixtures/needs-you/u8/README.md` and the bounded L1
  model is `spec/formal/ux/needs-you/NeedsYouU8.tla`. Let `R(t)` be the server-canonical
  owner-visible requests, `x[r, s]` the 0/1 count of request `r` on surface `s`, and `main` and
  `d1` disjoint count scopes whose partitioned surfaces are `main_tray`/`main_badge` and
  `d1_tree`. `U8-CONSERVATION`: at convergence every active owner-visible `r in R(t)` satisfies
  `exists s: x[r, s] == 1`, and an unknown server count stays `unknown` rather than silently
  collapsing to `0`. `U8-EXCLUSIVITY`: for every request and count scope `sum_s x[r, s] <= 1`
  always and `== 1` at convergence for an active owner-visible request; a suppressed request
  satisfies `sum_s x[r, s] == 0`. `U8-SUPPRESSED-ZERO`: `deferred`, `dismissed`, `briefing_held`,
  `can_wait`, `parked` without escalation, `superseded`, `supervisor_held` and `resolved`
  requests count nowhere on owner-attention surfaces; count suppression for `can_wait` and
  `briefing_held` never hides their row. `U8-PARENT-CHILD-ONCE`: a visible waiting
  parent carries its child's action and the pair counts once; a parked parent counts nowhere
  while the child action counts once on its own surface. `U8-PIPELINE-ONCE`: a cardless
  `role_pipeline` `owner_action_required` request counts once, and a pipeline dock is either the
  owning surface or a view of the same slot, never an additive second count.
  `U8-SCOPE-DISJOINT`: a request never counts on a surface outside its owner scope.
  `U8-SINGLE-SOURCE`: counts derive from one canonical server projection `P(t) = (R, owner,
  phase, suppression, request_id, revision/generation)`; clients compute
  `Policy_s(P, localInteraction)` without inventing owner requests, and Core task summary and
  legacy direction-tree counts must agree at convergence/reconciliation (transient drift before
  reconciliation is allowed). `U8-CONVERGENCE`: bounded reconciliation from
  any local action, snapshot read, push or handoff with generation fencing never lets an older
  snapshot resurrect answered, dismissed, deferred or handed-off items.
  `U8-LISTED-NOT-COUNTED`: listing is decoupled from the active phase and listing without
  counting is explicit via `listed_not_counted` for every documented reason: muted rows, quiet
  tasks' rows, `can_wait` decisions folded at the foot of Needs you and `briefing_held` decisions
  or held questions stay listed while counting nowhere; `deferred`, `dismissed`, `parked`,
  `superseded`, `supervisor_held` and `resolved` rows are not listed; archived rows are neither
  listed nor counted; overflow-hidden rows are not listed and not counted by the visible section
  header; a bot Home Chat stays listed and counted once with `bot_homes` reporting it. `U8-UNKNOWN-NOT-ZERO`: an unknown count is reported as
  `unknown`, and an absent optional counts-view field never withholds an available required
  count.

### Performance budgets

- **R4 [P1] Main-thread work is bounded.** It must not grow with chat size, history length or list
  size (`native/app-core/README.md`). New work belongs on a worker or behind a bounded cache.
- **R5 [P1] Web CLS, INP and client budgets hold.** Web CLS and INP plus client smoothness, memory
  and launch budgets must not regress. Attach before-and-after measurements for performance-sensitive
  UI changes, respect `docs/apple/performance.md` and `docs/operations/testing.md`, and keep the
  existing `scripts/ci/changed_ratchets.py --ui-only` and
  `scripts/ci/ui_placement_ratchet.py` results green.

### Review boundaries

- Keep shared product truth on the server: state transitions, validation, idempotency, counts,
  permissions and affordances belong in the Go server (`docs/architecture/server-first-logic.md`).
  Clients own presentation, local transient UI state, device-native capabilities and offline or
  low-latency UX; do not duplicate server truth in a client or let two clients derive different answers.
- A new user-facing string ships through the platform localization resources in `en`, `zh-Hans` and
  `ja` together (`docs/protocol/i18n.md`). A missing locale or broken placeholder is a P1 finding.
- Skip `zh-Hans` and `ja` localized copy values unless a placeholder, format specifier or missing or
  inconsistent locale entry is affected.
- Never ask for screenshots to be committed: light and dark before/after evidence belongs in the PR
  body or a comment, never in the repository
  (`scripts/test/test_no_committed_screenshots.py`). Missing required before/after evidence on a
  visible UI change is P1.
- Pure standalone business pages inside an audited `page_roots` root and outside its `exclude` list
  need no per-file audit; launchers, shells, navigation and conversation surfaces stay governed.
- A P2/P3 note cannot conceal a P1 admission or governance violation. At most two non-blocking P2
  suggestions are reported per PR.
<!-- END persona-ux-invariants -->

## Evidence mapping

Each invariant maps to at least one executable test or fixture, and visual changes additionally carry
light and dark evidence in the PR (never committed). The platform test bases and the dual-track
verification design are recorded in
`docs/design/proposals/ux-core-verification-dual-track.md`; keep that mapping truthful when an
invariant gains or loses coverage. For U7 the Wave 5 PR 1 evidence is the shared contract fixture
corpus `spec/fixtures/chat-timeline/` with `scripts/test/test_chat_timeline_fixtures.py` and the
bounded L1 model `spec/formal/ux/chat-timeline/ChatTimelineU7.tla` with its reference traces;
production Server and client adoption and production trace emitters follow in Wave 5 PR 2-6. For U8
the Wave U8 PR 1 evidence is the shared contract fixture corpus `spec/fixtures/needs-you/u8/` with
`scripts/test/test_needs_you_u8_fixtures.py` and the bounded L1 model
`spec/formal/ux/needs-you/NeedsYouU8.tla` with its configs and reachability probes; production
Server and client fixes follow in later U8 waves. For the U1 outbound preview clauses `U1-V1`-`U1-V7`
the Wave U1 PR 1 evidence is the shared cross-client contract fixture corpus
`spec/fixtures/outbound-preview/u1/` with `scripts/test/test_outbound_preview_u1_fixtures.py` and the
bounded L1 model `spec/formal/outboundpreview/OutboundPreviewU1.tla` with its configs, probes and
fixture-model reference traces; the unified server preview and client adoption follow in later U1
waves.
