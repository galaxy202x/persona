------------------------------ MODULE InboxReconcileU1 ------------------------------
(* Bounded TLA+ model of the inboxreconcile group state machine, inboxBook
   write-rollback boundaries, cursor advancement, ownership, filing,
   send-settlement, handoff and reconcile guard decisions in
   server/internal/assistant/inboxreconcile and server/internal/assistant:

     group_state.go       DecideGroupReadAction, DecideGroupRepliedAction,
                          ShouldClearFollowOnSuggest, ShouldClearSuggestionOnFollow,
                          GroupStateHasSelfReply
     reconcile.go         EvaluateDoneGuard, EvaluateUndoGuard, done/undo claim
     filing.go            MatchBulkItem, DoneByAction, DoneResult, UndoResult,
                          MatchLatestDone, bulk decode validation
     send_settle.go       EvaluateSendFactSettlement / supervisepure.SendSettlesItem
     inbox_ownership.go   ItemSessionOwnership
     handoff.go           HandoffView.Destination / status gating
     cursor.go            HoldsLast, CanAliasLast
     inbox_rollback.go    inboxWrite beginWrite / settle / holds / restore /
     inbox_book.go        unpublishItem and generation-guarded rollback
                          (consolidated in #41738)
     rows.go              PutRows rollback compensation boundary
     review_writes.go     PutReview compare-and-swap rollback snapshot

   The model selects one of ten disjoint components in Init so the reachable
   state space is the sum of the component machines rather than their product.
   Strict = TRUE models the current Go guards; Strict = FALSE is the ablation
   that lets a stale restore overwrite a concurrent move and must be caught by
   TLC.

   The state space is bounded: each component selects a closed case from a
   finite set, generation/ticks are small bounded integers, and the always
   enabled Idle action keeps every terminal state live. *)

EXTENDS Integers, TLC

CONSTANT Strict

VARIABLES
  component,          (* "group" | "guard" | "filing" | "send" | "ownership" |
                         "handoff" | "cursor" | "book" | "rows" | "review" *)
  (* group: group_state.go *)
  groupKind, groupCase, readAction,
  repliedClear, repliedFollow, repliedWaiting, repliedKeep, repliedDisarm,
  followClear, suggestClear, selfReply,
  (* guard: reconcile.go EvaluateDoneGuard / EvaluateUndoGuard *)
  guardKind, guardCase, guardResult, guardOpen, guardDoneBy,
  guardReconcileID, guardVersion, guardPrevOpen, guardPrevDoneBy,
  guardPrevReconcileID, guardPrevVersion,
  (* filing: filing.go *)
  filingKind, filingCase, filingMatch, filingDoneBy, filingResultAction,
  filingChanged, filingHasUndo, filingDone, filingEvidence,
  filingLatestMatches, filingDecodeOK,
  (* send: send_settle.go / supervisepure.SendSettlesItem *)
  sendKind, sendCase, sendClear, sendAdvance, sendFollow, sendKeep,
  sendDisarm, sendAnnotate,
  (* ownership: inbox_ownership.go ItemSessionOwnership *)
  ownCase, ownOpen, ownLooking, ownFailed, ownPending, ownDetached,
  (* handoff: handoff.go HandoffView *)
  handoffCase, handoffSend, handoffReason,
  (* cursor: cursor.go HoldsLast / CanAliasLast *)
  cursorKind, cursorCase, curLast, curAlias, curCursor, curLegacy,
  curThingLast, curAtTick, curUpdatedTick, curScoped, curMerged, curDone,
  curAdvanced, holdsLast, canAlias,
  (* book: inbox_rollback.go / inbox_book.go *)
  bookPhase, bookMem, bookDB, bookGen, bookWriteGen, bookCreated,
  bookConcurrent, bookHeld, bookUndone,
  (* rows: rows.go PutRows rollback boundary *)
  rowsKind, rowsCase, rowsStore, rowsRollback, rowsN, rowsFailAt,
  rowsNewInDB, rowsRestored, rowsFailed, rowsDowngraded, rowsOutcome,
  rowsWroteAfterFail,
  (* review: review_writes.go PutReview *)
  reviewKind, reviewCase, reviewBefore, reviewStore, reviewFailed,
  reviewSuperseded, reviewOutcome

vars == <<component,
          groupKind, groupCase, readAction,
          repliedClear, repliedFollow, repliedWaiting, repliedKeep,
          repliedDisarm, followClear, suggestClear, selfReply,
          guardKind, guardCase, guardResult, guardOpen, guardDoneBy,
          guardReconcileID, guardVersion, guardPrevOpen, guardPrevDoneBy,
          guardPrevReconcileID, guardPrevVersion,
          filingKind, filingCase, filingMatch, filingDoneBy,
          filingResultAction, filingChanged, filingHasUndo, filingDone,
          filingEvidence, filingLatestMatches, filingDecodeOK,
          sendKind, sendCase, sendClear, sendAdvance, sendFollow, sendKeep,
          sendDisarm, sendAnnotate,
          ownCase, ownOpen, ownLooking, ownFailed, ownPending, ownDetached,
          handoffCase, handoffSend, handoffReason,
          cursorKind, cursorCase, curLast, curAlias, curCursor, curLegacy,
          curThingLast, curAtTick, curUpdatedTick, curScoped, curMerged,
          curDone, curAdvanced, holdsLast, canAlias,
          bookPhase, bookMem, bookDB, bookGen, bookWriteGen, bookCreated,
          bookConcurrent, bookHeld, bookUndone,
          rowsKind, rowsCase, rowsStore, rowsRollback, rowsN, rowsFailAt,
          rowsNewInDB, rowsRestored, rowsFailed, rowsDowngraded, rowsOutcome,
          rowsWroteAfterFail,
          reviewKind, reviewCase, reviewBefore, reviewStore, reviewFailed,
          reviewSuperseded, reviewOutcome>>

Components ==
  {"group", "guard", "filing", "send", "ownership", "handoff", "cursor",
   "book", "rows", "review"}

(* ---------------------------------------------------------------------------
   Closed case vocabularies and pure specification helpers
   --------------------------------------------------------------------------- *)

GroupReadCases ==
  {"own_action", "own_fyi", "suggestion_action", "suggestion_fyi",
   "active_action", "active_fyi", "active_noise", "fyi_with_conv",
   "fyi_no_conv", "noise_with_conv", "fyi_with_follow", "noise_with_wake",
   "action_with_conv_twin", "untriaged_with_conv_twin",
   "action_no_conv", "action_twin_off", "unknown_tier"}
GroupFileCases == {"fyi_with_conv", "fyi_no_conv", "noise_with_conv"}
GroupWakeCases == {"action_with_conv_twin", "untriaged_with_conv_twin"}
GroupReadResult(c) ==
  CASE c \in GroupFileCases -> "file"
    [] c \in GroupWakeCases -> "wake"
    [] OTHER -> "record_only"

GroupRepliedCases ==
  {"no_suggestion_done", "no_suggestion_agent", "replaceable_reply_done",
   "replaceable_reply_agent", "fyi_conclusion_done",
   "fyi_conclusion_agent", "legacy_draft_done",
   "legacy_draft_with_sugg", "non_replaceable_done",
   "non_replaceable_agent"}
GroupRepliedClearCases ==
  {"no_suggestion_done", "no_suggestion_agent", "replaceable_reply_done",
   "replaceable_reply_agent", "fyi_conclusion_done",
   "fyi_conclusion_agent", "legacy_draft_done",
   "legacy_draft_with_sugg"}
GroupRepliedWaitingCases ==
  {"no_suggestion_done", "replaceable_reply_done", "fyi_conclusion_done",
   "legacy_draft_done", "legacy_draft_with_sugg"}
GroupRepliedKeepCases ==
  {"no_suggestion_agent", "replaceable_reply_agent", "fyi_conclusion_agent",
   "non_replaceable_agent"}
GroupRepliedDisarmCases == {"non_replaceable_done", "non_replaceable_agent"}
GroupRepliedClear(c) == c \in GroupRepliedClearCases
GroupRepliedWaiting(c) == c \in GroupRepliedWaitingCases
GroupRepliedKeep(c) == c \in GroupRepliedKeepCases
GroupRepliedDisarm(c) == c \in GroupRepliedDisarmCases

GroupFollowCases ==
  {"empty_kind_keeps", "conclusion_fyi_clears", "conclusion_done_clears",
   "todo_clears_default", "todo_preserves_task", "handoff_preserves_task",
   "agent_preserves_external", "reply_handback_preserves",
   "reply_preserves_task", "handoff_turn_reply_keeps",
   "handoff_turn_conclusion_fyi_keeps",
   "handoff_turn_conclusion_done_clears"}
GroupFollowClearCases ==
  {"conclusion_fyi_clears", "conclusion_done_clears", "todo_clears_default",
   "handoff_turn_conclusion_done_clears"}
FollowClearSpec(c) == c \in GroupFollowClearCases

GroupSuggestCases ==
  {"empty_kind_keeps", "reply_non_handback_kept", "reply_handback_kept",
   "todo_cleared", "todo_handback_kept", "handoff_cleared",
   "agent_cleared", "conclusion_fyi_cleared",
   "conclusion_handback_kept"}
GroupSuggestClearCases ==
  {"todo_cleared", "handoff_cleared", "agent_cleared",
   "conclusion_fyi_cleared"}
SuggestClearSpec(c) == c \in GroupSuggestClearCases

GroupSelfReplyCases ==
  {"settled_match", "replied_match", "chain_match", "unmatched"}
GroupSelfReplyTrueCases == {"settled_match", "replied_match", "chain_match"}
SelfReplySpec(c) == c \in GroupSelfReplyTrueCases

GuardDoneRefuseCases ==
  {"not_found", "merged", "external", "pending_filing",
   "version_mismatch", "watermark", "in_flight", "suggestion",
   "owner_response", "owed_reply"}
GuardUndoRefuseCases ==
  {"not_found", "merged", "external", "pending_filing",
   "reconcile_mismatch"}
GuardDoneRefuseResult(c) == c
GuardUndoRefuseResult(c) == c

FilingMatchCases ==
  {"open_all_match", "sources_all_connector", "closed_all",
   "connector_not_all", "source_match", "source_mismatch",
   "account_match", "account_mismatch", "tier_empty_untriaged",
   "tier_mismatch", "kind_match", "kind_mismatch",
   "all_filters_match", "closed_all_filters"}
FilingMatchTrueCases ==
  {"open_all_match", "sources_all_connector", "source_match",
   "account_match", "tier_empty_untriaged", "kind_match",
   "all_filters_match"}
FilingMatchSpec(c) == c \in FilingMatchTrueCases

FilingDoneByCases ==
  {"action_done", "action_dismiss", "action_reopen", "action_todo",
   "action_task", "action_other"}
FilingDoneBySpec(c) ==
  CASE c = "action_dismiss" -> "dismissed"
    [] c = "action_todo" -> "todo"
    [] c = "action_task" -> "task"
    [] OTHER -> "user"

FilingResultCases ==
  {"done_changed_url_undo", "done_changed_ref_no_undo", "done_unchanged",
   "undo_changed", "undo_unchanged"}
FilingResultActionSpec(c) ==
  IF c \in {"undo_changed", "undo_unchanged"} THEN "undo" ELSE "done"
FilingResultChangedSpec(c) ==
  c \in {"done_changed_url_undo", "done_changed_ref_no_undo",
         "undo_changed"}
FilingResultUndoSpec(c) == c = "done_changed_url_undo"
FilingResultDoneSpec(c) ==
  ~(c \in {"undo_changed", "undo_unchanged"})
FilingResultEvidenceSpec(c) ==
  CASE c = "done_changed_url_undo" -> "url"
    [] c = "done_changed_ref_no_undo" -> "ref"
    [] OTHER -> "none"

FilingLatestCases == {"latest_nil", "latest_match", "latest_mismatch"}
FilingLatestSpec(c) == c = "latest_match"

FilingDecodeCases ==
  {"decode_done_items", "decode_bulk_items", "decode_reopen_ids",
   "decode_filter_done", "decode_invalid_action",
   "decode_items_and_filter", "decode_no_targets",
   "decode_filter_reopen", "decode_filter_no_asof",
   "decode_invalid_tier", "decode_done_missing_bool"}
FilingDecodeTrueCases ==
  {"decode_done_items", "decode_bulk_items", "decode_reopen_ids",
   "decode_filter_done"}
FilingDecodeSpec(c) == c \in FilingDecodeTrueCases

SendFactCases ==
  {"fact_advance_ok", "fact_clear_newer_inbound", "fact_clear_agent",
   "fact_clear_not_waiting", "fact_annotate_non_replaceable",
   "fact_annotate_user_edited", "fact_annotate_no_suggestion",
   "fact_annotate_bot_identity", "fact_annotate_bot_target",
   "fact_annotate_unattributed", "fact_not_newer", "fact_seq_zero",
   "fact_unverified", "fact_closed", "fact_target_mismatch",
   "fact_legacy_time_ok", "fact_legacy_time_stale"}
SendPollCases ==
  {"poll_non_user", "poll_replaceable_advance",
   "poll_replaceable_agent", "poll_no_suggestion_advance",
   "poll_fyi_conclusion_advance", "poll_legacy_draft_advance",
   "poll_non_replaceable"}
SendCases == SendFactCases \cup SendPollCases
SendClearCases ==
  {"fact_advance_ok", "fact_clear_newer_inbound", "fact_clear_agent",
   "fact_clear_not_waiting", "fact_legacy_time_ok",
   "poll_replaceable_advance", "poll_replaceable_agent",
   "poll_no_suggestion_advance", "poll_fyi_conclusion_advance",
   "poll_legacy_draft_advance"}
SendAdvanceCases ==
  {"fact_advance_ok", "fact_legacy_time_ok",
   "poll_replaceable_advance", "poll_no_suggestion_advance",
   "poll_fyi_conclusion_advance", "poll_legacy_draft_advance"}
SendFollowCases ==
  {"fact_advance_ok", "fact_legacy_time_ok",
   "poll_replaceable_advance", "poll_replaceable_agent",
   "poll_no_suggestion_advance", "poll_fyi_conclusion_advance",
   "poll_legacy_draft_advance"}
SendKeepCases ==
  {"fact_clear_agent", "poll_non_user", "poll_replaceable_agent",
   "poll_non_replaceable"}
SendDisarmCases == {"poll_non_replaceable"}
SendAnnotateCases ==
  {"fact_advance_ok", "fact_clear_newer_inbound", "fact_clear_agent",
   "fact_clear_not_waiting", "fact_annotate_non_replaceable",
   "fact_annotate_user_edited", "fact_annotate_no_suggestion",
   "fact_annotate_bot_identity", "fact_annotate_bot_target",
   "fact_annotate_unattributed", "fact_legacy_time_ok",
   "poll_non_user", "poll_replaceable_advance",
   "poll_replaceable_agent", "poll_no_suggestion_advance",
   "poll_fyi_conclusion_advance", "poll_legacy_draft_advance",
   "poll_non_replaceable"}
SendClearSpec(c) == c \in SendClearCases
SendAdvanceSpec(c) == c \in SendAdvanceCases
SendFollowSpec(c) == c \in SendFollowCases
SendKeepSpec(c) == c \in SendKeepCases
SendDisarmSpec(c) == c \in SendDisarmCases \* disarm only non-replaceable poll
SendAnnotateSpec(c) == c \in SendAnnotateCases

OwnershipCases ==
  {"no_relation", "open_agent_looking", "open_agent_failed",
   "open_agent_running_no_handling", "open_agent_wake",
   "open_handling_attached_waiting", "open_pending_handoff",
   "resolved_handoff_detached", "closed_pending_handoff_detached",
   "id_ref_detached", "agent_lost_detached", "handling_other_machine"}
OwnOpenCases ==
  {"open_agent_looking", "open_agent_failed",
   "open_agent_running_no_handling", "open_agent_wake",
   "open_handling_attached_waiting"}
OwnLookingCases ==
  {"open_agent_looking", "open_agent_running_no_handling",
   "open_agent_wake"}
OwnFailedCases == {"open_agent_failed"}
OwnPendingCases == {"open_pending_handoff"}
OwnDetachedCases ==
  {"resolved_handoff_detached", "closed_pending_handoff_detached",
   "id_ref_detached", "agent_lost_detached"}
OwnOpenSpec(c) == c \in OwnOpenCases
OwnLookingSpec(c) == c \in OwnLookingCases
OwnFailedSpec(c) == c \in OwnFailedCases
OwnPendingSpec(c) == c \in OwnPendingCases
OwnDetachedSpec(c) == c \in OwnDetachedCases

HandoffCases ==
  {"send_ok", "archived", "stopped", "read_only", "guest",
   "not_assistant", "unreadable", "meeting_room", "excluded_origin_aside",
   "offline_resumable_ok", "offline_pane_present", "offline_wake_denied",
   "archive_unknown", "node_offline", "node_unreachable",
   "decorated_missing"}
HandoffSendCases == {"send_ok", "offline_resumable_ok"}
HandoffSendSpec(c) == c \in HandoffSendCases
HandoffReasonSpec(c) ==
  CASE c = "archived" -> "archived"
    [] c = "stopped" -> "stopped"
    [] c = "read_only" -> "read_only"
    [] c \in HandoffSendCases -> "none"
    [] OTHER -> "missing"

HoldsLastCases ==
  {"equal", "alias_match", "mismatch", "empty_cursor", "empty_both",
   "alias_empty_cursor"}
HoldsLastLastSpec(c) == IF c = "empty_both" THEN "" ELSE "legacy"
HoldsLastAliasSpec(c) == IF c = "alias_empty_cursor" THEN "" ELSE "built-in"
HoldsLastCursorSpec(c) ==
  CASE c = "equal" -> "legacy"
    [] c = "alias_match" -> "built-in"
    [] c = "mismatch" -> "new"
    [] OTHER -> ""
HoldsSpec(c) == c \in {"equal", "alias_match", "empty_both"}

AliasCases ==
  {"valid_same_time", "valid_older", "valid_tick_one", "newer_at",
   "zero_at", "missing_legacy", "other_legacy", "missing_last",
   "same_last", "existing_alias", "done_set", "scoped", "merged"}
AliasScopedSpec(c) == c = "scoped"
AliasMergedSpec(c) == c = "merged"
AliasDoneSpec(c) == c = "done_set"
AliasLegacySpec(c) ==
  CASE c = "missing_legacy" -> ""
    [] c = "other_legacy" -> "other"
    [] OTHER -> "legacy"
AliasLastSpec(c) == "legacy"
AliasAliasSpec(c) == IF c = "existing_alias" THEN "new" ELSE "built-in"
AliasThingLastSpec(c) ==
  CASE c = "missing_last" -> ""
    [] c = "same_last" -> "legacy"
    [] c = "existing_alias" -> "new"
    [] OTHER -> "new"
AliasAtSpec(c) ==
  CASE c = "zero_at" -> 0
    [] c \in {"valid_same_time", "newer_at"} -> 2
    [] OTHER -> 1
AliasUpdatedSpec(c) ==
  CASE c = "newer_at" -> 1
    [] c = "valid_tick_one" -> 1
    [] OTHER -> 2
AliasCanSpec(c) ==
  LET scoped == AliasScopedSpec(c)
      merged == AliasMergedSpec(c)
      done == AliasDoneSpec(c)
      legacy == AliasLegacySpec(c)
      last == AliasLastSpec(c)
      alias == AliasAliasSpec(c)
      thingLast == AliasThingLastSpec(c)
      at == AliasAtSpec(c)
      updated == AliasUpdatedSpec(c)
  IN ~scoped /\ ~merged /\ ~done /\ legacy /= "" /\ last = legacy /\
     thingLast /= "" /\
     ~((last = thingLast) \/ (thingLast /= "" /\ alias = thingLast)) /\
     at > 0 /\ at <= updated

RowsCases ==
  {"batch_ok", "batch_fail", "single_ok", "single_fail_at_0",
   "single_fail_at_1", "single_fail_at_2", "post_fail",
   "no_rollback_partial"}
RowsStoreSpec(c) ==
  CASE c \in {"batch_ok", "batch_fail"} -> "batch"
    [] c = "post_fail" -> "post"
    [] OTHER -> "single"
RowsRollbackSpec(c) == c /= "no_rollback_partial"
RowsNSpec(c) ==
  CASE c \in {"batch_ok", "batch_fail", "single_ok"} -> 2
    [] c = "post_fail" -> 1
    [] OTHER -> 3
RowsFailAtSpec(c) ==
  CASE c = "single_fail_at_1" -> 1
    [] c \in {"single_fail_at_2", "no_rollback_partial"} -> 2
    [] OTHER -> 0
RowsNewDBSpec(c) ==
  CASE c \in {"batch_ok", "single_ok"} -> RowsNSpec(c)
    [] c = "no_rollback_partial" -> 2
    [] OTHER -> 0
RowsRestoredSpec(c) ==
  CASE c = "single_fail_at_1" -> 1
    [] c = "single_fail_at_2" -> 2
    [] OTHER -> 0
RowsFailedSpec(c) ==
  CASE c \in {"batch_ok", "single_ok"} -> 0
    [] c = "no_rollback_partial" -> 1
    [] OTHER -> RowsNSpec(c)
RowsDowngradedSpec(c) == FALSE
RowsOutcomeSpec(c) ==
  IF c \in {"batch_ok", "single_ok"} THEN "ok" ELSE "failed"
RowsWroteAfterFailSpec(c) == FALSE

ReviewCases == {"save_ok", "conflict", "db_error"}
ReviewBeforeSpec(c) == IF c = "conflict" THEN "b1" ELSE "b0"
ReviewStoreSpec(c) == IF c = "save_ok" THEN "b0" ELSE "b1"
ReviewFailedSpec(c) == c /= "save_ok"
ReviewSupersededSpec(c) == c = "conflict"
ReviewOutcomeSpec(c) == IF c = "save_ok" THEN "saved" ELSE "failed"

(* ---------------------------------------------------------------------------
   Component neutral states (also the Init state of each component)
   --------------------------------------------------------------------------- *)

GroupNeutral ==
  /\ groupKind = "none" /\ groupCase = "none" /\ readAction = "none"
  /\ repliedClear = FALSE /\ repliedFollow = FALSE
  /\ repliedWaiting = FALSE /\ repliedKeep = FALSE
  /\ repliedDisarm = FALSE /\ followClear = FALSE
  /\ suggestClear = FALSE /\ selfReply = FALSE

GuardNeutral ==
  /\ guardKind = "none" /\ guardCase = "none" /\ guardResult = "none"
  /\ guardOpen = TRUE /\ guardDoneBy = "none"
  /\ guardReconcileID = "none" /\ guardVersion = 1
  /\ guardPrevOpen = TRUE /\ guardPrevDoneBy = "none"
  /\ guardPrevReconcileID = "none" /\ guardPrevVersion = 1

FilingNeutral ==
  /\ filingKind = "none" /\ filingCase = "none" /\ filingMatch = FALSE
  /\ filingDoneBy = "none" /\ filingResultAction = "none"
  /\ filingChanged = FALSE /\ filingHasUndo = FALSE
  /\ filingDone = FALSE /\ filingEvidence = "none"
  /\ filingLatestMatches = FALSE /\ filingDecodeOK = FALSE

SendNeutral ==
  /\ sendKind = "none" /\ sendCase = "none" /\ sendClear = FALSE
  /\ sendAdvance = FALSE /\ sendFollow = FALSE /\ sendKeep = FALSE
  /\ sendDisarm = FALSE /\ sendAnnotate = FALSE

OwnershipNeutral ==
  /\ ownCase = "no_relation" /\ ownOpen = FALSE /\ ownLooking = FALSE
  /\ ownFailed = FALSE /\ ownPending = FALSE /\ ownDetached = FALSE

HandoffNeutral ==
  /\ handoffCase = "none" /\ handoffSend = FALSE
  /\ handoffReason = "none"

CursorNeutral ==
  /\ cursorKind = "none" /\ cursorCase = "none" /\ curLast = ""
  /\ curAlias = "" /\ curCursor = "" /\ curLegacy = ""
  /\ curThingLast = "" /\ curAtTick = 0 /\ curUpdatedTick = 1
  /\ curScoped = FALSE /\ curMerged = FALSE /\ curDone = FALSE
  /\ curAdvanced = FALSE /\ holdsLast = FALSE /\ canAlias = FALSE

BookNeutral ==
  /\ bookPhase = "idle" /\ bookMem = "prev" /\ bookDB = "prev"
  /\ bookGen = 0 /\ bookWriteGen = 0 /\ bookCreated = FALSE
  /\ bookConcurrent = FALSE /\ bookHeld = FALSE /\ bookUndone = FALSE

RowsNeutral ==
  /\ rowsKind = "none" /\ rowsCase = "none" /\ rowsStore = "none"
  /\ rowsRollback = FALSE /\ rowsN = 0 /\ rowsFailAt = 0
  /\ rowsNewInDB = 0 /\ rowsRestored = 0 /\ rowsFailed = 0
  /\ rowsDowngraded = FALSE /\ rowsOutcome = "none"
  /\ rowsWroteAfterFail = FALSE

ReviewNeutral ==
  /\ reviewKind = "none" /\ reviewCase = "none" /\ reviewBefore = "b0"
  /\ reviewStore = "b0" /\ reviewFailed = FALSE
  /\ reviewSuperseded = FALSE /\ reviewOutcome = "none"

Init ==
  /\ component \in Components
  /\ GroupNeutral /\ GuardNeutral /\ FilingNeutral /\ SendNeutral
  /\ OwnershipNeutral /\ HandoffNeutral /\ CursorNeutral
  /\ BookNeutral /\ RowsNeutral /\ ReviewNeutral

(* ---------------------------------------------------------------------------
   Frame operators: every variable not listed by the active action is held.
   --------------------------------------------------------------------------- *)

FrameGroup ==
  /\ groupKind' = groupKind /\ groupCase' = groupCase
  /\ readAction' = readAction /\ repliedClear' = repliedClear
  /\ repliedFollow' = repliedFollow /\ repliedWaiting' = repliedWaiting
  /\ repliedKeep' = repliedKeep /\ repliedDisarm' = repliedDisarm
  /\ followClear' = followClear /\ suggestClear' = suggestClear
  /\ selfReply' = selfReply

FrameGuard ==
  /\ guardKind' = guardKind /\ guardCase' = guardCase
  /\ guardResult' = guardResult /\ guardOpen' = guardOpen
  /\ guardDoneBy' = guardDoneBy /\ guardReconcileID' = guardReconcileID
  /\ guardVersion' = guardVersion /\ guardPrevOpen' = guardPrevOpen
  /\ guardPrevDoneBy' = guardPrevDoneBy
  /\ guardPrevReconcileID' = guardPrevReconcileID
  /\ guardPrevVersion' = guardPrevVersion

FrameFiling ==
  /\ filingKind' = filingKind /\ filingCase' = filingCase
  /\ filingMatch' = filingMatch /\ filingDoneBy' = filingDoneBy
  /\ filingResultAction' = filingResultAction
  /\ filingChanged' = filingChanged /\ filingHasUndo' = filingHasUndo
  /\ filingDone' = filingDone /\ filingEvidence' = filingEvidence
  /\ filingLatestMatches' = filingLatestMatches
  /\ filingDecodeOK' = filingDecodeOK

FrameSend ==
  /\ sendKind' = sendKind /\ sendCase' = sendCase
  /\ sendClear' = sendClear /\ sendAdvance' = sendAdvance
  /\ sendFollow' = sendFollow /\ sendKeep' = sendKeep
  /\ sendDisarm' = sendDisarm /\ sendAnnotate' = sendAnnotate

FrameOwnership ==
  /\ ownCase' = ownCase /\ ownOpen' = ownOpen
  /\ ownLooking' = ownLooking /\ ownFailed' = ownFailed
  /\ ownPending' = ownPending /\ ownDetached' = ownDetached

FrameHandoff ==
  /\ handoffCase' = handoffCase /\ handoffSend' = handoffSend
  /\ handoffReason' = handoffReason

FrameCursor ==
  /\ cursorKind' = cursorKind /\ cursorCase' = cursorCase
  /\ curLast' = curLast /\ curAlias' = curAlias
  /\ curCursor' = curCursor /\ curLegacy' = curLegacy
  /\ curThingLast' = curThingLast /\ curAtTick' = curAtTick
  /\ curUpdatedTick' = curUpdatedTick /\ curScoped' = curScoped
  /\ curMerged' = curMerged /\ curDone' = curDone
  /\ curAdvanced' = curAdvanced /\ holdsLast' = holdsLast
  /\ canAlias' = canAlias

FrameBook ==
  /\ bookPhase' = bookPhase /\ bookMem' = bookMem
  /\ bookDB' = bookDB /\ bookGen' = bookGen
  /\ bookWriteGen' = bookWriteGen /\ bookCreated' = bookCreated
  /\ bookConcurrent' = bookConcurrent /\ bookHeld' = bookHeld
  /\ bookUndone' = bookUndone

FrameRows ==
  /\ rowsKind' = rowsKind /\ rowsCase' = rowsCase
  /\ rowsStore' = rowsStore /\ rowsRollback' = rowsRollback
  /\ rowsN' = rowsN /\ rowsFailAt' = rowsFailAt
  /\ rowsNewInDB' = rowsNewInDB /\ rowsRestored' = rowsRestored
  /\ rowsFailed' = rowsFailed /\ rowsDowngraded' = rowsDowngraded
  /\ rowsOutcome' = rowsOutcome
  /\ rowsWroteAfterFail' = rowsWroteAfterFail

FrameReview ==
  /\ reviewKind' = reviewKind /\ reviewCase' = reviewCase
  /\ reviewBefore' = reviewBefore /\ reviewStore' = reviewStore
  /\ reviewFailed' = reviewFailed /\ reviewSuperseded' = reviewSuperseded
  /\ reviewOutcome' = reviewOutcome

FramesExceptGroup ==
  /\ component' = component
  /\ FrameGuard /\ FrameFiling /\ FrameSend /\ FrameOwnership
  /\ FrameHandoff /\ FrameCursor /\ FrameBook /\ FrameRows /\ FrameReview

FramesExceptGuard ==
  /\ component' = component
  /\ FrameGroup /\ FrameFiling /\ FrameSend /\ FrameOwnership
  /\ FrameHandoff /\ FrameCursor /\ FrameBook /\ FrameRows /\ FrameReview

FramesExceptFiling ==
  /\ component' = component
  /\ FrameGroup /\ FrameGuard /\ FrameSend /\ FrameOwnership
  /\ FrameHandoff /\ FrameCursor /\ FrameBook /\ FrameRows /\ FrameReview

FramesExceptSend ==
  /\ component' = component
  /\ FrameGroup /\ FrameGuard /\ FrameFiling /\ FrameOwnership
  /\ FrameHandoff /\ FrameCursor /\ FrameBook /\ FrameRows /\ FrameReview

FramesExceptOwnership ==
  /\ component' = component
  /\ FrameGroup /\ FrameGuard /\ FrameFiling /\ FrameSend
  /\ FrameHandoff /\ FrameCursor /\ FrameBook /\ FrameRows /\ FrameReview

FramesExceptHandoff ==
  /\ component' = component
  /\ FrameGroup /\ FrameGuard /\ FrameFiling /\ FrameSend
  /\ FrameOwnership /\ FrameCursor /\ FrameBook /\ FrameRows /\ FrameReview

FramesExceptCursor ==
  /\ component' = component
  /\ FrameGroup /\ FrameGuard /\ FrameFiling /\ FrameSend
  /\ FrameOwnership /\ FrameHandoff /\ FrameBook /\ FrameRows /\ FrameReview

FramesExceptBook ==
  /\ component' = component
  /\ FrameGroup /\ FrameGuard /\ FrameFiling /\ FrameSend
  /\ FrameOwnership /\ FrameHandoff /\ FrameCursor /\ FrameRows
  /\ FrameReview

FramesExceptRows ==
  /\ component' = component
  /\ FrameGroup /\ FrameGuard /\ FrameFiling /\ FrameSend
  /\ FrameOwnership /\ FrameHandoff /\ FrameCursor /\ FrameBook
  /\ FrameReview

FramesExceptReview ==
  /\ component' = component
  /\ FrameGroup /\ FrameGuard /\ FrameFiling /\ FrameSend
  /\ FrameOwnership /\ FrameHandoff /\ FrameCursor /\ FrameBook
  /\ FrameRows

(* ---------------------------------------------------------------------------
   State setters for each component
   --------------------------------------------------------------------------- *)

GroupSet(k, c, r, rc, rf, rw, rk, rd, fc, sc, sr) ==
  /\ groupKind' = k /\ groupCase' = c /\ readAction' = r
  /\ repliedClear' = rc /\ repliedFollow' = rf /\ repliedWaiting' = rw
  /\ repliedKeep' = rk /\ repliedDisarm' = rd
  /\ followClear' = fc /\ suggestClear' = sc /\ selfReply' = sr

GuardSet(k, c, res, po, pdb, pri, pv, o, db, ri, v) ==
  /\ guardKind' = k /\ guardCase' = c /\ guardResult' = res
  /\ guardPrevOpen' = po /\ guardPrevDoneBy' = pdb
  /\ guardPrevReconcileID' = pri /\ guardPrevVersion' = pv
  /\ guardOpen' = o /\ guardDoneBy' = db
  /\ guardReconcileID' = ri /\ guardVersion' = v

FilingSet(k, c, m, dby, ra, ch, hu, dn, ev, lm, dec) ==
  /\ filingKind' = k /\ filingCase' = c /\ filingMatch' = m
  /\ filingDoneBy' = dby /\ filingResultAction' = ra
  /\ filingChanged' = ch /\ filingHasUndo' = hu
  /\ filingDone' = dn /\ filingEvidence' = ev
  /\ filingLatestMatches' = lm /\ filingDecodeOK' = dec

SendSet(k, c, cl, ad, fo, ke, di, an) ==
  /\ sendKind' = k /\ sendCase' = c
  /\ sendClear' = cl /\ sendAdvance' = ad /\ sendFollow' = fo
  /\ sendKeep' = ke /\ sendDisarm' = di /\ sendAnnotate' = an

OwnershipSet(c, o, l, f, p, d) ==
  /\ ownCase' = c /\ ownOpen' = o /\ ownLooking' = l
  /\ ownFailed' = f /\ ownPending' = p /\ ownDetached' = d

HandoffSet(c, s, r) ==
  /\ handoffCase' = c /\ handoffSend' = s /\ handoffReason' = r

CursorSet(k, c, last, alias, cursor, legacy, thingLast, at, updated,
           scoped, merged, done, advanced, holds, can) ==
  /\ cursorKind' = k /\ cursorCase' = c
  /\ curLast' = last /\ curAlias' = alias /\ curCursor' = cursor
  /\ curLegacy' = legacy /\ curThingLast' = thingLast
  /\ curAtTick' = at /\ curUpdatedTick' = updated
  /\ curScoped' = scoped /\ curMerged' = merged /\ curDone' = done
  /\ curAdvanced' = advanced /\ holdsLast' = holds /\ canAlias' = can

BookSet(ph, mem, db, gen, wgen, created, concurrent, held, undone) ==
  /\ bookPhase' = ph /\ bookMem' = mem /\ bookDB' = db
  /\ bookGen' = gen /\ bookWriteGen' = wgen
  /\ bookCreated' = created /\ bookConcurrent' = concurrent
  /\ bookHeld' = held /\ bookUndone' = undone

RowsSet(k, c, store, rollback, n, failAt, newInDB, restored, failed,
        downgraded, outcome, wroteAfterFail) ==
  /\ rowsKind' = k /\ rowsCase' = c /\ rowsStore' = store
  /\ rowsRollback' = rollback /\ rowsN' = n /\ rowsFailAt' = failAt
  /\ rowsNewInDB' = newInDB /\ rowsRestored' = restored
  /\ rowsFailed' = failed /\ rowsDowngraded' = downgraded
  /\ rowsOutcome' = outcome
  /\ rowsWroteAfterFail' = wroteAfterFail

ReviewSet(k, c, before, store, failed, superseded, outcome) ==
  /\ reviewKind' = k /\ reviewCase' = c
  /\ reviewBefore' = before /\ reviewStore' = store
  /\ reviewFailed' = failed /\ reviewSuperseded' = superseded
  /\ reviewOutcome' = outcome

(* ---------------------------------------------------------------------------
   Group actions (group_state.go)
   --------------------------------------------------------------------------- *)

EvalGroupRead(c) ==
  /\ component = "group" /\ c \in GroupReadCases
  /\ GroupSet("read", c, GroupReadResult(c), \* read action result
              FALSE, FALSE, FALSE, FALSE, FALSE, FALSE, FALSE, FALSE)
  /\ FramesExceptGroup

EvalGroupReplied(c) ==
  /\ component = "group" /\ c \in GroupRepliedCases
  /\ GroupSet("replied", c, "none",
              GroupRepliedClear(c), GroupRepliedClear(c), \* replied clears suggestion
              GroupRepliedWaiting(c), GroupRepliedKeep(c),
              GroupRepliedDisarm(c), FALSE, FALSE, FALSE)
  /\ FramesExceptGroup

EvalFollowClear(c) ==
  /\ component = "group" /\ c \in GroupFollowCases
  /\ GroupSet("follow", c, "none",
              FALSE, FALSE, FALSE, FALSE, FALSE,
              FollowClearSpec(c), FALSE, FALSE) \* follow clear rule
  /\ FramesExceptGroup

EvalSuggestionClear(c) ==
  /\ component = "group" /\ c \in GroupSuggestCases
  /\ GroupSet("suggest", c, "none",
              FALSE, FALSE, FALSE, FALSE, FALSE,
              FALSE, SuggestClearSpec(c), FALSE)
  /\ FramesExceptGroup

EvalSelfReply(c) ==
  /\ component = "group" /\ c \in GroupSelfReplyCases
  /\ GroupSet("selfreply", c, "none",
              FALSE, FALSE, FALSE, FALSE, FALSE,
              FALSE, FALSE, SelfReplySpec(c)) \* self reply detection
  /\ FramesExceptGroup

(* ---------------------------------------------------------------------------
   Guard actions (reconcile.go EvaluateDoneGuard / EvaluateUndoGuard)
   --------------------------------------------------------------------------- *)

GuardDoneAllow ==
  /\ component = "guard" /\ guardOpen /\ guardDoneBy = "none"
  /\ GuardSet("done", "done_allow", "allow",
              guardOpen, guardDoneBy, guardReconcileID, guardVersion,
              FALSE, "manager", "r1", guardVersion)
  /\ FramesExceptGuard

GuardDoneRefuse(c) ==
  /\ component = "guard" /\ c \in GuardDoneRefuseCases
  /\ GuardSet("done", c, GuardDoneRefuseResult(c), \* done refusal result
              guardOpen, guardDoneBy, guardReconcileID, guardVersion,
              guardOpen, guardDoneBy, guardReconcileID, guardVersion)
  /\ FramesExceptGuard

GuardAlreadyDone ==
  /\ component = "guard" /\ ~guardOpen
  /\ GuardSet("done", "already_done", "already_done",
              guardOpen, guardDoneBy, guardReconcileID, guardVersion,
              guardOpen, guardDoneBy, guardReconcileID, guardVersion)
  /\ FramesExceptGuard

GuardUndoAllowWithID ==
  /\ component = "guard" /\ ~guardOpen
  /\ guardDoneBy = "manager" /\ guardReconcileID = "r1"
  /\ GuardSet("undo", "undo_allow_with_id", "allow",
              guardOpen, guardDoneBy, guardReconcileID, guardVersion,
              TRUE, "none", "none", guardVersion)
  /\ FramesExceptGuard

GuardUndoAllowNoID ==
  /\ component = "guard" /\ ~guardOpen
  /\ GuardSet("undo", "undo_allow_no_id", "allow",
              guardOpen, guardDoneBy, guardReconcileID, guardVersion,
              TRUE, "none", "none", guardVersion)
  /\ FramesExceptGuard

GuardUndoRefuse(c) ==
  /\ component = "guard" /\ c \in GuardUndoRefuseCases
  /\ GuardSet("undo", c, GuardUndoRefuseResult(c),
              guardOpen, guardDoneBy, guardReconcileID, guardVersion,
              guardOpen, guardDoneBy, guardReconcileID, guardVersion)
  /\ FramesExceptGuard

GuardAlreadyOpen ==
  /\ component = "guard" /\ guardOpen
  /\ GuardSet("undo", "already_open", "already_open",
              guardOpen, guardDoneBy, guardReconcileID, guardVersion,
              guardOpen, guardDoneBy, guardReconcileID, guardVersion)
  /\ FramesExceptGuard

GuardNewMessage ==
  /\ component = "guard" /\ guardVersion = 1
  /\ GuardSet("newmsg", "new_message", "none",
              guardOpen, guardDoneBy, guardReconcileID, guardVersion,
              guardOpen, guardDoneBy, guardReconcileID, 2) \* new message bumps version
  /\ FramesExceptGuard

GuardUserClose ==
  /\ component = "guard" /\ guardOpen
  /\ GuardSet("done", "user_close", "allow",
              guardOpen, guardDoneBy, guardReconcileID, guardVersion,
              FALSE, "user", "none", guardVersion) \* user closure clears open
  /\ FramesExceptGuard

(* ---------------------------------------------------------------------------
   Filing actions (filing.go)
   --------------------------------------------------------------------------- *)

EvalFilingMatch(c) ==
  /\ component = "filing" /\ c \in FilingMatchCases
  /\ FilingSet("match", c, FilingMatchSpec(c), \* bulk filter match
               "none", "none", FALSE, FALSE, FALSE, "none", FALSE, FALSE)
  /\ FramesExceptFiling

EvalFilingDoneBy(c) ==
  /\ component = "filing" /\ c \in FilingDoneByCases
  /\ FilingSet("doneby", c, FALSE, FilingDoneBySpec(c), \* bulk action done_by
               "none", FALSE, FALSE, FALSE, "none", FALSE, FALSE)
  /\ FramesExceptFiling

EvalFilingResult(c) ==
  /\ component = "filing" /\ c \in FilingResultCases
  /\ FilingSet("result", c, FALSE, "none",
               FilingResultActionSpec(c), FilingResultChangedSpec(c),
               FilingResultUndoSpec(c), FilingResultDoneSpec(c), \* changed done result carries undo handle
               FilingResultEvidenceSpec(c), FALSE, FALSE)
  /\ FramesExceptFiling

EvalLatestDone(c) ==
  /\ component = "filing" /\ c \in FilingLatestCases
  /\ FilingSet("latest", c, FALSE, "none", "none",
               FALSE, FALSE, FALSE, "none", FilingLatestSpec(c), FALSE)
  /\ FramesExceptFiling

EvalDecode(c) ==
  /\ component = "filing" /\ c \in FilingDecodeCases
  /\ FilingSet("decode", c, FALSE, "none", "none",
               FALSE, FALSE, FALSE, "none", FALSE, FilingDecodeSpec(c)) \* decode validation
  /\ FramesExceptFiling

(* ---------------------------------------------------------------------------
   Send settlement actions (send_settle.go / supervisepure.SendSettlesItem)
   --------------------------------------------------------------------------- *)

EvalSendFact(c) ==
  /\ component = "send" /\ c \in SendFactCases
  /\ SendSet("fact", c,
             SendClearSpec(c), SendAdvanceSpec(c), SendFollowSpec(c), \* send fact decision
             SendKeepSpec(c), SendDisarmSpec(c), SendAnnotateSpec(c))
  /\ FramesExceptSend

EvalSendPoll(c) ==
  /\ component = "send" /\ c \in SendPollCases
  /\ SendSet("poll", c,
             SendClearSpec(c), SendAdvanceSpec(c), SendFollowSpec(c),
             SendKeepSpec(c), SendDisarmSpec(c), SendAnnotateSpec(c))
  /\ FramesExceptSend

(* ---------------------------------------------------------------------------
   Ownership actions (inbox_ownership.go ItemSessionOwnership)
   --------------------------------------------------------------------------- *)

EvalOwnership(c) ==
  /\ component = "ownership" /\ c \in OwnershipCases
  /\ OwnershipSet(c, OwnOpenSpec(c), OwnLookingSpec(c), \* ownership classification
                  OwnFailedSpec(c), OwnPendingSpec(c), OwnDetachedSpec(c)) \* pending handoff and detached
  /\ FramesExceptOwnership

(* ---------------------------------------------------------------------------
   Handoff actions (handoff.go HandoffView.Destination / status)
   --------------------------------------------------------------------------- *)

EvalHandoff(c) ==
  /\ component = "handoff" /\ c \in HandoffCases
  /\ HandoffSet(c, HandoffSendSpec(c), HandoffReasonSpec(c)) \* handoff destination gate
  /\ FramesExceptHandoff

(* ---------------------------------------------------------------------------
   Cursor actions (cursor.go HoldsLast / CanAliasLast)
   --------------------------------------------------------------------------- *)

EvalHolds(c) ==
  /\ component = "cursor" /\ c \in HoldsLastCases /\ ~curAdvanced
  /\ CursorSet("holds", c,
               HoldsLastLastSpec(c), HoldsLastAliasSpec(c),
               HoldsLastCursorSpec(c), "", "", 0, 1,
               FALSE, FALSE, FALSE, FALSE, HoldsSpec(c), FALSE) \* HoldsLast result
  /\ FramesExceptCursor

EvalCanAlias(c) ==
  /\ component = "cursor" /\ c \in AliasCases /\ ~curAdvanced
  /\ CursorSet("alias", c,
               AliasLastSpec(c), AliasAliasSpec(c), "",
               AliasLegacySpec(c), AliasThingLastSpec(c),
               AliasAtSpec(c), AliasUpdatedSpec(c),
               AliasScopedSpec(c), AliasMergedSpec(c),
               AliasDoneSpec(c), FALSE, FALSE, AliasCanSpec(c)) \* CanAliasLast result
  /\ FramesExceptCursor

ApplyCursorAlias ==
  /\ component = "cursor" /\ cursorKind = "alias"
  /\ canAlias /\ ~curAdvanced
  /\ CursorSet("apply", "applied",
               curThingLast, curLast, curCursor, curLegacy, curThingLast,
               curAtTick, curUpdatedTick, curScoped, curMerged, curDone, \* alias keeps timestamp order
               TRUE, FALSE, TRUE)
  /\ FramesExceptCursor

(* ---------------------------------------------------------------------------
   Book actions (inbox_rollback.go inboxWrite / inbox_book.go rollback)
   --------------------------------------------------------------------------- *)

BookBegin ==
  /\ component = "book" /\ bookPhase = "idle" /\ ~bookCreated
  /\ BookSet("begun", "prev", "prev", 0, 0,
             FALSE, FALSE, FALSE, FALSE)
  /\ FramesExceptBook

BookSettle ==
  /\ component = "book" /\ bookPhase = "begun" /\ ~bookCreated
  /\ BookSet("settled", "changed", "prev", 1, 1,
             FALSE, FALSE, FALSE, FALSE)
  /\ FramesExceptBook

BookSaveOK ==
  /\ component = "book" /\ bookPhase = "settled"
  /\ ~bookConcurrent /\ ~bookCreated
  /\ BookSet("saved", "changed", "changed", bookGen, bookWriteGen,
             FALSE, FALSE, FALSE, FALSE)
  /\ FramesExceptBook

BookSaveFail ==
  /\ component = "book" /\ bookPhase \in {"settled", "round_retaken"}
  /\ ~bookConcurrent /\ ~bookCreated \* restore requires holds
  /\ BookSet("restored", "prev", "prev", bookGen, bookWriteGen,
             FALSE, FALSE, TRUE, TRUE)
  /\ FramesExceptBook

BookConcurrentMove ==
  /\ component = "book" /\ bookPhase \in {"settled", "round_retaken"}
  /\ ~bookCreated /\ ~bookConcurrent
  /\ BookSet("settled", "concurrent", "prev", bookGen + 1, bookWriteGen,
             FALSE, TRUE, FALSE, FALSE)
  /\ FramesExceptBook

BookSaveFailConcurrent ==
  /\ component = "book" /\ bookPhase = "settled"
  /\ bookConcurrent /\ ~bookCreated
  /\ BookSet("concurrent", "concurrent", "prev", bookGen, bookWriteGen,
             FALSE, TRUE, FALSE, FALSE)
  /\ FramesExceptBook

BookConcurrentSaveOK ==
  /\ component = "book" /\ bookPhase = "concurrent" /\ bookConcurrent
  /\ BookSet("saved", "concurrent", "concurrent", bookGen, bookWriteGen,
             FALSE, TRUE, FALSE, FALSE)
  /\ FramesExceptBook

BookNewBegin ==
  /\ component = "book" /\ bookPhase = "idle"
  /\ BookSet("begun", "changed", "none", 1, 1,
             TRUE, FALSE, FALSE, FALSE)
  /\ FramesExceptBook

BookNewSaveFail ==
  /\ component = "book" /\ bookPhase = "begun" /\ bookCreated
  /\ BookSet("unpublished", "none", "none", bookGen, bookWriteGen, \* created item unpublish
             TRUE, FALSE, FALSE, TRUE)
  /\ FramesExceptBook

BookRoundRetake ==
  /\ component = "book" /\ bookPhase = "settled"
  /\ ~bookConcurrent /\ ~bookCreated
  /\ BookSet("round_retaken", "changed", "prev", bookGen, bookWriteGen,
             FALSE, FALSE, FALSE, FALSE)
  /\ FramesExceptBook

BookRestoreStale ==
  /\ component = "book" /\ ~Strict /\ bookPhase = "settled"
  /\ bookConcurrent /\ ~bookCreated
  /\ BookSet("restored", "prev", "prev", bookGen, bookWriteGen,
             FALSE, TRUE, FALSE, TRUE)
  /\ FramesExceptBook

(* ---------------------------------------------------------------------------
   Rows actions (rows.go PutRows rollback boundary)
   --------------------------------------------------------------------------- *)

PutRowsRollback(c) ==
  /\ component = "rows" /\ c \in RowsCases
  /\ RowsSet("result", c,
             RowsStoreSpec(c), RowsRollbackSpec(c), RowsNSpec(c),
             RowsFailAtSpec(c), RowsNewDBSpec(c), RowsRestoredSpec(c), \* rollback restores prior rows
             RowsFailedSpec(c), RowsDowngradedSpec(c), \* batch rejection is never downgraded
             RowsOutcomeSpec(c), RowsWroteAfterFailSpec(c))
  /\ FramesExceptRows

(* ---------------------------------------------------------------------------
   Review actions (review_writes.go PutReview compare-and-swap)
   --------------------------------------------------------------------------- *)

PutReview(c) ==
  /\ component = "review" /\ c \in ReviewCases
  /\ ReviewSet("result", c, ReviewBeforeSpec(c), ReviewStoreSpec(c), \* conflict replaces rollback snapshot
               ReviewFailedSpec(c), ReviewSupersededSpec(c),
               ReviewOutcomeSpec(c))
  /\ FramesExceptReview

(* Always-enabled stuttering step keeps every terminal state live so the
   deadlock gate only fires on a genuinely stuck transition. *)
Idle == UNCHANGED vars

Next ==
  \/ \E c \in GroupReadCases : EvalGroupRead(c)
  \/ \E c \in GroupRepliedCases : EvalGroupReplied(c)
  \/ \E c \in GroupFollowCases : EvalFollowClear(c)
  \/ \E c \in GroupSuggestCases : EvalSuggestionClear(c)
  \/ \E c \in GroupSelfReplyCases : EvalSelfReply(c)
  \/ GuardDoneAllow
  \/ \E c \in GuardDoneRefuseCases : GuardDoneRefuse(c)
  \/ GuardAlreadyDone
  \/ GuardUndoAllowWithID
  \/ GuardUndoAllowNoID
  \/ \E c \in GuardUndoRefuseCases : GuardUndoRefuse(c)
  \/ GuardAlreadyOpen
  \/ GuardNewMessage
  \/ GuardUserClose
  \/ \E c \in FilingMatchCases : EvalFilingMatch(c)
  \/ \E c \in FilingDoneByCases : EvalFilingDoneBy(c)
  \/ \E c \in FilingResultCases : EvalFilingResult(c)
  \/ \E c \in FilingLatestCases : EvalLatestDone(c)
  \/ \E c \in FilingDecodeCases : EvalDecode(c)
  \/ \E c \in SendFactCases : EvalSendFact(c)
  \/ \E c \in SendPollCases : EvalSendPoll(c)
  \/ \E c \in OwnershipCases : EvalOwnership(c)
  \/ \E c \in HandoffCases : EvalHandoff(c)
  \/ \E c \in HoldsLastCases : EvalHolds(c)
  \/ \E c \in AliasCases : EvalCanAlias(c)
  \/ ApplyCursorAlias
  \/ BookBegin
  \/ BookSettle
  \/ BookSaveOK
  \/ BookSaveFail
  \/ BookConcurrentMove
  \/ BookSaveFailConcurrent
  \/ BookConcurrentSaveOK
  \/ BookNewBegin
  \/ BookNewSaveFail
  \/ BookRoundRetake
  \/ BookRestoreStale
  \/ \E c \in RowsCases : PutRowsRollback(c)
  \/ \E c \in ReviewCases : PutReview(c)
  \/ Idle

NormalNext ==
  \/ EvalGroupRead("fyi_with_conv")
  \/ EvalGroupReplied("replaceable_reply_done")
  \/ EvalFollowClear("conclusion_fyi_clears")
  \/ EvalSuggestionClear("todo_cleared")
  \/ EvalSelfReply("replied_match")
  \/ GuardDoneAllow
  \/ GuardUndoAllowWithID
  \/ GuardNewMessage
  \/ GuardUserClose
  \/ EvalFilingMatch("all_filters_match")
  \/ EvalFilingDoneBy("action_done")
  \/ EvalFilingResult("done_changed_url_undo")
  \/ EvalLatestDone("latest_match")
  \/ EvalDecode("decode_done_items")
  \/ EvalSendFact("fact_advance_ok")
  \/ EvalSendPoll("poll_replaceable_advance")
  \/ EvalOwnership("open_agent_looking")
  \/ EvalHandoff("send_ok")
  \/ EvalHolds("alias_match")
  \/ EvalCanAlias("valid_same_time")
  \/ ApplyCursorAlias
  \/ BookBegin
  \/ BookSettle
  \/ BookSaveOK
  \/ BookNewBegin
  \/ BookNewSaveFail
  \/ PutRowsRollback("batch_ok")
  \/ PutRowsRollback("single_ok")
  \/ PutReview("save_ok")
  \/ Idle

(* ---------------------------------------------------------------------------
   Safety invariants
   --------------------------------------------------------------------------- *)

TypeOK ==
  /\ component \in Components
  /\ groupKind \in {"none", "read", "replied", "follow", "suggest", "selfreply"}
  /\ groupCase \in {"none"} \cup GroupReadCases \cup GroupRepliedCases \cup
        GroupFollowCases \cup GroupSuggestCases \cup GroupSelfReplyCases
  /\ readAction \in {"none", "record_only", "wake", "file"}
  /\ repliedClear \in BOOLEAN /\ repliedFollow \in BOOLEAN
  /\ repliedWaiting \in BOOLEAN /\ repliedKeep \in BOOLEAN
  /\ repliedDisarm \in BOOLEAN /\ followClear \in BOOLEAN
  /\ suggestClear \in BOOLEAN /\ selfReply \in BOOLEAN
  /\ guardKind \in {"none", "done", "undo", "newmsg"}
  /\ guardCase \in {"none", "done_allow", "already_done",
        "undo_allow_with_id", "undo_allow_no_id", "already_open",
        "user_close", "new_message"} \cup GuardDoneRefuseCases \cup
        GuardUndoRefuseCases
  /\ guardResult \in {"none", "allow", "already_done", "already_open"} \cup
        GuardDoneRefuseCases \cup GuardUndoRefuseCases
  /\ guardOpen \in BOOLEAN /\ guardPrevOpen \in BOOLEAN
  /\ guardDoneBy \in {"none", "user", "dismissed", "manager"}
  /\ guardPrevDoneBy \in {"none", "user", "dismissed", "manager"}
  /\ guardReconcileID \in {"none", "r1", "r2"}
  /\ guardPrevReconcileID \in {"none", "r1", "r2"}
  /\ guardVersion \in 1..2 /\ guardPrevVersion \in 1..2
  /\ filingKind \in {"none", "match", "doneby", "result", "latest", "decode"}
  /\ filingCase \in {"none"} \cup FilingMatchCases \cup FilingDoneByCases \cup
        FilingResultCases \cup FilingLatestCases \cup FilingDecodeCases
  /\ filingMatch \in BOOLEAN
  /\ filingDoneBy \in {"none", "user", "dismissed", "todo", "task"}
  /\ filingResultAction \in {"none", "done", "undo"}
  /\ filingChanged \in BOOLEAN /\ filingHasUndo \in BOOLEAN
  /\ filingDone \in BOOLEAN
  /\ filingEvidence \in {"none", "url", "ref"}
  /\ filingLatestMatches \in BOOLEAN /\ filingDecodeOK \in BOOLEAN
  /\ sendKind \in {"none", "fact", "poll"}
  /\ sendCase \in {"none"} \cup SendFactCases \cup SendPollCases
  /\ sendClear \in BOOLEAN /\ sendAdvance \in BOOLEAN
  /\ sendFollow \in BOOLEAN /\ sendKeep \in BOOLEAN
  /\ sendDisarm \in BOOLEAN /\ sendAnnotate \in BOOLEAN
  /\ ownCase \in OwnershipCases
  /\ ownOpen \in BOOLEAN /\ ownLooking \in BOOLEAN
  /\ ownFailed \in BOOLEAN /\ ownPending \in BOOLEAN
  /\ ownDetached \in BOOLEAN
  /\ handoffCase \in {"none"} \cup HandoffCases
  /\ handoffSend \in BOOLEAN
  /\ handoffReason \in {"none", "missing", "archived", "stopped", "read_only"}
  /\ cursorKind \in {"none", "holds", "alias", "apply"}
  /\ cursorCase \in {"none"} \cup HoldsLastCases \cup AliasCases \cup {"applied"}
  /\ curLast \in {"", "legacy", "built-in", "new", "other"}
  /\ curAlias \in {"", "legacy", "built-in", "new", "other"}
  /\ curCursor \in {"", "legacy", "built-in", "new", "other"}
  /\ curLegacy \in {"", "legacy", "built-in", "new", "other"}
  /\ curThingLast \in {"", "legacy", "built-in", "new", "other"}
  /\ curAtTick \in 0..2 /\ curUpdatedTick \in 1..2
  /\ curScoped \in BOOLEAN /\ curMerged \in BOOLEAN
  /\ curDone \in BOOLEAN /\ curAdvanced \in BOOLEAN
  /\ holdsLast \in BOOLEAN /\ canAlias \in BOOLEAN
  /\ bookPhase \in {"idle", "begun", "settled", "saved", "restored",
        "unpublished", "concurrent", "round_retaken"}
  /\ bookMem \in {"none", "prev", "changed", "concurrent"}
  /\ bookDB \in {"none", "prev", "changed", "concurrent"}
  /\ bookGen \in 0..2 /\ bookWriteGen \in 0..2
  /\ bookCreated \in BOOLEAN /\ bookConcurrent \in BOOLEAN
  /\ bookHeld \in BOOLEAN /\ bookUndone \in BOOLEAN
  /\ rowsKind \in {"none", "result"}
  /\ rowsCase \in {"none"} \cup RowsCases
  /\ rowsStore \in {"none", "batch", "single", "post"}
  /\ rowsRollback \in BOOLEAN
  /\ rowsN \in 0..3 /\ rowsFailAt \in 0..3
  /\ rowsNewInDB \in 0..3 /\ rowsRestored \in 0..3
  /\ rowsFailed \in 0..3 /\ rowsDowngraded \in BOOLEAN
  /\ rowsOutcome \in {"none", "ok", "failed"}
  /\ rowsWroteAfterFail \in BOOLEAN
  /\ reviewKind \in {"none", "result"}
  /\ reviewCase \in {"none"} \cup ReviewCases
  /\ reviewBefore \in {"b0", "b1"} /\ reviewStore \in {"b0", "b1"}
  /\ reviewFailed \in BOOLEAN /\ reviewSuperseded \in BOOLEAN
  /\ reviewOutcome \in {"none", "saved", "failed"}

GroupSafe ==
  (component /= "group") \/
  /\ (groupKind = "none" => (
       /\ groupCase = "none" /\ readAction = "none"
       /\ ~repliedClear /\ ~repliedFollow /\ ~repliedWaiting
       /\ ~repliedKeep /\ ~repliedDisarm /\ ~followClear
       /\ ~suggestClear /\ ~selfReply))
  /\ (groupKind = "read" => (
       /\ groupCase \in GroupReadCases
       /\ (groupCase \in GroupFileCases => readAction = "file")
       /\ (groupCase \in GroupWakeCases => readAction = "wake")
       /\ (groupCase \in GroupReadCases /\ groupCase \notin GroupFileCases /\
           groupCase \notin GroupWakeCases =>
             readAction = "record_only")
       /\ ~repliedClear /\ ~repliedFollow /\ ~repliedWaiting
       /\ ~repliedKeep /\ ~repliedDisarm /\ ~followClear
       /\ ~suggestClear /\ ~selfReply))
  /\ (groupKind = "replied" => (
       /\ groupCase \in GroupRepliedCases
       /\ repliedClear = (groupCase \in GroupRepliedClearCases)
       /\ repliedFollow = (groupCase \in GroupRepliedClearCases)
       /\ repliedWaiting = (groupCase \in GroupRepliedWaitingCases)
       /\ repliedKeep = (groupCase \in GroupRepliedKeepCases)
       /\ repliedDisarm = (groupCase \in GroupRepliedDisarmCases)
       /\ readAction = "none" /\ ~followClear
       /\ ~suggestClear /\ ~selfReply))
  /\ (groupKind = "follow" => (
       /\ groupCase \in GroupFollowCases
       /\ followClear = (groupCase \in GroupFollowClearCases)
       /\ readAction = "none" /\ ~repliedClear /\ ~repliedFollow
       /\ ~repliedWaiting /\ ~repliedKeep /\ ~repliedDisarm
       /\ ~suggestClear /\ ~selfReply))
  /\ (groupKind = "suggest" => (
       /\ groupCase \in GroupSuggestCases
       /\ suggestClear = (groupCase \in GroupSuggestClearCases)
       /\ readAction = "none" /\ ~repliedClear /\ ~repliedFollow
       /\ ~repliedWaiting /\ ~repliedKeep /\ ~repliedDisarm
       /\ ~followClear /\ ~selfReply))
  /\ (groupKind = "selfreply" => (
       /\ groupCase \in GroupSelfReplyCases
       /\ selfReply = (groupCase \in GroupSelfReplyTrueCases)
       /\ readAction = "none" /\ ~repliedClear /\ ~repliedFollow
       /\ ~repliedWaiting /\ ~repliedKeep /\ ~repliedDisarm
       /\ ~followClear /\ ~suggestClear))

GuardResultSafe ==
  (component /= "guard") \/
  /\ (guardKind = "none" =>
        (guardCase = "none" /\ guardResult = "none"))
  /\ (guardKind = "done" => (
       /\ guardCase \in {"done_allow", "user_close", "already_done"} \cup
            GuardDoneRefuseCases
       /\ (guardCase \in {"done_allow", "user_close"} => guardResult = "allow")
       /\ (guardCase = "already_done" => guardResult = "already_done")
       /\ (guardCase \in GuardDoneRefuseCases => guardResult = guardCase)))
  /\ (guardKind = "undo" => (
       /\ guardCase \in {"undo_allow_with_id", "undo_allow_no_id",
             "already_open"} \cup GuardUndoRefuseCases
       /\ (guardCase \in {"undo_allow_with_id", "undo_allow_no_id"} =>
             guardResult = "allow")
       /\ (guardCase = "already_open" => guardResult = "already_open")
       /\ (guardCase \in GuardUndoRefuseCases => guardResult = guardCase)))
  /\ (guardKind = "newmsg" =>
        (guardCase = "new_message" /\ guardResult = "none"))

GuardStateSafe ==
  (component /= "guard") \/
  /\ (guardKind = "none" => (
       /\ guardOpen /\ guardDoneBy = "none"
       /\ guardReconcileID = "none" /\ guardVersion = 1
       /\ guardPrevOpen /\ guardPrevDoneBy = "none"
       /\ guardPrevReconcileID = "none" /\ guardPrevVersion = 1))
  /\ (guardKind /= "none" => (
       /\ (guardOpen => (guardDoneBy = "none" /\ guardReconcileID = "none"))
       /\ (~guardOpen => guardDoneBy \in {"manager", "user", "dismissed"})
       /\ ((~guardOpen /\ guardDoneBy = "manager") => guardReconcileID = "r1")
       /\ ((~guardOpen /\ guardDoneBy \in {"user", "dismissed"}) =>
             guardReconcileID = "none")
       /\ guardVersion \in 1..2 /\ guardPrevVersion \in 1..2
       /\ ((guardKind = "done" /\ guardResult = "allow" /\
            guardCase = "done_allow") =>
             (guardPrevOpen /\ ~guardOpen /\ guardDoneBy = "manager" /\
              guardReconcileID = "r1"))
       /\ ((guardKind = "done" /\ guardResult = "allow" /\
            guardCase = "user_close") =>
             (guardPrevOpen /\ ~guardOpen /\ guardDoneBy = "user" /\
              guardReconcileID = "none"))
       /\ ((guardKind = "done" /\
           guardCase \in GuardDoneRefuseCases \cup {"already_done"}) => (
             /\ guardOpen = guardPrevOpen /\ guardDoneBy = guardPrevDoneBy
             /\ guardReconcileID = guardPrevReconcileID
             /\ guardVersion = guardPrevVersion
             /\ (guardCase = "already_done" => ~guardPrevOpen)))
       /\ ((guardKind = "undo" /\ guardResult = "allow" /\
           guardCase = "undo_allow_with_id") => (
             /\ ~guardPrevOpen /\ guardOpen /\ guardDoneBy = "none"
             /\ guardReconcileID = "none"
             /\ guardPrevDoneBy = "manager" /\ guardPrevReconcileID = "r1"))
       /\ ((guardKind = "undo" /\ guardResult = "allow" /\
           guardCase = "undo_allow_no_id") => (
             /\ ~guardPrevOpen /\ guardOpen /\ guardDoneBy = "none"
             /\ guardReconcileID = "none"))
       /\ ((guardKind = "undo" /\
           guardCase \in GuardUndoRefuseCases \cup {"already_open"}) => (
             /\ guardOpen = guardPrevOpen /\ guardDoneBy = guardPrevDoneBy
             /\ guardReconcileID = guardPrevReconcileID
             /\ guardVersion = guardPrevVersion
             /\ (guardCase = "already_open" => guardPrevOpen)))
       /\ (guardKind = "newmsg" => (
             /\ guardPrevVersion = 1 /\ guardVersion = 2
             /\ guardOpen = guardPrevOpen
             /\ guardDoneBy = guardPrevDoneBy
             /\ guardReconcileID = guardPrevReconcileID))))

FilingSafe ==
  (component /= "filing") \/
  /\ (filingKind = "none" => (
       /\ filingCase = "none" /\ ~filingMatch /\ filingDoneBy = "none"
       /\ filingResultAction = "none" /\ ~filingChanged
       /\ ~filingHasUndo /\ ~filingDone /\ filingEvidence = "none"
       /\ ~filingLatestMatches /\ ~filingDecodeOK))
  /\ (filingKind = "match" => (
       /\ filingCase \in FilingMatchCases
       /\ filingMatch = (filingCase \in FilingMatchTrueCases)
       /\ filingDoneBy = "none" /\ filingResultAction = "none"
       /\ ~filingChanged /\ ~filingHasUndo /\ ~filingDone
       /\ filingEvidence = "none" /\ ~filingLatestMatches
       /\ ~filingDecodeOK))
  /\ (filingKind = "doneby" => (
       /\ filingCase \in FilingDoneByCases
       /\ (filingCase = "action_dismiss" => filingDoneBy = "dismissed")
       /\ (filingCase = "action_todo" => filingDoneBy = "todo")
       /\ (filingCase = "action_task" => filingDoneBy = "task")
       /\ (filingCase \in {"action_done", "action_reopen", "action_other"} =>
             filingDoneBy = "user")
       /\ ~filingMatch /\ filingResultAction = "none"
       /\ ~filingChanged /\ ~filingHasUndo /\ ~filingDone
       /\ filingEvidence = "none" /\ ~filingLatestMatches
       /\ ~filingDecodeOK))
  /\ (filingKind = "result" => (
       /\ filingCase \in FilingResultCases
       /\ (filingCase = "done_changed_url_undo" => (
             filingResultAction = "done" /\ filingChanged /\
             filingHasUndo /\ filingDone /\ filingEvidence = "url"))
       /\ (filingCase = "done_changed_ref_no_undo" => (
             filingResultAction = "done" /\ filingChanged /\
             ~filingHasUndo /\ filingDone /\ filingEvidence = "ref"))
       /\ (filingCase = "done_unchanged" => (
             filingResultAction = "done" /\ ~filingChanged /\
             ~filingHasUndo /\ filingDone /\ filingEvidence = "none"))
       /\ (filingCase = "undo_changed" => (
             filingResultAction = "undo" /\ filingChanged /\
             ~filingHasUndo /\ ~filingDone /\ filingEvidence = "none"))
       /\ (filingCase = "undo_unchanged" => (
             filingResultAction = "undo" /\ ~filingChanged /\
             ~filingHasUndo /\ ~filingDone /\ filingEvidence = "none"))
       /\ ~filingMatch /\ filingDoneBy = "none"
       /\ ~filingLatestMatches /\ ~filingDecodeOK))
  /\ (filingKind = "latest" => (
       /\ filingCase \in FilingLatestCases
       /\ filingLatestMatches = (filingCase = "latest_match")
       /\ ~filingMatch /\ filingDoneBy = "none"
       /\ filingResultAction = "none" /\ ~filingChanged
       /\ ~filingHasUndo /\ ~filingDone /\ filingEvidence = "none"
       /\ ~filingDecodeOK))
  /\ (filingKind = "decode" => (
       /\ filingCase \in FilingDecodeCases
       /\ filingDecodeOK = (filingCase \in FilingDecodeTrueCases)
       /\ ~filingMatch /\ filingDoneBy = "none"
       /\ filingResultAction = "none" /\ ~filingChanged
       /\ ~filingHasUndo /\ ~filingDone /\ filingEvidence = "none"
       /\ ~filingLatestMatches))

SendSettleSafe ==
  (component /= "send") \/
  /\ (sendKind = "none" => (
       /\ sendCase = "none" /\ ~sendClear /\ ~sendAdvance
       /\ ~sendFollow /\ ~sendKeep /\ ~sendDisarm /\ ~sendAnnotate))
  /\ (sendKind = "fact" => (
       /\ sendCase \in SendFactCases
       /\ sendClear = (sendCase \in SendClearCases)
       /\ sendAdvance = (sendCase \in SendAdvanceCases)
       /\ sendFollow = (sendCase \in SendFollowCases)
       /\ sendKeep = (sendCase \in SendKeepCases)
       /\ sendDisarm = (sendCase \in SendDisarmCases)
       /\ sendAnnotate = (sendCase \in SendAnnotateCases)
       /\ sendFollow = sendAdvance
       /\ (sendAdvance => sendClear)
       /\ (sendClear => sendAnnotate)
       /\ ~sendDisarm))
  /\ (sendKind = "poll" => (
       /\ sendCase \in SendPollCases
       /\ sendClear = (sendCase \in SendClearCases)
       /\ sendAdvance = (sendCase \in SendAdvanceCases)
       /\ sendFollow = (sendCase \in SendFollowCases)
       /\ sendKeep = (sendCase \in SendKeepCases)
       /\ sendDisarm = (sendCase \in SendDisarmCases)
       /\ sendAnnotate = (sendCase \in SendAnnotateCases)
       /\ (sendAdvance => sendClear)
       /\ (sendFollow => sendClear)
       /\ (sendClear => sendAnnotate)
       /\ (sendDisarm => ~sendClear)))

OwnershipSafe ==
  (component /= "ownership") \/
  /\ ownCase \in OwnershipCases
  /\ ownOpen = (ownCase \in OwnOpenCases)
  /\ ownLooking = (ownCase \in OwnLookingCases)
  /\ ownFailed = (ownCase \in OwnFailedCases)
  /\ ownPending = (ownCase \in OwnPendingCases)
  /\ ownDetached = (ownCase \in OwnDetachedCases)
  /\ ((ownLooking \/ ownFailed) => ownOpen)
  /\ (ownOpen => (~ownPending /\ ~ownDetached))
  /\ (ownPending => ~ownDetached)

HandoffSafe ==
  (component /= "handoff") \/
  /\ handoffCase \in {"none"} \cup HandoffCases
  /\ (handoffCase = "none" => (~handoffSend /\ handoffReason = "none"))
  /\ (handoffCase /= "none" => (
       /\ handoffSend = (handoffCase \in HandoffSendCases)
       /\ (handoffCase = "archived" =>
             (handoffReason = "archived" /\ ~handoffSend))
       /\ (handoffCase = "stopped" =>
             (handoffReason = "stopped" /\ ~handoffSend))
       /\ (handoffCase = "read_only" =>
             (handoffReason = "read_only" /\ ~handoffSend))
       /\ (handoffCase \in {"guest", "not_assistant", "unreadable",
             "meeting_room", "excluded_origin_aside",
             "offline_pane_present", "offline_wake_denied",
             "archive_unknown", "node_offline", "node_unreachable",
             "decorated_missing"} =>
             (handoffReason = "missing" /\ ~handoffSend))
       /\ (handoffCase \in HandoffSendCases =>
             (handoffSend /\ handoffReason = "none"))))

CursorHoldsSafe ==
  (component /= "cursor") \/
  /\ (cursorKind = "none" =>
        (~holdsLast /\ ~canAlias /\ ~curAdvanced))
  /\ (cursorKind = "holds" => (
       /\ cursorCase \in HoldsLastCases
       /\ holdsLast = ((curLast = curCursor) \/
            (curCursor /= "" /\ curAlias = curCursor))
       /\ ~canAlias /\ ~curAdvanced))

CursorAliasSafe ==
  (component /= "cursor") \/
  /\ (cursorKind = "alias" => (
       /\ cursorCase \in AliasCases
       /\ canAlias = (
            ~curScoped /\ ~curMerged /\ ~curDone /\
            curLegacy /= "" /\ curLast = curLegacy /\
            curThingLast /= "" /\
            ~((curLast = curThingLast) \/
              (curThingLast /= "" /\ curAlias = curThingLast)) /\
            curAtTick > 0 /\ curAtTick <= curUpdatedTick)
       /\ ~holdsLast /\ ~curAdvanced))
  /\ (cursorKind = "apply" => (
       /\ cursorCase = "applied" /\ curAdvanced
       /\ holdsLast = FALSE /\ canAlias = TRUE
       /\ curLast = curThingLast /\ curAlias = "legacy"
       /\ curThingLast /= "" /\ curThingLast /= "legacy"
       /\ ~curScoped /\ ~curMerged /\ ~curDone
       /\ curAtTick > 0 /\ curAtTick <= curUpdatedTick))

BookSafe ==
  (component /= "book") \/
  /\ bookGen >= bookWriteGen
  /\ (bookPhase = "idle" => (
       /\ bookMem = "prev" /\ bookDB = "prev"
       /\ bookGen = 0 /\ bookWriteGen = 0
       /\ ~bookCreated /\ ~bookConcurrent /\ ~bookHeld /\ ~bookUndone))
  /\ (bookPhase = "begun" => (
       /\ bookMem \in {"prev", "changed"}
       /\ bookDB \in {"prev", "none"}
       /\ ~bookConcurrent /\ ~bookUndone
       /\ (bookCreated = FALSE => bookMem = "prev")
       /\ (bookCreated = TRUE => (bookMem = "changed" /\ bookDB = "none" /\
            bookGen = 1 /\ bookWriteGen = 1))))
  /\ (bookPhase = "settled" => (
       /\ bookDB = "prev" /\ ~bookUndone /\ ~bookCreated
       /\ (bookConcurrent = FALSE => (
             bookMem = "changed" /\ bookWriteGen = bookGen /\
             ~bookHeld))
       /\ (bookConcurrent = TRUE => (
             bookMem = "concurrent" /\ bookGen = bookWriteGen + 1 /\
             ~bookHeld))))
  /\ (bookPhase = "round_retaken" => (
       /\ bookMem = "changed" /\ bookDB = "prev"
       /\ bookWriteGen = bookGen /\ ~bookConcurrent
       /\ ~bookCreated /\ ~bookUndone /\ ~bookHeld))
  /\ (bookPhase = "restored" => (
       /\ bookMem = "prev" /\ bookDB = "prev"
       /\ bookUndone /\ bookHeld /\ ~bookConcurrent /\ ~bookCreated
       /\ bookWriteGen = bookGen))
  /\ (bookPhase = "unpublished" => (
       /\ bookMem = "none" /\ bookDB = "none"
       /\ bookUndone /\ bookCreated /\ ~bookConcurrent
       /\ bookWriteGen = bookGen))
  /\ (bookPhase = "concurrent" => (
       /\ bookMem = "concurrent" /\ bookDB = "prev"
       /\ bookConcurrent /\ ~bookUndone /\ ~bookCreated))
  /\ (bookPhase = "saved" => (
       /\ bookDB = bookMem /\ bookDB \in {"changed", "concurrent"}
       /\ ~bookUndone /\ ~bookCreated))
  /\ (bookUndone => ~bookConcurrent)

RowsSafe ==
  (component /= "rows") \/
  /\ (rowsKind = "none" => (
       /\ rowsCase = "none" /\ rowsStore = "none"
       /\ ~rowsRollback /\ rowsN = 0 /\ rowsFailAt = 0
       /\ rowsNewInDB = 0 /\ rowsRestored = 0 /\ rowsFailed = 0
       /\ ~rowsDowngraded /\ rowsOutcome = "none"
       /\ ~rowsWroteAfterFail))
  /\ (rowsKind = "result" => (
       /\ rowsCase \in RowsCases
       /\ rowsOutcome \in {"ok", "failed"}
       /\ rowsNewInDB = rowsN - rowsFailed
       /\ ~rowsDowngraded /\ ~rowsWroteAfterFail
       /\ rowsRestored <= rowsFailAt
       /\ (rowsOutcome = "ok" => (
             rowsFailed = 0 /\ rowsNewInDB = rowsN /\
             rowsRestored = 0))
       /\ (rowsRollback /\ rowsOutcome = "failed" => (
             rowsNewInDB = 0 /\ rowsFailed = rowsN /\
             (rowsStore = "single" => rowsRestored = rowsFailAt) /\
             (rowsStore /= "single" => rowsRestored = 0)))
       /\ (rowsStore = "batch" /\ rowsOutcome = "failed" =>
             rowsNewInDB = 0)
       /\ (rowsStore = "post" /\ rowsOutcome = "failed" =>
             rowsNewInDB = 0)))

ReviewSafe ==
  (component /= "review") \/
  /\ (reviewKind = "none" => (
       /\ reviewCase = "none" /\ reviewBefore = "b0"
       /\ reviewStore = "b0" /\ ~reviewFailed
       /\ ~reviewSuperseded /\ reviewOutcome = "none"))
  /\ (reviewKind = "result" => (
       /\ reviewCase \in ReviewCases
       /\ (reviewCase = "save_ok" => (
             reviewOutcome = "saved" /\ ~reviewFailed /\
             ~reviewSuperseded /\ reviewBefore = "b0" /\
             reviewStore = "b0"))
       /\ (reviewCase = "conflict" => (
             reviewOutcome = "failed" /\ reviewFailed /\
             reviewSuperseded /\ reviewBefore = "b1" /\
             reviewStore = "b1"))
       /\ (reviewCase = "db_error" => (
             reviewOutcome = "failed" /\ reviewFailed /\
             ~reviewSuperseded /\ reviewBefore = "b0" /\
             reviewStore = "b1"))))

AllSafe ==
  /\ TypeOK
  /\ GroupSafe
  /\ GuardResultSafe
  /\ GuardStateSafe
  /\ FilingSafe
  /\ SendSettleSafe
  /\ OwnershipSafe
  /\ HandoffSafe
  /\ CursorHoldsSafe
  /\ CursorAliasSafe
  /\ BookSafe
  /\ RowsSafe
  /\ ReviewSafe

(* ---------------------------------------------------------------------------
   BFS-minimal reachability probes (negated targets)
   --------------------------------------------------------------------------- *)

(* PROBES_BEGIN *)
ProbeGroupReadOwn == ~(
  /\ component = "group"
  /\ groupKind = "read"
  /\ groupCase = "own_action"
  /\ readAction = "record_only")

ProbeGroupReadFileFYI == ~(
  /\ component = "group"
  /\ groupKind = "read"
  /\ groupCase = "fyi_with_conv"
  /\ readAction = "file")

ProbeGroupReadWakeAction == ~(
  /\ component = "group"
  /\ groupKind = "read"
  /\ groupCase = "action_with_conv_twin"
  /\ readAction = "wake")

ProbeGroupRepliedReplaceable == ~(
  /\ component = "group"
  /\ groupKind = "replied"
  /\ groupCase = "replaceable_reply_done"
  /\ repliedClear = TRUE
  /\ repliedFollow = TRUE
  /\ repliedWaiting = TRUE
  /\ repliedKeep = FALSE
  /\ repliedDisarm = FALSE)

ProbeGroupRepliedNonReplaceableAgent == ~(
  /\ component = "group"
  /\ groupKind = "replied"
  /\ groupCase = "non_replaceable_agent"
  /\ repliedClear = FALSE
  /\ repliedFollow = FALSE
  /\ repliedWaiting = FALSE
  /\ repliedKeep = TRUE
  /\ repliedDisarm = TRUE)

ProbeGroupFollowClears == ~(
  /\ component = "group"
  /\ groupKind = "follow"
  /\ groupCase = "conclusion_done_clears"
  /\ followClear = TRUE)

ProbeGroupSuggestionHandbackKept == ~(
  /\ component = "group"
  /\ groupKind = "suggest"
  /\ groupCase = "conclusion_handback_kept"
  /\ suggestClear = FALSE)

ProbeGroupSelfReplyChain == ~(
  /\ component = "group"
  /\ groupKind = "selfreply"
  /\ groupCase = "chain_match"
  /\ selfReply = TRUE)

ProbeGuardDoneAllowed == ~(
  /\ component = "guard"
  /\ guardKind = "done"
  /\ guardCase = "done_allow"
  /\ guardResult = "allow"
  /\ guardOpen = FALSE
  /\ guardDoneBy = "manager"
  /\ guardReconcileID = "r1")

ProbeGuardAlreadyDone == ~(
  /\ component = "guard"
  /\ guardKind = "done"
  /\ guardCase = "already_done"
  /\ guardResult = "already_done"
  /\ guardOpen = FALSE
  /\ guardDoneBy = "manager"
  /\ guardReconcileID = "r1")

ProbeGuardUndoReopened == ~(
  /\ component = "guard"
  /\ guardKind = "undo"
  /\ guardCase = "undo_allow_with_id"
  /\ guardResult = "allow"
  /\ guardOpen = TRUE
  /\ guardDoneBy = "none"
  /\ guardReconcileID = "none"
  /\ guardPrevDoneBy = "manager"
  /\ guardPrevReconcileID = "r1")

ProbeGuardUserClosed == ~(
  /\ component = "guard"
  /\ guardKind = "done"
  /\ guardCase = "user_close"
  /\ guardResult = "allow"
  /\ guardOpen = FALSE
  /\ guardDoneBy = "user"
  /\ guardReconcileID = "none")

ProbeGuardNewMessageBumped == ~(
  /\ component = "guard"
  /\ guardKind = "newmsg"
  /\ guardCase = "new_message"
  /\ guardResult = "none"
  /\ guardVersion = 2
  /\ guardPrevVersion = 1)

ProbeGuardUndoMismatchRefused == ~(
  /\ component = "guard"
  /\ guardKind = "undo"
  /\ guardCase = "reconcile_mismatch"
  /\ guardResult = "reconcile_mismatch")

ProbeFilingMatchOpen == ~(
  /\ component = "filing"
  /\ filingKind = "match"
  /\ filingCase = "all_filters_match"
  /\ filingMatch = TRUE)

ProbeFilingMatchClosedNo == ~(
  /\ component = "filing"
  /\ filingKind = "match"
  /\ filingCase = "closed_all_filters"
  /\ filingMatch = FALSE)

ProbeFilingDoneByDismiss == ~(
  /\ component = "filing"
  /\ filingKind = "doneby"
  /\ filingCase = "action_dismiss"
  /\ filingDoneBy = "dismissed")

ProbeFilingDoneChangedUndo == ~(
  /\ component = "filing"
  /\ filingKind = "result"
  /\ filingCase = "done_changed_url_undo"
  /\ filingResultAction = "done"
  /\ filingChanged = TRUE
  /\ filingHasUndo = TRUE
  /\ filingDone = TRUE
  /\ filingEvidence = "url")

ProbeFilingUndoNoUndo == ~(
  /\ component = "filing"
  /\ filingKind = "result"
  /\ filingCase = "undo_changed"
  /\ filingResultAction = "undo"
  /\ filingChanged = TRUE
  /\ filingHasUndo = FALSE
  /\ filingDone = FALSE
  /\ filingEvidence = "none")

ProbeFilingLatestMismatch == ~(
  /\ component = "filing"
  /\ filingKind = "latest"
  /\ filingCase = "latest_mismatch"
  /\ filingLatestMatches = FALSE)

ProbeFilingDecodeRejectsReopenFilter == ~(
  /\ component = "filing"
  /\ filingKind = "decode"
  /\ filingCase = "decode_filter_reopen"
  /\ filingDecodeOK = FALSE)

ProbeSendFactAdvance == ~(
  /\ component = "send"
  /\ sendKind = "fact"
  /\ sendCase = "fact_advance_ok"
  /\ sendClear = TRUE
  /\ sendAdvance = TRUE
  /\ sendFollow = TRUE
  /\ sendKeep = FALSE
  /\ sendDisarm = FALSE
  /\ sendAnnotate = TRUE)

ProbeSendFactNewerInbound == ~(
  /\ component = "send"
  /\ sendKind = "fact"
  /\ sendCase = "fact_clear_newer_inbound"
  /\ sendClear = TRUE
  /\ sendAdvance = FALSE
  /\ sendFollow = FALSE
  /\ sendAnnotate = TRUE)

ProbeSendFactBotAnnotate == ~(
  /\ component = "send"
  /\ sendKind = "fact"
  /\ sendCase = "fact_annotate_bot_identity"
  /\ sendClear = FALSE
  /\ sendAdvance = FALSE
  /\ sendAnnotate = TRUE)

ProbeSendPollReplaceableAgent == ~(
  /\ component = "send"
  /\ sendKind = "poll"
  /\ sendCase = "poll_replaceable_agent"
  /\ sendClear = TRUE
  /\ sendAdvance = FALSE
  /\ sendFollow = TRUE
  /\ sendKeep = TRUE
  /\ sendDisarm = FALSE
  /\ sendAnnotate = TRUE)

ProbeSendPollNonReplaceableDisarm == ~(
  /\ component = "send"
  /\ sendKind = "poll"
  /\ sendCase = "poll_non_replaceable"
  /\ sendClear = FALSE
  /\ sendAdvance = FALSE
  /\ sendFollow = FALSE
  /\ sendKeep = TRUE
  /\ sendDisarm = TRUE
  /\ sendAnnotate = TRUE)

ProbeOwnershipOpenLooking == ~(
  /\ component = "ownership"
  /\ ownCase = "open_agent_looking"
  /\ ownOpen = TRUE
  /\ ownLooking = TRUE
  /\ ownFailed = FALSE
  /\ ownPending = FALSE
  /\ ownDetached = FALSE)

ProbeOwnershipPendingHandoff == ~(
  /\ component = "ownership"
  /\ ownCase = "open_pending_handoff"
  /\ ownOpen = FALSE
  /\ ownLooking = FALSE
  /\ ownFailed = FALSE
  /\ ownPending = TRUE
  /\ ownDetached = FALSE)

ProbeOwnershipResolvedDetached == ~(
  /\ component = "ownership"
  /\ ownCase = "resolved_handoff_detached"
  /\ ownOpen = FALSE
  /\ ownPending = FALSE
  /\ ownDetached = TRUE)

ProbeOwnershipClosedPendingDetached == ~(
  /\ component = "ownership"
  /\ ownCase = "closed_pending_handoff_detached"
  /\ ownOpen = FALSE
  /\ ownPending = FALSE
  /\ ownDetached = TRUE)

ProbeHandoffSendOK == ~(
  /\ component = "handoff"
  /\ handoffCase = "send_ok"
  /\ handoffSend = TRUE
  /\ handoffReason = "none")

ProbeHandoffArchived == ~(
  /\ component = "handoff"
  /\ handoffCase = "archived"
  /\ handoffSend = FALSE
  /\ handoffReason = "archived")

ProbeHandoffStopped == ~(
  /\ component = "handoff"
  /\ handoffCase = "stopped"
  /\ handoffSend = FALSE
  /\ handoffReason = "stopped")

ProbeHandoffReadOnly == ~(
  /\ component = "handoff"
  /\ handoffCase = "read_only"
  /\ handoffSend = FALSE
  /\ handoffReason = "read_only")

ProbeHandoffGuestMissing == ~(
  /\ component = "handoff"
  /\ handoffCase = "guest"
  /\ handoffSend = FALSE
  /\ handoffReason = "missing")

ProbeHandoffOfflineResumable == ~(
  /\ component = "handoff"
  /\ handoffCase = "offline_resumable_ok"
  /\ handoffSend = TRUE
  /\ handoffReason = "none")

ProbeCursorHoldsEqual == ~(
  /\ component = "cursor"
  /\ cursorKind = "holds"
  /\ cursorCase = "equal"
  /\ holdsLast = TRUE)

ProbeCursorHoldsAlias == ~(
  /\ component = "cursor"
  /\ cursorKind = "holds"
  /\ cursorCase = "alias_match"
  /\ holdsLast = TRUE)

ProbeCursorHoldsMismatch == ~(
  /\ component = "cursor"
  /\ cursorKind = "holds"
  /\ cursorCase = "mismatch"
  /\ holdsLast = FALSE)

ProbeCursorAliasAccepted == ~(
  /\ component = "cursor"
  /\ cursorKind = "alias"
  /\ cursorCase = "valid_same_time"
  /\ canAlias = TRUE)

ProbeCursorAliasRefusedScoped == ~(
  /\ component = "cursor"
  /\ cursorKind = "alias"
  /\ cursorCase = "scoped"
  /\ canAlias = FALSE)

ProbeCursorAliasApplied == ~(
  /\ component = "cursor"
  /\ cursorKind = "apply"
  /\ cursorCase = "applied"
  /\ curLast = "new"
  /\ curAlias = "legacy"
  /\ curThingLast = "new"
  /\ curAdvanced = TRUE
  /\ holdsLast = FALSE
  /\ canAlias = TRUE)

ProbeBookSaved == ~(
  /\ component = "book"
  /\ bookPhase = "saved"
  /\ bookMem = "changed"
  /\ bookDB = "changed"
  /\ bookGen = 1
  /\ bookWriteGen = 1)

ProbeBookRestored == ~(
  /\ component = "book"
  /\ bookPhase = "restored"
  /\ bookMem = "prev"
  /\ bookDB = "prev"
  /\ bookGen = 1
  /\ bookWriteGen = 1
  /\ bookHeld = TRUE
  /\ bookUndone = TRUE
  /\ bookConcurrent = FALSE)

ProbeBookUnpublished == ~(
  /\ component = "book"
  /\ bookPhase = "unpublished"
  /\ bookMem = "none"
  /\ bookDB = "none"
  /\ bookCreated = TRUE
  /\ bookUndone = TRUE
  /\ bookGen = 1
  /\ bookWriteGen = 1)

ProbeBookConcurrentWins == ~(
  /\ component = "book"
  /\ bookPhase = "concurrent"
  /\ bookMem = "concurrent"
  /\ bookDB = "prev"
  /\ bookConcurrent = TRUE
  /\ bookGen = 2
  /\ bookWriteGen = 1
  /\ bookUndone = FALSE)

ProbeBookRoundRetaken == ~(
  /\ component = "book"
  /\ bookPhase = "round_retaken"
  /\ bookMem = "changed"
  /\ bookDB = "prev"
  /\ bookGen = 1
  /\ bookWriteGen = 1
  /\ bookConcurrent = FALSE)

ProbeRowsBatchOK == ~(
  /\ component = "rows"
  /\ rowsKind = "result"
  /\ rowsCase = "batch_ok"
  /\ rowsStore = "batch"
  /\ rowsRollback = TRUE
  /\ rowsN = 2
  /\ rowsNewInDB = 2
  /\ rowsFailed = 0
  /\ rowsRestored = 0
  /\ rowsOutcome = "ok"
  /\ rowsDowngraded = FALSE)

ProbeRowsBatchFail == ~(
  /\ component = "rows"
  /\ rowsKind = "result"
  /\ rowsCase = "batch_fail"
  /\ rowsStore = "batch"
  /\ rowsRollback = TRUE
  /\ rowsN = 2
  /\ rowsNewInDB = 0
  /\ rowsFailed = 2
  /\ rowsRestored = 0
  /\ rowsOutcome = "failed"
  /\ rowsDowngraded = FALSE)

ProbeRowsSingleFailRestored == ~(
  /\ component = "rows"
  /\ rowsKind = "result"
  /\ rowsCase = "single_fail_at_2"
  /\ rowsStore = "single"
  /\ rowsRollback = TRUE
  /\ rowsN = 3
  /\ rowsFailAt = 2
  /\ rowsNewInDB = 0
  /\ rowsRestored = 2
  /\ rowsFailed = 3
  /\ rowsOutcome = "failed"
  /\ rowsWroteAfterFail = FALSE)

ProbeRowsPostFail == ~(
  /\ component = "rows"
  /\ rowsKind = "result"
  /\ rowsCase = "post_fail"
  /\ rowsStore = "post"
  /\ rowsRollback = TRUE
  /\ rowsN = 1
  /\ rowsNewInDB = 0
  /\ rowsFailed = 1
  /\ rowsRestored = 0
  /\ rowsOutcome = "failed")

ProbeReviewSaved == ~(
  /\ component = "review"
  /\ reviewKind = "result"
  /\ reviewCase = "save_ok"
  /\ reviewBefore = "b0"
  /\ reviewStore = "b0"
  /\ reviewFailed = FALSE
  /\ reviewSuperseded = FALSE
  /\ reviewOutcome = "saved")

ProbeReviewConflict == ~(
  /\ component = "review"
  /\ reviewKind = "result"
  /\ reviewCase = "conflict"
  /\ reviewBefore = "b1"
  /\ reviewStore = "b1"
  /\ reviewFailed = TRUE
  /\ reviewSuperseded = TRUE
  /\ reviewOutcome = "failed")

ProbeReviewError == ~(
  /\ component = "review"
  /\ reviewKind = "result"
  /\ reviewCase = "db_error"
  /\ reviewBefore = "b0"
  /\ reviewStore = "b1"
  /\ reviewFailed = TRUE
  /\ reviewSuperseded = FALSE
  /\ reviewOutcome = "failed")
(* PROBES_END *)

=============================================================================
