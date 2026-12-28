# Outbound preview full-content visibility fixtures (U1)

Shared cross-client fixtures pinning the U1 outbound preview full-content visibility contract
(`docs/review/ux-invariants.md`, `docs/operations/dual-track-verification.md`) for the hub, Web, Apple,
Android and HarmonyOS clients. They are machine-verifiable data only.

The directory is nested under `spec/fixtures/outbound-preview/u1/` so the existing top-level fixture
readers stay unchanged. Android `FixtureReader.read(domain)` reads only direct
`spec/fixtures/<domain>/*.json` files, and `scripts/test/test_wire_schema.py` globs direct JSON files
under named wire domains; neither sees this nested `u1/` directory. Android PR 2 must read
`spec/fixtures/outbound-preview/u1/cases.json` directly through a dedicated fixture reader; it must not
call `FixtureReader.read("outbound-preview/u1")`, which would treat `schema.json` as a cases file and
fail on its missing `version`/`cases` shape. Declare the path as `spec/fixtures/outbound-preview/u1/cases.json`
in Android test sources so `FixtureReferences` records the `outbound-preview` fixture domain as an input.

## Files

| File | Purpose |
| --- | --- |
| `schema.json` | JSON Schema (draft 2020-12 subset used by `scripts/test/test_extension_schema.py`) for `cases.json`. |
| `cases.json` | `{"version": 1, "cases": [...]}` with the 32 required scenarios. |
| `scripts/test/test_outbound_preview_u1_fixtures.py` | Pure Python standard-library validator: schema check, independent contract replay, invariant checks, verified `source` and `known_differences` shape, and negative tamper self-tests. |

## Contract clauses

The fixture reference model enforces the seven U1 visibility clauses from
`docs/review/ux-invariants.md`:

- `U1-V1` Full-Content Visibility: every outward card (`outward_write=true`, non-empty
  `editable_text`, non-empty `message_preview`, or outward channels `message_send`, `larkx_send`,
  `larkx_send_dm`, `larkx_edit`, `mail_send`, `collab_send`, `mcp_outward` and `larkcli`) must allow
  viewing the full outgoing body (including edited text, target, mentions, attachments and quoted
  reply) in-card or within one explicit expand before an irreversible Approve, Send or Confirm. The
  model derives this outward-card predicate once as `is_outward_card()` from `outward_write`, a
  non-absent preview, non-blank editable text and the outward channel list. In the model an in-card
  `approve` requires `shown_full_body=true`; `expand` sets it at most once.
- `U1-V2` No Unseen Direct Send: no entry surface (`notification`, `lockscreen`, `watch`, `siri`,
  `tray`, `inbox_draft`, `inbox_suggestion`, `feed_message`, `agents_list`, `glass_needs_you`,
  `overview`, `spacepro`, `xiaoyi_inline`, `feishu_card`) may offer one-tap Allow, Send or Confirm
  while the body is truncated, folded or absent. A body is folded when `body_lines > fold_lines`.
  Direct-send surfaces require full-body visibility (`shown_full_body=true`) or an explicit
  full-body confirmation dialog (`confirm_full_body` sets `confirmed_full_body=true`). The model also
  refuses quick Allow on any outward write and requires a canonical full preview with no
  `requires_review` and no `sender_options` for a non-outward quick Allow offer.
- `U1-V3` Single Preview Source of Truth: the server canonical additive `message_preview`
  (`proto.ApprovalMessagePreview`) is the single source of truth for the body; `summary` is title and
  context only and is never treated as the body. `has_editable_text()` is true only for a string with
  non-whitespace content, so `""` and whitespace-only `editable_text` count as absent. Optional
  `body_text` supplies the real canonical body text in place of the deterministic placeholder.
  `preview_source` is `canonical` only when `preview_state` is `full` or `truncated`, or
  `has_editable_text()` is true; it is `summary` when `preview_state` is `absent` and editable text is
  absent, independent of `shown_full_body`. A missing `message_preview` without non-blank
  `editable_text` on an outward card (`is_outward_card()`) requires server `requires_review=true`;
  `degrade_preview` enforces that floor. `requires_review=true` is a fail-closed review floor, not a
  substitute for a canonical body: when `preview_state` is `absent` and editable text is absent,
  `view`, `expand`, quick Allow and approve all refuse fail-closed and the body is never shown or
  approved.
- `U1-V4` Edit and Revision Consistency: the displayed edited text equals the submitted `edited_text`
  equals the applied body (`displayed_text == submitted_text == applied_body`). `draft_sha256` binds
  the original draft `canonical_text()` and `approved_text_sha256` binds the final displayed text
  (`edited_text` when edited, else `canonical_text()`). Both digests normalize CRLF and bare CR line
  endings to LF before UTF-8 SHA-256 hashing, matching production `proto.DraftSHA256` and
  `sha256HexSync`. Approval requires both digests to be present
  and to match (`hash_bound=true` only when both digests, the submitted text and the applied body
  match); a missing digest (`draft_hash_missing`, `approved_hash_missing`), a stale digest
  (`draft_hash_mismatch`, `approved_hash_mismatch`) or a stale, missing or unknown revision fails
  closed and never approves.
- `U1-V5` Explicit Truncation Gate: any body truncation carries `truncated=true`, a
  `truncation_reason` of `transport_cap`, `preview_cap`, `summary_cap` or `card_cap`, and
  `original_runes` equal to the full outgoing body rune count. A truncated state blocks no-card send
  (`outbound_user_confirm=off`), autonomous approval, quick Allow and direct Send; only an explicit
  in-card review with the full body viewed and the metadata and notice shown may approve.
- `U1-V6` Target, Sender and Attachments Visibility: target, sender identity (`sender_options` and
  `default_sender`), mentions, attachment names and quoted reply preview are visible with the body
  (`target_visible`, `sender_visible`, `mentions_visible`, `attachments_visible`, `reply_visible`),
  and non-empty `sender_options` forbids a silent default quick Allow. Everyone-mention enforcement
  mirrors production `sender_guard.go`: 20 or more mentions, exact labels `all`, `everyone`, the CJK
  labels `\u6240\u6709\u4eba`, `\u5168\u4f53\u6210\u5458` and `\u5168\u54e1` (lowercased,
  stripped and leading `@` trimmed), labels ending in `(all)`, `...` or `\u2026`, and a raw
  `<at ... all ...>` tag in the canonical or displayed body all block no-card send and autonomous
  approval (`mentions_everyone`).
- `U1-V7` Backward Compatibility: server extensions are strictly additive (`omitempty`), legacy
  clients ignore unknown fields while the existing `requires_review=true` enforces the fail-closed
  review floor.

## Case shape

- `name`: stable snake_case scenario id; all 32 names are required.
- `description`: what contract rule the case pins.
- `contract`: non-empty list of the U1 clause names above.
- `initial`: `channel`, `surface`, `client` (`server`, `web`, `apple`, `android`, `harmony`, `legacy`),
  `entry` (`card`, `quick`, `direct`, `open`), `outward_write`, `requires_review`, `body_runes`,
  `body_lines`, `fold_lines`, `preview_state` (`absent`, `full`, `truncated`), `truncation`
  (`{reason, original_runes}` or null), `editable_text`, optional `body_text` (string or null),
  `summary`, `target` (`{name, id, kind}` or null), `mentions`, `sender_options`, `default_sender`,
  `attachments`, `reply_preview`,
  `outbound_user_confirm` (`on` or `off`), `autonomous` and `revision`.
- `events`: ordered operations applied to the reference model; an event may carry a `checkpoint` name.
- `expected`: the exact final summary fields (`shown_full_body`, `expanded`, `confirmed_full_body`,
  `decision`, `decision_entry`, `send_mode`, `decisions_recorded`, `displayed_text`,
  `submitted_text`, `applied_body`, `applied_text_source`, `hash_bound`, `revision`,
  `submitted_revision`, `applied_revision`, `preview_state`, `preview_source`, `requires_review`,
  `truncation`, `truncation_notice`, `target_visible`, `sender_visible`, `mentions_visible`,
  `attachments_visible`, `reply_visible`, `quick_allow_offered`, `direct_send_offered`,
  `no_card_send_allowed`, `autonomous_allowed` and `refusals`).
- `source`: verified repository `path:line` references for the scenario's motivating code.
- `known_differences`: explicit baseline client/server drift marks (`client`, `decision`, `why`,
  `source`, `replace`).

The displayed body text is the `editable_text` when it has non-whitespace content, otherwise
`body_text` when provided, otherwise the deterministic placeholder `body:<channel>:<body_runes>`.
Edited cases compare exact text values; non-editable cases stay readable without embedding long
bodies.

### Events

| Event | Meaning |
| --- | --- |
| `view` | Show the full body in-card or in Details. Requires a non-absent preview or non-blank `editable_text`; a missing preview with no editable text is refused (`preview_absent`) even when `requires_review=true`. Sets `shown_full_body=true`. |
| `expand` | One explicit expand; a second expand is refused (`already_expanded`). Requires a non-absent preview or non-blank `editable_text` (`preview_absent` otherwise) and sets `expanded=true` and `shown_full_body=true`. |
| `confirm_full_body` | Explicit full-body confirmation dialog for direct-send surfaces; requires a full canonical preview. |
| `edit {text}` | Edit non-blank `editable_text`; refused when the card has no editable text or is already decided. |
| `submit {revision, edited_text?, draft_sha256?, approved_text_sha256?}` | Submit the resolution revision, optional edited text, the draft digest over `canonical_text()` and the approved digest over `displayed_text()`. Missing/unknown/stale revisions, mismatched text and missing or stale digests fail closed at decision time (`draft_hash_missing`, `draft_hash_mismatch`, `approved_hash_missing`, `approved_hash_mismatch`). |
| `approve` | In-card or open approval; requires the full body shown, a matching submitted text and revision, and both digests present and matching. |
| `quick_allow` | One-tap Allow; refused on outward cards (`is_outward_card()`), unseen folded/truncated/absent bodies, `requires_review`, or `sender_options`. |
| `direct_send` | Direct Send; requires a full canonical preview and either a shown or explicitly confirmed full body. |
| `no_card_send` | `outbound_user_confirm=off` no-card send; requires a full canonical body shown, sender identity allowed by `sender_autonomous_ok()` (no `sender_options`, or a unique enabled bot `default_sender`), and no everyone mention (including CJK labels, ellipsis labels, raw body tags and 20+ mentions). |
| `autonomous_approve` | Autonomous approval; requires the autonomous flag, a full canonical body shown and safe sender/mention state. |
| `deny` | Deny once; a second decision is refused (`already_decided`). |
| `truncate_preview {reason}` | Server refresh truncates the body with explicit metadata and clears shown/confirmed state. |
| `degrade_preview` | Server refresh drops `message_preview` to summary-only and enforces `requires_review=true` when `is_outward_card()` is true without non-blank `editable_text`. |

The model checks every U1-V1 through U1-V7 invariant after every event and on the final and expected
summaries. Every decision action requires a submitted matching revision; every approval records at
most one decision.

## The 32 scenarios

| Scenario | Contract | Expected outcome |
| --- | --- | --- |
| `message_send_short_full_preview_web` | U1-V1, U1-V3, U1-V4, U1-V6 | A short Web card shows the canonical preview, target, sender and mentions, then approves the original body. |
| `message_send_long_folded_expand_before_allow` | U1-V1, U1-V2 | Approve before expand is refused (`full_body_unseen`); one expand enables the in-card approval. |
| `message_send_editable_edited_revision_matches` | U1-V3, U1-V4 | The edited text, submitted `edited_text`, applied body and approved digest match the card revision. |
| `message_send_outward_requires_review_quick_denied` | U1-V2, U1-V3 | Quick Allow on an outward `requires_review` card is refused (`requires_review`) with no decision. |
| `larkx_send_full_summary_card_most_boundary` | U1-V1, U1-V3, U1-V4, U1-V6 | An 8000-rune larkx send body at the preview boundary is full with no truncation notice and approves after review; baseline larkx emits a plain summary and PR 3 unifies it to the 8000-rune preview. |
| `larkx_send_over_card_most_truncated_notice` | U1-V2, U1-V5 | A larkx send body over the 8000-rune boundary is truncated with `preview_cap` metadata, shows the notice, and denies quick Allow. |
| `larkx_edit_original_120_truncated_marked` | U1-V2, U1-V5 | A larkx edit original text cut at 120 runes is explicitly marked truncated and denies quick Allow. |
| `larkx_edit_reply_quoted_200_truncated_marked` | U1-V2, U1-V5, U1-V6 | A quoted reply cut at 200 runes keeps reply visibility, explicit truncation metadata and the quick-Allow denial. |
| `larkx_send_dm_target_and_sender_visible` | U1-V2, U1-V3, U1-V6 | A DM target and sender options are visible, and sender options deny silent quick Allow (`sender_options`). |
| `mail_send_body_and_attachments_preview_required` | U1-V1, U1-V2, U1-V3, U1-V6 | Missing preview without editable text requires `requires_review` and fail-closed refuses quick Allow, view and approve; the body and attachments are never shown or approved. |
| `mcp_outward_500_summary_cap_blocks_quick_allow` | U1-V2, U1-V5 | An `mcp_outward` describe body over the 500-rune summary cap is explicitly marked truncated and blocks quick Allow. |
| `mcp_outward_editable_full_preview` | U1-V1, U1-V3, U1-V4 | An editable `mcp_outward` preview applies the edited text bound to the submitted digest and revision. |
| `collab_send_body_only_in_preview_all_clients` | U1-V1, U1-V3, U1-V4, U1-V6 | A `collab_send` preview shows the full body and target before approval. |
| `larkcli_single_static_call_preview_full` | U1-V1, U1-V3, U1-V4, U1-V6 | One static lark-cli send call yields a full preview with target and mentions before approval. |
| `larkcli_multi_call_no_preview_requires_review` | U1-V2, U1-V3 | A multi-call command has no preview and requires `requires_review`, blocking quick Allow. |
| `larkcli_inline_preview_off_requires_review` | U1-V2, U1-V3, U1-V7 | With inline preview off, the outward card requires `requires_review` and blocks quick Allow. |
| `feishu_bot_2500_summary_cap_blocks_allow` | U1-V2, U1-V5, U1-V6 | A Feishu ask card summary over the 2500-rune clip shows truncation metadata, target and sender, and blocks quick Allow. |
| `feishu_bot_editable_1000_degrade_note` | U1-V1, U1-V3, U1-V4 | A 1000-rune editable draft with no preview still shows its full editable body and applies an edited body. |
| `android_blocks_quick_allow_outward_editable_preview` | U1-V1, U1-V2 | An outward editable Android list preview keeps quick Allow disabled and the decision pending. |
| `apple_requires_interactive_outward_missing_field` | U1-V1, U1-V2, U1-V3 | An outward card missing preview and editable text requires `requires_review` and fail-closed refuses quick Allow, view and approve without ever showing or approving a body. |
| `tray_inbox_draft_requires_full_confirm` | U1-V1, U1-V2, U1-V5 | A folded tray inbox draft refuses direct Send until an explicit full-body confirmation, then approves. |
| `inbox_draft_card_expand_or_confirm_before_send` | U1-V1, U1-V2, U1-V4 | A folded Web inbox draft expands its full body before in-card approval. |
| `harmony_suggestion_five_line_fold_requires_full` | U1-V1, U1-V2, U1-V6 | A five-line folded Harmony suggestion refuses quick Allow while folded; expanding shows the full body. |
| `truncated_preview_blocks_no_card_and_autonomous_send` | U1-V1, U1-V2, U1-V3, U1-V5 | A truncated preview denies no-card send and autonomous approval while an explicit card review still shows metadata and approves. |
| `blank_editable_text_absent_refuses_preview` | U1-V1, U1-V2, U1-V3 | A blank `editable_text` with no preview stays summary-only and fail-closed refuses quick Allow, view, expand and approve under `requires_review`. |
| `whitespace_editable_text_degrade_forces_review` | U1-V1, U1-V2, U1-V3 | A whitespace-only `editable_text` does not count as a preview; degrading forces `requires_review=true` and refuses view and approve. |
| `outward_channel_without_outward_flag_degrade_review_floor` | U1-V2, U1-V3 | A `message_send` card with `outward_write=false` is still an outward card by channel; quick Allow is refused as outward and degradation forces `requires_review=true`. |
| `edited_stale_and_missing_approved_digest_refused` | U1-V3, U1-V4 | After an edit, stale and missing `approved_text_sha256` refuse approval fail-closed while the original `draft_sha256` plus edited `approved_text_sha256` approve with `hash_bound=true`. |
| `everyone_mention_cjk_labels_block_no_card_and_autonomous` | U1-V2, U1-V3, U1-V6 | CJK everyone-mention labels block no-card send and autonomous approval with the full body shown. |
| `everyone_mention_ellipsis_label_blocks_no_card_and_autonomous` | U1-V2, U1-V3, U1-V6 | An ellipsis-truncated mention label blocks no-card send and autonomous approval. |
| `everyone_mention_body_tag_blocks_no_card_and_autonomous` | U1-V2, U1-V3, U1-V6 | A raw `<at ... all ...>` tag in the canonical body blocks no-card send and autonomous approval. |
| `crlf_bare_cr_draft_lf_normalized_digest_approves` | U1-V1, U1-V3, U1-V4 | A draft with CRLF and bare CR line endings submits LF-normalized `draft_sha256` and `approved_text_sha256` digests and approves with `hash_bound=true`. |

## Known differences

Each `known_differences` entry marks today's baseline drift for one client (`server`, `web`, `apple`,
`android` or `harmony`). The corpus carries 44 marks across 20 of the 32 scenarios (server 15, apple
10, android 10, harmony 7, web 2); later U1 PRs burn these marks down to zero as the unified server
preview and client adoption land:

- `decision`: the defect-class decision id (`U1-V2-*`, `U1-V3-*`, `U1-V5-*`).
- `why`: one sentence naming the production behavior that drifts.
- `source`: verified repository `path:line` references for the drifting code.
- `replace`: non-empty dotted paths into `expected` with today's value. Every path must exist in
  `expected` and every replacement must differ from the expected value; the validator rejects a
  vacuous mark.

All 32 scenarios have verified `source` `path:line` references (103 scenario references and 65
known-difference references); the validator rejects any reference to a missing file or an out-of-range line.

## Verification

```sh
python3 -B scripts/test/test_outbound_preview_u1_fixtures.py -v
```

The validator checks `cases.json` against `schema.json`, requires exactly the 32 scenario names,
replays every event sequence through the independent reference model, checks every U1-V1 through
U1-V7 invariant at every event and on the final and expected summaries, compares every expected field,
checks `known_differences` shape and non-vacuous replacements, verifies every source `path:line`
exists, and asserts that all seven clauses are covered. Negative tamper self-tests assert the exact
`U1-V4`, `U1-V5`, `U1-V2`, `U1-V3` and `U1-V7` invariant error text for a broken expectation, missing
truncation metadata, a truncated quick Allow, an unseen quick Allow, a stale revision approval, a
missing `requires_review` floor, a vacuous known difference, an out-of-range source line and a double
decision. A dedicated test proves that a missing preview with no editable text and
`requires_review=true` refuses `view` and `expand` and never flips `preview_source` to `canonical`.
Dedicated unit tests cover blank and whitespace-only `editable_text`, the outward-card predicate,
the two digest fields with missing and stale digests plus CRLF and bare-CR line-ending normalization,
and every production everyone-mention form across both `no_card_send` and `autonomous_approve`.
