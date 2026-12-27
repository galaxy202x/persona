------------------------------ MODULE DispatchControlU1 ------------------------------
(* Bounded TLA+ model of the dispatchcontrol package boundaries in
   server/internal/assistant/dispatch/dispatchcontrol and its plancheck/waitcheck
   testkit gates:

     lease.go          Lease acquisition/exclusivity/fencing/release
     plan.go           PlanKind and PlanLocked saved-plan gates
     plancheck/        schema, dispatch PlanTypes, UsageSwitch, binding,
                       recovery and transfer gates
     control.go        Validate, Apply, Match and config parsing
     signal.go         ExecutionSnapshot signal/quality/stall locking
     initial.go        Role, Initial route projection, StartObserveGuard
     live_initial.go   InitialPermit and ResolveInitialRoute
     execute.go        Evaluate gates, HandoffTarget, NeedsRecover,
                       RecoveredHandoff and Reserve
     rework.go         KeepReworkRounds, LadderHistory, LadderKind and
     samples.go        Quality/QualityNext rework caps and escalation
     waits.go          WaitStore registration, CAS updates and open listing
     waitcheck/        ambiguous condition and default-example gates
     background_park.go BuildBackgroundPark deadline/target/reason rules
     background.go     AdmitBackground, BackgroundHit receive receipts,
                       BackgroundSweepHit and CompleteBackground gates
     turn.go           Turn stall sampling, ShadowProject and activeCommitment
     ownerwords.go     OwnerMessageText, LatestTextInputIsTurnStarter and
                       OwnerWordsAllowed
     settled.go        OwnsAgents, Eligible, Criteria, ActiveSince and
     class.go          ConversationClass and ObserveSettled flow
     evidence.go       Evidence/Match receipt attribution and start targets
     binding.go        RecordStart, RecordReplacement, RetryContext/RetrySent
     rules.go          ValidateRules policy bounds

   The model selects one of twelve disjoint components in Init so the
   reachable state space is the sum of the component machines rather than
   their product. Strict = TRUE models the current Go guards; Strict = FALSE
   is the ablation that lets a fenced lease clear its fence without an
   authoritative ownership read and must be caught by TLC.

   The state space is bounded: each component selects a closed case from a
   finite set, counters are small bounded integers, and the always enabled
   Idle action keeps every terminal state live. *)

EXTENDS Integers, TLC

CONSTANT Strict

VARIABLES
  component,          (* "lease" | "plan" | "control" | "signal" |
                         "initial" | "execute" | "rework" | "wait" |
                         "turn" | "settled" | "evidence" | "rules" *)
  (* lease: lease.go Lease *)
  leasePhase, leaseCase, leaseOwner, leaseVersion, leaseReqs, leasePending,
  leaseUsedKey1, leaseUsedKey2, leaseRunCalls, leaseProposal, leaseOutcome,
  (* plan: plan.go + plancheck schema/dispatch gates *)
  planKind, planCase, planKindResult, planLockedResult, planSchemaResult,
  planTypesResult, planUsageResult, planUsageFlag,
  (* control: control.go Validate/Apply/Match and config.go Parse/Prepare *)
  controlKind, controlCase, controlOutcome, controlCommitKey,
  controlMatchResult,
  (* signal: signal.go ExecutionSnapshot *)
  signalCase, signalOutcome, signalSignal, signalLocked, signalConfirmed,
  signalHasFailures, signalFailures,
  (* initial: initial.go + live_initial.go *)
  initialKind, initialCase, initialRoleResult, initialLocked,
  initialRouteCount, initialRouteFirst, initialRouteSecond,
  initialResolveOutcome, initialResolveRole, initialResolveRoute,
  initialResolveModel, initialResolveEffort, initialGuardResult,
  initialPermitAuthorized, initialPermitBudget, initialPermitLease,
  (* execute: execute.go Evaluate/HandoffTarget/NeedsRecover/Recovered/Reserve *)
  executeKind, executeCase, executeOutcome, executeTargetMachine,
  executeTargetSession, executeNeedsRecover, executeUnavailable,
  (* rework: rework.go + samples.go Quality caps and escalation *)
  reworkKind, reworkCase, reworkCount, reworkFoldVerdict, reworkFoldKind,
  reworkLadderAction, reworkLadderHandled, reworkQualityOutcome,
  reworkQualityCount, reworkQualityProposal, reworkQualityNext,
  reworkRetryDelivery,
  (* wait: waits.go WaitStore + waitcheck + background_park + background *)
  waitKind, waitCase, waitResult, waitPhase, waitOpen, waitStamp, waitRev,
  waitStored, waitListed, waitAdvanced, waitGateError, waitExample,
  waitDeadline, waitTarget, waitReason, waitEvidence, waitSkip,
  (* turn: turn.go Turn/ShadowProject and ownerwords.go *)
  turnKind, turnCase, turnShadowResult, turnOutcome, turnPattern,
  turnRoundsDistinct, turnEvidenceDistinct, turnRedacted, turnOwnerText,
  turnOwnerStarter, turnOwnerAllowed,
  (* settled: settled.go + class.go *)
  settledKind, settledCase, settledClass, settledOwn, settledEligible,
  settledCriteria, settledSinceFound, settledSinceKind,
  settledObserveOutcome,
  (* evidence: evidence.go + binding.go + plancheck binding/transfer gates *)
  evidencePhase, evidenceCase, evidenceOutcome, evidenceMatch,
  evidenceHasServed, evidenceHasRequest, evidenceTargetKind,
  evidenceRecordKey, evidenceRecordAction, evidenceBlocked,
  evidenceUnavailable,
  (* rules: rules.go ValidateRules *)
  rulesCase, rulesOutcome, rulesReason

vars == <<component,
          leasePhase, leaseCase, leaseOwner, leaseVersion, leaseReqs,
          leasePending, leaseUsedKey1, leaseUsedKey2, leaseRunCalls,
          leaseProposal, leaseOutcome,
          planKind, planCase, planKindResult, planLockedResult,
          planSchemaResult, planTypesResult, planUsageResult, planUsageFlag,
          controlKind, controlCase, controlOutcome, controlCommitKey,
          controlMatchResult,
          signalCase, signalOutcome, signalSignal, signalLocked,
          signalConfirmed, signalHasFailures, signalFailures,
          initialKind, initialCase, initialRoleResult, initialLocked,
          initialRouteCount, initialRouteFirst, initialRouteSecond,
          initialResolveOutcome, initialResolveRole, initialResolveRoute,
          initialResolveModel, initialResolveEffort, initialGuardResult,
          initialPermitAuthorized, initialPermitBudget, initialPermitLease,
          executeKind, executeCase, executeOutcome, executeTargetMachine,
          executeTargetSession, executeNeedsRecover, executeUnavailable,
          reworkKind, reworkCase, reworkCount, reworkFoldVerdict,
          reworkFoldKind, reworkLadderAction, reworkLadderHandled,
          reworkQualityOutcome, reworkQualityCount, reworkQualityProposal,
          reworkQualityNext, reworkRetryDelivery,
          waitKind, waitCase, waitResult, waitPhase, waitOpen, waitStamp,
          waitRev, waitStored, waitListed, waitAdvanced, waitGateError,
          waitExample, waitDeadline, waitTarget, waitReason, waitEvidence,
          waitSkip,
          turnKind, turnCase, turnShadowResult, turnOutcome, turnPattern,
          turnRoundsDistinct, turnEvidenceDistinct, turnRedacted,
          turnOwnerText, turnOwnerStarter, turnOwnerAllowed,
          settledKind, settledCase, settledClass, settledOwn,
          settledEligible, settledCriteria, settledSinceFound,
          settledSinceKind, settledObserveOutcome,
          evidencePhase, evidenceCase, evidenceOutcome, evidenceMatch,
          evidenceHasServed, evidenceHasRequest, evidenceTargetKind,
          evidenceRecordKey, evidenceRecordAction, evidenceBlocked,
          evidenceUnavailable,
          rulesCase, rulesOutcome, rulesReason>>

Components ==
  {"lease", "plan", "control", "signal", "initial", "execute",
   "rework", "wait", "turn", "settled", "evidence", "rules"}

(* ---------------------------------------------------------------------------
   Closed case vocabularies and pure specification helpers
   --------------------------------------------------------------------------- *)

(* --- lease (lease.go) ---------------------------------------------------- *)

LeaseRejectCases ==
  {"gate_mismatch", "zero_owner", "stale_version", "stale_requirements",
   "nil_run", "ctx_canceled"}
LeaseNextInvalidCases ==
  {"next_empty", "handoff_same_owner", "route_changed_owner"}
LeaseCases ==
  LeaseRejectCases \cup LeaseNextInvalidCases \cup
  {"route_ok", "handoff_ok", "run_error", "duplicate_key", "pending_fence",
   "advance_idle", "advance_after_commit", "advance_fenced",
   "stale_recover"}

LeaseNoExecCases == {"idle", "rejected", "fenced", "committed", "advanced"}

(* --- plan (plan.go, plancheck/schema.go, plancheck/dispatch.go PlanTypes) -- *)

PlanKindCases ==
  {"started_architecture", "started_complex_plan", "started_plan",
   "started_research", "started_development", "started_frontend",
   "started_review", "started_visual", "started_diagnose",
   "state_not_started", "plan_id_empty", "plan_id_mismatch",
   "negative_index", "task_id_empty", "saved_todo_mismatch",
   "saved_type_mismatch", "unknown_family", "saved_nil"}
PlanKindValidCases ==
  {"started_architecture", "started_complex_plan", "started_plan",
   "started_research", "started_development", "started_frontend",
   "started_review", "started_visual", "started_diagnose"}
PlanKindResult(c) ==
  CASE c = "started_architecture" -> "architecture"
    [] c = "started_complex_plan" -> "complex_plan"
    [] c = "started_plan" -> "plan"
    [] c = "started_research" -> "research"
    [] c = "started_development" -> "development"
    [] c = "started_frontend" -> "frontend"
    [] c = "started_review" -> "review"
    [] c = "started_visual" -> "visual"
    [] c = "started_diagnose" -> "diagnose"
    [] OTHER -> "unknown"

PlanLockedCases ==
  {"none_set", "model_set", "launcher_set", "effort_set", "channel_set",
   "runtime_set", "pool_set", "role_pipeline_set", "all_set"}
PlanLockedSpec(c) == c /= "none_set"

PlanSchemaCases ==
  {"schema_ok", "missing_task_type_property", "missing_field",
   "bad_enum", "bad_workspace_const"}
PlanSchemaSpec(c) ==
  CASE c = "schema_ok" -> "ok"
    [] c = "missing_task_type_property" -> "missing_task_type"
    [] OTHER -> c

PlanTypeCases ==
  {"roundtrip_research", "roundtrip_complex_plan", "roundtrip_missing",
   "roundtrip_bogus"}
PlanTypeSpec(c) ==
  CASE c = "roundtrip_research" -> "research"
    [] c = "roundtrip_complex_plan" -> "complex_plan"
    [] OTHER -> "unknown"

PlanUsageCases ==
  {"default_absent", "enable_true", "enable_empty_preserves_true",
   "enable_false", "reject_untargeted_true",
   "reject_untargeted_after_enabled", "reject_body"}
PlanUsageResultSpec(c) ==
  CASE c = "default_absent" -> "same"
    [] c = "enable_true" -> "enabled"
    [] c = "enable_empty_preserves_true" -> "same"
    [] c = "enable_false" -> "disabled"
    [] c = "reject_untargeted_true" -> "rejected_untargeted"
    [] c = "reject_untargeted_after_enabled" -> "rejected_untargeted"
    [] OTHER -> "rejected_body"
PlanUsageFlagSpec(c) ==
  CASE c = "enable_true" -> TRUE
    [] c = "enable_empty_preserves_true" -> TRUE
    [] c = "reject_untargeted_after_enabled" -> TRUE
    [] OTHER -> FALSE

(* --- control (control.go, config.go) ------------------------------------- *)

ControlValidateCases ==
  {"keep_no_route", "initial_route_ok", "stalled_rejected",
   "locked_rejected", "unknown_kind_rejected",
   "initial_route_not_allowed", "execution_missing_trigger",
   "external_wait_ok", "decision_ask_ok", "missing_failure_rejected",
   "quality_first_retry_ok", "quality_second_handoff_ok",
   "quality_second_handoff_not_next", "quality_third_rejected",
   "bad_json_rejected", "negative_failures_rejected",
   "key_mismatch_rejected", "reason_invalid_rejected",
   "missing_field_rejected"}
ControlValidateAcceptedCases ==
  {"keep_no_route", "initial_route_ok", "external_wait_ok",
   "decision_ask_ok", "quality_first_retry_ok", "quality_second_handoff_ok"}

ControlApplyCases ==
  {"off_skips_commit", "shadow_skips_commit", "keep_skips_commit",
   "route_committed", "route_gate_off_rejected", "wait_committed",
   "ask_committed", "wait_gate_off_rejected", "retry_committed",
   "handoff_committed", "handoff_no_escalation_rejected",
   "handoff_no_safepoint_rejected",
   "handoff_requirements_mismatch_rejected", "live_unauthorized_rejected",
   "live_no_budget_rejected", "live_no_lease_rejected",
   "live_commit_nil_rejected", "live_ctx_canceled_rejected",
   "live_mode_missing_rejected", "unknown_action_rejected"}
ControlApplySkippedCases ==
  {"off_skips_commit", "shadow_skips_commit", "keep_skips_commit"}
ControlApplyCommittedCases ==
  {"route_committed", "wait_committed", "ask_committed", "retry_committed",
   "handoff_committed"}
ControlApplyFailureKeyCases == {"retry_committed", "handoff_committed"}
ControlApplyActionKeyCases ==
  {"route_committed", "wait_committed", "ask_committed"}
ControlApplyOutcomeSpec(c) ==
  CASE c \in ControlApplySkippedCases -> "skipped_ok"
    [] c \in ControlApplyCommittedCases -> "committed"
    [] OTHER -> "rejected"
ControlApplyKeySpec(c) ==
  CASE c \in ControlApplyFailureKeyCases -> "failure_key"
    [] c \in ControlApplyActionKeyCases -> "action_key"
    [] OTHER -> "none"

ControlMatchCases ==
  {"match_exact", "match_want_no_effort", "match_request_empty",
   "match_request_mismatch", "match_want_model_empty",
   "match_got_model_empty", "match_model_diff", "match_got_effort_empty",
   "match_effort_diff"}
ControlMatchMatchedCases == {"match_exact", "match_want_no_effort"}
ControlMatchMismatchCases == {"match_model_diff", "match_effort_diff"}
ControlMatchUnknownCases ==
  {"match_request_empty", "match_request_mismatch",
   "match_want_model_empty", "match_got_model_empty",
   "match_got_effort_empty"}
ControlMatchResultSpec(c) ==
  CASE c \in ControlMatchMatchedCases -> "matched"
    [] c \in ControlMatchMismatchCases -> "mismatch"
    [] OTHER -> "unknown"

ControlParseCases ==
  {"mode_off", "mode_shadow_ok", "mode_live_projects_ok",
   "mode_live_no_projects_rejected", "bad_mode_rejected",
   "provider_wrong_rejected", "empty_project_rejected",
   "bad_role_key_rejected", "bad_role_value_rejected",
   "route_kind_empty_rejected", "route_too_many_rejected",
   "route_duplicate_rejected", "live_route_unmapped_role_rejected",
   "duplicate_json_key_rejected", "unknown_field_rejected",
   "wrong_case_key_rejected"}
ControlParseAcceptedCases ==
  {"mode_off", "mode_shadow_ok", "mode_live_projects_ok"}

ControlPrepareCases ==
  {"unchanged", "changed", "parse_error", "read_error", "canonical_same"}
ControlPrepareUnchangedCases == {"unchanged", "canonical_same"}
ControlPrepareOutcomeSpec(c) ==
  CASE c \in ControlPrepareUnchangedCases -> "unchanged"
    [] c = "changed" -> "changed"
    [] OTHER -> "rejected"

(* --- signal (signal.go ExecutionSnapshot) -------------------------------- *)

SignalRejectCases ==
  {"nil_review", "consumed", "missing_trigger", "missing_todo",
   "missing_attempt", "missing_revision", "missing_requirements",
   "quality_negative", "quality_missing_failure", "unknown_signal"}
SignalQualityCases ==
  {"quality_n1_retry", "quality_n2_handoff_escalate",
   "quality_n2_handoff_no_escalate", "quality_n1_handoff",
   "quality_n2_retry", "quality_n3", "quality_n0",
   "quality_count_missing", "quality_locked_input"}
SignalStalledCases == {"stalled_confirmed", "stalled_unconfirmed"}
SignalAcceptedCases ==
  SignalQualityCases \cup SignalStalledCases \cup
  {"progress", "none_signal", "external", "decision"}
SignalCases == SignalRejectCases \cup SignalAcceptedCases
SignalLockedCases ==
  {"quality_n2_handoff_no_escalate", "quality_n1_handoff",
   "quality_n2_retry", "quality_n3", "quality_n0",
   "quality_count_missing", "quality_locked_input",
   "stalled_confirmed", "stalled_unconfirmed", "progress", "none_signal"}
SignalUnlockedCases ==
  {"quality_n1_retry", "quality_n2_handoff_escalate", "external",
   "decision"}
SignalHasFailuresCases == SignalQualityCases \ {"quality_count_missing"}
SignalSignalSpec(c) ==
  CASE c \in SignalQualityCases -> "quality"
    [] c \in SignalStalledCases -> "stalled"
    [] c = "progress" -> "progress"
    [] c = "none_signal" -> "none"
    [] c = "external" -> "external"
    [] c = "decision" -> "decision"
    [] OTHER -> "none"
SignalFailuresSpec(c) ==
  CASE c = "quality_n1_retry" -> 1
    [] c \in {"quality_n2_handoff_escalate",
              "quality_n2_handoff_no_escalate", "quality_n2_retry"} -> 2
    [] c = "quality_n3" -> 3
    [] c = "quality_n1_handoff" -> 1
    [] c = "quality_locked_input" -> 1
    [] OTHER -> 0

(* --- initial (initial.go, live_initial.go) ------------------------------- *)

InitialRoleCases ==
  {"architecture", "complex_plan", "plan", "research", "development",
   "frontend", "review", "visual", "diagnose", "configured_match",
   "configured_mismatch", "missing_tier", "empty_candidate", "unknown_kind"}
InitialRoleSpec(c) ==
  CASE c = "architecture" -> "architecture"
    [] c = "complex_plan" -> "architecture"
    [] c = "plan" -> "core"
    [] c = "research" -> "core"
    [] c = "development" -> "dev"
    [] c = "frontend" -> "dev"
    [] c = "review" -> "review"
    [] c = "visual" -> "design"
    [] c = "diagnose" -> "diagnose"
    [] c = "configured_match" -> "dev"
    [] OTHER -> ""

InitialCases ==
  {"profile_error", "profile_nil", "locked_input",
   "research_locked_route", "architecture_two", "architecture_stale",
   "architecture_missing_tier", "review_two_sol_max",
   "review_first_only", "review_wrong_first", "plan_seed_only",
   "plan_seed_astra", "plan_seed_sol_max", "dev_second_mismatch",
   "restricted_config_ok", "restricted_config_stale",
   "role_override_conflict", "design_two", "diagnose_two",
   "unknown_kind_locked"}
InitialLockedCases ==
  {"profile_error", "profile_nil", "locked_input",
   "architecture_stale", "architecture_missing_tier", "review_wrong_first",
   "restricted_config_stale", "role_override_conflict",
   "unknown_kind_locked"}
InitialLockedSpec(c) ==
  (c \in InitialLockedCases) \/ (c = "research_locked_route")
InitialCountSpec(c) ==
  CASE c = "architecture_two" -> 2
    [] c = "review_two_sol_max" -> 2
    [] c = "review_first_only" -> 1
    [] c = "plan_seed_only" -> 1
    [] c = "plan_seed_astra" -> 2
    [] c = "plan_seed_sol_max" -> 2
    [] c = "dev_second_mismatch" -> 1
    [] c = "restricted_config_ok" -> 2
    [] c = "design_two" -> 2
    [] c = "diagnose_two" -> 2
    [] c = "research_locked_route" -> 1
    [] OTHER -> 0
InitialFirstSpec(c) ==
  CASE c = "research_locked_route" -> "seed"
    [] c \in {"architecture_two"} -> "neon_xhigh"
    [] c \in {"review_two_sol_max", "review_first_only"} -> "neon_medium"
    [] c \in {"plan_seed_only", "plan_seed_astra", "plan_seed_sol_max",
              "dev_second_mismatch", "restricted_config_ok",
              "diagnose_two"} -> "seed"
    [] c = "design_two" -> "neon_high"
    [] OTHER -> "none"
InitialSecondSpec(c) ==
  CASE c = "architecture_two" -> "astra"
    [] c = "review_two_sol_max" -> "sol_max"
    [] c = "plan_seed_astra" -> "astra"
    [] c = "plan_seed_sol_max" -> "sol_max"
    [] c = "restricted_config_ok" -> "astra"
    [] c = "design_two" -> "opus_5_5"
    [] c = "diagnose_two" -> "neon_high"
    [] OTHER -> "none"

InitialResolveCases ==
  {"astra_ok", "sol_max_ok", "seed_ok", "profile_nil",
   "action_not_route", "route_empty", "locked", "role_empty",
   "route_not_allowed", "index_out_of_list", "empty_candidate"}
InitialResolveOKCases == {"astra_ok", "sol_max_ok", "seed_ok"}
InitialResolveOutcomeSpec(c) ==
  IF c \in InitialResolveOKCases THEN "ok" ELSE "rejected"
InitialResolveRoleSpec(c) ==
  IF c \in InitialResolveOKCases THEN "dev" ELSE "none"
InitialResolveRouteSpec(c) ==
  CASE c = "astra_ok" -> "astra"
    [] c = "sol_max_ok" -> "sol_max"
    [] c = "seed_ok" -> "seed"
    [] OTHER -> "none"
InitialResolveModelSpec(c) ==
  CASE c = "astra_ok" -> "codex/gpt-6.3-astra"
    [] c = "sol_max_ok" -> "ade/gpt-6.2-sol"
    [] c = "seed_ok" -> "seed-model"
    [] OTHER -> "none"
InitialResolveEffortSpec(c) ==
  CASE c = "astra_ok" -> "medium"
    [] c = "sol_max_ok" -> "max"
    [] c = "seed_ok" -> ""
    [] OTHER -> "none"

InitialGuardCases ==
  {"first_try_ok", "all_clear", "not_first_try", "retry", "reconnect",
   "handoff", "reuse", "todo_empty"}
InitialGuardTrueCases == {"first_try_ok", "all_clear"}

InitialPermitCases ==
  {"unlocked_dev", "all_good", "locked", "kind_unknown", "kind_empty"}
InitialPermitAuthorizedCases == {"unlocked_dev", "all_good"}

(* --- execute (execute.go) ------------------------------------------------ *)

ExecuteEvaluateCases ==
  {"config_bad", "config_off", "live_not_isolated", "phase_not_execution",
   "policy_not_v1", "key_mismatch", "profile_error", "profile_nil",
   "routes_mismatch", "advice_error", "lease_nil", "session_empty",
   "machine_empty", "gate_lease_mismatch", "ladder_load_error",
   "shadow_advice_ok", "shadow_keep_ok", "live_ordinary_committed",
   "live_ordinary_missing_rejected", "live_mode_changed_rejected",
   "live_brief_invalid_rejected",
   "live_handoff_profile_changed_rejected",
   "live_handoff_routing_mismatch_rejected",
   "live_handoff_no_next_rejected",
   "live_handoff_list_mismatch_rejected",
   "live_handoff_next_empty_rejected",
   "live_handoff_check_changed_rejected", "live_handoff_ok_committed"}
ExecuteEvaluateSkippedCases == {"shadow_advice_ok", "shadow_keep_ok"}
ExecuteEvaluateCommittedCases ==
  {"live_ordinary_committed", "live_handoff_ok_committed"}
ExecuteEvaluateRunErrorCases ==
  {"live_ordinary_missing_rejected", "live_mode_changed_rejected",
   "live_brief_invalid_rejected",
   "live_handoff_profile_changed_rejected",
   "live_handoff_routing_mismatch_rejected",
   "live_handoff_no_next_rejected",
   "live_handoff_list_mismatch_rejected",
   "live_handoff_next_empty_rejected",
   "live_handoff_check_changed_rejected"}
ExecuteEvaluateRejectedCases ==
  ExecuteEvaluateCases \ (ExecuteEvaluateSkippedCases \cup
    ExecuteEvaluateCommittedCases \cup ExecuteEvaluateRunErrorCases)
ExecuteEvaluateOutcomeSpec(c) ==
  CASE c \in ExecuteEvaluateSkippedCases -> "shadow_skipped"
    [] c \in ExecuteEvaluateCommittedCases -> "committed"
    [] c \in ExecuteEvaluateRunErrorCases -> "run_error"
    [] OTHER -> "rejected"

ExecuteHandoffTargetCases ==
  {"accepted_ok", "nil_handoff", "err", "status_not_accepted",
   "target_session_empty", "target_machine_empty"}
ExecuteHandoffTargetOutcomeSpec(c) ==
  CASE c = "accepted_ok" -> "accepted"
    [] c = "err" -> "error"
    [] OTHER -> "rejected"

ExecuteNeedsRecoverCases ==
  {"needs", "nil_dispatch_check", "claim_false", "nil_handoff",
   "accepted", "empty_target"}

ExecuteRecoverCases ==
  {"recovered_ok", "recover_error", "get_error", "get_nil",
   "store_missing_interface"}
ExecuteRecoverOutcomeSpec(c) ==
  CASE c = "recovered_ok" -> "recovered"
    [] c \in {"recover_error", "store_missing_interface"} -> "error"
    [] OTHER -> "rejected"
ExecuteRecoverUnavailableSpec(c) == c \in {"get_error", "get_nil"}

ExecuteReserveCases ==
  {"reserve_ok", "no_interface", "check_nil", "brief_empty", "run_nil",
   "requirements_err", "check_err"}
ExecuteReserveOutcomeSpec(c) ==
  CASE c = "reserve_ok" -> "accepted"
    [] c \in {"requirements_err", "check_err"} -> "error"
    [] OTHER -> "rejected"

(* --- rework (rework.go, samples.go Quality) ------------------------------ *)

ReworkKeepCases ==
  {"two_new_cycle", "without_reopen_window", "pure_external",
   "user_check_continues", "cancelled_stops", "pre_reopen_only",
   "all_reworks_three", "empty_ledger"}
ReworkKeepCountSpec(c) ==
  CASE c = "two_new_cycle" -> 2
    [] c = "without_reopen_window" -> 2
    [] c = "user_check_continues" -> 1
    [] c = "cancelled_stops" -> 1
    [] c = "all_reworks_three" -> 3
    [] OTHER -> 0

ReworkLadderCases ==
  {"pre_reopen_folded", "no_anchor_passthrough", "quality_defect_marked",
   "external_input_kept"}
ReworkFoldVerdictSpec(c) ==
  IF c = "pre_reopen_folded" THEN "accepted" ELSE "rework"
ReworkFoldKindSpec(c) ==
  CASE c = "pre_reopen_folded" -> ""
    [] c = "no_anchor_passthrough" -> "repeated_error"
    [] c = "quality_defect_marked" -> "quality_defect"
    [] c = "external_input_kept" -> "external_input"
    [] OTHER -> ""

ReworkQualityCases ==
  {"count1_retry", "count2_handoff", "count3_keep", "missing_identity",
   "round_not_positive", "not_quality_defect", "incomplete_nonquality",
   "acceptance_resets"}
ReworkQualityAcceptedCases ==
  {"count1_retry", "count2_handoff", "count3_keep", "acceptance_resets"}
ReworkQualityCountSpec(c) ==
  CASE c \in {"count1_retry", "acceptance_resets"} -> 1
    [] c = "count2_handoff" -> 2
    [] c = "count3_keep" -> 3
    [] OTHER -> 0
ReworkQualityProposalSpec(c) ==
  CASE c \in {"count1_retry", "acceptance_resets"} -> "retry"
    [] c = "count2_handoff" -> "handoff"
    [] c = "count3_keep" -> "keep"
    [] OTHER -> "none"

ReworkQualityNextCases ==
  {"next_true", "wrong_action", "wrong_count", "missing_ctx",
   "wrong_todo"}

ReworkEscalateCases ==
  {"next_after_reopen", "disabled", "retry_cell_no_identity",
   "retry_context_set", "stay_third", "owner_top", "handoff_error"}
ReworkEscalateActionSpec(c) ==
  CASE c = "disabled" -> ""
    [] c \in {"retry_cell_no_identity", "retry_context_set"} -> "retry"
    [] c = "stay_third" -> "stay"
    [] c = "owner_top" -> "owner"
    [] OTHER -> "next"
ReworkEscalateHandledSpec(c) == c \in {"next_after_reopen", "owner_top"}
ReworkEscalateRetryDeliverySpec(c) == c = "retry_context_set"

(* --- wait (waits.go, waitcheck, background_park.go, background.go) ------- *)

WaitStoreCases ==
  {"insert_ok", "bad_key", "zero_stamp", "closed_record", "nil_record",
   "list_bad_row", "duplicate", "update_ok", "update_forces_advance",
   "update_unchanged", "update_expect_mismatch", "update_lost_cas",
   "update_closed_noop", "list_open", "list_skips_closed", "load_ok",
   "load_mismatch", "load_missing", "load_bad_key"}

WaitRegisterCases ==
  {"ambig_reason_only", "ambig_mixed_conditions", "ambig_unsafe_command",
   "defaults_missing_watch_command", "defaults_missing_watch_trigger",
   "defaults_match_without_pattern", "defaults_watch_with_pr_event",
   "defaults_pr_missing_fields", "defaults_deploy_missing_fields",
   "defaults_pr_example_ok"}
WaitRegisterResultSpec(c) ==
  IF c = "defaults_pr_example_ok" THEN "accepted" ELSE "rejected"
WaitRegisterErrorSpec(c) ==
  CASE c \in {"ambig_reason_only", "ambig_mixed_conditions",
              "ambig_unsafe_command"} -> "invalid_condition"
    [] c \in {"defaults_missing_watch_command",
              "defaults_missing_watch_trigger"} -> "missing_watch_args"
    [] c \in {"defaults_match_without_pattern",
              "defaults_watch_with_pr_event"} -> "ambiguous_watch"
    [] c = "defaults_pr_missing_fields" -> "pr_missing"
    [] c = "defaults_deploy_missing_fields" -> "deploy_missing"
    [] OTHER -> "none"
WaitRegisterExampleSpec(c) ==
  CASE c \in {"defaults_missing_watch_command",
              "defaults_missing_watch_trigger"} -> "watch_changed"
    [] c \in {"defaults_match_without_pattern",
              "defaults_watch_with_pr_event"} -> "watch_any"
    [] c = "defaults_pr_missing_fields" -> "pr"
    [] c = "defaults_deploy_missing_fields" -> "deploy"
    [] OTHER -> "none"
WaitRegisterDeadlineSpec(c) ==
  IF c = "defaults_pr_example_ok" THEN "two_hours" ELSE "none"

WaitParkCases ==
  {"explicit_until", "empty_uses_default", "clipped_reason",
   "invalid_until"}
WaitParkResultSpec(c) ==
  IF c = "invalid_until" THEN "error" ELSE "ok"
WaitParkDeadlineSpec(c) ==
  CASE c = "invalid_until" -> "none"
    [] c = "empty_uses_default" -> "default"
    [] OTHER -> "explicit"
WaitParkReasonSpec(c) ==
  CASE c = "invalid_until" -> "none"
    [] c = "clipped_reason" -> "clipped"
    [] OTHER -> "short"

WaitAdmitCases ==
  {"admit_ok", "mixed", "empty_todo", "empty_supervisor", "empty_job",
   "untrimmed_job", "long_job", "mode_off", "mode_live", "wait_false",
   "project_other", "job_missing", "job_id_mismatch",
   "job_todo_mismatch", "job_supervisor_mismatch", "job_shadow",
   "job_disabled"}
WaitAdmitResultSpec(c) ==
  IF c = "admit_ok" THEN "accepted" ELSE "rejected"

WaitHitCases ==
  {"running", "completed_proof_ok", "completed_proof_missing",
   "completed_proof_mismatch", "deadline_passed", "check_job_fails",
   "register_completed_ok"}
WaitHitResultSpec(c) ==
  CASE c \in {"completed_proof_ok", "register_completed_ok"} -> "hit"
    [] c \in {"running", "deadline_passed"} -> "miss"
    [] OTHER -> "rejected"

WaitReceiveCases ==
  {"receive_ok", "replay_same_proof", "replay_conflict", "stale_event",
   "wrong_outcome", "wrong_wait", "bad_key", "wrong_condition"}
WaitReceiveResultSpec(c) ==
  IF c \in {"receive_ok", "replay_same_proof"} THEN "accepted"
  ELSE "rejected"

WaitSweepCases == {"no_background", "error_skip", "hit_ok"}
WaitSweepResultSpec(c) ==
  CASE c = "no_background" -> "miss"
    [] c = "error_skip" -> "error"
    [] OTHER -> "hit"

WaitCompleteCases == {"not_found", "resume_registered"}

(* --- turn (turn.go, ownerwords.go) --------------------------------------- *)

TurnShadowCases ==
  {"mode_shadow_allowed", "mode_shadow_project_in",
   "mode_shadow_project_out", "mode_off", "mode_live", "read_error",
   "parse_error"}
TurnShadowTrueCases == {"mode_shadow_allowed", "mode_shadow_project_in"}

TurnCases ==
  {"repeated_conclusion", "todo_write_promise", "task_update_promise",
   "same_action_same_result", "mode_off_no_publish",
   "project_other_no_publish", "parallel_same_round", "new_evidence",
   "changed_params", "counter_only", "unknown_shell_wait",
   "user_message_resets", "fold_resets", "unclosed_tool_use",
   "duplicate_tool_use", "delivery_clears", "missing_result",
   "parallel_commitments", "empty_items", "store_missing_error",
   "parse_error"}
TurnPublishedCases ==
  {"repeated_conclusion", "todo_write_promise", "task_update_promise",
   "same_action_same_result"}
TurnErrorCases == {"store_missing_error", "parse_error"}
TurnNoSampleCases == TurnCases \ (TurnPublishedCases \cup TurnErrorCases)
TurnOutcomeSpec(c) ==
  CASE c \in TurnPublishedCases -> "published"
    [] c \in TurnErrorCases -> "error"
    [] OTHER -> "no_sample"
TurnPatternSpec(c) ==
  CASE c = "repeated_conclusion" -> "repeated_conclusion"
    [] c \in {"todo_write_promise", "task_update_promise"} ->
         "repeated_promise_unfulfilled"
    [] c = "same_action_same_result" -> "same_action_same_result"
    [] OTHER -> "none"

TurnOwnerTextCases ==
  {"valid_hello", "missing_client_id", "from_set", "wake",
   "scheduled_source", "padded_hello"}
TurnOwnerTextSpec(c) ==
  IF c \in {"valid_hello", "padded_hello"} THEN "hello" ELSE ""

TurnStarterCases ==
  {"owner_latest", "queued_later_skipped", "task_notice_skipped",
   "assistant_latest_ignored", "owner_queued_only", "no_user_text"}
TurnStarterTrueCases ==
  {"owner_latest", "queued_later_skipped", "task_notice_skipped",
   "assistant_latest_ignored"}

TurnAllowedCases ==
  {"prefix_match", "turn_starter_match", "queued_only_false",
   "scheduled_after_false", "suffix_only_false"}
TurnAllowedTrueCases == {"prefix_match", "turn_starter_match"}

(* --- settled (settled.go, class.go) -------------------------------------- *)

SettledClassCases ==
  {"empty_session", "main_match", "leader", "background",
   "task_conversation", "origin_task", "other", "main_mismatch_leader",
   "leader_and_main"}
SettledClassSpec(c) ==
  CASE c = "main_match" -> "main"
    [] c = "leader_and_main" -> "main"
    [] c = "main_mismatch_leader" -> "leader"
    [] c = "leader" -> "leader"
    [] c = "background" -> "background_supervisor"
    [] c \in {"task_conversation", "origin_task"} -> "scheduled"
    [] OTHER -> "other"

SettledOwnCases ==
  {"done_one_active_match", "one_active_match", "no_agents",
   "all_inactive", "active_other_machine", "active_other_session",
   "two_active_both_match", "two_active_one_other",
   "inactive_plus_active_match"}
SettledOwnTrueCases == {"one_active_match", "inactive_plus_active_match"}

SettledEligibleCases ==
  {"eligible_ok", "no_supervision", "super_state_set", "waiting",
   "wait_state_present", "phase_waiting", "not_owned", "done_todo"}

SettledCriteriaCases ==
  {"not_owned", "no_supervision", "done_when_present",
   "supervision_empty_donewhen"}
SettledCriteriaSpec(c) ==
  CASE c = "not_owned" -> "nil_false"
    [] c = "done_when_present" -> "done_when_true"
    [] OTHER -> "nil_true"

SettledSinceCases ==
  {"no_active_agent", "linked_later", "review_later", "equal",
   "matching_inactive", "other_session_only"}
SettledSinceFoundSpec(c) == c \in {"linked_later", "review_later", "equal"}
SettledSinceKindSpec(c) ==
  CASE c = "review_later" -> "review"
    [] c \in {"linked_later", "equal"} -> "linked"
    [] OTHER -> "none"

SettledObserveCases ==
  {"followed_not_observe", "followed_observe_ok", "followed_shadow_off",
   "not_followed_not_observe_items", "not_followed_observe_turn",
   "not_followed_observe_newer_no_turn",
   "not_followed_observe_session_mismatch_no_turn",
   "followed_observe_latest_round_changed",
   "followed_observe_latest_ineligible",
   "followed_observe_latest_id_changed",
   "followed_observe_since_missing", "fetch_error",
   "followed_observe_turn_error_logged"}
SettledObserveEarlyCases ==
  {"followed_not_observe", "followed_shadow_off",
   "followed_observe_latest_round_changed",
   "followed_observe_latest_ineligible",
   "followed_observe_latest_id_changed",
   "followed_observe_since_missing", "fetch_error"}
SettledObserveItemsCases ==
  {"not_followed_not_observe_items", "not_followed_observe_newer_no_turn",
   "not_followed_observe_session_mismatch_no_turn"}
SettledObserveTurnCases ==
  {"followed_observe_ok", "not_followed_observe_turn",
   "followed_observe_turn_error_logged"}
SettledObserveOutcomeSpec(c) ==
  CASE c \in SettledObserveEarlyCases -> "return_early"
    [] c \in SettledObserveItemsCases -> "items_only"
    [] OTHER -> "turn_called"

(* --- evidence (evidence.go, binding.go, plancheck gates) ----------------- *)

EvidenceCases ==
  {"valid_basic", "valid_header_match", "valid_header_model_mismatch",
   "valid_partial_reply", "valid_wrong_request",
   "valid_untrusted_source", "valid_before_release",
   "invalid_todo_empty", "invalid_agent_todo_mismatch",
   "invalid_attempt_empty", "invalid_key_empty",
   "invalid_session_empty", "invalid_machine_empty",
   "invalid_start_error", "invalid_dismissed", "invalid_linked_zero",
   "invalid_before_linked", "invalid_at_released"}
EvidenceInvalidCases ==
  {"invalid_todo_empty", "invalid_agent_todo_mismatch",
   "invalid_attempt_empty", "invalid_key_empty",
   "invalid_session_empty", "invalid_machine_empty",
   "invalid_start_error", "invalid_dismissed", "invalid_linked_zero",
   "invalid_before_linked", "invalid_at_released"}
EvidenceValidCases == EvidenceCases \ EvidenceInvalidCases
EvidenceRequestCases ==
  {"valid_header_match", "valid_header_model_mismatch",
   "valid_partial_reply", "valid_wrong_request",
   "valid_untrusted_source"}
EvidenceServedCases ==
  {"valid_header_match", "valid_header_model_mismatch",
   "valid_partial_reply"}
EvidenceMatchSpec(c) ==
  CASE c = "valid_header_match" -> "matched"
    [] c = "valid_header_model_mismatch" -> "mismatch"
    [] OTHER -> "unknown"

EvidenceMatchCases ==
  {"exact", "want_no_effort", "request_empty", "request_mismatch",
   "want_model_empty", "got_model_empty", "model_diff",
   "got_effort_empty", "effort_diff"}
EvidenceMatchMatchedCases == {"exact", "want_no_effort"}
EvidenceMatchMismatchCases == {"model_diff", "effort_diff"}
EvidenceMatchUnknownCases ==
  {"request_empty", "request_mismatch", "want_model_empty",
   "got_model_empty", "got_effort_empty"}
EvidenceMatchResultSpec(c) ==
  CASE c \in EvidenceMatchMatchedCases -> "matched"
    [] c \in EvidenceMatchMismatchCases -> "mismatch"
    [] OTHER -> "unknown"

EvidenceStartTargetCases ==
  {"no_run_or_handoff", "usage_disabled", "usage_enabled_no_op",
   "usage_enabled_replay_op", "store_unsupported"}
EvidenceStartTargetKindSpec(c) ==
  CASE c = "usage_enabled_no_op" -> "filled"
    [] c = "usage_enabled_replay_op" -> "empty"
    [] OTHER -> "nil"

EvidenceRecordCases ==
  {"start_default_key", "start_explicit_key", "start_no_run",
   "start_no_op", "start_no_want", "replacement_ok",
   "replacement_no_handoff", "replacement_not_accepted",
   "replacement_same_session", "replacement_op_mismatch",
   "record_disabled_usage", "record_ctx_canceled"}
EvidenceRecordedCases ==
  {"start_default_key", "start_explicit_key", "replacement_ok"}
EvidenceRecordOutcomeSpec(c) ==
  IF c \in EvidenceRecordedCases THEN "recorded" ELSE "skipped"
EvidenceRecordActionSpec(c) ==
  CASE c \in {"start_default_key", "start_explicit_key"} -> "start"
    [] c = "replacement_ok" -> "quality_next"
    [] OTHER -> "none"
EvidenceRecordKeySpec(c) ==
  CASE c = "start_default_key" -> "start_key"
    [] c = "start_explicit_key" -> "action_key"
    [] c = "replacement_ok" -> "quality_next_key"
    [] OTHER -> "none"

EvidenceRetryCases ==
  {"retry_ok", "retry_wrong_action", "retry_plan_error",
   "retry_wrong_todo", "retry_missing_identity",
   "retry_usage_disabled", "retry_read_error"}
EvidenceRetryOutcomeSpec(c) ==
  IF c = "retry_ok" THEN "delivery_set" ELSE "unchanged"

EvidenceBindGateCases ==
  {"recovered_exact", "recovered_duplicate", "recovered_wrong_key",
   "disabled_no_binding", "enabled_start_binding", "replay_same_op",
   "quality_next_distinct", "closed_switch_no_binding",
   "invented_receipt_rejected"}
EvidenceBindGateAcceptedCases ==
  {"recovered_exact", "enabled_start_binding", "quality_next_distinct"}
EvidenceBindGateSkippedCases ==
  {"disabled_no_binding", "replay_same_op", "closed_switch_no_binding"}
EvidenceBindGateOutcomeSpec(c) ==
  CASE c \in EvidenceBindGateAcceptedCases -> "accepted"
    [] c \in EvidenceBindGateSkippedCases -> "skipped"
    [] OTHER -> "rejected"
EvidenceBindGateActionSpec(c) ==
  CASE c = "enabled_start_binding" -> "start"
    [] c = "quality_next_distinct" -> "quality_next"
    [] OTHER -> "none"
EvidenceBindGateKeySpec(c) ==
  CASE c = "enabled_start_binding" -> "action_key"
    [] c = "quality_next_distinct" -> "quality_next_key"
    [] OTHER -> "none"

EvidenceTransferCases ==
  {"stale_requirements_blocked", "stale_epoch_blocked",
   "competing_one_winner", "pending_write_blocked",
   "unfenced_link_blocked", "wrong_target_blocked",
   "unconfirmed_write_blocked", "recover_then_accept",
   "late_reversal_blocked", "late_report_after_decision_blocked",
   "drop_confirmation_needs_recover", "recovered_handoff_unavailable",
   "recovered_handoff_ok"}
EvidenceTransferBlockedCases ==
  {"stale_requirements_blocked", "stale_epoch_blocked",
   "pending_write_blocked", "unfenced_link_blocked",
   "wrong_target_blocked", "unconfirmed_write_blocked",
   "late_reversal_blocked", "late_report_after_decision_blocked"}
EvidenceTransferOutcomeSpec(c) ==
  CASE c \in EvidenceTransferBlockedCases -> "rejected"
    [] c = "competing_one_winner" -> "accepted"
    [] c \in {"recover_then_accept", "drop_confirmation_needs_recover",
              "recovered_handoff_ok"} -> "accepted"
    [] OTHER -> "unavailable"
EvidenceTransferBlockedSpec(c) ==
  (c \in EvidenceTransferBlockedCases) \/ (c = "competing_one_winner")
EvidenceTransferUnavailableSpec(c) == c = "recovered_handoff_unavailable"

(* --- rules (rules.go ValidateRules) -------------------------------------- *)

RulesCases ==
  {"empty_count", "too_many", "unknown_class", "duplicate_class",
   "empty_deny", "unknown_action", "message_too_long",
   "expiry_required_missing", "expiry_nil_owner_ok", "expiry_equal_now",
   "expiry_past", "expiry_too_far_extension", "expiry_far_owner_ok",
   "expiry_in_range_ok", "max_rules_boundary_ok", "valid_single",
   "message_exact_max_ok", "multiple_rules_valid"}
RulesAcceptedCases ==
  {"expiry_nil_owner_ok", "expiry_far_owner_ok", "expiry_in_range_ok",
   "max_rules_boundary_ok", "valid_single", "message_exact_max_ok",
   "multiple_rules_valid"}
RulesRejectedCases == RulesCases \ RulesAcceptedCases
RulesReasonSpec(c) ==
  CASE c = "empty_count" -> "no_rules"
    [] c = "too_many" -> "too_many"
    [] c = "unknown_class" -> "bad_class"
    [] c = "duplicate_class" -> "duplicate_class"
    [] c = "empty_deny" -> "empty_deny"
    [] c = "unknown_action" -> "unknown_action"
    [] c = "message_too_long" -> "message_too_long"
    [] c = "expiry_required_missing" -> "expiry_required"
    [] c \in {"expiry_equal_now", "expiry_past"} -> "expiry_past"
    [] c = "expiry_too_far_extension" -> "expiry_too_far"
    [] OTHER -> "none"

(* ---------------------------------------------------------------------------
   Component neutral states (also the Init state of each component)
   --------------------------------------------------------------------------- *)

LeaseNeutral ==
  /\ leasePhase = "idle" /\ leaseCase = "none" /\ leaseOwner = "old"
  /\ leaseVersion = "r1" /\ leaseReqs = "q1" /\ leasePending = ""
  /\ leaseUsedKey1 = FALSE /\ leaseUsedKey2 = FALSE /\ leaseRunCalls = 0
  /\ leaseProposal = "none" /\ leaseOutcome = "none"

PlanNeutral ==
  /\ planKind = "none" /\ planCase = "none" /\ planKindResult = "none"
  /\ planLockedResult = FALSE /\ planSchemaResult = "none"
  /\ planTypesResult = "none" /\ planUsageResult = "none"
  /\ planUsageFlag = FALSE

ControlNeutral ==
  /\ controlKind = "none" /\ controlCase = "none"
  /\ controlOutcome = "none" /\ controlCommitKey = "none"
  /\ controlMatchResult = "none"

SignalNeutral ==
  /\ signalCase = "none" /\ signalOutcome = "none"
  /\ signalSignal = "none" /\ signalLocked = FALSE /\ signalConfirmed = FALSE
  /\ signalHasFailures = FALSE /\ signalFailures = 0

InitialNeutral ==
  /\ initialKind = "none" /\ initialCase = "none"
  /\ initialRoleResult = "none" /\ initialLocked = FALSE
  /\ initialRouteCount = 0 /\ initialRouteFirst = "none"
  /\ initialRouteSecond = "none" /\ initialResolveOutcome = "none"
  /\ initialResolveRole = "none" /\ initialResolveRoute = "none"
  /\ initialResolveModel = "none" /\ initialResolveEffort = "none"
  /\ initialGuardResult = FALSE /\ initialPermitAuthorized = FALSE
  /\ initialPermitBudget = FALSE /\ initialPermitLease = "none"

ExecuteNeutral ==
  /\ executeKind = "none" /\ executeCase = "none"
  /\ executeOutcome = "none" /\ executeTargetMachine = "none"
  /\ executeTargetSession = "none" /\ executeNeedsRecover = FALSE
  /\ executeUnavailable = FALSE

ReworkNeutral ==
  /\ reworkKind = "none" /\ reworkCase = "none" /\ reworkCount = 0
  /\ reworkFoldVerdict = "none" /\ reworkFoldKind = "none"
  /\ reworkLadderAction = "none" /\ reworkLadderHandled = FALSE
  /\ reworkQualityOutcome = "none" /\ reworkQualityCount = 0
  /\ reworkQualityProposal = "none" /\ reworkQualityNext = FALSE
  /\ reworkRetryDelivery = FALSE

WaitNeutral ==
  /\ waitKind = "none" /\ waitCase = "none" /\ waitResult = "none"
  /\ waitPhase = "idle" /\ waitOpen = FALSE /\ waitStamp = 0 /\ waitRev = 0
  /\ waitStored = 0 /\ waitListed = 0 /\ waitAdvanced = FALSE
  /\ waitGateError = "none" /\ waitExample = "none"
  /\ waitDeadline = "none" /\ waitTarget = "none"
  /\ waitReason = "none" /\ waitEvidence = "none" /\ waitSkip = FALSE

TurnNeutral ==
  /\ turnKind = "none" /\ turnCase = "none" /\ turnShadowResult = FALSE
  /\ turnOutcome = "none" /\ turnPattern = "none"
  /\ turnRoundsDistinct = FALSE /\ turnEvidenceDistinct = FALSE /\ turnRedacted = FALSE
  /\ turnOwnerText = "none" /\ turnOwnerStarter = FALSE
  /\ turnOwnerAllowed = FALSE

SettledNeutral ==
  /\ settledKind = "none" /\ settledCase = "none"
  /\ settledClass = "none" /\ settledOwn = FALSE /\ settledEligible = FALSE
  /\ settledCriteria = "none" /\ settledSinceFound = FALSE
  /\ settledSinceKind = "none" /\ settledObserveOutcome = "none"

EvidenceNeutral ==
  /\ evidencePhase = "none" /\ evidenceCase = "none"
  /\ evidenceOutcome = "none" /\ evidenceMatch = "none"
  /\ evidenceHasServed = FALSE /\ evidenceHasRequest = FALSE
  /\ evidenceTargetKind = "none" /\ evidenceRecordKey = "none"
  /\ evidenceRecordAction = "none" /\ evidenceBlocked = FALSE
  /\ evidenceUnavailable = FALSE

RulesNeutral ==
  /\ rulesCase = "none" /\ rulesOutcome = "none" /\ rulesReason = "none"

Init ==
  /\ component \in Components
  /\ LeaseNeutral /\ PlanNeutral /\ ControlNeutral /\ SignalNeutral
  /\ InitialNeutral /\ ExecuteNeutral /\ ReworkNeutral /\ WaitNeutral
  /\ TurnNeutral /\ SettledNeutral /\ EvidenceNeutral /\ RulesNeutral

(* ---------------------------------------------------------------------------
   Frame operators: every variable not listed is held by UNCHANGED.
   --------------------------------------------------------------------------- *)

FramesExceptLease ==
  /\ component' = component
  /\ UNCHANGED <<planKind, planCase, planKindResult, planLockedResult,
       planSchemaResult, planTypesResult, planUsageResult, planUsageFlag,
       controlKind, controlCase, controlOutcome, controlCommitKey,
       controlMatchResult,
       signalCase, signalOutcome, signalSignal, signalLocked,
       signalConfirmed, signalHasFailures, signalFailures,
       initialKind, initialCase, initialRoleResult, initialLocked,
       initialRouteCount, initialRouteFirst, initialRouteSecond,
       initialResolveOutcome, initialResolveRole, initialResolveRoute,
       initialResolveModel, initialResolveEffort, initialGuardResult,
       initialPermitAuthorized, initialPermitBudget, initialPermitLease,
       executeKind, executeCase, executeOutcome, executeTargetMachine,
       executeTargetSession, executeNeedsRecover, executeUnavailable,
       reworkKind, reworkCase, reworkCount, reworkFoldVerdict,
       reworkFoldKind, reworkLadderAction, reworkLadderHandled,
       reworkQualityOutcome, reworkQualityCount, reworkQualityProposal,
       reworkQualityNext, reworkRetryDelivery,
       waitKind, waitCase, waitResult, waitPhase, waitOpen, waitStamp,
       waitRev, waitStored, waitListed, waitAdvanced, waitGateError,
       waitExample, waitDeadline, waitTarget, waitReason, waitEvidence,
       waitSkip,
       turnKind, turnCase, turnShadowResult, turnOutcome, turnPattern,
       turnRoundsDistinct, turnEvidenceDistinct, turnRedacted,
       turnOwnerText, turnOwnerStarter, turnOwnerAllowed,
       settledKind, settledCase, settledClass, settledOwn, settledEligible,
       settledCriteria, settledSinceFound, settledSinceKind,
       settledObserveOutcome,
       evidencePhase, evidenceCase, evidenceOutcome, evidenceMatch,
       evidenceHasServed, evidenceHasRequest, evidenceTargetKind,
       evidenceRecordKey, evidenceRecordAction, evidenceBlocked,
       evidenceUnavailable,
       rulesCase, rulesOutcome, rulesReason>>

FramesExceptPlan ==
  /\ component' = component
  /\ UNCHANGED <<leasePhase, leaseCase, leaseOwner, leaseVersion,
       leaseReqs, leasePending, leaseUsedKey1, leaseUsedKey2,
       leaseRunCalls, leaseProposal, leaseOutcome,
       controlKind, controlCase, controlOutcome, controlCommitKey,
       controlMatchResult,
       signalCase, signalOutcome, signalSignal, signalLocked,
       signalConfirmed, signalHasFailures, signalFailures,
       initialKind, initialCase, initialRoleResult, initialLocked,
       initialRouteCount, initialRouteFirst, initialRouteSecond,
       initialResolveOutcome, initialResolveRole, initialResolveRoute,
       initialResolveModel, initialResolveEffort, initialGuardResult,
       initialPermitAuthorized, initialPermitBudget, initialPermitLease,
       executeKind, executeCase, executeOutcome, executeTargetMachine,
       executeTargetSession, executeNeedsRecover, executeUnavailable,
       reworkKind, reworkCase, reworkCount, reworkFoldVerdict,
       reworkFoldKind, reworkLadderAction, reworkLadderHandled,
       reworkQualityOutcome, reworkQualityCount, reworkQualityProposal,
       reworkQualityNext, reworkRetryDelivery,
       waitKind, waitCase, waitResult, waitPhase, waitOpen, waitStamp,
       waitRev, waitStored, waitListed, waitAdvanced, waitGateError,
       waitExample, waitDeadline, waitTarget, waitReason, waitEvidence,
       waitSkip,
       turnKind, turnCase, turnShadowResult, turnOutcome, turnPattern,
       turnRoundsDistinct, turnEvidenceDistinct, turnRedacted,
       turnOwnerText, turnOwnerStarter, turnOwnerAllowed,
       settledKind, settledCase, settledClass, settledOwn, settledEligible,
       settledCriteria, settledSinceFound, settledSinceKind,
       settledObserveOutcome,
       evidencePhase, evidenceCase, evidenceOutcome, evidenceMatch,
       evidenceHasServed, evidenceHasRequest, evidenceTargetKind,
       evidenceRecordKey, evidenceRecordAction, evidenceBlocked,
       evidenceUnavailable,
       rulesCase, rulesOutcome, rulesReason>>

FramesExceptControl ==
  /\ component' = component
  /\ UNCHANGED <<leasePhase, leaseCase, leaseOwner, leaseVersion,
       leaseReqs, leasePending, leaseUsedKey1, leaseUsedKey2,
       leaseRunCalls, leaseProposal, leaseOutcome,
       planKind, planCase, planKindResult, planLockedResult,
       planSchemaResult, planTypesResult, planUsageResult, planUsageFlag,
       signalCase, signalOutcome, signalSignal, signalLocked,
       signalConfirmed, signalHasFailures, signalFailures,
       initialKind, initialCase, initialRoleResult, initialLocked,
       initialRouteCount, initialRouteFirst, initialRouteSecond,
       initialResolveOutcome, initialResolveRole, initialResolveRoute,
       initialResolveModel, initialResolveEffort, initialGuardResult,
       initialPermitAuthorized, initialPermitBudget, initialPermitLease,
       executeKind, executeCase, executeOutcome, executeTargetMachine,
       executeTargetSession, executeNeedsRecover, executeUnavailable,
       reworkKind, reworkCase, reworkCount, reworkFoldVerdict,
       reworkFoldKind, reworkLadderAction, reworkLadderHandled,
       reworkQualityOutcome, reworkQualityCount, reworkQualityProposal,
       reworkQualityNext, reworkRetryDelivery,
       waitKind, waitCase, waitResult, waitPhase, waitOpen, waitStamp,
       waitRev, waitStored, waitListed, waitAdvanced, waitGateError,
       waitExample, waitDeadline, waitTarget, waitReason, waitEvidence,
       waitSkip,
       turnKind, turnCase, turnShadowResult, turnOutcome, turnPattern,
       turnRoundsDistinct, turnEvidenceDistinct, turnRedacted,
       turnOwnerText, turnOwnerStarter, turnOwnerAllowed,
       settledKind, settledCase, settledClass, settledOwn, settledEligible,
       settledCriteria, settledSinceFound, settledSinceKind,
       settledObserveOutcome,
       evidencePhase, evidenceCase, evidenceOutcome, evidenceMatch,
       evidenceHasServed, evidenceHasRequest, evidenceTargetKind,
       evidenceRecordKey, evidenceRecordAction, evidenceBlocked,
       evidenceUnavailable,
       rulesCase, rulesOutcome, rulesReason>>

FramesExceptSignal ==
  /\ component' = component
  /\ UNCHANGED <<leasePhase, leaseCase, leaseOwner, leaseVersion,
       leaseReqs, leasePending, leaseUsedKey1, leaseUsedKey2,
       leaseRunCalls, leaseProposal, leaseOutcome,
       planKind, planCase, planKindResult, planLockedResult,
       planSchemaResult, planTypesResult, planUsageResult, planUsageFlag,
       controlKind, controlCase, controlOutcome, controlCommitKey,
       controlMatchResult,
       initialKind, initialCase, initialRoleResult, initialLocked,
       initialRouteCount, initialRouteFirst, initialRouteSecond,
       initialResolveOutcome, initialResolveRole, initialResolveRoute,
       initialResolveModel, initialResolveEffort, initialGuardResult,
       initialPermitAuthorized, initialPermitBudget, initialPermitLease,
       executeKind, executeCase, executeOutcome, executeTargetMachine,
       executeTargetSession, executeNeedsRecover, executeUnavailable,
       reworkKind, reworkCase, reworkCount, reworkFoldVerdict,
       reworkFoldKind, reworkLadderAction, reworkLadderHandled,
       reworkQualityOutcome, reworkQualityCount, reworkQualityProposal,
       reworkQualityNext, reworkRetryDelivery,
       waitKind, waitCase, waitResult, waitPhase, waitOpen, waitStamp,
       waitRev, waitStored, waitListed, waitAdvanced, waitGateError,
       waitExample, waitDeadline, waitTarget, waitReason, waitEvidence,
       waitSkip,
       turnKind, turnCase, turnShadowResult, turnOutcome, turnPattern,
       turnRoundsDistinct, turnEvidenceDistinct, turnRedacted,
       turnOwnerText, turnOwnerStarter, turnOwnerAllowed,
       settledKind, settledCase, settledClass, settledOwn, settledEligible,
       settledCriteria, settledSinceFound, settledSinceKind,
       settledObserveOutcome,
       evidencePhase, evidenceCase, evidenceOutcome, evidenceMatch,
       evidenceHasServed, evidenceHasRequest, evidenceTargetKind,
       evidenceRecordKey, evidenceRecordAction, evidenceBlocked,
       evidenceUnavailable,
       rulesCase, rulesOutcome, rulesReason>>

FramesExceptInitial ==
  /\ component' = component
  /\ UNCHANGED <<leasePhase, leaseCase, leaseOwner, leaseVersion,
       leaseReqs, leasePending, leaseUsedKey1, leaseUsedKey2,
       leaseRunCalls, leaseProposal, leaseOutcome,
       planKind, planCase, planKindResult, planLockedResult,
       planSchemaResult, planTypesResult, planUsageResult, planUsageFlag,
       controlKind, controlCase, controlOutcome, controlCommitKey,
       controlMatchResult,
       signalCase, signalOutcome, signalSignal, signalLocked,
       signalConfirmed, signalHasFailures, signalFailures,
       executeKind, executeCase, executeOutcome, executeTargetMachine,
       executeTargetSession, executeNeedsRecover, executeUnavailable,
       reworkKind, reworkCase, reworkCount, reworkFoldVerdict,
       reworkFoldKind, reworkLadderAction, reworkLadderHandled,
       reworkQualityOutcome, reworkQualityCount, reworkQualityProposal,
       reworkQualityNext, reworkRetryDelivery,
       waitKind, waitCase, waitResult, waitPhase, waitOpen, waitStamp,
       waitRev, waitStored, waitListed, waitAdvanced, waitGateError,
       waitExample, waitDeadline, waitTarget, waitReason, waitEvidence,
       waitSkip,
       turnKind, turnCase, turnShadowResult, turnOutcome, turnPattern,
       turnRoundsDistinct, turnEvidenceDistinct, turnRedacted,
       turnOwnerText, turnOwnerStarter, turnOwnerAllowed,
       settledKind, settledCase, settledClass, settledOwn, settledEligible,
       settledCriteria, settledSinceFound, settledSinceKind,
       settledObserveOutcome,
       evidencePhase, evidenceCase, evidenceOutcome, evidenceMatch,
       evidenceHasServed, evidenceHasRequest, evidenceTargetKind,
       evidenceRecordKey, evidenceRecordAction, evidenceBlocked,
       evidenceUnavailable,
       rulesCase, rulesOutcome, rulesReason>>

FramesExceptExecute ==
  /\ component' = component
  /\ UNCHANGED <<leasePhase, leaseCase, leaseOwner, leaseVersion,
       leaseReqs, leasePending, leaseUsedKey1, leaseUsedKey2,
       leaseRunCalls, leaseProposal, leaseOutcome,
       planKind, planCase, planKindResult, planLockedResult,
       planSchemaResult, planTypesResult, planUsageResult, planUsageFlag,
       controlKind, controlCase, controlOutcome, controlCommitKey,
       controlMatchResult,
       signalCase, signalOutcome, signalSignal, signalLocked,
       signalConfirmed, signalHasFailures, signalFailures,
       initialKind, initialCase, initialRoleResult, initialLocked,
       initialRouteCount, initialRouteFirst, initialRouteSecond,
       initialResolveOutcome, initialResolveRole, initialResolveRoute,
       initialResolveModel, initialResolveEffort, initialGuardResult,
       initialPermitAuthorized, initialPermitBudget, initialPermitLease,
       reworkKind, reworkCase, reworkCount, reworkFoldVerdict,
       reworkFoldKind, reworkLadderAction, reworkLadderHandled,
       reworkQualityOutcome, reworkQualityCount, reworkQualityProposal,
       reworkQualityNext, reworkRetryDelivery,
       waitKind, waitCase, waitResult, waitPhase, waitOpen, waitStamp,
       waitRev, waitStored, waitListed, waitAdvanced, waitGateError,
       waitExample, waitDeadline, waitTarget, waitReason, waitEvidence,
       waitSkip,
       turnKind, turnCase, turnShadowResult, turnOutcome, turnPattern,
       turnRoundsDistinct, turnEvidenceDistinct, turnRedacted,
       turnOwnerText, turnOwnerStarter, turnOwnerAllowed,
       settledKind, settledCase, settledClass, settledOwn, settledEligible,
       settledCriteria, settledSinceFound, settledSinceKind,
       settledObserveOutcome,
       evidencePhase, evidenceCase, evidenceOutcome, evidenceMatch,
       evidenceHasServed, evidenceHasRequest, evidenceTargetKind,
       evidenceRecordKey, evidenceRecordAction, evidenceBlocked,
       evidenceUnavailable,
       rulesCase, rulesOutcome, rulesReason>>

FramesExceptRework ==
  /\ component' = component
  /\ UNCHANGED <<leasePhase, leaseCase, leaseOwner, leaseVersion,
       leaseReqs, leasePending, leaseUsedKey1, leaseUsedKey2,
       leaseRunCalls, leaseProposal, leaseOutcome,
       planKind, planCase, planKindResult, planLockedResult,
       planSchemaResult, planTypesResult, planUsageResult, planUsageFlag,
       controlKind, controlCase, controlOutcome, controlCommitKey,
       controlMatchResult,
       signalCase, signalOutcome, signalSignal, signalLocked,
       signalConfirmed, signalHasFailures, signalFailures,
       initialKind, initialCase, initialRoleResult, initialLocked,
       initialRouteCount, initialRouteFirst, initialRouteSecond,
       initialResolveOutcome, initialResolveRole, initialResolveRoute,
       initialResolveModel, initialResolveEffort, initialGuardResult,
       initialPermitAuthorized, initialPermitBudget, initialPermitLease,
       executeKind, executeCase, executeOutcome, executeTargetMachine,
       executeTargetSession, executeNeedsRecover, executeUnavailable,
       waitKind, waitCase, waitResult, waitPhase, waitOpen, waitStamp,
       waitRev, waitStored, waitListed, waitAdvanced, waitGateError,
       waitExample, waitDeadline, waitTarget, waitReason, waitEvidence,
       waitSkip,
       turnKind, turnCase, turnShadowResult, turnOutcome, turnPattern,
       turnRoundsDistinct, turnEvidenceDistinct, turnRedacted,
       turnOwnerText, turnOwnerStarter, turnOwnerAllowed,
       settledKind, settledCase, settledClass, settledOwn, settledEligible,
       settledCriteria, settledSinceFound, settledSinceKind,
       settledObserveOutcome,
       evidencePhase, evidenceCase, evidenceOutcome, evidenceMatch,
       evidenceHasServed, evidenceHasRequest, evidenceTargetKind,
       evidenceRecordKey, evidenceRecordAction, evidenceBlocked,
       evidenceUnavailable,
       rulesCase, rulesOutcome, rulesReason>>

FramesExceptWait ==
  /\ component' = component
  /\ UNCHANGED <<leasePhase, leaseCase, leaseOwner, leaseVersion,
       leaseReqs, leasePending, leaseUsedKey1, leaseUsedKey2,
       leaseRunCalls, leaseProposal, leaseOutcome,
       planKind, planCase, planKindResult, planLockedResult,
       planSchemaResult, planTypesResult, planUsageResult, planUsageFlag,
       controlKind, controlCase, controlOutcome, controlCommitKey,
       controlMatchResult,
       signalCase, signalOutcome, signalSignal, signalLocked,
       signalConfirmed, signalHasFailures, signalFailures,
       initialKind, initialCase, initialRoleResult, initialLocked,
       initialRouteCount, initialRouteFirst, initialRouteSecond,
       initialResolveOutcome, initialResolveRole, initialResolveRoute,
       initialResolveModel, initialResolveEffort, initialGuardResult,
       initialPermitAuthorized, initialPermitBudget, initialPermitLease,
       executeKind, executeCase, executeOutcome, executeTargetMachine,
       executeTargetSession, executeNeedsRecover, executeUnavailable,
       reworkKind, reworkCase, reworkCount, reworkFoldVerdict,
       reworkFoldKind, reworkLadderAction, reworkLadderHandled,
       reworkQualityOutcome, reworkQualityCount, reworkQualityProposal,
       reworkQualityNext, reworkRetryDelivery,
       turnKind, turnCase, turnShadowResult, turnOutcome, turnPattern,
       turnRoundsDistinct, turnEvidenceDistinct, turnRedacted,
       turnOwnerText, turnOwnerStarter, turnOwnerAllowed,
       settledKind, settledCase, settledClass, settledOwn, settledEligible,
       settledCriteria, settledSinceFound, settledSinceKind,
       settledObserveOutcome,
       evidencePhase, evidenceCase, evidenceOutcome, evidenceMatch,
       evidenceHasServed, evidenceHasRequest, evidenceTargetKind,
       evidenceRecordKey, evidenceRecordAction, evidenceBlocked,
       evidenceUnavailable,
       rulesCase, rulesOutcome, rulesReason>>

FramesExceptTurn ==
  /\ component' = component
  /\ UNCHANGED <<leasePhase, leaseCase, leaseOwner, leaseVersion,
       leaseReqs, leasePending, leaseUsedKey1, leaseUsedKey2,
       leaseRunCalls, leaseProposal, leaseOutcome,
       planKind, planCase, planKindResult, planLockedResult,
       planSchemaResult, planTypesResult, planUsageResult, planUsageFlag,
       controlKind, controlCase, controlOutcome, controlCommitKey,
       controlMatchResult,
       signalCase, signalOutcome, signalSignal, signalLocked,
       signalConfirmed, signalHasFailures, signalFailures,
       initialKind, initialCase, initialRoleResult, initialLocked,
       initialRouteCount, initialRouteFirst, initialRouteSecond,
       initialResolveOutcome, initialResolveRole, initialResolveRoute,
       initialResolveModel, initialResolveEffort, initialGuardResult,
       initialPermitAuthorized, initialPermitBudget, initialPermitLease,
       executeKind, executeCase, executeOutcome, executeTargetMachine,
       executeTargetSession, executeNeedsRecover, executeUnavailable,
       reworkKind, reworkCase, reworkCount, reworkFoldVerdict,
       reworkFoldKind, reworkLadderAction, reworkLadderHandled,
       reworkQualityOutcome, reworkQualityCount, reworkQualityProposal,
       reworkQualityNext, reworkRetryDelivery,
       waitKind, waitCase, waitResult, waitPhase, waitOpen, waitStamp,
       waitRev, waitStored, waitListed, waitAdvanced, waitGateError,
       waitExample, waitDeadline, waitTarget, waitReason, waitEvidence,
       waitSkip,
       settledKind, settledCase, settledClass, settledOwn, settledEligible,
       settledCriteria, settledSinceFound, settledSinceKind,
       settledObserveOutcome,
       evidencePhase, evidenceCase, evidenceOutcome, evidenceMatch,
       evidenceHasServed, evidenceHasRequest, evidenceTargetKind,
       evidenceRecordKey, evidenceRecordAction, evidenceBlocked,
       evidenceUnavailable,
       rulesCase, rulesOutcome, rulesReason>>

FramesExceptSettled ==
  /\ component' = component
  /\ UNCHANGED <<leasePhase, leaseCase, leaseOwner, leaseVersion,
       leaseReqs, leasePending, leaseUsedKey1, leaseUsedKey2,
       leaseRunCalls, leaseProposal, leaseOutcome,
       planKind, planCase, planKindResult, planLockedResult,
       planSchemaResult, planTypesResult, planUsageResult, planUsageFlag,
       controlKind, controlCase, controlOutcome, controlCommitKey,
       controlMatchResult,
       signalCase, signalOutcome, signalSignal, signalLocked,
       signalConfirmed, signalHasFailures, signalFailures,
       initialKind, initialCase, initialRoleResult, initialLocked,
       initialRouteCount, initialRouteFirst, initialRouteSecond,
       initialResolveOutcome, initialResolveRole, initialResolveRoute,
       initialResolveModel, initialResolveEffort, initialGuardResult,
       initialPermitAuthorized, initialPermitBudget, initialPermitLease,
       executeKind, executeCase, executeOutcome, executeTargetMachine,
       executeTargetSession, executeNeedsRecover, executeUnavailable,
       reworkKind, reworkCase, reworkCount, reworkFoldVerdict,
       reworkFoldKind, reworkLadderAction, reworkLadderHandled,
       reworkQualityOutcome, reworkQualityCount, reworkQualityProposal,
       reworkQualityNext, reworkRetryDelivery,
       waitKind, waitCase, waitResult, waitPhase, waitOpen, waitStamp,
       waitRev, waitStored, waitListed, waitAdvanced, waitGateError,
       waitExample, waitDeadline, waitTarget, waitReason, waitEvidence,
       waitSkip,
       turnKind, turnCase, turnShadowResult, turnOutcome, turnPattern,
       turnRoundsDistinct, turnEvidenceDistinct, turnRedacted,
       turnOwnerText, turnOwnerStarter, turnOwnerAllowed,
       evidencePhase, evidenceCase, evidenceOutcome, evidenceMatch,
       evidenceHasServed, evidenceHasRequest, evidenceTargetKind,
       evidenceRecordKey, evidenceRecordAction, evidenceBlocked,
       evidenceUnavailable,
       rulesCase, rulesOutcome, rulesReason>>

FramesExceptEvidence ==
  /\ component' = component
  /\ UNCHANGED <<leasePhase, leaseCase, leaseOwner, leaseVersion,
       leaseReqs, leasePending, leaseUsedKey1, leaseUsedKey2,
       leaseRunCalls, leaseProposal, leaseOutcome,
       planKind, planCase, planKindResult, planLockedResult,
       planSchemaResult, planTypesResult, planUsageResult, planUsageFlag,
       controlKind, controlCase, controlOutcome, controlCommitKey,
       controlMatchResult,
       signalCase, signalOutcome, signalSignal, signalLocked,
       signalConfirmed, signalHasFailures, signalFailures,
       initialKind, initialCase, initialRoleResult, initialLocked,
       initialRouteCount, initialRouteFirst, initialRouteSecond,
       initialResolveOutcome, initialResolveRole, initialResolveRoute,
       initialResolveModel, initialResolveEffort, initialGuardResult,
       initialPermitAuthorized, initialPermitBudget, initialPermitLease,
       executeKind, executeCase, executeOutcome, executeTargetMachine,
       executeTargetSession, executeNeedsRecover, executeUnavailable,
       reworkKind, reworkCase, reworkCount, reworkFoldVerdict,
       reworkFoldKind, reworkLadderAction, reworkLadderHandled,
       reworkQualityOutcome, reworkQualityCount, reworkQualityProposal,
       reworkQualityNext, reworkRetryDelivery,
       waitKind, waitCase, waitResult, waitPhase, waitOpen, waitStamp,
       waitRev, waitStored, waitListed, waitAdvanced, waitGateError,
       waitExample, waitDeadline, waitTarget, waitReason, waitEvidence,
       waitSkip,
       turnKind, turnCase, turnShadowResult, turnOutcome, turnPattern,
       turnRoundsDistinct, turnEvidenceDistinct, turnRedacted,
       turnOwnerText, turnOwnerStarter, turnOwnerAllowed,
       settledKind, settledCase, settledClass, settledOwn, settledEligible,
       settledCriteria, settledSinceFound, settledSinceKind,
       settledObserveOutcome,
       rulesCase, rulesOutcome, rulesReason>>

FramesExceptRules ==
  /\ component' = component
  /\ UNCHANGED <<leasePhase, leaseCase, leaseOwner, leaseVersion,
       leaseReqs, leasePending, leaseUsedKey1, leaseUsedKey2,
       leaseRunCalls, leaseProposal, leaseOutcome,
       planKind, planCase, planKindResult, planLockedResult,
       planSchemaResult, planTypesResult, planUsageResult, planUsageFlag,
       controlKind, controlCase, controlOutcome, controlCommitKey,
       controlMatchResult,
       signalCase, signalOutcome, signalSignal, signalLocked,
       signalConfirmed, signalHasFailures, signalFailures,
       initialKind, initialCase, initialRoleResult, initialLocked,
       initialRouteCount, initialRouteFirst, initialRouteSecond,
       initialResolveOutcome, initialResolveRole, initialResolveRoute,
       initialResolveModel, initialResolveEffort, initialGuardResult,
       initialPermitAuthorized, initialPermitBudget, initialPermitLease,
       executeKind, executeCase, executeOutcome, executeTargetMachine,
       executeTargetSession, executeNeedsRecover, executeUnavailable,
       reworkKind, reworkCase, reworkCount, reworkFoldVerdict,
       reworkFoldKind, reworkLadderAction, reworkLadderHandled,
       reworkQualityOutcome, reworkQualityCount, reworkQualityProposal,
       reworkQualityNext, reworkRetryDelivery,
       waitKind, waitCase, waitResult, waitPhase, waitOpen, waitStamp,
       waitRev, waitStored, waitListed, waitAdvanced, waitGateError,
       waitExample, waitDeadline, waitTarget, waitReason, waitEvidence,
       waitSkip,
       turnKind, turnCase, turnShadowResult, turnOutcome, turnPattern,
       turnRoundsDistinct, turnEvidenceDistinct, turnRedacted,
       turnOwnerText, turnOwnerStarter, turnOwnerAllowed,
       settledKind, settledCase, settledClass, settledOwn, settledEligible,
       settledCriteria, settledSinceFound, settledSinceKind,
       settledObserveOutcome,
       evidencePhase, evidenceCase, evidenceOutcome, evidenceMatch,
       evidenceHasServed, evidenceHasRequest, evidenceTargetKind,
       evidenceRecordKey, evidenceRecordAction, evidenceBlocked,
       evidenceUnavailable>>

(* ---------------------------------------------------------------------------
   State setters for table components
   --------------------------------------------------------------------------- *)

PlanSet(k, c, kr, lr, sr, tr, ur, uf) ==
  /\ planKind' = k /\ planCase' = c /\ planKindResult' = kr
  /\ planLockedResult' = lr /\ planSchemaResult' = sr
  /\ planTypesResult' = tr /\ planUsageResult' = ur
  /\ planUsageFlag' = uf

ControlSet(k, c, o, ck, mr) ==
  /\ controlKind' = k /\ controlCase' = c /\ controlOutcome' = o
  /\ controlCommitKey' = ck /\ controlMatchResult' = mr

SignalSet(c, o, sig, lk, cf, hf, n) ==
  /\ signalCase' = c /\ signalOutcome' = o /\ signalSignal' = sig
  /\ signalLocked' = lk /\ signalConfirmed' = cf
  /\ signalHasFailures' = hf /\ signalFailures' = n

InitialSet(k, c, rr, lk, rc, rf, rs, ro, rrl, rrr, rrm, rre, gr,
           pa, pb, pl) ==
  /\ initialKind' = k /\ initialCase' = c
  /\ initialRoleResult' = rr /\ initialLocked' = lk
  /\ initialRouteCount' = rc /\ initialRouteFirst' = rf
  /\ initialRouteSecond' = rs /\ initialResolveOutcome' = ro
  /\ initialResolveRole' = rrl /\ initialResolveRoute' = rrr
  /\ initialResolveModel' = rrm /\ initialResolveEffort' = rre
  /\ initialGuardResult' = gr /\ initialPermitAuthorized' = pa
  /\ initialPermitBudget' = pb /\ initialPermitLease' = pl

ExecuteSet(k, c, o, tm, ts, nr, un) ==
  /\ executeKind' = k /\ executeCase' = c /\ executeOutcome' = o
  /\ executeTargetMachine' = tm /\ executeTargetSession' = ts
  /\ executeNeedsRecover' = nr /\ executeUnavailable' = un

ReworkSet(k, c, cnt, fv, fk, la, lh, qo, qc, qp, qn, rd) ==
  /\ reworkKind' = k /\ reworkCase' = c /\ reworkCount' = cnt
  /\ reworkFoldVerdict' = fv /\ reworkFoldKind' = fk
  /\ reworkLadderAction' = la /\ reworkLadderHandled' = lh
  /\ reworkQualityOutcome' = qo /\ reworkQualityCount' = qc
  /\ reworkQualityProposal' = qp /\ reworkQualityNext' = qn
  /\ reworkRetryDelivery' = rd

WaitStoreAction(ph, c, res, o, st, rv, stored, listed, adv) ==
  /\ waitKind' = "store" /\ waitCase' = c /\ waitResult' = res
  /\ waitPhase' = ph /\ waitOpen' = o /\ waitStamp' = st
  /\ waitRev' = rv /\ waitStored' = stored /\ waitListed' = listed
  /\ waitAdvanced' = adv
  /\ waitGateError' = "none" /\ waitExample' = "none"
  /\ waitDeadline' = "none" /\ waitTarget' = "none"
  /\ waitReason' = "none" /\ waitEvidence' = "none" /\ waitSkip' = FALSE

WaitGateAction(kind, c, res, err, ex, dl, tg, rs, ev, sk) ==
  /\ waitKind' = kind /\ waitCase' = c /\ waitResult' = res
  /\ waitPhase' = "idle" /\ waitOpen' = FALSE /\ waitStamp' = 0
  /\ waitRev' = 0 /\ waitStored' = 0 /\ waitListed' = 0
  /\ waitAdvanced' = FALSE
  /\ waitGateError' = err /\ waitExample' = ex
  /\ waitDeadline' = dl /\ waitTarget' = tg
  /\ waitReason' = rs /\ waitEvidence' = ev /\ waitSkip' = sk

TurnSet(k, c, sh, o, pat, rd, ed, red, ot, ost, oa) ==
  /\ turnKind' = k /\ turnCase' = c /\ turnShadowResult' = sh
  /\ turnOutcome' = o /\ turnPattern' = pat
  /\ turnRoundsDistinct' = rd /\ turnEvidenceDistinct' = ed
  /\ turnRedacted' = red /\ turnOwnerText' = ot
  /\ turnOwnerStarter' = ost /\ turnOwnerAllowed' = oa

SettledSet(k, c, cl, own, el, cr, sf, sk, ob) ==
  /\ settledKind' = k /\ settledCase' = c /\ settledClass' = cl
  /\ settledOwn' = own /\ settledEligible' = el
  /\ settledCriteria' = cr /\ settledSinceFound' = sf
  /\ settledSinceKind' = sk /\ settledObserveOutcome' = ob

EvidenceSet(ph, c, o, m, hs, hr, tk, rk, ra, bl, un) ==
  /\ evidencePhase' = ph /\ evidenceCase' = c
  /\ evidenceOutcome' = o /\ evidenceMatch' = m
  /\ evidenceHasServed' = hs /\ evidenceHasRequest' = hr
  /\ evidenceTargetKind' = tk /\ evidenceRecordKey' = rk
  /\ evidenceRecordAction' = ra /\ evidenceBlocked' = bl
  /\ evidenceUnavailable' = un

RulesSet(c, o, r) ==
  /\ rulesCase' = c /\ rulesOutcome' = o /\ rulesReason' = r

(* ---------------------------------------------------------------------------
   Lease actions (lease.go Lease: fencing, exclusivity, transfer, advance)
   --------------------------------------------------------------------------- *)

LeaseReject(c) ==
  /\ component = "lease"
  /\ c \in LeaseRejectCases
  /\ leasePhase' = "rejected" /\ leaseCase' = c
  /\ leaseOwner' = IF c = "zero_owner" THEN "none" ELSE "old"
  /\ leaseVersion' = "r1" /\ leaseReqs' = "q1" /\ leasePending' = ""
  /\ leaseUsedKey1' = FALSE /\ leaseUsedKey2' = FALSE
  /\ leaseRunCalls' = 0 \* rejected precondition never runs
  /\ leaseProposal' = "route" /\ leaseOutcome' = "rejected"
  /\ FramesExceptLease

LeaseExecuteOK ==
  /\ component = "lease" /\ leasePhase = "idle"
  /\ leasePhase' = "committed" /\ leaseCase' = "route_ok"
  /\ leaseOwner' = "old" \* non-handoff keeps owner
  /\ leaseVersion' = "r1" /\ leaseReqs' = "q1" /\ leasePending' = ""
  /\ leaseUsedKey1' = TRUE /\ leaseUsedKey2' = FALSE
  /\ leaseRunCalls' = 1 /\ leaseProposal' = "route"
  /\ leaseOutcome' = "committed"
  /\ FramesExceptLease

LeaseExecuteOKHandoff ==
  /\ component = "lease" /\ leasePhase = "idle"
  /\ leasePhase' = "committed" /\ leaseCase' = "handoff_ok"
  /\ leaseOwner' = "new" \* handoff transfers ownership
  /\ leaseVersion' = "r1" /\ leaseReqs' = "q1" /\ leasePending' = ""
  /\ leaseUsedKey1' = FALSE /\ leaseUsedKey2' = TRUE
  /\ leaseRunCalls' = 1 /\ leaseProposal' = "handoff"
  /\ leaseOutcome' = "committed"
  /\ FramesExceptLease

LeaseExecuteRunError ==
  /\ component = "lease" /\ leasePhase = "idle"
  /\ leasePhase' = "fenced" /\ leaseCase' = "run_error"
  /\ leaseOwner' = "old" /\ leaseVersion' = "r1" /\ leaseReqs' = "q1"
  /\ leasePending' = "key2" \* uncertain transfer stays fenced
  /\ leaseUsedKey1' = FALSE /\ leaseUsedKey2' = TRUE
  /\ leaseRunCalls' = 1 /\ leaseProposal' = "handoff"
  /\ leaseOutcome' = "run_error"
  /\ FramesExceptLease

LeaseExecuteNextInvalid(c) ==
  /\ component = "lease"
  /\ c \in LeaseNextInvalidCases
  /\ leasePhase' = "fenced" /\ leaseCase' = c
  /\ leaseOwner' = "old" /\ leaseVersion' = "r1" /\ leaseReqs' = "q1"
  /\ leasePending' = IF c = "route_changed_owner" THEN "key1" ELSE "key2"
  /\ leaseUsedKey1' = (c = "route_changed_owner")
  /\ leaseUsedKey2' = (c /= "route_changed_owner")
  /\ leaseRunCalls' = 1
  /\ leaseProposal' = IF c = "route_changed_owner" THEN "route" ELSE "handoff"
  /\ leaseOutcome' = "next_invalid"
  /\ FramesExceptLease

LeaseDuplicate ==
  /\ component = "lease" /\ leasePhase = "committed"
  /\ leasePhase' = "committed" /\ leaseCase' = "duplicate_key"
  /\ leaseOwner' = leaseOwner /\ leaseVersion' = leaseVersion
  /\ leaseReqs' = leaseReqs /\ leasePending' = leasePending
  /\ leaseUsedKey1' = leaseUsedKey1 /\ leaseUsedKey2' = leaseUsedKey2
  /\ leaseRunCalls' = leaseRunCalls /\ leaseProposal' = leaseProposal
  /\ leaseOutcome' = "rejected" \* duplicate never runs again
  /\ FramesExceptLease

LeaseRetryAfterFence ==
  /\ component = "lease" /\ leasePhase = "fenced"
  /\ leasePhase' = "fenced" /\ leaseCase' = "pending_fence"
  /\ leaseOwner' = leaseOwner /\ leaseVersion' = leaseVersion
  /\ leaseReqs' = leaseReqs
  /\ leasePending' = leasePending \* fence holds until reconciliation
  /\ leaseUsedKey1' = leaseUsedKey1 /\ leaseUsedKey2' = leaseUsedKey2
  /\ leaseRunCalls' = leaseRunCalls /\ leaseProposal' = leaseProposal
  /\ leaseOutcome' = "rejected"
  /\ FramesExceptLease

LeaseAdvance ==
  /\ component = "lease"
  /\ leasePhase \in {"idle", "committed", "fenced"}
  /\ leasePhase' = "advanced"
  /\ leaseCase' = CASE leasePhase = "idle" -> "advance_idle"
       [] leasePhase = "committed" -> "advance_after_commit"
       [] OTHER -> "advance_fenced"
  /\ leaseOwner' = leaseOwner
  /\ leaseVersion' = "r2" \* new requirements invalidate old version
  /\ leaseReqs' = "q2"
  /\ leasePending' = leasePending /\ leaseUsedKey1' = leaseUsedKey1
  /\ leaseUsedKey2' = leaseUsedKey2 /\ leaseRunCalls' = leaseRunCalls
  /\ leaseProposal' = leaseProposal /\ leaseOutcome' = "advanced"
  /\ FramesExceptLease

LeaseStaleRecover ==
  /\ component = "lease" /\ ~Strict /\ leasePhase = "fenced"
  /\ leasePhase' = "committed" /\ leaseCase' = "stale_recover"
  /\ leaseOwner' = "old" /\ leaseVersion' = leaseVersion
  /\ leaseReqs' = leaseReqs
  /\ leasePending' = "" \* ablation: clears fence without ownership read
  /\ leaseUsedKey1' = leaseUsedKey1 /\ leaseUsedKey2' = leaseUsedKey2
  /\ leaseRunCalls' = leaseRunCalls /\ leaseProposal' = leaseProposal
  /\ leaseOutcome' = "committed"
  /\ FramesExceptLease

(* ---------------------------------------------------------------------------
   Plan actions (plan.go + plancheck schema/dispatch gates)
   --------------------------------------------------------------------------- *)

EvalPlanKind(c) ==
  /\ component = "plan" /\ c \in PlanKindCases
  /\ PlanSet("kind", c, PlanKindResult(c), \* saved plan kind table
             FALSE, "none", "none", "none", FALSE)
  /\ FramesExceptPlan

EvalPlanLocked(c) ==
  /\ component = "plan" /\ c \in PlanLockedCases
  /\ PlanSet("locked", c, "none", PlanLockedSpec(c), \* explicit placement locks
             "none", "none", "none", FALSE)
  /\ FramesExceptPlan

EvalSchema(c) ==
  /\ component = "plan" /\ c \in PlanSchemaCases
  /\ PlanSet("schema", c, "none", FALSE,
             PlanSchemaSpec(c), \* task plan schema gate
             "none", "none", FALSE)
  /\ FramesExceptPlan

EvalPlanTypes(c) ==
  /\ component = "plan" /\ c \in PlanTypeCases
  /\ PlanSet("types", c, "none", FALSE, "none",
             PlanTypeSpec(c), \* task_type round-trip
             "none", FALSE)
  /\ FramesExceptPlan

EvalUsageSwitch(c) ==
  /\ component = "plan" /\ c \in PlanUsageCases
  /\ PlanSet("usage", c, "none", FALSE, "none", "none",
             PlanUsageResultSpec(c), \* usage_task_outcomes switch
             PlanUsageFlagSpec(c))
  /\ FramesExceptPlan

(* ---------------------------------------------------------------------------
   Control actions (control.go Validate/Apply/Match, config.go Parse/Prepare)
   --------------------------------------------------------------------------- *)

EvalValidate(c) ==
  /\ component = "control" /\ c \in ControlValidateCases
  /\ controlKind' = "validate" /\ controlCase' = c
  /\ controlOutcome' = IF c \in ControlValidateAcceptedCases THEN "accepted" ELSE "rejected" \* validate table
  /\ controlCommitKey' = "none" /\ controlMatchResult' = "none"
  /\ FramesExceptControl

EvalApply(c) ==
  /\ component = "control" /\ c \in ControlApplyCases
  /\ ControlSet("apply", c, ControlApplyOutcomeSpec(c), \* apply gate table
                ControlApplyKeySpec(c), "none")
  /\ FramesExceptControl

EvalMatch(c) ==
  /\ component = "control" /\ c \in ControlMatchCases
  /\ ControlSet("match", c, "none", "none",
                ControlMatchResultSpec(c)) \* receipt match table
  /\ FramesExceptControl

EvalParse(c) ==
  /\ component = "control" /\ c \in ControlParseCases
  /\ controlKind' = "parse" /\ controlCase' = c
  /\ controlOutcome' = IF c \in ControlParseAcceptedCases THEN "accepted" ELSE "rejected" \* strict config parse
  /\ controlCommitKey' = "none" /\ controlMatchResult' = "none"
  /\ FramesExceptControl

EvalPrepare(c) ==
  /\ component = "control" /\ c \in ControlPrepareCases
  /\ ControlSet("prepare", c, ControlPrepareOutcomeSpec(c), \* prepare mode change
                "none", "none")
  /\ FramesExceptControl

(* ---------------------------------------------------------------------------
   Signal action (signal.go ExecutionSnapshot)
   --------------------------------------------------------------------------- *)

EvalExecutionSnapshot(c) ==
  /\ component = "signal" /\ c \in SignalCases
  /\ SignalSet(c,
               IF c \in SignalRejectCases THEN "rejected" ELSE "accepted",
               SignalSignalSpec(c), \* signal vocabulary
               c \in SignalLockedCases, \* lock rule
               c = "stalled_confirmed", \* stall confirmation
               c \in SignalHasFailuresCases, \* failures present
               SignalFailuresSpec(c))
  /\ FramesExceptSignal

(* ---------------------------------------------------------------------------
   Initial actions (initial.go + live_initial.go)
   --------------------------------------------------------------------------- *)

EvalRole(c) ==
  /\ component = "initial" /\ c \in InitialRoleCases
  /\ InitialSet("role", c, InitialRoleSpec(c), \* role projection
                FALSE, 0, "none", "none", "none", "none", "none", "none",
                "none", FALSE, FALSE, FALSE, "none")
  /\ FramesExceptInitial

EvalInitial(c) ==
  /\ component = "initial" /\ c \in InitialCases
  /\ InitialSet("initial", c, "none",
                InitialLockedSpec(c), \* route projection and lock
                InitialCountSpec(c), InitialFirstSpec(c),
                InitialSecondSpec(c), "none", "none", "none", "none",
                "none", FALSE, FALSE, FALSE, "none")
  /\ FramesExceptInitial

EvalResolveInitialRoute(c) ==
  /\ component = "initial" /\ c \in InitialResolveCases
  /\ InitialSet("resolve", c, "none", FALSE, 0, "none", "none",
                InitialResolveOutcomeSpec(c), \* resolve alias
                InitialResolveRoleSpec(c), InitialResolveRouteSpec(c),
                InitialResolveModelSpec(c), InitialResolveEffortSpec(c),
                FALSE, FALSE, FALSE, "none")
  /\ FramesExceptInitial

EvalStartObserveGuard(c) ==
  /\ component = "initial" /\ c \in InitialGuardCases
  /\ InitialSet("guard", c, "none", FALSE, 0, "none", "none",
                "none", "none", "none", "none", "none",
                c \in InitialGuardTrueCases, \* start observe guard
                FALSE, FALSE, "none")
  /\ FramesExceptInitial

EvalInitialPermit(c) ==
  /\ component = "initial" /\ c \in InitialPermitCases
  /\ InitialSet("permit", c, "none", FALSE, 0, "none", "none",
                "none", "none", "none", "none", "none", FALSE,
                c \in InitialPermitAuthorizedCases, \* initial permit authorized
                TRUE, "attempt")
  /\ FramesExceptInitial

(* ---------------------------------------------------------------------------
   Execute actions (execute.go gates)
   --------------------------------------------------------------------------- *)

EvalEvaluate(c) ==
  /\ component = "execute" /\ c \in ExecuteEvaluateCases
  /\ ExecuteSet("evaluate", c, ExecuteEvaluateOutcomeSpec(c), \* evaluate outcome
                "none", "none", FALSE, FALSE)
  /\ FramesExceptExecute

EvalHandoffTarget(c) ==
  /\ component = "execute" /\ c \in ExecuteHandoffTargetCases
  /\ ExecuteSet("handofftarget", c,
                ExecuteHandoffTargetOutcomeSpec(c), \* handoff target gate
                IF c = "accepted_ok" THEN "box" ELSE "none",
                IF c = "accepted_ok" THEN "next" ELSE "none",
                FALSE, FALSE)
  /\ FramesExceptExecute

EvalNeedsRecover(c) ==
  /\ component = "execute" /\ c \in ExecuteNeedsRecoverCases
  /\ ExecuteSet("needsrecover", c, "none", "none", "none",
                c = "needs", \* needs recover predicate
                FALSE)
  /\ FramesExceptExecute

EvalRecoveredHandoff(c) ==
  /\ component = "execute" /\ c \in ExecuteRecoverCases
  /\ ExecuteSet("recovered", c, ExecuteRecoverOutcomeSpec(c), \* recovery result
                "none", "none", FALSE, ExecuteRecoverUnavailableSpec(c))
  /\ FramesExceptExecute

EvalReserve(c) ==
  /\ component = "execute" /\ c \in ExecuteReserveCases
  /\ ExecuteSet("reserve", c, ExecuteReserveOutcomeSpec(c), \* reserve gate
                "none", "none", FALSE, FALSE)
  /\ FramesExceptExecute

(* ---------------------------------------------------------------------------
   Rework actions (rework.go + samples.go Quality/QualityNext)
   --------------------------------------------------------------------------- *)

EvalKeepReworkRounds(c) ==
  /\ component = "rework" /\ c \in ReworkKeepCases
  /\ ReworkSet("keep", c, ReworkKeepCountSpec(c), \* keep rework rounds
               "none", "none", "none", FALSE, "none", 0, "none", FALSE,
               FALSE)
  /\ FramesExceptRework

EvalLadderHistory(c) ==
  /\ component = "rework" /\ c \in ReworkLadderCases
  /\ ReworkSet("ladder", c, 0,
               ReworkFoldVerdictSpec(c), ReworkFoldKindSpec(c), \* ladder history
               "none", FALSE, "none", 0, "none", FALSE, FALSE)
  /\ FramesExceptRework

EvalQuality(c) ==
  /\ component = "rework" /\ c \in ReworkQualityCases
  /\ ReworkSet("quality", c, 0, "none", "none", "none", FALSE,
               IF c \in ReworkQualityAcceptedCases THEN "accepted" ELSE "rejected",
               ReworkQualityCountSpec(c), ReworkQualityProposalSpec(c), \* quality cap
               FALSE, FALSE)
  /\ FramesExceptRework

EvalQualityNext(c) ==
  /\ component = "rework" /\ c \in ReworkQualityNextCases
  /\ ReworkSet("qualitynext", c, 0, "none", "none", "none", FALSE,
               "none", 0, "none", c = "next_true", FALSE)
  /\ FramesExceptRework

EvalEscalate(c) ==
  /\ component = "rework" /\ c \in ReworkEscalateCases
  /\ ReworkSet("escalate", c, 0, "none", "none",
               ReworkEscalateActionSpec(c), \* escalation ladder
               ReworkEscalateHandledSpec(c), "none", 0, "none", FALSE,
               ReworkEscalateRetryDeliverySpec(c))
  /\ FramesExceptRework

(* ---------------------------------------------------------------------------
   Wait actions (waits.go WaitStore + waitcheck + background_park + background)
   --------------------------------------------------------------------------- *)

WaitInsertOK ==
  /\ component = "wait"
  /\ WaitStoreAction("stored", "insert_ok", "inserted",
                     TRUE, 1, 1, 1, 0, FALSE) \* one registration wins
  /\ FramesExceptWait

WaitInsertReject(c) ==
  /\ component = "wait"
  /\ c \in {"bad_key", "zero_stamp", "closed_record", "nil_record"}
  /\ WaitStoreAction("rejected", c, "rejected",
                     FALSE, 0, 0, 0, 0, FALSE) \* invalid insert rejected
  /\ FramesExceptWait

WaitListReject ==
  /\ component = "wait"
  /\ WaitStoreAction("rejected", "list_bad_row", "rejected",
                     FALSE, 0, 0, 0, 0, FALSE) \* malformed row rejected
  /\ FramesExceptWait

WaitLoadMissing ==
  /\ component = "wait"
  /\ WaitStoreAction("idle", "load_missing", "missing",
                     FALSE, 0, 0, 0, 0, FALSE) \* absent wait record
  /\ FramesExceptWait

WaitLoadBadKey ==
  /\ component = "wait"
  /\ WaitStoreAction("idle", "load_bad_key", "rejected",
                     FALSE, 0, 0, 0, 0, FALSE) \* bad wait key rejected
  /\ FramesExceptWait

WaitDuplicate ==
  /\ component = "wait" /\ waitKind = "store" /\ waitPhase = "stored"
  /\ WaitStoreAction("stored", "duplicate", "duplicate",
                     TRUE, 1, 1, 1, 0, FALSE) \* duplicate keeps revision
  /\ FramesExceptWait

WaitUpdateOK ==
  /\ component = "wait" /\ waitKind = "store" /\ waitPhase = "stored"
  /\ WaitStoreAction("closed", "update_ok", "updated",
                     FALSE, 2, 2, 1, 0, TRUE) \* CAS update advances and closes
  /\ FramesExceptWait

WaitUpdateForcesAdvance ==
  /\ component = "wait" /\ waitKind = "store" /\ waitPhase = "stored"
  /\ WaitStoreAction("closed", "update_forces_advance", "updated",
                     FALSE, 2, 2, 1, 0, TRUE) \* stamp forced strictly after
  /\ FramesExceptWait

WaitUpdateUnchanged ==
  /\ component = "wait" /\ waitKind = "store" /\ waitPhase = "stored"
  /\ WaitStoreAction("stored", "update_unchanged", "noop",
                     TRUE, 1, 1, 1, 0, FALSE) \* unchanged mutation no-op
  /\ FramesExceptWait

WaitUpdateExpectMismatch ==
  /\ component = "wait" /\ waitKind = "store" /\ waitPhase = "stored"
  /\ WaitStoreAction("stored", "update_expect_mismatch", "noop",
                     TRUE, 1, 1, 1, 0, FALSE) \* stale stamp no-op
  /\ FramesExceptWait

WaitUpdateLostCAS ==
  /\ component = "wait" /\ waitKind = "store" /\ waitPhase = "stored"
  /\ WaitStoreAction("stored", "update_lost_cas", "lost_cas",
                     TRUE, 1, 1, 1, 0, FALSE) \* CAS loser reloads current
  /\ FramesExceptWait

WaitUpdateClosedNoop ==
  /\ component = "wait" /\ waitKind = "store" /\ waitPhase = "closed"
  /\ WaitStoreAction("closed", "update_closed_noop", "noop",
                     FALSE, 2, 2, 1, 0, TRUE) \* closed record no-op
  /\ FramesExceptWait

WaitListOpen ==
  /\ component = "wait" /\ waitKind = "store" /\ waitPhase = "stored"
  /\ WaitStoreAction("stored", "list_open", "open_listed",
                     TRUE, 1, 1, 1, 1, FALSE) \* open row listed
  /\ FramesExceptWait

WaitListClosed ==
  /\ component = "wait" /\ waitKind = "store" /\ waitPhase = "closed"
  /\ WaitStoreAction("closed", "list_skips_closed", "closed_skipped",
                     FALSE, 2, 2, 1, 0, TRUE) \* closed rows skipped
  /\ FramesExceptWait

WaitLoadOK ==
  /\ component = "wait" /\ waitKind = "store" /\ waitPhase = "stored"
  /\ WaitStoreAction("stored", "load_ok", "loaded",
                     TRUE, 1, 1, 1, 0, FALSE) \* stored record loads
  /\ FramesExceptWait

WaitLoadMismatch ==
  /\ component = "wait" /\ waitKind = "store" /\ waitPhase = "stored"
  /\ WaitStoreAction("stored", "load_mismatch", "rejected",
                     TRUE, 1, 1, 1, 0, FALSE) \* mismatched id rejected
  /\ FramesExceptWait

EvalWaitRegister(c) ==
  /\ component = "wait" /\ c \in WaitRegisterCases
  /\ WaitGateAction("register", c, WaitRegisterResultSpec(c), \* waitcheck registration
                    WaitRegisterErrorSpec(c), WaitRegisterExampleSpec(c),
                    WaitRegisterDeadlineSpec(c), "none", "none", "none",
                    FALSE)
  /\ FramesExceptWait

EvalPark(c) ==
  /\ component = "wait" /\ c \in WaitParkCases
  /\ WaitGateAction("park", c, WaitParkResultSpec(c), "none", "none",
                    WaitParkDeadlineSpec(c), \* background park deadline
                    IF c = "invalid_until" THEN "none" ELSE "background_task:job1",
                    WaitParkReasonSpec(c),
                    IF c = "invalid_until" THEN "none" ELSE "raw", \* park evidence keeps raw reason
                    FALSE)
  /\ FramesExceptWait

EvalAdmit(c) ==
  /\ component = "wait" /\ c \in WaitAdmitCases
  /\ WaitGateAction("admit", c, WaitAdmitResultSpec(c), \* background admit gate
                    "none", "none", "none", "none", "none", "none", FALSE)
  /\ FramesExceptWait

EvalHit(c) ==
  /\ component = "wait" /\ c \in WaitHitCases
  /\ WaitGateAction("hit", c, WaitHitResultSpec(c), \* background hit proof
                    "none", "none", "none", "none", "none", "none", FALSE)
  /\ FramesExceptWait

EvalReceive(c) ==
  /\ component = "wait" /\ c \in WaitReceiveCases
  /\ WaitGateAction("receive", c, WaitReceiveResultSpec(c), \* wake receipt gate
                    "none", "none", "none", "none", "none", "none", FALSE)
  /\ FramesExceptWait

EvalSweep(c) ==
  /\ component = "wait" /\ c \in WaitSweepCases
  /\ WaitGateAction("sweep", c, WaitSweepResultSpec(c), \* background sweep branch
                    "none", "none", "none", "none", "none", "none",
                    c = "error_skip")
  /\ FramesExceptWait

EvalComplete(c) ==
  /\ component = "wait" /\ c \in WaitCompleteCases
  /\ WaitGateAction("complete", c,
                    IF c = "not_found" THEN "noop" ELSE "accepted", \* background completion
                    "none", "none", "none", "none", "none", "none", FALSE)
  /\ FramesExceptWait

(* ---------------------------------------------------------------------------
   Turn actions (turn.go Turn/ShadowProject + ownerwords.go)
   --------------------------------------------------------------------------- *)

EvalShadowProject(c) ==
  /\ component = "turn" /\ c \in TurnShadowCases
  /\ TurnSet("shadow", c, c \in TurnShadowTrueCases, \* shadow project gate
             "none", "none", FALSE, FALSE, FALSE, "none", FALSE, FALSE)
  /\ FramesExceptTurn

EvalTurn(c) ==
  /\ component = "turn" /\ c \in TurnCases
  /\ TurnSet("turn", c, FALSE,
             TurnOutcomeSpec(c), TurnPatternSpec(c), \* turn stall sampling
             c \in TurnPublishedCases, c \in TurnPublishedCases,
             c \in TurnPublishedCases, "none", FALSE, FALSE)
  /\ FramesExceptTurn

EvalOwnerMessageText(c) ==
  /\ component = "turn" /\ c \in TurnOwnerTextCases
  /\ TurnSet("ownertext", c, FALSE, "none", "none", FALSE, FALSE, FALSE,
             TurnOwnerTextSpec(c), FALSE, FALSE) \* owner words text
  /\ FramesExceptTurn

EvalOwnerStarter(c) ==
  /\ component = "turn" /\ c \in TurnStarterCases
  /\ TurnSet("starter", c, FALSE, "none", "none", FALSE, FALSE, FALSE,
             "none", c \in TurnStarterTrueCases, FALSE) \* turn starter
  /\ FramesExceptTurn

EvalOwnerAllowed(c) ==
  /\ component = "turn" /\ c \in TurnAllowedCases
  /\ TurnSet("allowed", c, FALSE, "none", "none", FALSE, FALSE, FALSE,
             "none", FALSE, c \in TurnAllowedTrueCases) \* owner words allowed
  /\ FramesExceptTurn

(* ---------------------------------------------------------------------------
   Settled actions (settled.go + class.go)
   --------------------------------------------------------------------------- *)

EvalConversationClass(c) ==
  /\ component = "settled" /\ c \in SettledClassCases
  /\ SettledSet("class", c, SettledClassSpec(c), \* conversation class
                FALSE, FALSE, "none", FALSE, "none", "none")
  /\ FramesExceptSettled

EvalOwnAgents(c) ==
  /\ component = "settled" /\ c \in SettledOwnCases
  /\ SettledSet("own", c, "none",
                c \in SettledOwnTrueCases, \* single-agent ownership
                FALSE, "none", FALSE, "none", "none")
  /\ FramesExceptSettled

EvalEligible(c) ==
  /\ component = "settled" /\ c \in SettledEligibleCases
  /\ SettledSet("eligible", c, "none", FALSE,
                c = "eligible_ok", \* eligible shadow candidate
                "none", FALSE, "none", "none")
  /\ FramesExceptSettled

EvalCriteria(c) ==
  /\ component = "settled" /\ c \in SettledCriteriaCases
  /\ SettledSet("criteria", c, "none", FALSE, FALSE,
                SettledCriteriaSpec(c), \* executor criteria
                FALSE, "none", "none")
  /\ FramesExceptSettled

EvalActiveSince(c) ==
  /\ component = "settled" /\ c \in SettledSinceCases
  /\ SettledSet("since", c, "none", FALSE, FALSE, "none",
                SettledSinceFoundSpec(c), \* active since anchor
                SettledSinceKindSpec(c), "none")
  /\ FramesExceptSettled

EvalObserveSettled(c) ==
  /\ component = "settled" /\ c \in SettledObserveCases
  /\ SettledSet("observe", c, "none", FALSE, FALSE, "none", FALSE, "none",
                SettledObserveOutcomeSpec(c)) \* observe settled gate
  /\ FramesExceptSettled

(* ---------------------------------------------------------------------------
   Evidence/binding actions (evidence.go, binding.go, plancheck gates)
   --------------------------------------------------------------------------- *)

EvalEvidence(c) ==
  /\ component = "evidence" /\ c \in EvidenceCases
  /\ EvidenceSet("evidence", c,
                 IF c \in EvidenceInvalidCases THEN "invalid" ELSE "valid",
                 IF c \in EvidenceValidCases THEN EvidenceMatchSpec(c) ELSE "none",
                 c \in EvidenceServedCases, c \in EvidenceRequestCases,
                 "none", "none", "none", FALSE, FALSE)
  /\ FramesExceptEvidence

EvalEvidenceMatch(c) ==
  /\ component = "evidence" /\ c \in EvidenceMatchCases
  /\ EvidenceSet("match", c, "none", EvidenceMatchResultSpec(c), \* receipt match
                 FALSE, FALSE, "none", "none", "none", FALSE, FALSE)
  /\ FramesExceptEvidence

EvalStartTarget(c) ==
  /\ component = "evidence" /\ c \in EvidenceStartTargetCases
  /\ EvidenceSet("starttarget", c, "none", "none", FALSE, FALSE,
                 EvidenceStartTargetKindSpec(c), \* start receipt target
                 "none", "none", FALSE, FALSE)
  /\ FramesExceptEvidence

EvalRecord(c) ==
  /\ component = "evidence" /\ c \in EvidenceRecordCases
  /\ EvidenceSet("record", c, EvidenceRecordOutcomeSpec(c), "none",
                 FALSE, FALSE, "none", EvidenceRecordKeySpec(c),
                 EvidenceRecordActionSpec(c), FALSE, FALSE) \* record binding
  /\ FramesExceptEvidence

EvalRetry(c) ==
  /\ component = "evidence" /\ c \in EvidenceRetryCases
  /\ EvidenceSet("retry", c, EvidenceRetryOutcomeSpec(c), "none", \* retry context
                 FALSE, FALSE, "none", "none", "none", FALSE, FALSE)
  /\ FramesExceptEvidence

EvalBindGate(c) ==
  /\ component = "evidence" /\ c \in EvidenceBindGateCases
  /\ EvidenceSet("bindgate", c, EvidenceBindGateOutcomeSpec(c), "none",
                 FALSE, FALSE, "none", EvidenceBindGateKeySpec(c),
                 EvidenceBindGateActionSpec(c), FALSE, FALSE) \* binding gates
  /\ FramesExceptEvidence

EvalTransfer(c) ==
  /\ component = "evidence" /\ c \in EvidenceTransferCases
  /\ EvidenceSet("transfer", c, EvidenceTransferOutcomeSpec(c), "none",
                 FALSE, FALSE, "none", "none", "none",
                 EvidenceTransferBlockedSpec(c), \* transfer fences
                 EvidenceTransferUnavailableSpec(c))
  /\ FramesExceptEvidence

(* ---------------------------------------------------------------------------
   Rules action (rules.go ValidateRules)
   --------------------------------------------------------------------------- *)

EvalRules(c) ==
  /\ component = "rules" /\ c \in RulesCases
  /\ RulesSet(c,
              IF c \in RulesAcceptedCases THEN "accepted" ELSE "rejected",
              RulesReasonSpec(c)) \* policy validation
  /\ FramesExceptRules

(* Always-enabled stuttering step keeps every terminal state live. *)
Idle == UNCHANGED vars

Next ==
  \/ \E c \in LeaseRejectCases : LeaseReject(c)
  \/ LeaseExecuteOK
  \/ LeaseExecuteOKHandoff
  \/ LeaseExecuteRunError
  \/ \E c \in LeaseNextInvalidCases : LeaseExecuteNextInvalid(c)
  \/ LeaseDuplicate
  \/ LeaseRetryAfterFence
  \/ LeaseAdvance
  \/ LeaseStaleRecover
  \/ \E c \in PlanKindCases : EvalPlanKind(c)
  \/ \E c \in PlanLockedCases : EvalPlanLocked(c)
  \/ \E c \in PlanSchemaCases : EvalSchema(c)
  \/ \E c \in PlanTypeCases : EvalPlanTypes(c)
  \/ \E c \in PlanUsageCases : EvalUsageSwitch(c)
  \/ \E c \in ControlValidateCases : EvalValidate(c)
  \/ \E c \in ControlApplyCases : EvalApply(c)
  \/ \E c \in ControlMatchCases : EvalMatch(c)
  \/ \E c \in ControlParseCases : EvalParse(c)
  \/ \E c \in ControlPrepareCases : EvalPrepare(c)
  \/ \E c \in SignalCases : EvalExecutionSnapshot(c)
  \/ \E c \in InitialRoleCases : EvalRole(c)
  \/ \E c \in InitialCases : EvalInitial(c)
  \/ \E c \in InitialResolveCases : EvalResolveInitialRoute(c)
  \/ \E c \in InitialGuardCases : EvalStartObserveGuard(c)
  \/ \E c \in InitialPermitCases : EvalInitialPermit(c)
  \/ \E c \in ExecuteEvaluateCases : EvalEvaluate(c)
  \/ \E c \in ExecuteHandoffTargetCases : EvalHandoffTarget(c)
  \/ \E c \in ExecuteNeedsRecoverCases : EvalNeedsRecover(c)
  \/ \E c \in ExecuteRecoverCases : EvalRecoveredHandoff(c)
  \/ \E c \in ExecuteReserveCases : EvalReserve(c)
  \/ \E c \in ReworkKeepCases : EvalKeepReworkRounds(c)
  \/ \E c \in ReworkLadderCases : EvalLadderHistory(c)
  \/ \E c \in ReworkQualityCases : EvalQuality(c)
  \/ \E c \in ReworkQualityNextCases : EvalQualityNext(c)
  \/ \E c \in ReworkEscalateCases : EvalEscalate(c)
  \/ WaitInsertOK
  \/ \E c \in {"bad_key", "zero_stamp", "closed_record", "nil_record"} :
       WaitInsertReject(c)
  \/ WaitListReject
  \/ WaitLoadMissing
  \/ WaitLoadBadKey
  \/ WaitDuplicate
  \/ WaitUpdateOK
  \/ WaitUpdateForcesAdvance
  \/ WaitUpdateUnchanged
  \/ WaitUpdateExpectMismatch
  \/ WaitUpdateLostCAS
  \/ WaitUpdateClosedNoop
  \/ WaitListOpen
  \/ WaitListClosed
  \/ WaitLoadOK
  \/ WaitLoadMismatch
  \/ \E c \in WaitRegisterCases : EvalWaitRegister(c)
  \/ \E c \in WaitParkCases : EvalPark(c)
  \/ \E c \in WaitAdmitCases : EvalAdmit(c)
  \/ \E c \in WaitHitCases : EvalHit(c)
  \/ \E c \in WaitReceiveCases : EvalReceive(c)
  \/ \E c \in WaitSweepCases : EvalSweep(c)
  \/ \E c \in WaitCompleteCases : EvalComplete(c)
  \/ \E c \in TurnShadowCases : EvalShadowProject(c)
  \/ \E c \in TurnCases : EvalTurn(c)
  \/ \E c \in TurnOwnerTextCases : EvalOwnerMessageText(c)
  \/ \E c \in TurnStarterCases : EvalOwnerStarter(c)
  \/ \E c \in TurnAllowedCases : EvalOwnerAllowed(c)
  \/ \E c \in SettledClassCases : EvalConversationClass(c)
  \/ \E c \in SettledOwnCases : EvalOwnAgents(c)
  \/ \E c \in SettledEligibleCases : EvalEligible(c)
  \/ \E c \in SettledCriteriaCases : EvalCriteria(c)
  \/ \E c \in SettledSinceCases : EvalActiveSince(c)
  \/ \E c \in SettledObserveCases : EvalObserveSettled(c)
  \/ \E c \in EvidenceCases : EvalEvidence(c)
  \/ \E c \in EvidenceMatchCases : EvalEvidenceMatch(c)
  \/ \E c \in EvidenceStartTargetCases : EvalStartTarget(c)
  \/ \E c \in EvidenceRecordCases : EvalRecord(c)
  \/ \E c \in EvidenceRetryCases : EvalRetry(c)
  \/ \E c \in EvidenceBindGateCases : EvalBindGate(c)
  \/ \E c \in EvidenceTransferCases : EvalTransfer(c)
  \/ \E c \in RulesCases : EvalRules(c)
  \/ Idle

NormalNext ==
  \/ LeaseExecuteOK
  \/ LeaseExecuteOKHandoff
  \/ \E c \in {"gate_mismatch", "zero_owner"} : LeaseReject(c)
  \/ \E c \in {"next_empty", "handoff_same_owner"} :
       LeaseExecuteNextInvalid(c)
  \/ \E c \in {"started_development", "started_architecture"} :
       EvalPlanKind(c)
  \/ \E c \in {"none_set", "model_set"} : EvalPlanLocked(c)
  \/ \E c \in {"schema_ok", "missing_task_type_property"} : EvalSchema(c)
  \/ \E c \in {"roundtrip_research", "roundtrip_complex_plan"} :
       EvalPlanTypes(c)
  \/ \E c \in {"enable_true", "enable_empty_preserves_true"} :
       EvalUsageSwitch(c)
  \/ \E c \in {"keep_no_route", "initial_route_ok", "external_wait_ok"} :
       EvalValidate(c)
  \/ \E c \in {"off_skips_commit", "shadow_skips_commit", "route_committed",
               "handoff_committed"} : EvalApply(c)
  \/ \E c \in {"match_exact", "match_want_no_effort"} : EvalMatch(c)
  \/ \E c \in {"mode_off", "mode_shadow_ok", "mode_live_projects_ok"} :
       EvalParse(c)
  \/ \E c \in {"unchanged", "changed"} : EvalPrepare(c)
  \/ \E c \in {"quality_n1_retry", "quality_n2_handoff_escalate",
               "stalled_confirmed", "external"} :
       EvalExecutionSnapshot(c)
  \/ \E c \in {"architecture", "plan", "development"} : EvalRole(c)
  \/ \E c \in {"architecture_two", "review_two_sol_max",
               "plan_seed_astra"} : EvalInitial(c)
  \/ \E c \in {"astra_ok", "sol_max_ok", "seed_ok"} :
       EvalResolveInitialRoute(c)
  \/ \E c \in {"first_try_ok", "all_clear"} : EvalStartObserveGuard(c)
  \/ \E c \in {"unlocked_dev", "all_good"} : EvalInitialPermit(c)
  \/ \E c \in {"shadow_advice_ok", "live_ordinary_committed",
               "live_handoff_ok_committed"} : EvalEvaluate(c)
  \/ \E c \in {"accepted_ok", "nil_handoff"} : EvalHandoffTarget(c)
  \/ \E c \in {"needs", "nil_dispatch_check"} : EvalNeedsRecover(c)
  \/ \E c \in {"recovered_ok", "get_error"} : EvalRecoveredHandoff(c)
  \/ \E c \in {"reserve_ok", "no_interface"} : EvalReserve(c)
  \/ \E c \in {"two_new_cycle", "pure_external", "user_check_continues"} :
       EvalKeepReworkRounds(c)
  \/ \E c \in {"pre_reopen_folded", "quality_defect_marked"} :
       EvalLadderHistory(c)
  \/ \E c \in {"count1_retry", "count2_handoff", "count3_keep"} :
       EvalQuality(c)
  \/ \E c \in {"next_true", "wrong_action"} : EvalQualityNext(c)
  \/ \E c \in {"next_after_reopen", "disabled", "owner_top"} :
       EvalEscalate(c)
  \/ WaitInsertOK
  \/ WaitDuplicate
  \/ WaitUpdateOK
  \/ WaitUpdateForcesAdvance
  \/ WaitUpdateUnchanged
  \/ WaitListOpen
  \/ WaitLoadOK
  \/ \E c \in {"defaults_pr_example_ok", "ambig_reason_only"} :
       EvalWaitRegister(c)
  \/ \E c \in {"explicit_until", "empty_uses_default", "clipped_reason"} :
       EvalPark(c)
  \/ \E c \in {"admit_ok", "mixed"} : EvalAdmit(c)
  \/ \E c \in {"completed_proof_ok", "running"} : EvalHit(c)
  \/ \E c \in {"receive_ok", "replay_same_proof"} : EvalReceive(c)
  \/ \E c \in {"hit_ok", "no_background"} : EvalSweep(c)
  \/ \E c \in {"not_found", "resume_registered"} : EvalComplete(c)
  \/ \E c \in {"mode_shadow_allowed", "mode_off"} : EvalShadowProject(c)
  \/ \E c \in {"repeated_conclusion", "same_action_same_result",
               "mode_off_no_publish"} : EvalTurn(c)
  \/ \E c \in {"valid_hello", "missing_client_id"} : EvalOwnerMessageText(c)
  \/ \E c \in {"owner_latest", "owner_queued_only"} : EvalOwnerStarter(c)
  \/ \E c \in {"prefix_match", "turn_starter_match"} : EvalOwnerAllowed(c)
  \/ \E c \in {"main_match", "leader", "background"} : EvalConversationClass(c)
  \/ \E c \in {"one_active_match", "done_one_active_match"} : EvalOwnAgents(c)
  \/ \E c \in {"eligible_ok", "no_supervision"} : EvalEligible(c)
  \/ \E c \in {"not_owned", "no_supervision", "done_when_present"} :
       EvalCriteria(c)
  \/ \E c \in {"linked_later", "review_later"} : EvalActiveSince(c)
  \/ \E c \in {"followed_observe_ok", "not_followed_observe_turn"} :
       EvalObserveSettled(c)
  \/ \E c \in {"valid_basic", "valid_header_match"} : EvalEvidence(c)
  \/ \E c \in {"exact", "want_no_effort"} : EvalEvidenceMatch(c)
  \/ \E c \in {"usage_enabled_no_op", "usage_enabled_replay_op"} :
       EvalStartTarget(c)
  \/ \E c \in {"start_default_key", "replacement_ok"} : EvalRecord(c)
  \/ \E c \in {"retry_ok", "retry_wrong_action"} : EvalRetry(c)
  \/ \E c \in {"recovered_exact", "enabled_start_binding"} : EvalBindGate(c)
  \/ \E c \in {"competing_one_winner", "recover_then_accept"} :
       EvalTransfer(c)
  \/ \E c \in {"valid_single", "expiry_in_range_ok"} : EvalRules(c)
  \/ Idle

(* ---------------------------------------------------------------------------
   Safety invariants
   --------------------------------------------------------------------------- *)

TypeOK ==
  /\ component \in Components
  /\ leasePhase \in LeaseNoExecCases
  /\ leaseCase \in {"none"} \cup LeaseCases
  /\ leaseOwner \in {"none", "old", "new"}
  /\ leaseVersion \in {"r1", "r2"} /\ leaseReqs \in {"q1", "q2"}
  /\ leasePending \in {"", "key1", "key2"}
  /\ leaseRunCalls \in 0..1
  /\ leaseProposal \in {"none", "route", "handoff"}
  /\ leaseOutcome \in {"none", "rejected", "committed", "run_error",
                       "next_invalid", "advanced"}
  /\ planKind \in {"none", "kind", "locked", "schema", "types", "usage"}
  /\ planCase \in {"none"} \cup PlanKindCases \cup PlanLockedCases \cup
       PlanSchemaCases \cup PlanTypeCases \cup PlanUsageCases
  /\ planKindResult \in {"none", "unknown", "architecture", "complex_plan",
       "plan", "research", "development", "frontend", "review", "visual",
       "diagnose"}
  /\ planSchemaResult \in {"none", "ok", "missing_task_type",
       "missing_field", "bad_enum", "bad_workspace_const"}
  /\ planTypesResult \in {"none", "research", "complex_plan", "unknown"}
  /\ planUsageResult \in {"none", "same", "enabled", "disabled",
       "rejected_untargeted", "rejected_body"}
  /\ controlKind \in {"none", "validate", "apply", "match", "parse",
       "prepare"}
  /\ controlCase \in {"none"} \cup ControlValidateCases \cup
       ControlApplyCases \cup ControlMatchCases \cup ControlParseCases \cup
       ControlPrepareCases
  /\ controlOutcome \in {"none", "accepted", "rejected", "skipped_ok",
       "committed", "unchanged", "changed"}
  /\ controlCommitKey \in {"none", "action_key", "failure_key"}
  /\ controlMatchResult \in {"none", "matched", "mismatch", "unknown"}
  /\ signalCase \in {"none"} \cup SignalCases
  /\ signalOutcome \in {"none", "accepted", "rejected"}
  /\ signalSignal \in {"none", "quality", "stalled", "progress",
       "external", "decision"}
  /\ signalFailures \in 0..3
  /\ initialKind \in {"none", "role", "initial", "resolve", "guard",
       "permit"}
  /\ initialCase \in {"none"} \cup InitialRoleCases \cup InitialCases \cup
       InitialResolveCases \cup InitialGuardCases \cup InitialPermitCases
  /\ initialRoleResult \in {"none", "", "architecture", "core", "dev",
       "review", "design", "diagnose"}
  /\ initialRouteCount \in 0..2
  /\ initialRouteFirst \in {"none", "seed", "neon_xhigh", "neon_medium",
       "neon_high", "astra", "sol_max"}
  /\ initialRouteSecond \in {"none", "astra", "sol_max", "opus_5_5",
       "neon_high"}
  /\ initialResolveOutcome \in {"none", "ok", "rejected"}
  /\ initialResolveRole \in {"none", "dev"}
  /\ initialResolveRoute \in {"none", "astra", "sol_max", "seed"}
  /\ initialResolveModel \in {"none", "codex/gpt-6.3-astra",
       "ade/gpt-6.2-sol", "seed-model"}
  /\ initialResolveEffort \in {"none", "", "medium", "max"}
  /\ initialPermitLease \in {"none", "attempt"}
  /\ executeKind \in {"none", "evaluate", "handofftarget", "needsrecover",
       "recovered", "reserve"}
  /\ executeCase \in {"none"} \cup ExecuteEvaluateCases \cup
       ExecuteHandoffTargetCases \cup ExecuteNeedsRecoverCases \cup
       ExecuteRecoverCases \cup ExecuteReserveCases
  /\ executeOutcome \in {"none", "rejected", "shadow_skipped", "committed",
       "run_error", "accepted", "error", "recovered"}
  /\ executeTargetMachine \in {"none", "box"}
  /\ executeTargetSession \in {"none", "next"}
  /\ reworkKind \in {"none", "keep", "ladder", "quality", "qualitynext",
       "escalate"}
  /\ reworkCase \in {"none"} \cup ReworkKeepCases \cup ReworkLadderCases \cup
       ReworkQualityCases \cup ReworkQualityNextCases \cup
       ReworkEscalateCases
  /\ reworkCount \in 0..3
  /\ reworkFoldVerdict \in {"none", "accepted", "rework"}
  /\ reworkFoldKind \in {"none", "", "repeated_error", "quality_defect",
       "external_input"}
  /\ reworkLadderAction \in {"none", "", "retry", "next", "stay", "owner"}
  /\ reworkQualityOutcome \in {"none", "accepted", "rejected"}
  /\ reworkQualityCount \in 0..3
  /\ reworkQualityProposal \in {"none", "keep", "retry", "handoff"}
  /\ waitKind \in {"none", "store", "register", "park", "admit", "hit",
       "receive", "sweep", "complete"}
  /\ waitCase \in {"none"} \cup WaitStoreCases \cup WaitRegisterCases \cup
       WaitParkCases \cup WaitAdmitCases \cup WaitHitCases \cup
       WaitReceiveCases \cup WaitSweepCases \cup WaitCompleteCases
  /\ waitResult \in {"none", "inserted", "duplicate", "missing",
       "rejected", "updated", "noop", "lost_cas", "open_listed",
       "closed_skipped", "loaded", "error", "accepted", "ok", "hit",
       "miss", "skipped"}
  /\ waitPhase \in {"idle", "stored", "closed", "rejected"}
  /\ waitStamp \in 0..2 /\ waitRev \in 0..2
  /\ waitStored \in 0..1 /\ waitListed \in 0..1
  /\ waitGateError \in {"none", "invalid_condition", "missing_watch_args",
       "ambiguous_watch", "pr_missing", "deploy_missing"}
  /\ waitExample \in {"none", "watch_changed", "watch_any", "pr", "deploy"}
  /\ waitDeadline \in {"none", "explicit", "default", "two_hours"}
  /\ waitTarget \in {"none", "background_task:job1"}
  /\ waitReason \in {"none", "short", "clipped"}
  /\ waitEvidence \in {"none", "raw"}
  /\ turnKind \in {"none", "shadow", "turn", "ownertext", "starter",
       "allowed"}
  /\ turnCase \in {"none"} \cup TurnShadowCases \cup TurnCases \cup
       TurnOwnerTextCases \cup TurnStarterCases \cup TurnAllowedCases
  /\ turnOutcome \in {"none", "published", "no_sample", "error"}
  /\ turnPattern \in {"none", "repeated_conclusion",
       "repeated_promise_unfulfilled", "same_action_same_result"}
  /\ turnOwnerText \in {"none", "", "hello"}
  /\ settledKind \in {"none", "class", "own", "eligible", "criteria",
       "since", "observe"}
  /\ settledCase \in {"none"} \cup SettledClassCases \cup SettledOwnCases \cup
       SettledEligibleCases \cup SettledCriteriaCases \cup
       SettledSinceCases \cup SettledObserveCases
  /\ settledClass \in {"none", "main", "leader", "background_supervisor",
       "scheduled", "other"}
  /\ settledCriteria \in {"none", "nil_true", "done_when_true",
       "nil_false"}
  /\ settledSinceKind \in {"none", "linked", "review"}
  /\ settledObserveOutcome \in {"none", "return_early", "items_only",
       "turn_called"}
  /\ evidencePhase \in {"none", "evidence", "match", "starttarget",
       "record", "retry", "bindgate", "transfer"}
  /\ evidenceCase \in {"none"} \cup EvidenceCases \cup EvidenceMatchCases \cup
       EvidenceStartTargetCases \cup EvidenceRecordCases \cup
       EvidenceRetryCases \cup EvidenceBindGateCases \cup
       EvidenceTransferCases
  /\ evidenceOutcome \in {"none", "valid", "invalid", "matched", "mismatch",
       "unknown", "nil_target", "empty_target", "receipt_target",
       "recorded", "skipped", "error", "delivery_set", "unchanged",
       "accepted", "rejected", "recovered", "unavailable"}
  /\ evidenceMatch \in {"none", "matched", "mismatch", "unknown"}
  /\ evidenceTargetKind \in {"none", "nil", "empty", "filled"}
  /\ evidenceRecordKey \in {"none", "action_key", "start_key",
       "quality_next_key"}
  /\ evidenceRecordAction \in {"none", "start", "quality_next"}
  /\ rulesCase \in {"none"} \cup RulesCases
  /\ rulesOutcome \in {"none", "accepted", "rejected"}
  /\ rulesReason \in {"none", "no_rules", "too_many", "bad_class",
       "duplicate_class", "empty_deny", "unknown_action",
       "message_too_long", "expiry_required", "expiry_past",
       "expiry_too_far"}

LeaseSafe ==
  (component /= "lease") \/
  /\ (leasePhase = "idle" => (
       /\ leaseCase = "none" /\ leaseOwner = "old"
       /\ leaseVersion = "r1" /\ leaseReqs = "q1"
       /\ leasePending = ""
       /\ ~leaseUsedKey1 /\ ~leaseUsedKey2 /\ leaseRunCalls = 0
       /\ leaseProposal = "none" /\ leaseOutcome = "none"))
  /\ (leasePhase = "rejected" => (
       /\ leaseCase \in LeaseRejectCases
       /\ leaseOutcome = "rejected" /\ leaseRunCalls = 0
       /\ leasePending = ""
       /\ leaseVersion = "r1" /\ leaseReqs = "q1"
       /\ leaseProposal = "route"
       /\ ~leaseUsedKey1 /\ ~leaseUsedKey2
       /\ ((leaseCase = "zero_owner") <=> (leaseOwner = "none"))
       /\ (leaseCase /= "zero_owner" => leaseOwner = "old")))
  /\ (leasePhase = "fenced" => (
       /\ leaseCase \in LeaseNextInvalidCases \cup {"run_error",
            "pending_fence"}
       /\ leaseOwner = "old" /\ leasePending /= ""
       /\ leaseVersion = "r1" /\ leaseReqs = "q1"
       /\ leaseRunCalls = 1
       /\ ((leaseCase \in LeaseNextInvalidCases \cup {"run_error"}) => (
             /\ ((leaseCase = "route_changed_owner") => (
                   /\ leasePending = "key1"
                   /\ leaseUsedKey1 /\ ~leaseUsedKey2
                   /\ leaseProposal = "route"))
             /\ ((leaseCase /= "route_changed_owner") => (
                   /\ leasePending = "key2"
                   /\ leaseUsedKey2 /\ ~leaseUsedKey1
                   /\ leaseProposal = "handoff"))
             /\ ((leaseCase = "run_error") => leaseOutcome = "run_error")
             /\ ((leaseCase \in {"next_empty", "handoff_same_owner"}) =>
                   leaseOutcome = "next_invalid")
             /\ ((leaseCase = "route_changed_owner") =>
                   leaseOutcome = "next_invalid")))
       /\ ((leaseCase = "pending_fence") => (
             /\ leaseOutcome = "rejected"
             /\ ((leasePending = "key1" /\ leaseUsedKey1 /\
                  ~leaseUsedKey2 /\ leaseProposal = "route")
              \/ (leasePending = "key2" /\ ~leaseUsedKey1 /\
                  leaseUsedKey2 /\ leaseProposal = "handoff"))))))
  /\ (leasePhase = "committed" => (
       /\ leaseCase \in {"route_ok", "handoff_ok", "duplicate_key",
            "stale_recover"}
       /\ leasePending = "" /\ leaseRunCalls = 1
       /\ ~(leaseUsedKey1 /\ leaseUsedKey2)
       /\ ((leaseCase = "route_ok") => (
             /\ leaseOwner = "old"
             /\ leaseVersion = "r1" /\ leaseReqs = "q1"
             /\ leaseUsedKey1 /\ ~leaseUsedKey2
             /\ leaseProposal = "route" /\ leaseOutcome = "committed"))
       /\ ((leaseCase = "handoff_ok") => (
             /\ leaseOwner = "new"
             /\ leaseVersion = "r1" /\ leaseReqs = "q1"
             /\ ~leaseUsedKey1 /\ leaseUsedKey2
             /\ leaseProposal = "handoff" /\ leaseOutcome = "committed"))
       /\ ((leaseCase = "duplicate_key") => (
             /\ leaseVersion = "r1" /\ leaseReqs = "q1"
             /\ leaseOutcome = "rejected"
             /\ ((leaseOwner = "old" /\ leaseUsedKey1 /\
                  ~leaseUsedKey2 /\ leaseProposal = "route")
              \/ (leaseOwner = "new" /\ ~leaseUsedKey1 /\
                  leaseUsedKey2 /\ leaseProposal = "handoff"))))
       /\ ((leaseCase = "stale_recover") => (
             /\ leaseVersion = "r1" /\ leaseReqs = "q1"
             /\ leaseProposal = "handoff"
             /\ leaseUsedKey2 /\ ~leaseUsedKey1
             /\ leaseOutcome = "committed"))))
  /\ (leasePhase = "advanced" => (
       /\ leaseCase \in {"advance_idle", "advance_after_commit",
            "advance_fenced"}
       /\ leaseVersion = "r2" /\ leaseReqs = "q2"
       /\ leaseOutcome = "advanced"
       /\ ~(leaseUsedKey1 /\ leaseUsedKey2)
       /\ ((leaseCase = "advance_idle") => (
             /\ leaseOwner = "old" /\ leasePending = ""
             /\ ~leaseUsedKey1 /\ ~leaseUsedKey2
             /\ leaseRunCalls = 0 /\ leaseProposal = "none"))
       /\ ((leaseCase = "advance_after_commit") => (
             /\ leasePending = "" /\ leaseRunCalls = 1
             /\ ((leaseOwner = "old" /\ leaseUsedKey1 /\
                  ~leaseUsedKey2 /\ leaseProposal = "route")
              \/ (leaseOwner = "new" /\ ~leaseUsedKey1 /\
                  leaseUsedKey2 /\ leaseProposal = "handoff"))))
       /\ ((leaseCase = "advance_fenced") => (
             /\ leaseOwner = "old" /\ leasePending /= ""
             /\ leaseRunCalls = 1
             /\ ((leasePending = "key1" /\ leaseUsedKey1 /\
                  ~leaseUsedKey2 /\ leaseProposal = "route")
              \/ (leasePending = "key2" /\ ~leaseUsedKey1 /\
                  leaseUsedKey2 /\ leaseProposal = "handoff"))))))
  /\ (* executed handoff never leaves the old owner writable *)
     ((leaseProposal = "handoff" /\ leaseRunCalls = 1) =>
       (leaseOwner = "new" \/ leasePending /= ""))
  /\ (* non-handoff execution keeps the same owner *)
     ((leaseProposal = "route" /\ leaseRunCalls = 1 /\
       leasePending = "") => leaseOwner = "old")
  /\ (* advance invalidates the previous version/requirements pair *)
     (leasePhase = "advanced" =>
       (leaseVersion = "r2" /\ leaseReqs = "q2"))
  /\ (* single-use action keys: never both key lanes consumed *)
     ~(leaseUsedKey1 /\ leaseUsedKey2)

PlanSafe ==
  (component /= "plan") \/
  /\ (planKind = "none" => (
       /\ planCase = "none" /\ planKindResult = "none"
       /\ ~planLockedResult /\ planSchemaResult = "none"
       /\ planTypesResult = "none" /\ planUsageResult = "none"
       /\ ~planUsageFlag))
  /\ (planKind = "kind" => (
       /\ planCase \in PlanKindCases
       /\ (planCase = "started_architecture" =>
             planKindResult = "architecture")
       /\ (planCase = "started_complex_plan" =>
             planKindResult = "complex_plan")
       /\ (planCase = "started_plan" => planKindResult = "plan")
       /\ (planCase = "started_research" => planKindResult = "research")
       /\ (planCase = "started_development" =>
             planKindResult = "development")
       /\ (planCase = "started_frontend" => planKindResult = "frontend")
       /\ (planCase = "started_review" => planKindResult = "review")
       /\ (planCase = "started_visual" => planKindResult = "visual")
       /\ (planCase = "started_diagnose" => planKindResult = "diagnose")
       /\ (planCase \notin PlanKindValidCases =>
             planKindResult = "unknown")
       /\ ~planLockedResult /\ planSchemaResult = "none"
       /\ planTypesResult = "none" /\ planUsageResult = "none"
       /\ ~planUsageFlag))
  /\ (planKind = "locked" => (
       /\ planCase \in PlanLockedCases
       /\ planKindResult = "none"
       /\ (planLockedResult <=> (planCase /= "none_set"))
       /\ planSchemaResult = "none" /\ planTypesResult = "none"
       /\ planUsageResult = "none" /\ ~planUsageFlag))
  /\ (planKind = "schema" => (
       /\ planCase \in PlanSchemaCases
       /\ planKindResult = "none" /\ ~planLockedResult
       /\ (planCase = "schema_ok" => planSchemaResult = "ok")
       /\ (planCase = "missing_task_type_property" =>
             planSchemaResult = "missing_task_type")
       /\ (planCase = "missing_field" =>
             planSchemaResult = "missing_field")
       /\ (planCase = "bad_enum" => planSchemaResult = "bad_enum")
       /\ (planCase = "bad_workspace_const" =>
             planSchemaResult = "bad_workspace_const")
       /\ planTypesResult = "none" /\ planUsageResult = "none"
       /\ ~planUsageFlag))
  /\ (planKind = "types" => (
       /\ planCase \in PlanTypeCases
       /\ planKindResult = "none" /\ ~planLockedResult
       /\ planSchemaResult = "none"
       /\ (planCase = "roundtrip_research" =>
             planTypesResult = "research")
       /\ (planCase = "roundtrip_complex_plan" =>
             planTypesResult = "complex_plan")
       /\ (planCase \in {"roundtrip_missing", "roundtrip_bogus"} =>
             planTypesResult = "unknown")
       /\ planUsageResult = "none" /\ ~planUsageFlag))
  /\ (planKind = "usage" => (
       /\ planCase \in PlanUsageCases
       /\ planKindResult = "none" /\ ~planLockedResult
       /\ planSchemaResult = "none" /\ planTypesResult = "none"
       /\ (planCase = "default_absent" =>
             planUsageResult = "same")
       /\ (planCase = "enable_true" =>
             planUsageResult = "enabled")
       /\ (planCase = "enable_empty_preserves_true" =>
             planUsageResult = "same")
       /\ (planCase = "enable_false" =>
             planUsageResult = "disabled")
       /\ (planCase \in {"reject_untargeted_true",
             "reject_untargeted_after_enabled"} =>
             planUsageResult = "rejected_untargeted")
       /\ (planCase = "reject_body" =>
             planUsageResult = "rejected_body")
       /\ (planUsageFlag <=> (planCase \in {"enable_true",
             "enable_empty_preserves_true",
             "reject_untargeted_after_enabled"}))))

ControlSafe ==
  (component /= "control") \/
  /\ (controlKind = "none" => (
       /\ controlCase = "none" /\ controlOutcome = "none"
       /\ controlCommitKey = "none" /\ controlMatchResult = "none"))
  /\ (controlKind = "validate" => (
       /\ controlCase \in ControlValidateCases
       /\ (controlOutcome = "accepted" <=>
             (controlCase \in ControlValidateAcceptedCases))
       /\ (controlOutcome \in {"accepted", "rejected"})
       /\ controlCommitKey = "none" /\ controlMatchResult = "none"))
  /\ (controlKind = "apply" => (
       /\ controlCase \in ControlApplyCases
       /\ (controlOutcome = "skipped_ok" <=>
             (controlCase \in ControlApplySkippedCases))
       /\ (controlOutcome = "committed" <=>
             (controlCase \in ControlApplyCommittedCases))
       /\ (controlOutcome = "rejected" <=>
             (controlCase \in ControlApplyCases /\
              controlCase \notin ControlApplySkippedCases /\
              controlCase \notin ControlApplyCommittedCases))
       /\ (controlCommitKey = "failure_key" <=>
             (controlCase \in ControlApplyFailureKeyCases))
       /\ (controlCommitKey = "action_key" <=>
             (controlCase \in ControlApplyActionKeyCases))
       /\ ((controlCase \in ControlApplySkippedCases \/
            (controlCase \in ControlApplyCases /\
             controlCase \notin ControlApplySkippedCases /\
             controlCase \notin ControlApplyCommittedCases)) =>
              controlCommitKey = "none")
       /\ controlMatchResult = "none"))
  /\ (controlKind = "match" => (
       /\ controlCase \in ControlMatchCases
       /\ controlOutcome = "none" /\ controlCommitKey = "none"
       /\ (controlMatchResult = "matched" <=>
             (controlCase \in ControlMatchMatchedCases))
       /\ (controlMatchResult = "mismatch" <=>
             (controlCase \in ControlMatchMismatchCases))
       /\ (controlMatchResult = "unknown" <=>
             (controlCase \in ControlMatchUnknownCases))))
  /\ (controlKind = "parse" => (
       /\ controlCase \in ControlParseCases
       /\ (controlOutcome = "accepted" <=>
             (controlCase \in ControlParseAcceptedCases))
       /\ (controlOutcome \in {"accepted", "rejected"})
       /\ controlCommitKey = "none" /\ controlMatchResult = "none"))
  /\ (controlKind = "prepare" => (
       /\ controlCase \in ControlPrepareCases
       /\ (controlOutcome = "unchanged" <=>
             (controlCase \in ControlPrepareUnchangedCases))
       /\ (controlOutcome = "changed" <=> (controlCase = "changed"))
       /\ (controlOutcome = "rejected" <=>
             (controlCase \in {"parse_error", "read_error"}))
       /\ controlCommitKey = "none" /\ controlMatchResult = "none"))

SignalSafe ==
  (component /= "signal") \/
  /\ (signalCase = "none" => (
       /\ signalOutcome = "none" /\ signalSignal = "none"
       /\ ~signalLocked /\ ~signalConfirmed /\ ~signalHasFailures
       /\ signalFailures = 0))
  /\ (signalOutcome = "rejected" => (
       /\ signalCase \in SignalRejectCases
       /\ signalSignal = "none"
       /\ ~signalLocked /\ ~signalConfirmed
       /\ ~signalHasFailures /\ signalFailures = 0))
  /\ (signalOutcome = "accepted" => (
       /\ signalCase \in SignalAcceptedCases
       /\ (signalCase \in SignalQualityCases =>
             signalSignal = "quality")
       /\ (signalCase \in SignalStalledCases =>
             signalSignal = "stalled")
       /\ (signalCase = "progress" => signalSignal = "progress")
       /\ (signalCase = "none_signal" => signalSignal = "none")
       /\ (signalCase = "external" => signalSignal = "external")
       /\ (signalCase = "decision" => signalSignal = "decision")
       /\ (signalLocked <=> (signalCase \in SignalLockedCases))
       /\ ((signalCase \in SignalUnlockedCases) => ~signalLocked)
       /\ (signalConfirmed <=> (signalCase = "stalled_confirmed"))
       /\ (signalHasFailures <=>
             (signalCase \in SignalHasFailuresCases))
       /\ (signalCase = "quality_count_missing" =>
             ~signalHasFailures)
       /\ (signalCase = "quality_n1_retry" =>
             (signalHasFailures /\ signalFailures = 1 /\ ~signalLocked))
       /\ (signalCase = "quality_n2_handoff_escalate" =>
             (signalHasFailures /\ signalFailures = 2 /\ ~signalLocked))
       /\ (signalCase = "quality_n2_handoff_no_escalate" =>
             (signalHasFailures /\ signalFailures = 2 /\ signalLocked))
       /\ (signalCase = "quality_n1_handoff" =>
             (signalHasFailures /\ signalFailures = 1 /\ signalLocked))
       /\ (signalCase = "quality_n2_retry" =>
             (signalHasFailures /\ signalFailures = 2 /\ signalLocked))
       /\ (signalCase = "quality_n3" =>
             (signalHasFailures /\ signalFailures = 3 /\ signalLocked))
       /\ (signalCase = "quality_n0" =>
             (signalHasFailures /\ signalFailures = 0 /\ signalLocked))
       /\ (signalCase = "quality_locked_input" =>
             (signalHasFailures /\ signalFailures = 1 /\ signalLocked))
       /\ (signalCase \in SignalStalledCases => signalLocked)
       /\ (signalCase \in {"progress", "none_signal"} => signalLocked)
       /\ (signalCase \in {"external", "decision"} => ~signalLocked)
       /\ (signalCase /= "stalled_confirmed" => ~signalConfirmed)
       /\ (signalCase \notin SignalQualityCases =>
             (~signalHasFailures /\ signalFailures = 0))))

InitialSafe ==
  (component /= "initial") \/
  /\ (initialKind = "none" => (
       /\ initialCase = "none" /\ initialRoleResult = "none"
       /\ ~initialLocked /\ initialRouteCount = 0
       /\ initialRouteFirst = "none" /\ initialRouteSecond = "none"
       /\ initialResolveOutcome = "none" /\ initialResolveRole = "none"
       /\ initialResolveRoute = "none" /\ initialResolveModel = "none"
       /\ initialResolveEffort = "none" /\ ~initialGuardResult
       /\ ~initialPermitAuthorized /\ ~initialPermitBudget
       /\ initialPermitLease = "none"))
  /\ (initialKind = "role" => (
       /\ initialCase \in InitialRoleCases
       /\ (initialCase = "architecture" =>
             initialRoleResult = "architecture")
       /\ (initialCase = "complex_plan" =>
             initialRoleResult = "architecture")
       /\ (initialCase \in {"plan", "research"} =>
             initialRoleResult = "core")
       /\ (initialCase \in {"development", "frontend",
             "configured_match"} => initialRoleResult = "dev")
       /\ (initialCase = "review" => initialRoleResult = "review")
       /\ (initialCase = "visual" => initialRoleResult = "design")
       /\ (initialCase = "diagnose" => initialRoleResult = "diagnose")
       /\ (initialCase \in {"configured_mismatch", "missing_tier",
             "empty_candidate", "unknown_kind"} =>
             initialRoleResult = "")
       /\ ~initialLocked /\ initialRouteCount = 0
       /\ initialRouteFirst = "none" /\ initialRouteSecond = "none"
       /\ initialResolveOutcome = "none" /\ initialResolveRole = "none"
       /\ initialResolveRoute = "none" /\ initialResolveModel = "none"
       /\ initialResolveEffort = "none" /\ ~initialGuardResult
       /\ ~initialPermitAuthorized /\ ~initialPermitBudget
       /\ initialPermitLease = "none"))
  /\ (initialKind = "initial" => (
       /\ initialCase \in InitialCases
       /\ (initialCase \in InitialLockedCases => (
             /\ initialLocked /\ initialRouteCount = 0
             /\ initialRouteFirst = "none"
             /\ initialRouteSecond = "none"))
       /\ (initialCase = "research_locked_route" => (
             /\ initialLocked /\ initialRouteCount = 1
             /\ initialRouteFirst = "seed"
             /\ initialRouteSecond = "none"))
       /\ (initialCase = "architecture_two" => (
             /\ ~initialLocked /\ initialRouteCount = 2
             /\ initialRouteFirst = "neon_xhigh"
             /\ initialRouteSecond = "astra"))
       /\ (initialCase = "review_two_sol_max" => (
             /\ ~initialLocked /\ initialRouteCount = 2
             /\ initialRouteFirst = "neon_medium"
             /\ initialRouteSecond = "sol_max"))
       /\ (initialCase = "review_first_only" => (
             /\ ~initialLocked /\ initialRouteCount = 1
             /\ initialRouteFirst = "neon_medium"
             /\ initialRouteSecond = "none"))
       /\ (initialCase = "plan_seed_only" => (
             /\ ~initialLocked /\ initialRouteCount = 1
             /\ initialRouteFirst = "seed"
             /\ initialRouteSecond = "none"))
       /\ (initialCase = "plan_seed_astra" => (
             /\ ~initialLocked /\ initialRouteCount = 2
             /\ initialRouteFirst = "seed"
             /\ initialRouteSecond = "astra"))
       /\ (initialCase = "plan_seed_sol_max" => (
             /\ ~initialLocked /\ initialRouteCount = 2
             /\ initialRouteFirst = "seed"
             /\ initialRouteSecond = "sol_max"))
       /\ (initialCase = "dev_second_mismatch" => (
             /\ ~initialLocked /\ initialRouteCount = 1
             /\ initialRouteFirst = "seed"
             /\ initialRouteSecond = "none"))
       /\ (initialCase = "restricted_config_ok" => (
             /\ ~initialLocked /\ initialRouteCount = 2
             /\ initialRouteFirst = "seed"
             /\ initialRouteSecond = "astra"))
       /\ (initialCase = "design_two" => (
             /\ ~initialLocked /\ initialRouteCount = 2
             /\ initialRouteFirst = "neon_high"
             /\ initialRouteSecond = "opus_5_5"))
       /\ (initialCase = "diagnose_two" => (
             /\ ~initialLocked /\ initialRouteCount = 2
             /\ initialRouteFirst = "seed"
             /\ initialRouteSecond = "neon_high"))
       /\ initialRoleResult = "none"
       /\ initialResolveOutcome = "none" /\ initialResolveRole = "none"
       /\ initialResolveRoute = "none" /\ initialResolveModel = "none"
       /\ initialResolveEffort = "none" /\ ~initialGuardResult
       /\ ~initialPermitAuthorized /\ ~initialPermitBudget
       /\ initialPermitLease = "none"))
  /\ (initialKind = "resolve" => (
       /\ initialCase \in InitialResolveCases
       /\ (initialResolveOutcome = "ok" <=>
             (initialCase \in InitialResolveOKCases))
       /\ (initialResolveOutcome = "rejected" <=>
             (initialCase \notin InitialResolveOKCases))
       /\ (initialResolveOutcome = "ok" => (
             /\ initialResolveRole = "dev"
             /\ (initialCase = "astra_ok" => (
                   /\ initialResolveRoute = "astra"
                   /\ initialResolveModel = "codex/gpt-6.3-astra"
                   /\ initialResolveEffort = "medium"))
             /\ (initialCase = "sol_max_ok" => (
                   /\ initialResolveRoute = "sol_max"
                   /\ initialResolveModel = "ade/gpt-6.2-sol"
                   /\ initialResolveEffort = "max"))
             /\ (initialCase = "seed_ok" => (
                   /\ initialResolveRoute = "seed"
                   /\ initialResolveModel = "seed-model"
                   /\ initialResolveEffort = ""))))
       /\ (initialResolveOutcome = "rejected" => (
             /\ initialResolveRole = "none"
             /\ initialResolveRoute = "none"
             /\ initialResolveModel = "none"
             /\ initialResolveEffort = "none"))
       /\ initialRoleResult = "none" /\ ~initialLocked
       /\ initialRouteCount = 0
       /\ initialRouteFirst = "none" /\ initialRouteSecond = "none"
       /\ ~initialGuardResult /\ ~initialPermitAuthorized
       /\ ~initialPermitBudget /\ initialPermitLease = "none"))
  /\ (initialKind = "guard" => (
       /\ initialCase \in InitialGuardCases
       /\ (initialGuardResult <=>
             (initialCase \in InitialGuardTrueCases))
       /\ initialRoleResult = "none" /\ ~initialLocked
       /\ initialRouteCount = 0
       /\ initialRouteFirst = "none" /\ initialRouteSecond = "none"
       /\ initialResolveOutcome = "none" /\ initialResolveRole = "none"
       /\ initialResolveRoute = "none" /\ initialResolveModel = "none"
       /\ initialResolveEffort = "none" /\ ~initialPermitAuthorized
       /\ ~initialPermitBudget /\ initialPermitLease = "none"))
  /\ (initialKind = "permit" => (
       /\ initialCase \in InitialPermitCases
       /\ (initialPermitAuthorized <=>
             (initialCase \in InitialPermitAuthorizedCases))
       /\ initialPermitBudget /\ initialPermitLease = "attempt"
       /\ initialRoleResult = "none" /\ ~initialLocked
       /\ initialRouteCount = 0
       /\ initialRouteFirst = "none" /\ initialRouteSecond = "none"
       /\ initialResolveOutcome = "none" /\ initialResolveRole = "none"
       /\ initialResolveRoute = "none" /\ initialResolveModel = "none"
       /\ initialResolveEffort = "none" /\ ~initialGuardResult))

ExecuteSafe ==
  (component /= "execute") \/
  /\ (executeKind = "none" => (
       /\ executeCase = "none" /\ executeOutcome = "none"
       /\ executeTargetMachine = "none"
       /\ executeTargetSession = "none"
       /\ ~executeNeedsRecover /\ ~executeUnavailable))
  /\ (executeKind = "evaluate" => (
       /\ executeCase \in ExecuteEvaluateCases
       /\ (executeOutcome = "shadow_skipped" <=>
             (executeCase \in ExecuteEvaluateSkippedCases))
       /\ (executeOutcome = "committed" <=>
             (executeCase \in ExecuteEvaluateCommittedCases))
       /\ (executeOutcome = "run_error" <=>
             (executeCase \in ExecuteEvaluateRunErrorCases))
       /\ (executeOutcome = "rejected" <=>
             (executeCase \in ExecuteEvaluateRejectedCases))
       /\ (executeOutcome = "committed" =>
             (executeCase \in ExecuteEvaluateCommittedCases))
       /\ ((executeCase = "live_ordinary_committed") =>
             executeOutcome = "committed")
       /\ ((executeCase = "live_handoff_ok_committed") =>
             executeOutcome = "committed")
       /\ executeTargetMachine = "none"
       /\ executeTargetSession = "none"
       /\ ~executeNeedsRecover /\ ~executeUnavailable))
  /\ (executeKind = "handofftarget" => (
       /\ executeCase \in ExecuteHandoffTargetCases
       /\ (executeOutcome = "accepted" <=>
             (executeCase = "accepted_ok"))
       /\ (executeOutcome = "error" <=> (executeCase = "err"))
       /\ (executeOutcome = "rejected" <=>
             (executeCase \in {"nil_handoff", "status_not_accepted",
                  "target_session_empty", "target_machine_empty"}))
       /\ (executeOutcome = "accepted" => (
             /\ executeTargetMachine = "box"
             /\ executeTargetSession = "next"))
       /\ (executeOutcome /= "accepted" => (
             /\ executeTargetMachine = "none"
             /\ executeTargetSession = "none"))
       /\ ~executeNeedsRecover /\ ~executeUnavailable))
  /\ (executeKind = "needsrecover" => (
       /\ executeCase \in ExecuteNeedsRecoverCases
       /\ (executeNeedsRecover <=> (executeCase = "needs"))
       /\ executeOutcome = "none"
       /\ executeTargetMachine = "none"
       /\ executeTargetSession = "none"
       /\ ~executeUnavailable))
  /\ (executeKind = "recovered" => (
       /\ executeCase \in ExecuteRecoverCases
       /\ (executeOutcome = "recovered" <=>
             (executeCase = "recovered_ok"))
       /\ (executeOutcome = "error" <=>
             (executeCase \in {"recover_error",
                  "store_missing_interface"}))
       /\ (executeOutcome = "rejected" <=>
             (executeCase \in {"get_error", "get_nil"}))
       /\ (executeUnavailable <=>
             (executeCase \in {"get_error", "get_nil"}))
       /\ (executeOutcome = "recovered" => ~executeUnavailable)
       /\ executeTargetMachine = "none"
       /\ executeTargetSession = "none"
       /\ ~executeNeedsRecover))
  /\ (executeKind = "reserve" => (
       /\ executeCase \in ExecuteReserveCases
       /\ (executeOutcome = "accepted" <=>
             (executeCase = "reserve_ok"))
       /\ (executeOutcome = "error" <=>
             (executeCase \in {"requirements_err", "check_err"}))
       /\ (executeOutcome = "rejected" <=>
             (executeCase \in {"no_interface", "check_nil",
                  "brief_empty", "run_nil"}))
       /\ executeTargetMachine = "none"
       /\ executeTargetSession = "none"
       /\ ~executeNeedsRecover /\ ~executeUnavailable))

ReworkSafe ==
  (component /= "rework") \/
  /\ (reworkKind = "none" => (
       /\ reworkCase = "none" /\ reworkCount = 0
       /\ reworkFoldVerdict = "none" /\ reworkFoldKind = "none"
       /\ reworkLadderAction = "none" /\ ~reworkLadderHandled
       /\ reworkQualityOutcome = "none" /\ reworkQualityCount = 0
       /\ reworkQualityProposal = "none" /\ ~reworkQualityNext
       /\ ~reworkRetryDelivery))
  /\ (reworkKind = "keep" => (
       /\ reworkCase \in ReworkKeepCases
       /\ (reworkCase = "two_new_cycle" => reworkCount = 2)
       /\ (reworkCase = "without_reopen_window" => reworkCount = 2)
       /\ (reworkCase = "pure_external" => reworkCount = 0)
       /\ (reworkCase = "user_check_continues" => reworkCount = 1)
       /\ (reworkCase = "cancelled_stops" => reworkCount = 1)
       /\ (reworkCase = "pre_reopen_only" => reworkCount = 0)
       /\ (reworkCase = "all_reworks_three" => reworkCount = 3)
       /\ (reworkCase = "empty_ledger" => reworkCount = 0)
       /\ reworkFoldVerdict = "none" /\ reworkFoldKind = "none"
       /\ reworkLadderAction = "none" /\ ~reworkLadderHandled
       /\ reworkQualityOutcome = "none" /\ reworkQualityCount = 0
       /\ reworkQualityProposal = "none" /\ ~reworkQualityNext
       /\ ~reworkRetryDelivery))
  /\ (reworkKind = "ladder" => (
       /\ reworkCase \in ReworkLadderCases
       /\ (reworkCase = "pre_reopen_folded" =>
             (reworkFoldVerdict = "accepted" /\ reworkFoldKind = ""))
       /\ (reworkCase = "no_anchor_passthrough" =>
             (reworkFoldVerdict = "rework" /\
              reworkFoldKind = "repeated_error"))
       /\ (reworkCase = "quality_defect_marked" =>
             (reworkFoldVerdict = "rework" /\
              reworkFoldKind = "quality_defect"))
       /\ (reworkCase = "external_input_kept" =>
             (reworkFoldVerdict = "rework" /\
              reworkFoldKind = "external_input"))
       /\ reworkCount = 0 /\ reworkLadderAction = "none"
       /\ ~reworkLadderHandled /\ reworkQualityOutcome = "none"
       /\ reworkQualityCount = 0 /\ reworkQualityProposal = "none"
       /\ ~reworkQualityNext /\ ~reworkRetryDelivery))
  /\ (reworkKind = "quality" => (
       /\ reworkCase \in ReworkQualityCases
       /\ (reworkQualityOutcome = "accepted" <=>
             (reworkCase \in ReworkQualityAcceptedCases))
       /\ (reworkQualityOutcome = "rejected" <=>
             (reworkCase \notin ReworkQualityAcceptedCases))
       /\ (reworkQualityOutcome = "accepted" => (
             /\ (reworkCase \in {"count1_retry", "acceptance_resets"} =>
                   (reworkQualityCount = 1 /\
                    reworkQualityProposal = "retry"))
             /\ (reworkCase = "count2_handoff" =>
                   (reworkQualityCount = 2 /\
                    reworkQualityProposal = "handoff"))
             /\ (reworkCase = "count3_keep" =>
                   (reworkQualityCount = 3 /\
                    reworkQualityProposal = "keep"))))
       /\ (reworkQualityOutcome = "rejected" => (
             /\ reworkQualityCount = 0
             /\ reworkQualityProposal = "none"))
       /\ (reworkQualityProposal = "retry" =>
             reworkQualityCount = 1)
       /\ (reworkQualityProposal = "handoff" =>
             reworkQualityCount = 2)
       /\ (reworkQualityProposal = "keep" =>
             reworkQualityCount = 3)
       /\ reworkCount = 0 /\ reworkFoldVerdict = "none"
       /\ reworkFoldKind = "none" /\ reworkLadderAction = "none"
       /\ ~reworkLadderHandled /\ ~reworkQualityNext
       /\ ~reworkRetryDelivery))
  /\ (reworkKind = "qualitynext" => (
       /\ reworkCase \in ReworkQualityNextCases
       /\ (reworkQualityNext <=> (reworkCase = "next_true"))
       /\ reworkCount = 0 /\ reworkFoldVerdict = "none"
       /\ reworkFoldKind = "none" /\ reworkLadderAction = "none"
       /\ ~reworkLadderHandled /\ reworkQualityOutcome = "none"
       /\ reworkQualityCount = 0 /\ reworkQualityProposal = "none"
       /\ ~reworkRetryDelivery))
  /\ (reworkKind = "escalate" => (
       /\ reworkCase \in ReworkEscalateCases
       /\ (reworkCase = "next_after_reopen" =>
             (reworkLadderAction = "next" /\ reworkLadderHandled))
       /\ (reworkCase = "disabled" =>
             (reworkLadderAction = "" /\ ~reworkLadderHandled))
       /\ (reworkCase \in {"retry_cell_no_identity",
             "retry_context_set"} =>
             (reworkLadderAction = "retry" /\ ~reworkLadderHandled))
       /\ (reworkCase = "stay_third" =>
             (reworkLadderAction = "stay" /\ ~reworkLadderHandled))
       /\ (reworkCase = "owner_top" =>
             (reworkLadderAction = "owner" /\ reworkLadderHandled))
       /\ (reworkCase = "handoff_error" =>
             (reworkLadderAction = "next" /\ ~reworkLadderHandled /\
              ~reworkRetryDelivery))
       /\ (reworkRetryDelivery <=>
             (reworkCase = "retry_context_set"))
       /\ reworkCount = 0 /\ reworkFoldVerdict = "none"
       /\ reworkFoldKind = "none" /\ reworkQualityOutcome = "none"
       /\ reworkQualityCount = 0 /\ reworkQualityProposal = "none"
       /\ ~reworkQualityNext))

WaitSafe ==
  (component /= "wait") \/
  /\ (waitKind = "none" => (
       /\ waitCase = "none" /\ waitResult = "none"
       /\ waitPhase = "idle" /\ ~waitOpen /\ waitStamp = 0
       /\ waitRev = 0 /\ waitStored = 0 /\ waitListed = 0
       /\ ~waitAdvanced /\ waitGateError = "none"
       /\ waitExample = "none" /\ waitDeadline = "none"
       /\ waitTarget = "none" /\ waitReason = "none"
       /\ waitEvidence = "none" /\ ~waitSkip))
  /\ (waitKind = "store" => (
       /\ waitCase \in WaitStoreCases
       /\ waitGateError = "none" /\ waitExample = "none"
       /\ waitDeadline = "none" /\ waitTarget = "none"
       /\ waitReason = "none" /\ waitEvidence = "none" /\ ~waitSkip
       /\ (waitPhase = "idle" => (
             /\ waitCase \in {"load_missing", "load_bad_key"}
             /\ (waitResult = "missing" <=>
                   (waitCase = "load_missing"))
             /\ (waitResult = "rejected" <=>
                   (waitCase = "load_bad_key"))
             /\ ~waitOpen /\ waitStamp = 0 /\ waitRev = 0
             /\ waitStored = 0 /\ waitListed = 0
             /\ ~waitAdvanced))
       /\ (waitPhase = "stored" => (
             /\ waitCase \in {"insert_ok", "duplicate",
                  "update_unchanged", "update_expect_mismatch",
                  "update_lost_cas", "list_open", "load_ok",
                  "load_mismatch"}
             /\ waitOpen /\ waitStamp = 1 /\ waitRev = 1
             /\ waitStored = 1 /\ ~waitAdvanced
             /\ (waitListed = 1 <=> (waitCase = "list_open"))
             /\ (waitCase = "insert_ok" =>
                   waitResult = "inserted")
             /\ (waitCase = "duplicate" =>
                   waitResult = "duplicate")
             /\ (waitCase = "update_unchanged" =>
                   waitResult = "noop")
             /\ (waitCase = "update_expect_mismatch" =>
                   waitResult = "noop")
             /\ (waitCase = "update_lost_cas" =>
                   waitResult = "lost_cas")
             /\ (waitCase = "list_open" =>
                   waitResult = "open_listed")
             /\ (waitCase = "load_ok" => waitResult = "loaded")
             /\ (waitCase = "load_mismatch" =>
                   waitResult = "rejected")))
       /\ (waitPhase = "closed" => (
             /\ waitCase \in {"update_ok", "update_forces_advance",
                  "update_closed_noop", "list_skips_closed"}
             /\ ~waitOpen /\ waitStamp = 2 /\ waitRev = 2
             /\ waitStored = 1 /\ waitListed = 0 /\ waitAdvanced
             /\ (waitCase \in {"update_ok", "update_forces_advance"} =>
                   waitResult = "updated")
             /\ (waitCase = "update_closed_noop" =>
                   waitResult = "noop")
             /\ (waitCase = "list_skips_closed" =>
                   waitResult = "closed_skipped")))
       /\ (waitPhase = "rejected" => (
             /\ waitCase \in {"bad_key", "zero_stamp", "closed_record",
                  "nil_record", "list_bad_row"}
             /\ waitResult = "rejected"
             /\ ~waitOpen /\ waitStamp = 0 /\ waitRev = 0
             /\ waitStored = 0 /\ waitListed = 0
             /\ ~waitAdvanced))))
  /\ (waitKind = "register" => (
       /\ waitCase \in WaitRegisterCases
       /\ (waitResult = "accepted" <=>
             (waitCase = "defaults_pr_example_ok"))
       /\ (waitResult = "rejected" <=>
             (waitCase /= "defaults_pr_example_ok"))
       /\ (waitCase \in {"ambig_reason_only",
             "ambig_mixed_conditions", "ambig_unsafe_command"} =>
             waitGateError = "invalid_condition")
       /\ (waitCase \in {"defaults_missing_watch_command",
             "defaults_missing_watch_trigger"} =>
             (waitGateError = "missing_watch_args" /\
              waitExample = "watch_changed"))
       /\ (waitCase \in {"defaults_match_without_pattern",
             "defaults_watch_with_pr_event"} =>
             (waitGateError = "ambiguous_watch" /\
              waitExample = "watch_any"))
       /\ (waitCase = "defaults_pr_missing_fields" =>
             (waitGateError = "pr_missing" /\ waitExample = "pr"))
       /\ (waitCase = "defaults_deploy_missing_fields" =>
             (waitGateError = "deploy_missing" /\
              waitExample = "deploy"))
       /\ (waitCase = "defaults_pr_example_ok" =>
             (waitGateError = "none" /\ waitExample = "none" /\
              waitDeadline = "two_hours"))
       /\ (waitCase /= "defaults_pr_example_ok" =>
             waitDeadline = "none")
       /\ waitTarget = "none" /\ waitReason = "none"
       /\ waitEvidence = "none" /\ ~waitSkip
       /\ waitPhase = "idle" /\ ~waitOpen /\ waitStamp = 0
       /\ waitRev = 0 /\ waitStored = 0 /\ waitListed = 0
       /\ ~waitAdvanced))
  /\ (waitKind = "park" => (
       /\ waitCase \in WaitParkCases
       /\ (waitResult = "ok" <=> (waitCase /= "invalid_until"))
       /\ (waitResult = "error" <=> (waitCase = "invalid_until"))
       /\ (waitCase /= "invalid_until" => (
             /\ waitTarget = "background_task:job1"
             /\ waitEvidence = "raw"
             /\ (waitDeadline = "default" <=>
                   (waitCase = "empty_uses_default"))
             /\ (waitDeadline \in {"explicit", "default"})
             /\ (waitReason = "clipped" <=>
                   (waitCase = "clipped_reason"))
             /\ (waitReason \in {"short", "clipped"})))
       /\ (waitCase = "invalid_until" => (
             /\ waitDeadline = "none" /\ waitTarget = "none"
             /\ waitReason = "none" /\ waitEvidence = "none"))
       /\ waitGateError = "none" /\ waitExample = "none"
       /\ ~waitSkip
       /\ waitPhase = "idle" /\ ~waitOpen /\ waitStamp = 0
       /\ waitRev = 0 /\ waitStored = 0 /\ waitListed = 0
       /\ ~waitAdvanced))
  /\ (waitKind = "admit" => (
       /\ waitCase \in WaitAdmitCases
       /\ (waitResult = "accepted" <=> (waitCase = "admit_ok"))
       /\ (waitResult = "rejected" <=> (waitCase /= "admit_ok"))
       /\ waitGateError = "none" /\ waitExample = "none"
       /\ waitDeadline = "none" /\ waitTarget = "none"
       /\ waitReason = "none" /\ waitEvidence = "none" /\ ~waitSkip
       /\ waitPhase = "idle" /\ ~waitOpen /\ waitStamp = 0
       /\ waitRev = 0 /\ waitStored = 0 /\ waitListed = 0
       /\ ~waitAdvanced))
  /\ (waitKind = "hit" => (
       /\ waitCase \in WaitHitCases
       /\ (waitResult = "hit" <=>
             (waitCase \in {"completed_proof_ok",
                  "register_completed_ok"}))
       /\ (waitResult = "miss" <=>
             (waitCase \in {"running", "deadline_passed"}))
       /\ (waitResult = "rejected" <=>
             (waitCase \in {"completed_proof_missing",
                  "completed_proof_mismatch", "check_job_fails"}))
       /\ waitGateError = "none" /\ waitExample = "none"
       /\ waitDeadline = "none" /\ waitTarget = "none"
       /\ waitReason = "none" /\ waitEvidence = "none" /\ ~waitSkip
       /\ waitPhase = "idle" /\ ~waitOpen /\ waitStamp = 0
       /\ waitRev = 0 /\ waitStored = 0 /\ waitListed = 0
       /\ ~waitAdvanced))
  /\ (waitKind = "receive" => (
       /\ waitCase \in WaitReceiveCases
       /\ (waitResult = "accepted" <=>
             (waitCase \in {"receive_ok", "replay_same_proof"}))
       /\ (waitResult = "rejected" <=>
             (waitCase \notin {"receive_ok", "replay_same_proof"}))
       /\ waitGateError = "none" /\ waitExample = "none"
       /\ waitDeadline = "none" /\ waitTarget = "none"
       /\ waitReason = "none" /\ waitEvidence = "none" /\ ~waitSkip
       /\ waitPhase = "idle" /\ ~waitOpen /\ waitStamp = 0
       /\ waitRev = 0 /\ waitStored = 0 /\ waitListed = 0
       /\ ~waitAdvanced))
  /\ (waitKind = "sweep" => (
       /\ waitCase \in WaitSweepCases
       /\ (waitResult = "miss" <=> (waitCase = "no_background"))
       /\ (waitResult = "error" <=> (waitCase = "error_skip"))
       /\ (waitResult = "hit" <=> (waitCase = "hit_ok"))
       /\ (waitSkip <=> (waitCase = "error_skip"))
       /\ waitGateError = "none" /\ waitExample = "none"
       /\ waitDeadline = "none" /\ waitTarget = "none"
       /\ waitReason = "none" /\ waitEvidence = "none"
       /\ waitPhase = "idle" /\ ~waitOpen /\ waitStamp = 0
       /\ waitRev = 0 /\ waitStored = 0 /\ waitListed = 0
       /\ ~waitAdvanced))
  /\ (waitKind = "complete" => (
       /\ waitCase \in WaitCompleteCases
       /\ (waitResult = "noop" <=> (waitCase = "not_found"))
       /\ (waitResult = "accepted" <=>
             (waitCase = "resume_registered"))
       /\ waitGateError = "none" /\ waitExample = "none"
       /\ waitDeadline = "none" /\ waitTarget = "none"
       /\ waitReason = "none" /\ waitEvidence = "none" /\ ~waitSkip
       /\ waitPhase = "idle" /\ ~waitOpen /\ waitStamp = 0
       /\ waitRev = 0 /\ waitStored = 0 /\ waitListed = 0
       /\ ~waitAdvanced))

TurnSafe ==
  (component /= "turn") \/
  /\ (turnKind = "none" => (
       /\ turnCase = "none" /\ ~turnShadowResult
       /\ turnOutcome = "none" /\ turnPattern = "none"
       /\ ~turnRoundsDistinct /\ ~turnEvidenceDistinct
       /\ ~turnRedacted /\ turnOwnerText = "none"
       /\ ~turnOwnerStarter /\ ~turnOwnerAllowed))
  /\ (turnKind = "shadow" => (
       /\ turnCase \in TurnShadowCases
       /\ (turnShadowResult <=> (turnCase \in TurnShadowTrueCases))
       /\ turnOutcome = "none" /\ turnPattern = "none"
       /\ ~turnRoundsDistinct /\ ~turnEvidenceDistinct
       /\ ~turnRedacted /\ turnOwnerText = "none"
       /\ ~turnOwnerStarter /\ ~turnOwnerAllowed))
  /\ (turnKind = "turn" => (
       /\ turnCase \in TurnCases
       /\ (turnOutcome = "published" <=>
             (turnCase \in TurnPublishedCases))
       /\ (turnOutcome = "error" <=> (turnCase \in TurnErrorCases))
       /\ (turnOutcome = "no_sample" <=>
             (turnCase \in TurnNoSampleCases))
       /\ (turnCase = "repeated_conclusion" =>
             turnPattern = "repeated_conclusion")
       /\ (turnCase \in {"todo_write_promise", "task_update_promise"} =>
             turnPattern = "repeated_promise_unfulfilled")
       /\ (turnCase = "same_action_same_result" =>
             turnPattern = "same_action_same_result")
       /\ (turnOutcome /= "published" => turnPattern = "none")
       /\ (turnOutcome = "published" => (
             /\ turnRoundsDistinct /\ turnEvidenceDistinct
             /\ turnRedacted))
       /\ ~turnShadowResult /\ turnOwnerText = "none"
       /\ ~turnOwnerStarter /\ ~turnOwnerAllowed))
  /\ (turnKind = "ownertext" => (
       /\ turnCase \in TurnOwnerTextCases
       /\ (turnOwnerText = "hello" <=>
             (turnCase \in {"valid_hello", "padded_hello"}))
       /\ (turnOwnerText = "" <=>
             (turnCase \in {"missing_client_id", "from_set", "wake",
                  "scheduled_source"}))
       /\ ~turnShadowResult /\ turnOutcome = "none"
       /\ turnPattern = "none" /\ ~turnRoundsDistinct
       /\ ~turnEvidenceDistinct /\ ~turnRedacted
       /\ ~turnOwnerStarter /\ ~turnOwnerAllowed))
  /\ (turnKind = "starter" => (
       /\ turnCase \in TurnStarterCases
       /\ (turnOwnerStarter <=> (turnCase \in TurnStarterTrueCases))
       /\ ~turnShadowResult /\ turnOutcome = "none"
       /\ turnPattern = "none" /\ ~turnRoundsDistinct
       /\ ~turnEvidenceDistinct /\ ~turnRedacted
       /\ turnOwnerText = "none" /\ ~turnOwnerAllowed))
  /\ (turnKind = "allowed" => (
       /\ turnCase \in TurnAllowedCases
       /\ (turnOwnerAllowed <=> (turnCase \in TurnAllowedTrueCases))
       /\ ~turnShadowResult /\ turnOutcome = "none"
       /\ turnPattern = "none" /\ ~turnRoundsDistinct
       /\ ~turnEvidenceDistinct /\ ~turnRedacted
       /\ turnOwnerText = "none" /\ ~turnOwnerStarter))

SettledSafe ==
  (component /= "settled") \/
  /\ (settledKind = "none" => (
       /\ settledCase = "none" /\ settledClass = "none"
       /\ ~settledOwn /\ ~settledEligible /\ settledCriteria = "none"
       /\ ~settledSinceFound /\ settledSinceKind = "none"
       /\ settledObserveOutcome = "none"))
  /\ (settledKind = "class" => (
       /\ settledCase \in SettledClassCases
       /\ (settledCase = "main_match" => settledClass = "main")
       /\ (settledCase = "leader_and_main" =>
             settledClass = "main")
       /\ (settledCase = "main_mismatch_leader" =>
             settledClass = "leader")
       /\ (settledCase = "leader" => settledClass = "leader")
       /\ (settledCase = "background" =>
             settledClass = "background_supervisor")
       /\ (settledCase \in {"task_conversation", "origin_task"} =>
             settledClass = "scheduled")
       /\ (settledCase \in {"empty_session", "other"} =>
             settledClass = "other")
       /\ ~settledOwn /\ ~settledEligible
       /\ settledCriteria = "none" /\ ~settledSinceFound
       /\ settledSinceKind = "none" /\ settledObserveOutcome = "none"))
  /\ (settledKind = "own" => (
       /\ settledCase \in SettledOwnCases
       /\ (settledOwn <=> (settledCase \in SettledOwnTrueCases))
       /\ settledClass = "none" /\ ~settledEligible
       /\ settledCriteria = "none" /\ ~settledSinceFound
       /\ settledSinceKind = "none" /\ settledObserveOutcome = "none"))
  /\ (settledKind = "eligible" => (
       /\ settledCase \in SettledEligibleCases
       /\ (settledEligible <=> (settledCase = "eligible_ok"))
       /\ settledClass = "none" /\ ~settledOwn
       /\ settledCriteria = "none" /\ ~settledSinceFound
       /\ settledSinceKind = "none" /\ settledObserveOutcome = "none"))
  /\ (settledKind = "criteria" => (
       /\ settledCase \in SettledCriteriaCases
       /\ (settledCase = "not_owned" =>
             settledCriteria = "nil_false")
       /\ (settledCase \in {"no_supervision",
             "supervision_empty_donewhen"} =>
             settledCriteria = "nil_true")
       /\ (settledCase = "done_when_present" =>
             settledCriteria = "done_when_true")
       /\ settledClass = "none" /\ ~settledOwn /\ ~settledEligible
       /\ ~settledSinceFound /\ settledSinceKind = "none"
       /\ settledObserveOutcome = "none"))
  /\ (settledKind = "since" => (
       /\ settledCase \in SettledSinceCases
       /\ (settledSinceFound <=>
             (settledCase \in {"linked_later", "review_later",
                  "equal"}))
       /\ (settledCase = "review_later" =>
             settledSinceKind = "review")
       /\ (settledCase \in {"linked_later", "equal"} =>
             settledSinceKind = "linked")
       /\ (settledCase \in {"no_active_agent", "matching_inactive",
             "other_session_only"} => settledSinceKind = "none")
       /\ settledClass = "none" /\ ~settledOwn /\ ~settledEligible
       /\ settledCriteria = "none" /\ settledObserveOutcome = "none"))
  /\ (settledKind = "observe" => (
       /\ settledCase \in SettledObserveCases
       /\ (settledObserveOutcome = "return_early" <=>
             (settledCase \in SettledObserveEarlyCases))
       /\ (settledObserveOutcome = "items_only" <=>
             (settledCase \in SettledObserveItemsCases))
       /\ (settledObserveOutcome = "turn_called" <=>
             (settledCase \in SettledObserveTurnCases))
       /\ settledClass = "none" /\ ~settledOwn /\ ~settledEligible
       /\ settledCriteria = "none" /\ ~settledSinceFound
       /\ settledSinceKind = "none"))

EvidenceSafe ==
  (component /= "evidence") \/
  /\ (evidencePhase = "none" => (
       /\ evidenceCase = "none" /\ evidenceOutcome = "none"
       /\ evidenceMatch = "none" /\ ~evidenceHasServed
       /\ ~evidenceHasRequest /\ evidenceTargetKind = "none"
       /\ evidenceRecordKey = "none" /\ evidenceRecordAction = "none"
       /\ ~evidenceBlocked /\ ~evidenceUnavailable))
  /\ (evidencePhase = "evidence" => (
       /\ evidenceCase \in EvidenceCases
       /\ (evidenceOutcome = "invalid" <=>
             (evidenceCase \in EvidenceInvalidCases))
       /\ (evidenceOutcome = "valid" <=>
             (evidenceCase \in EvidenceValidCases))
       /\ (evidenceCase \in EvidenceInvalidCases => (
             /\ evidenceMatch = "none" /\ ~evidenceHasServed
             /\ ~evidenceHasRequest))
       /\ (evidenceOutcome = "valid" => (
             /\ (evidenceHasRequest <=>
                   (evidenceCase \in EvidenceRequestCases))
             /\ (evidenceHasServed <=>
                   (evidenceCase \in EvidenceServedCases))))
       /\ (evidenceCase = "valid_header_match" =>
             (evidenceHasServed /\ evidenceMatch = "matched"))
       /\ (evidenceCase = "valid_header_model_mismatch" =>
             (evidenceHasServed /\ evidenceMatch = "mismatch"))
       /\ (evidenceCase = "valid_partial_reply" =>
             (evidenceHasServed /\ evidenceMatch = "unknown"))
       /\ (evidenceCase = "valid_wrong_request" =>
             (~evidenceHasServed /\ evidenceMatch = "unknown"))
       /\ (evidenceCase = "valid_untrusted_source" =>
             (~evidenceHasServed /\ evidenceMatch = "unknown"))
       /\ (evidenceCase \in {"valid_basic", "valid_before_release"} =>
             (/\ ~evidenceHasServed /\ ~evidenceHasRequest
              /\ evidenceMatch = "unknown"))
       /\ evidenceTargetKind = "none" /\ evidenceRecordKey = "none"
       /\ evidenceRecordAction = "none" /\ ~evidenceBlocked
       /\ ~evidenceUnavailable))
  /\ (evidencePhase = "match" => (
       /\ evidenceCase \in EvidenceMatchCases
       /\ (evidenceMatch = "matched" <=>
             (evidenceCase \in EvidenceMatchMatchedCases))
       /\ (evidenceMatch = "mismatch" <=>
             (evidenceCase \in EvidenceMatchMismatchCases))
       /\ (evidenceMatch = "unknown" <=>
             (evidenceCase \in EvidenceMatchUnknownCases))
       /\ evidenceOutcome = "none" /\ ~evidenceHasServed
       /\ ~evidenceHasRequest /\ evidenceTargetKind = "none"
       /\ evidenceRecordKey = "none" /\ evidenceRecordAction = "none"
       /\ ~evidenceBlocked /\ ~evidenceUnavailable))
  /\ (evidencePhase = "starttarget" => (
       /\ evidenceCase \in EvidenceStartTargetCases
       /\ (evidenceTargetKind = "filled" <=>
             (evidenceCase = "usage_enabled_no_op"))
       /\ (evidenceTargetKind = "empty" <=>
             (evidenceCase = "usage_enabled_replay_op"))
       /\ (evidenceTargetKind = "nil" <=>
             (evidenceCase \in {"no_run_or_handoff", "usage_disabled",
                  "store_unsupported"}))
       /\ evidenceOutcome = "none" /\ evidenceMatch = "none"
       /\ ~evidenceHasServed /\ ~evidenceHasRequest
       /\ evidenceRecordKey = "none" /\ evidenceRecordAction = "none"
       /\ ~evidenceBlocked /\ ~evidenceUnavailable))
  /\ (evidencePhase = "record" => (
       /\ evidenceCase \in EvidenceRecordCases
       /\ (evidenceOutcome = "recorded" <=>
             (evidenceCase \in EvidenceRecordedCases))
       /\ (evidenceOutcome = "skipped" <=>
             (evidenceCase \notin EvidenceRecordedCases))
       /\ (evidenceCase = "start_default_key" =>
             (evidenceRecordKey = "start_key" /\
              evidenceRecordAction = "start"))
       /\ (evidenceCase = "start_explicit_key" =>
             (evidenceRecordKey = "action_key" /\
              evidenceRecordAction = "start"))
       /\ (evidenceCase = "replacement_ok" =>
             (evidenceRecordKey = "quality_next_key" /\
              evidenceRecordAction = "quality_next"))
       /\ (evidenceCase \notin EvidenceRecordedCases => (
             /\ evidenceRecordKey = "none"
             /\ evidenceRecordAction = "none"))
       /\ evidenceMatch = "none" /\ ~evidenceHasServed
       /\ ~evidenceHasRequest /\ evidenceTargetKind = "none"
       /\ ~evidenceBlocked /\ ~evidenceUnavailable))
  /\ (evidencePhase = "retry" => (
       /\ evidenceCase \in EvidenceRetryCases
       /\ (evidenceOutcome = "delivery_set" <=>
             (evidenceCase = "retry_ok"))
       /\ (evidenceOutcome = "unchanged" <=>
             (evidenceCase /= "retry_ok"))
       /\ evidenceMatch = "none" /\ ~evidenceHasServed
       /\ ~evidenceHasRequest /\ evidenceTargetKind = "none"
       /\ evidenceRecordKey = "none" /\ evidenceRecordAction = "none"
       /\ ~evidenceBlocked /\ ~evidenceUnavailable))
  /\ (evidencePhase = "bindgate" => (
       /\ evidenceCase \in EvidenceBindGateCases
       /\ (evidenceOutcome = "accepted" <=>
             (evidenceCase \in EvidenceBindGateAcceptedCases))
       /\ (evidenceOutcome = "skipped" <=>
             (evidenceCase \in EvidenceBindGateSkippedCases))
       /\ (evidenceOutcome = "rejected" <=>
             (evidenceCase \in {"recovered_duplicate",
                  "recovered_wrong_key", "invented_receipt_rejected"}))
       /\ (evidenceCase = "enabled_start_binding" =>
             (evidenceRecordKey = "action_key" /\
              evidenceRecordAction = "start"))
       /\ (evidenceCase = "quality_next_distinct" =>
             (evidenceRecordKey = "quality_next_key" /\
              evidenceRecordAction = "quality_next"))
       /\ (evidenceCase \notin {"enabled_start_binding",
             "quality_next_distinct"} => (
             /\ evidenceRecordKey = "none"
             /\ evidenceRecordAction = "none"))
       /\ evidenceMatch = "none" /\ ~evidenceHasServed
       /\ ~evidenceHasRequest /\ evidenceTargetKind = "none"
       /\ ~evidenceBlocked /\ ~evidenceUnavailable))
  /\ (evidencePhase = "transfer" => (
       /\ evidenceCase \in EvidenceTransferCases
       /\ (evidenceOutcome = "rejected" <=>
             (evidenceCase \in EvidenceTransferBlockedCases))
       /\ (evidenceOutcome = "accepted" <=>
             (evidenceCase \in {"competing_one_winner",
                  "recover_then_accept",
                  "drop_confirmation_needs_recover",
                  "recovered_handoff_ok"}))
       /\ (evidenceOutcome = "unavailable" <=>
             (evidenceCase = "recovered_handoff_unavailable"))
       /\ (evidenceBlocked <=>
             ((evidenceCase \in EvidenceTransferBlockedCases) \/
              (evidenceCase = "competing_one_winner")))
       /\ (evidenceUnavailable <=>
             (evidenceCase = "recovered_handoff_unavailable"))
       /\ evidenceMatch = "none" /\ ~evidenceHasServed
       /\ ~evidenceHasRequest /\ evidenceTargetKind = "none"
       /\ evidenceRecordKey = "none" /\ evidenceRecordAction = "none"))

RulesSafe ==
  (component /= "rules") \/
  /\ (rulesCase = "none" => (
       /\ rulesOutcome = "none" /\ rulesReason = "none"))
  /\ (rulesCase /= "none" => (
       /\ rulesCase \in RulesCases
       /\ (rulesOutcome = "accepted" <=>
             (rulesCase \in RulesAcceptedCases))
       /\ (rulesOutcome = "rejected" <=>
             (rulesCase \in RulesRejectedCases))
       /\ (rulesCase = "empty_count" =>
             rulesReason = "no_rules")
       /\ (rulesCase = "too_many" => rulesReason = "too_many")
       /\ (rulesCase = "unknown_class" =>
             rulesReason = "bad_class")
       /\ (rulesCase = "duplicate_class" =>
             rulesReason = "duplicate_class")
       /\ (rulesCase = "empty_deny" =>
             rulesReason = "empty_deny")
       /\ (rulesCase = "unknown_action" =>
             rulesReason = "unknown_action")
       /\ (rulesCase = "message_too_long" =>
             rulesReason = "message_too_long")
       /\ (rulesCase = "expiry_required_missing" =>
             rulesReason = "expiry_required")
       /\ (rulesCase \in {"expiry_equal_now", "expiry_past"} =>
             rulesReason = "expiry_past")
       /\ (rulesCase = "expiry_too_far_extension" =>
             rulesReason = "expiry_too_far")
       /\ (rulesOutcome = "accepted" => rulesReason = "none")
       /\ (rulesOutcome = "rejected" => rulesReason /= "none")))

AllSafe ==
  /\ TypeOK
  /\ LeaseSafe
  /\ PlanSafe
  /\ ControlSafe
  /\ SignalSafe
  /\ InitialSafe
  /\ ExecuteSafe
  /\ ReworkSafe
  /\ WaitSafe
  /\ TurnSafe
  /\ SettledSafe
  /\ EvidenceSafe
  /\ RulesSafe

(* ---------------------------------------------------------------------------
   BFS-minimal reachability probes (negated targets)
   --------------------------------------------------------------------------- *)

(* PROBES_BEGIN *)
ProbeLeaseCommittedRoute == ~(
  /\ component = "lease"
  /\ leasePhase = "committed"
  /\ leaseCase = "route_ok"
  /\ leaseOwner = "old"
  /\ leaseOutcome = "committed"
  /\ leasePending = ""
  /\ leaseUsedKey1 = TRUE
  /\ leaseUsedKey2 = FALSE
  /\ leaseProposal = "route"
  /\ leaseRunCalls = 1
  )

ProbeLeaseCommittedHandoff == ~(
  /\ component = "lease"
  /\ leasePhase = "committed"
  /\ leaseCase = "handoff_ok"
  /\ leaseOwner = "new"
  /\ leaseOutcome = "committed"
  /\ leasePending = ""
  /\ leaseUsedKey1 = FALSE
  /\ leaseUsedKey2 = TRUE
  /\ leaseProposal = "handoff"
  /\ leaseRunCalls = 1
  )

ProbeLeaseRunErrorFenced == ~(
  /\ component = "lease"
  /\ leasePhase = "fenced"
  /\ leaseCase = "run_error"
  /\ leaseOwner = "old"
  /\ leaseOutcome = "run_error"
  /\ leasePending = "key2"
  /\ leaseUsedKey1 = FALSE
  /\ leaseUsedKey2 = TRUE
  /\ leaseProposal = "handoff"
  /\ leaseRunCalls = 1
  )

ProbeLeaseNextInvalidFenced == ~(
  /\ component = "lease"
  /\ leasePhase = "fenced"
  /\ leaseCase = "handoff_same_owner"
  /\ leaseOwner = "old"
  /\ leasePending = "key2"
  /\ leaseOutcome = "next_invalid"
  /\ leaseUsedKey1 = FALSE
  /\ leaseUsedKey2 = TRUE
  /\ leaseProposal = "handoff"
  /\ leaseRunCalls = 1
  )

ProbeLeaseRejectedZeroOwner == ~(
  /\ component = "lease"
  /\ leasePhase = "rejected"
  /\ leaseCase = "zero_owner"
  /\ leaseOwner = "none"
  /\ leaseOutcome = "rejected"
  /\ leasePending = ""
  /\ leaseRunCalls = 0
  /\ leaseUsedKey1 = FALSE
  /\ leaseUsedKey2 = FALSE
  )

ProbeLeaseDuplicateRejected == ~(
  /\ component = "lease"
  /\ leasePhase = "committed"
  /\ leaseCase = "duplicate_key"
  /\ leaseOwner = "new"
  /\ leaseOutcome = "rejected"
  /\ leasePending = ""
  /\ leaseUsedKey1 = FALSE
  /\ leaseUsedKey2 = TRUE
  /\ leaseProposal = "handoff"
  /\ leaseRunCalls = 1
  )

ProbeLeaseRetryAfterFenceRejected == ~(
  /\ component = "lease"
  /\ leasePhase = "fenced"
  /\ leaseCase = "pending_fence"
  /\ leaseOwner = "old"
  /\ leasePending = "key2"
  /\ leaseOutcome = "rejected"
  /\ leaseUsedKey1 = FALSE
  /\ leaseUsedKey2 = TRUE
  /\ leaseProposal = "handoff"
  /\ leaseRunCalls = 1
  )

ProbeLeaseAdvanceFenced == ~(
  /\ component = "lease"
  /\ leasePhase = "advanced"
  /\ leaseCase = "advance_fenced"
  /\ leaseVersion = "r2"
  /\ leaseReqs = "q2"
  /\ leasePending = "key2"
  /\ leaseOwner = "old"
  /\ leaseRunCalls = 1
  /\ leaseUsedKey2 = TRUE
  )

ProbeLeaseAdvanceAfterCommit == ~(
  /\ component = "lease"
  /\ leasePhase = "advanced"
  /\ leaseCase = "advance_after_commit"
  /\ leaseVersion = "r2"
  /\ leaseReqs = "q2"
  /\ leaseOwner = "new"
  /\ leasePending = ""
  /\ leaseRunCalls = 1
  /\ leaseUsedKey2 = TRUE
  /\ leaseProposal = "handoff"
  )

ProbeLeaseAdvanceIdle == ~(
  /\ component = "lease"
  /\ leasePhase = "advanced"
  /\ leaseCase = "advance_idle"
  /\ leaseVersion = "r2"
  /\ leaseReqs = "q2"
  /\ leaseOwner = "old"
  /\ leasePending = ""
  /\ leaseRunCalls = 0
  /\ leaseProposal = "none"
  /\ leaseUsedKey1 = FALSE
  /\ leaseUsedKey2 = FALSE
  )

ProbePlanKindArchitecture == ~(
  /\ component = "plan"
  /\ planKind = "kind"
  /\ planCase = "started_architecture"
  /\ planKindResult = "architecture"
  /\ planLockedResult = FALSE
  /\ planSchemaResult = "none"
  /\ planTypesResult = "none"
  /\ planUsageResult = "none"
  /\ planUsageFlag = FALSE
  )

ProbePlanKindDevelopment == ~(
  /\ component = "plan"
  /\ planKind = "kind"
  /\ planCase = "started_development"
  /\ planKindResult = "development"
  /\ planLockedResult = FALSE
  /\ planSchemaResult = "none"
  /\ planTypesResult = "none"
  /\ planUsageResult = "none"
  /\ planUsageFlag = FALSE
  )

ProbePlanKindNotStartedUnknown == ~(
  /\ component = "plan"
  /\ planKind = "kind"
  /\ planCase = "state_not_started"
  /\ planKindResult = "unknown"
  /\ planLockedResult = FALSE
  /\ planSchemaResult = "none"
  /\ planTypesResult = "none"
  /\ planUsageResult = "none"
  /\ planUsageFlag = FALSE
  )

ProbePlanKindStalePlanUnknown == ~(
  /\ component = "plan"
  /\ planKind = "kind"
  /\ planCase = "plan_id_mismatch"
  /\ planKindResult = "unknown"
  /\ planLockedResult = FALSE
  /\ planSchemaResult = "none"
  /\ planTypesResult = "none"
  /\ planUsageResult = "none"
  /\ planUsageFlag = FALSE
  )

ProbePlanKindUnknownFamily == ~(
  /\ component = "plan"
  /\ planKind = "kind"
  /\ planCase = "unknown_family"
  /\ planKindResult = "unknown"
  /\ planLockedResult = FALSE
  /\ planSchemaResult = "none"
  /\ planTypesResult = "none"
  /\ planUsageResult = "none"
  /\ planUsageFlag = FALSE
  )

ProbePlanKindSavedNil == ~(
  /\ component = "plan"
  /\ planKind = "kind"
  /\ planCase = "saved_nil"
  /\ planKindResult = "unknown"
  /\ planLockedResult = FALSE
  /\ planSchemaResult = "none"
  /\ planTypesResult = "none"
  /\ planUsageResult = "none"
  /\ planUsageFlag = FALSE
  )

ProbePlanLockedExplicit == ~(
  /\ component = "plan"
  /\ planKind = "locked"
  /\ planCase = "model_set"
  /\ planKindResult = "none"
  /\ planLockedResult = TRUE
  /\ planSchemaResult = "none"
  /\ planTypesResult = "none"
  /\ planUsageResult = "none"
  /\ planUsageFlag = FALSE
  )

ProbePlanLockedFree == ~(
  /\ component = "plan"
  /\ planKind = "locked"
  /\ planCase = "none_set"
  /\ planKindResult = "none"
  /\ planLockedResult = FALSE
  /\ planSchemaResult = "none"
  /\ planTypesResult = "none"
  /\ planUsageResult = "none"
  /\ planUsageFlag = FALSE
  )

ProbePlanSchemaMissingTaskType == ~(
  /\ component = "plan"
  /\ planKind = "schema"
  /\ planCase = "missing_task_type_property"
  /\ planKindResult = "none"
  /\ planLockedResult = FALSE
  /\ planSchemaResult = "missing_task_type"
  /\ planTypesResult = "none"
  /\ planUsageResult = "none"
  /\ planUsageFlag = FALSE
  )

ProbePlanTypesResearch == ~(
  /\ component = "plan"
  /\ planKind = "types"
  /\ planCase = "roundtrip_research"
  /\ planKindResult = "none"
  /\ planLockedResult = FALSE
  /\ planSchemaResult = "none"
  /\ planTypesResult = "research"
  /\ planUsageResult = "none"
  /\ planUsageFlag = FALSE
  )

ProbePlanTypesBogusUnknown == ~(
  /\ component = "plan"
  /\ planKind = "types"
  /\ planCase = "roundtrip_bogus"
  /\ planKindResult = "none"
  /\ planLockedResult = FALSE
  /\ planSchemaResult = "none"
  /\ planTypesResult = "unknown"
  /\ planUsageResult = "none"
  /\ planUsageFlag = FALSE
  )

ProbePlanUsageSwitchEnabled == ~(
  /\ component = "plan"
  /\ planKind = "usage"
  /\ planCase = "enable_true"
  /\ planKindResult = "none"
  /\ planLockedResult = FALSE
  /\ planSchemaResult = "none"
  /\ planTypesResult = "none"
  /\ planUsageResult = "enabled"
  /\ planUsageFlag = TRUE
  )

ProbePlanUsageSwitchRejectedKeepsFlag == ~(
  /\ component = "plan"
  /\ planKind = "usage"
  /\ planCase = "reject_untargeted_after_enabled"
  /\ planKindResult = "none"
  /\ planLockedResult = FALSE
  /\ planSchemaResult = "none"
  /\ planTypesResult = "none"
  /\ planUsageResult = "rejected_untargeted"
  /\ planUsageFlag = TRUE
  )

ProbePlanUsageSwitchDefaultAbsent == ~(
  /\ component = "plan"
  /\ planKind = "usage"
  /\ planCase = "default_absent"
  /\ planKindResult = "none"
  /\ planLockedResult = FALSE
  /\ planSchemaResult = "none"
  /\ planTypesResult = "none"
  /\ planUsageResult = "same"
  /\ planUsageFlag = FALSE
  )

ProbeValidateKeepAccepted == ~(
  /\ component = "control"
  /\ controlKind = "validate"
  /\ controlCase = "keep_no_route"
  /\ controlOutcome = "accepted"
  /\ controlCommitKey = "none"
  /\ controlMatchResult = "none"
  )

ProbeValidateStalledRejected == ~(
  /\ component = "control"
  /\ controlKind = "validate"
  /\ controlCase = "stalled_rejected"
  /\ controlOutcome = "rejected"
  /\ controlCommitKey = "none"
  /\ controlMatchResult = "none"
  )

ProbeValidateQualityHandoffAccepted == ~(
  /\ component = "control"
  /\ controlKind = "validate"
  /\ controlCase = "quality_second_handoff_ok"
  /\ controlOutcome = "accepted"
  /\ controlCommitKey = "none"
  /\ controlMatchResult = "none"
  )

ProbeValidateQualityThirdRejected == ~(
  /\ component = "control"
  /\ controlKind = "validate"
  /\ controlCase = "quality_third_rejected"
  /\ controlOutcome = "rejected"
  /\ controlCommitKey = "none"
  /\ controlMatchResult = "none"
  )

ProbeApplyOffSkipped == ~(
  /\ component = "control"
  /\ controlKind = "apply"
  /\ controlCase = "off_skips_commit"
  /\ controlOutcome = "skipped_ok"
  /\ controlCommitKey = "none"
  /\ controlMatchResult = "none"
  )

ProbeApplyRouteCommitted == ~(
  /\ component = "control"
  /\ controlKind = "apply"
  /\ controlCase = "route_committed"
  /\ controlOutcome = "committed"
  /\ controlCommitKey = "action_key"
  /\ controlMatchResult = "none"
  )

ProbeApplyHandoffCommitted == ~(
  /\ component = "control"
  /\ controlKind = "apply"
  /\ controlCase = "handoff_committed"
  /\ controlOutcome = "committed"
  /\ controlCommitKey = "failure_key"
  /\ controlMatchResult = "none"
  )

ProbeApplyHandoffNoEscalationRejected == ~(
  /\ component = "control"
  /\ controlKind = "apply"
  /\ controlCase = "handoff_no_escalation_rejected"
  /\ controlOutcome = "rejected"
  /\ controlCommitKey = "none"
  /\ controlMatchResult = "none"
  )

ProbeMatchExact == ~(
  /\ component = "control"
  /\ controlKind = "match"
  /\ controlCase = "match_exact"
  /\ controlOutcome = "none"
  /\ controlCommitKey = "none"
  /\ controlMatchResult = "matched"
  )

ProbeMatchPartialUnknown == ~(
  /\ component = "control"
  /\ controlKind = "match"
  /\ controlCase = "match_got_effort_empty"
  /\ controlOutcome = "none"
  /\ controlCommitKey = "none"
  /\ controlMatchResult = "unknown"
  )

ProbeMatchModelDiffMismatch == ~(
  /\ component = "control"
  /\ controlKind = "match"
  /\ controlCase = "match_model_diff"
  /\ controlOutcome = "none"
  /\ controlCommitKey = "none"
  /\ controlMatchResult = "mismatch"
  )

ProbeParseLiveNoProjectsRejected == ~(
  /\ component = "control"
  /\ controlKind = "parse"
  /\ controlCase = "mode_live_no_projects_rejected"
  /\ controlOutcome = "rejected"
  /\ controlCommitKey = "none"
  /\ controlMatchResult = "none"
  )

ProbeParseDuplicateKeyRejected == ~(
  /\ component = "control"
  /\ controlKind = "parse"
  /\ controlCase = "duplicate_json_key_rejected"
  /\ controlOutcome = "rejected"
  /\ controlCommitKey = "none"
  /\ controlMatchResult = "none"
  )

ProbePrepareChanged == ~(
  /\ component = "control"
  /\ controlKind = "prepare"
  /\ controlCase = "changed"
  /\ controlOutcome = "changed"
  /\ controlCommitKey = "none"
  /\ controlMatchResult = "none"
  )

ProbeSignalQualityRetry == ~(
  /\ component = "signal"
  /\ signalCase = "quality_n1_retry"
  /\ signalOutcome = "accepted"
  /\ signalSignal = "quality"
  /\ signalLocked = FALSE
  /\ signalConfirmed = FALSE
  /\ signalHasFailures = TRUE
  /\ signalFailures = 1
  )

ProbeSignalQualityHandoffEscalate == ~(
  /\ component = "signal"
  /\ signalCase = "quality_n2_handoff_escalate"
  /\ signalOutcome = "accepted"
  /\ signalSignal = "quality"
  /\ signalLocked = FALSE
  /\ signalConfirmed = FALSE
  /\ signalHasFailures = TRUE
  /\ signalFailures = 2
  )

ProbeSignalQualityHandoffNoEscalate == ~(
  /\ component = "signal"
  /\ signalCase = "quality_n2_handoff_no_escalate"
  /\ signalOutcome = "accepted"
  /\ signalSignal = "quality"
  /\ signalLocked = TRUE
  /\ signalConfirmed = FALSE
  /\ signalHasFailures = TRUE
  /\ signalFailures = 2
  )

ProbeSignalQualityThird == ~(
  /\ component = "signal"
  /\ signalCase = "quality_n3"
  /\ signalOutcome = "accepted"
  /\ signalSignal = "quality"
  /\ signalLocked = TRUE
  /\ signalConfirmed = FALSE
  /\ signalHasFailures = TRUE
  /\ signalFailures = 3
  )

ProbeSignalQualityCountMissing == ~(
  /\ component = "signal"
  /\ signalCase = "quality_count_missing"
  /\ signalOutcome = "accepted"
  /\ signalSignal = "quality"
  /\ signalLocked = TRUE
  /\ signalConfirmed = FALSE
  /\ signalHasFailures = FALSE
  /\ signalFailures = 0
  )

ProbeSignalStalledConfirmed == ~(
  /\ component = "signal"
  /\ signalCase = "stalled_confirmed"
  /\ signalOutcome = "accepted"
  /\ signalSignal = "stalled"
  /\ signalLocked = TRUE
  /\ signalConfirmed = TRUE
  /\ signalHasFailures = FALSE
  /\ signalFailures = 0
  )

ProbeSignalExternalUnlocked == ~(
  /\ component = "signal"
  /\ signalCase = "external"
  /\ signalOutcome = "accepted"
  /\ signalSignal = "external"
  /\ signalLocked = FALSE
  /\ signalConfirmed = FALSE
  /\ signalHasFailures = FALSE
  /\ signalFailures = 0
  )

ProbeSignalProgressLocked == ~(
  /\ component = "signal"
  /\ signalCase = "progress"
  /\ signalOutcome = "accepted"
  /\ signalSignal = "progress"
  /\ signalLocked = TRUE
  /\ signalConfirmed = FALSE
  /\ signalHasFailures = FALSE
  /\ signalFailures = 0
  )

ProbeSignalRejectConsumed == ~(
  /\ component = "signal"
  /\ signalCase = "consumed"
  /\ signalOutcome = "rejected"
  /\ signalSignal = "none"
  /\ signalLocked = FALSE
  /\ signalConfirmed = FALSE
  /\ signalHasFailures = FALSE
  /\ signalFailures = 0
  )

ProbeSignalRejectMissingIdentity == ~(
  /\ component = "signal"
  /\ signalCase = "missing_trigger"
  /\ signalOutcome = "rejected"
  /\ signalSignal = "none"
  /\ signalLocked = FALSE
  /\ signalConfirmed = FALSE
  /\ signalHasFailures = FALSE
  /\ signalFailures = 0
  )

ProbeRoleArchitecture == ~(
  /\ component = "initial"
  /\ initialKind = "role"
  /\ initialCase = "architecture"
  /\ initialRoleResult = "architecture"
  /\ initialLocked = FALSE
  /\ initialRouteCount = 0
  /\ initialRouteFirst = "none"
  /\ initialRouteSecond = "none"
  /\ initialResolveOutcome = "none"
  /\ initialResolveRole = "none"
  /\ initialResolveRoute = "none"
  /\ initialResolveModel = "none"
  /\ initialResolveEffort = "none"
  /\ initialGuardResult = FALSE
  /\ initialPermitAuthorized = FALSE
  /\ initialPermitBudget = FALSE
  /\ initialPermitLease = "none"
  )

ProbeRoleUnknown == ~(
  /\ component = "initial"
  /\ initialKind = "role"
  /\ initialCase = "unknown_kind"
  /\ initialRoleResult = ""
  /\ initialLocked = FALSE
  /\ initialRouteCount = 0
  /\ initialRouteFirst = "none"
  /\ initialRouteSecond = "none"
  /\ initialResolveOutcome = "none"
  /\ initialResolveRole = "none"
  /\ initialResolveRoute = "none"
  /\ initialResolveModel = "none"
  /\ initialResolveEffort = "none"
  /\ initialGuardResult = FALSE
  /\ initialPermitAuthorized = FALSE
  /\ initialPermitBudget = FALSE
  /\ initialPermitLease = "none"
  )

ProbeInitialArchitectureTwo == ~(
  /\ component = "initial"
  /\ initialKind = "initial"
  /\ initialCase = "architecture_two"
  /\ initialRoleResult = "none"
  /\ initialLocked = FALSE
  /\ initialRouteCount = 2
  /\ initialRouteFirst = "neon_xhigh"
  /\ initialRouteSecond = "astra"
  /\ initialResolveOutcome = "none"
  /\ initialResolveRole = "none"
  /\ initialResolveRoute = "none"
  /\ initialResolveModel = "none"
  /\ initialResolveEffort = "none"
  /\ initialGuardResult = FALSE
  /\ initialPermitAuthorized = FALSE
  /\ initialPermitBudget = FALSE
  /\ initialPermitLease = "none"
  )

ProbeInitialResearchLockedRoute == ~(
  /\ component = "initial"
  /\ initialKind = "initial"
  /\ initialCase = "research_locked_route"
  /\ initialRoleResult = "none"
  /\ initialLocked = TRUE
  /\ initialRouteCount = 1
  /\ initialRouteFirst = "seed"
  /\ initialRouteSecond = "none"
  /\ initialResolveOutcome = "none"
  /\ initialResolveRole = "none"
  /\ initialResolveRoute = "none"
  /\ initialResolveModel = "none"
  /\ initialResolveEffort = "none"
  /\ initialGuardResult = FALSE
  /\ initialPermitAuthorized = FALSE
  /\ initialPermitBudget = FALSE
  /\ initialPermitLease = "none"
  )

ProbeInitialStaleAliasLocked == ~(
  /\ component = "initial"
  /\ initialKind = "initial"
  /\ initialCase = "architecture_stale"
  /\ initialRoleResult = "none"
  /\ initialLocked = TRUE
  /\ initialRouteCount = 0
  /\ initialRouteFirst = "none"
  /\ initialRouteSecond = "none"
  /\ initialResolveOutcome = "none"
  /\ initialResolveRole = "none"
  /\ initialResolveRoute = "none"
  /\ initialResolveModel = "none"
  /\ initialResolveEffort = "none"
  /\ initialGuardResult = FALSE
  /\ initialPermitAuthorized = FALSE
  /\ initialPermitBudget = FALSE
  /\ initialPermitLease = "none"
  )

ProbeInitialRestrictedStaleLocked == ~(
  /\ component = "initial"
  /\ initialKind = "initial"
  /\ initialCase = "restricted_config_stale"
  /\ initialRoleResult = "none"
  /\ initialLocked = TRUE
  /\ initialRouteCount = 0
  /\ initialRouteFirst = "none"
  /\ initialRouteSecond = "none"
  /\ initialResolveOutcome = "none"
  /\ initialResolveRole = "none"
  /\ initialResolveRoute = "none"
  /\ initialResolveModel = "none"
  /\ initialResolveEffort = "none"
  /\ initialGuardResult = FALSE
  /\ initialPermitAuthorized = FALSE
  /\ initialPermitBudget = FALSE
  /\ initialPermitLease = "none"
  )

ProbeResolveAstraOK == ~(
  /\ component = "initial"
  /\ initialKind = "resolve"
  /\ initialCase = "astra_ok"
  /\ initialRoleResult = "none"
  /\ initialLocked = FALSE
  /\ initialRouteCount = 0
  /\ initialRouteFirst = "none"
  /\ initialRouteSecond = "none"
  /\ initialResolveOutcome = "ok"
  /\ initialResolveRole = "dev"
  /\ initialResolveRoute = "astra"
  /\ initialResolveModel = "codex/gpt-6.3-astra"
  /\ initialResolveEffort = "medium"
  /\ initialGuardResult = FALSE
  /\ initialPermitAuthorized = FALSE
  /\ initialPermitBudget = FALSE
  /\ initialPermitLease = "none"
  )

ProbeResolveLockedRejected == ~(
  /\ component = "initial"
  /\ initialKind = "resolve"
  /\ initialCase = "locked"
  /\ initialRoleResult = "none"
  /\ initialLocked = FALSE
  /\ initialRouteCount = 0
  /\ initialRouteFirst = "none"
  /\ initialRouteSecond = "none"
  /\ initialResolveOutcome = "rejected"
  /\ initialResolveRole = "none"
  /\ initialResolveRoute = "none"
  /\ initialResolveModel = "none"
  /\ initialResolveEffort = "none"
  /\ initialGuardResult = FALSE
  /\ initialPermitAuthorized = FALSE
  /\ initialPermitBudget = FALSE
  /\ initialPermitLease = "none"
  )

ProbeGuardRetryFalse == ~(
  /\ component = "initial"
  /\ initialKind = "guard"
  /\ initialCase = "retry"
  /\ initialRoleResult = "none"
  /\ initialLocked = FALSE
  /\ initialRouteCount = 0
  /\ initialRouteFirst = "none"
  /\ initialRouteSecond = "none"
  /\ initialResolveOutcome = "none"
  /\ initialResolveRole = "none"
  /\ initialResolveRoute = "none"
  /\ initialResolveModel = "none"
  /\ initialResolveEffort = "none"
  /\ initialGuardResult = FALSE
  /\ initialPermitAuthorized = FALSE
  /\ initialPermitBudget = FALSE
  /\ initialPermitLease = "none"
  )

ProbePermitLockedDenied == ~(
  /\ component = "initial"
  /\ initialKind = "permit"
  /\ initialCase = "locked"
  /\ initialRoleResult = "none"
  /\ initialLocked = FALSE
  /\ initialRouteCount = 0
  /\ initialRouteFirst = "none"
  /\ initialRouteSecond = "none"
  /\ initialResolveOutcome = "none"
  /\ initialResolveRole = "none"
  /\ initialResolveRoute = "none"
  /\ initialResolveModel = "none"
  /\ initialResolveEffort = "none"
  /\ initialGuardResult = FALSE
  /\ initialPermitAuthorized = FALSE
  /\ initialPermitBudget = TRUE
  /\ initialPermitLease = "attempt"
  )

ProbeEvalShadowAdviceSkipped == ~(
  /\ component = "execute"
  /\ executeKind = "evaluate"
  /\ executeCase = "shadow_advice_ok"
  /\ executeOutcome = "shadow_skipped"
  /\ executeTargetMachine = "none"
  /\ executeTargetSession = "none"
  /\ executeNeedsRecover = FALSE
  /\ executeUnavailable = FALSE
  )

ProbeEvalLiveOrdinaryCommitted == ~(
  /\ component = "execute"
  /\ executeKind = "evaluate"
  /\ executeCase = "live_ordinary_committed"
  /\ executeOutcome = "committed"
  /\ executeTargetMachine = "none"
  /\ executeTargetSession = "none"
  /\ executeNeedsRecover = FALSE
  /\ executeUnavailable = FALSE
  )

ProbeEvalLiveHandoffCommitted == ~(
  /\ component = "execute"
  /\ executeKind = "evaluate"
  /\ executeCase = "live_handoff_ok_committed"
  /\ executeOutcome = "committed"
  /\ executeTargetMachine = "none"
  /\ executeTargetSession = "none"
  /\ executeNeedsRecover = FALSE
  /\ executeUnavailable = FALSE
  )

ProbeEvalPreGateRejected == ~(
  /\ component = "execute"
  /\ executeKind = "evaluate"
  /\ executeCase = "phase_not_execution"
  /\ executeOutcome = "rejected"
  /\ executeTargetMachine = "none"
  /\ executeTargetSession = "none"
  /\ executeNeedsRecover = FALSE
  /\ executeUnavailable = FALSE
  )

ProbeEvalRunErrorRejected == ~(
  /\ component = "execute"
  /\ executeKind = "evaluate"
  /\ executeCase = "live_mode_changed_rejected"
  /\ executeOutcome = "run_error"
  /\ executeTargetMachine = "none"
  /\ executeTargetSession = "none"
  /\ executeNeedsRecover = FALSE
  /\ executeUnavailable = FALSE
  )

ProbeHandoffTargetAccepted == ~(
  /\ component = "execute"
  /\ executeKind = "handofftarget"
  /\ executeCase = "accepted_ok"
  /\ executeOutcome = "accepted"
  /\ executeTargetMachine = "box"
  /\ executeTargetSession = "next"
  /\ executeNeedsRecover = FALSE
  /\ executeUnavailable = FALSE
  )

ProbeHandoffTargetNilRejected == ~(
  /\ component = "execute"
  /\ executeKind = "handofftarget"
  /\ executeCase = "nil_handoff"
  /\ executeOutcome = "rejected"
  /\ executeTargetMachine = "none"
  /\ executeTargetSession = "none"
  /\ executeNeedsRecover = FALSE
  /\ executeUnavailable = FALSE
  )

ProbeNeedsRecoverTrue == ~(
  /\ component = "execute"
  /\ executeKind = "needsrecover"
  /\ executeCase = "needs"
  /\ executeOutcome = "none"
  /\ executeTargetMachine = "none"
  /\ executeTargetSession = "none"
  /\ executeNeedsRecover = TRUE
  /\ executeUnavailable = FALSE
  )

ProbeRecoveredHandoffUnavailable == ~(
  /\ component = "execute"
  /\ executeKind = "recovered"
  /\ executeCase = "get_error"
  /\ executeOutcome = "rejected"
  /\ executeTargetMachine = "none"
  /\ executeTargetSession = "none"
  /\ executeNeedsRecover = FALSE
  /\ executeUnavailable = TRUE
  )

ProbeReserveError == ~(
  /\ component = "execute"
  /\ executeKind = "reserve"
  /\ executeCase = "check_err"
  /\ executeOutcome = "error"
  /\ executeTargetMachine = "none"
  /\ executeTargetSession = "none"
  /\ executeNeedsRecover = FALSE
  /\ executeUnavailable = FALSE
  )

ProbeKeepTwoNewCycle == ~(
  /\ component = "rework"
  /\ reworkKind = "keep"
  /\ reworkCase = "two_new_cycle"
  /\ reworkCount = 2
  /\ reworkFoldVerdict = "none"
  /\ reworkFoldKind = "none"
  /\ reworkLadderAction = "none"
  /\ reworkLadderHandled = FALSE
  /\ reworkQualityOutcome = "none"
  /\ reworkQualityCount = 0
  /\ reworkQualityProposal = "none"
  /\ reworkQualityNext = FALSE
  /\ reworkRetryDelivery = FALSE
  )

ProbeKeepPureExternalZero == ~(
  /\ component = "rework"
  /\ reworkKind = "keep"
  /\ reworkCase = "pure_external"
  /\ reworkCount = 0
  /\ reworkFoldVerdict = "none"
  /\ reworkFoldKind = "none"
  /\ reworkLadderAction = "none"
  /\ reworkLadderHandled = FALSE
  /\ reworkQualityOutcome = "none"
  /\ reworkQualityCount = 0
  /\ reworkQualityProposal = "none"
  /\ reworkQualityNext = FALSE
  /\ reworkRetryDelivery = FALSE
  )

ProbeKeepUserCheckContinues == ~(
  /\ component = "rework"
  /\ reworkKind = "keep"
  /\ reworkCase = "user_check_continues"
  /\ reworkCount = 1
  /\ reworkFoldVerdict = "none"
  /\ reworkFoldKind = "none"
  /\ reworkLadderAction = "none"
  /\ reworkLadderHandled = FALSE
  /\ reworkQualityOutcome = "none"
  /\ reworkQualityCount = 0
  /\ reworkQualityProposal = "none"
  /\ reworkQualityNext = FALSE
  /\ reworkRetryDelivery = FALSE
  )

ProbeLadderPreReopenFolded == ~(
  /\ component = "rework"
  /\ reworkKind = "ladder"
  /\ reworkCase = "pre_reopen_folded"
  /\ reworkCount = 0
  /\ reworkFoldVerdict = "accepted"
  /\ reworkFoldKind = ""
  /\ reworkLadderAction = "none"
  /\ reworkLadderHandled = FALSE
  /\ reworkQualityOutcome = "none"
  /\ reworkQualityCount = 0
  /\ reworkQualityProposal = "none"
  /\ reworkQualityNext = FALSE
  /\ reworkRetryDelivery = FALSE
  )

ProbeLadderQualityDefectKind == ~(
  /\ component = "rework"
  /\ reworkKind = "ladder"
  /\ reworkCase = "quality_defect_marked"
  /\ reworkCount = 0
  /\ reworkFoldVerdict = "rework"
  /\ reworkFoldKind = "quality_defect"
  /\ reworkLadderAction = "none"
  /\ reworkLadderHandled = FALSE
  /\ reworkQualityOutcome = "none"
  /\ reworkQualityCount = 0
  /\ reworkQualityProposal = "none"
  /\ reworkQualityNext = FALSE
  /\ reworkRetryDelivery = FALSE
  )

ProbeQualityCount1Retry == ~(
  /\ component = "rework"
  /\ reworkKind = "quality"
  /\ reworkCase = "count1_retry"
  /\ reworkCount = 0
  /\ reworkFoldVerdict = "none"
  /\ reworkFoldKind = "none"
  /\ reworkLadderAction = "none"
  /\ reworkLadderHandled = FALSE
  /\ reworkQualityOutcome = "accepted"
  /\ reworkQualityCount = 1
  /\ reworkQualityProposal = "retry"
  /\ reworkQualityNext = FALSE
  /\ reworkRetryDelivery = FALSE
  )

ProbeQualityCount2Handoff == ~(
  /\ component = "rework"
  /\ reworkKind = "quality"
  /\ reworkCase = "count2_handoff"
  /\ reworkCount = 0
  /\ reworkFoldVerdict = "none"
  /\ reworkFoldKind = "none"
  /\ reworkLadderAction = "none"
  /\ reworkLadderHandled = FALSE
  /\ reworkQualityOutcome = "accepted"
  /\ reworkQualityCount = 2
  /\ reworkQualityProposal = "handoff"
  /\ reworkQualityNext = FALSE
  /\ reworkRetryDelivery = FALSE
  )

ProbeQualityCount3Keep == ~(
  /\ component = "rework"
  /\ reworkKind = "quality"
  /\ reworkCase = "count3_keep"
  /\ reworkCount = 0
  /\ reworkFoldVerdict = "none"
  /\ reworkFoldKind = "none"
  /\ reworkLadderAction = "none"
  /\ reworkLadderHandled = FALSE
  /\ reworkQualityOutcome = "accepted"
  /\ reworkQualityCount = 3
  /\ reworkQualityProposal = "keep"
  /\ reworkQualityNext = FALSE
  /\ reworkRetryDelivery = FALSE
  )

ProbeQualityMissingIdentityRejected == ~(
  /\ component = "rework"
  /\ reworkKind = "quality"
  /\ reworkCase = "missing_identity"
  /\ reworkCount = 0
  /\ reworkFoldVerdict = "none"
  /\ reworkFoldKind = "none"
  /\ reworkLadderAction = "none"
  /\ reworkLadderHandled = FALSE
  /\ reworkQualityOutcome = "rejected"
  /\ reworkQualityCount = 0
  /\ reworkQualityProposal = "none"
  /\ reworkQualityNext = FALSE
  /\ reworkRetryDelivery = FALSE
  )

ProbeEscalateNextAfterReopen == ~(
  /\ component = "rework"
  /\ reworkKind = "escalate"
  /\ reworkCase = "next_after_reopen"
  /\ reworkCount = 0
  /\ reworkFoldVerdict = "none"
  /\ reworkFoldKind = "none"
  /\ reworkLadderAction = "next"
  /\ reworkLadderHandled = TRUE
  /\ reworkQualityOutcome = "none"
  /\ reworkQualityCount = 0
  /\ reworkQualityProposal = "none"
  /\ reworkQualityNext = FALSE
  /\ reworkRetryDelivery = FALSE
  )

ProbeEscalateDisabled == ~(
  /\ component = "rework"
  /\ reworkKind = "escalate"
  /\ reworkCase = "disabled"
  /\ reworkCount = 0
  /\ reworkFoldVerdict = "none"
  /\ reworkFoldKind = "none"
  /\ reworkLadderAction = ""
  /\ reworkLadderHandled = FALSE
  /\ reworkQualityOutcome = "none"
  /\ reworkQualityCount = 0
  /\ reworkQualityProposal = "none"
  /\ reworkQualityNext = FALSE
  /\ reworkRetryDelivery = FALSE
  )

ProbeRetryContextSet == ~(
  /\ component = "rework"
  /\ reworkKind = "escalate"
  /\ reworkCase = "retry_context_set"
  /\ reworkCount = 0
  /\ reworkFoldVerdict = "none"
  /\ reworkFoldKind = "none"
  /\ reworkLadderAction = "retry"
  /\ reworkLadderHandled = FALSE
  /\ reworkQualityOutcome = "none"
  /\ reworkQualityCount = 0
  /\ reworkQualityProposal = "none"
  /\ reworkQualityNext = FALSE
  /\ reworkRetryDelivery = TRUE
  )

ProbeWaitInsertOK == ~(
  /\ component = "wait"
  /\ waitKind = "store"
  /\ waitCase = "insert_ok"
  /\ waitResult = "inserted"
  /\ waitPhase = "stored"
  /\ waitOpen = TRUE
  /\ waitStamp = 1
  /\ waitRev = 1
  /\ waitStored = 1
  /\ waitListed = 0
  /\ waitAdvanced = FALSE
  /\ waitGateError = "none"
  /\ waitExample = "none"
  /\ waitDeadline = "none"
  /\ waitTarget = "none"
  /\ waitReason = "none"
  /\ waitEvidence = "none"
  /\ waitSkip = FALSE
  )

ProbeWaitInsertBadKeyRejected == ~(
  /\ component = "wait"
  /\ waitKind = "store"
  /\ waitCase = "bad_key"
  /\ waitResult = "rejected"
  /\ waitPhase = "rejected"
  /\ waitOpen = FALSE
  /\ waitStamp = 0
  /\ waitRev = 0
  /\ waitStored = 0
  /\ waitListed = 0
  /\ waitAdvanced = FALSE
  /\ waitGateError = "none"
  /\ waitExample = "none"
  /\ waitDeadline = "none"
  /\ waitTarget = "none"
  /\ waitReason = "none"
  /\ waitEvidence = "none"
  /\ waitSkip = FALSE
  )

ProbeWaitDuplicateLoses == ~(
  /\ component = "wait"
  /\ waitKind = "store"
  /\ waitCase = "duplicate"
  /\ waitResult = "duplicate"
  /\ waitPhase = "stored"
  /\ waitOpen = TRUE
  /\ waitStamp = 1
  /\ waitRev = 1
  /\ waitStored = 1
  /\ waitListed = 0
  /\ waitAdvanced = FALSE
  /\ waitGateError = "none"
  /\ waitExample = "none"
  /\ waitDeadline = "none"
  /\ waitTarget = "none"
  /\ waitReason = "none"
  /\ waitEvidence = "none"
  /\ waitSkip = FALSE
  )

ProbeWaitUpdateOKAdvanced == ~(
  /\ component = "wait"
  /\ waitKind = "store"
  /\ waitCase = "update_ok"
  /\ waitResult = "updated"
  /\ waitPhase = "closed"
  /\ waitOpen = FALSE
  /\ waitStamp = 2
  /\ waitRev = 2
  /\ waitStored = 1
  /\ waitListed = 0
  /\ waitAdvanced = TRUE
  /\ waitGateError = "none"
  /\ waitExample = "none"
  /\ waitDeadline = "none"
  /\ waitTarget = "none"
  /\ waitReason = "none"
  /\ waitEvidence = "none"
  /\ waitSkip = FALSE
  )

ProbeWaitUpdateForcesAdvance == ~(
  /\ component = "wait"
  /\ waitKind = "store"
  /\ waitCase = "update_forces_advance"
  /\ waitResult = "updated"
  /\ waitPhase = "closed"
  /\ waitOpen = FALSE
  /\ waitStamp = 2
  /\ waitRev = 2
  /\ waitStored = 1
  /\ waitListed = 0
  /\ waitAdvanced = TRUE
  /\ waitGateError = "none"
  /\ waitExample = "none"
  /\ waitDeadline = "none"
  /\ waitTarget = "none"
  /\ waitReason = "none"
  /\ waitEvidence = "none"
  /\ waitSkip = FALSE
  )

ProbeWaitUpdateLostCAS == ~(
  /\ component = "wait"
  /\ waitKind = "store"
  /\ waitCase = "update_lost_cas"
  /\ waitResult = "lost_cas"
  /\ waitPhase = "stored"
  /\ waitOpen = TRUE
  /\ waitStamp = 1
  /\ waitRev = 1
  /\ waitStored = 1
  /\ waitListed = 0
  /\ waitAdvanced = FALSE
  /\ waitGateError = "none"
  /\ waitExample = "none"
  /\ waitDeadline = "none"
  /\ waitTarget = "none"
  /\ waitReason = "none"
  /\ waitEvidence = "none"
  /\ waitSkip = FALSE
  )

ProbeWaitUpdateClosedNoop == ~(
  /\ component = "wait"
  /\ waitKind = "store"
  /\ waitCase = "update_closed_noop"
  /\ waitResult = "noop"
  /\ waitPhase = "closed"
  /\ waitOpen = FALSE
  /\ waitStamp = 2
  /\ waitRev = 2
  /\ waitStored = 1
  /\ waitListed = 0
  /\ waitAdvanced = TRUE
  /\ waitGateError = "none"
  /\ waitExample = "none"
  /\ waitDeadline = "none"
  /\ waitTarget = "none"
  /\ waitReason = "none"
  /\ waitEvidence = "none"
  /\ waitSkip = FALSE
  )

ProbeWaitListOpen == ~(
  /\ component = "wait"
  /\ waitKind = "store"
  /\ waitCase = "list_open"
  /\ waitResult = "open_listed"
  /\ waitPhase = "stored"
  /\ waitOpen = TRUE
  /\ waitStamp = 1
  /\ waitRev = 1
  /\ waitStored = 1
  /\ waitListed = 1
  /\ waitAdvanced = FALSE
  /\ waitGateError = "none"
  /\ waitExample = "none"
  /\ waitDeadline = "none"
  /\ waitTarget = "none"
  /\ waitReason = "none"
  /\ waitEvidence = "none"
  /\ waitSkip = FALSE
  )

ProbeWaitListSkipsClosed == ~(
  /\ component = "wait"
  /\ waitKind = "store"
  /\ waitCase = "list_skips_closed"
  /\ waitResult = "closed_skipped"
  /\ waitPhase = "closed"
  /\ waitOpen = FALSE
  /\ waitStamp = 2
  /\ waitRev = 2
  /\ waitStored = 1
  /\ waitListed = 0
  /\ waitAdvanced = TRUE
  /\ waitGateError = "none"
  /\ waitExample = "none"
  /\ waitDeadline = "none"
  /\ waitTarget = "none"
  /\ waitReason = "none"
  /\ waitEvidence = "none"
  /\ waitSkip = FALSE
  )

ProbeWaitLoadBadKeyRejected == ~(
  /\ component = "wait"
  /\ waitKind = "store"
  /\ waitCase = "load_bad_key"
  /\ waitResult = "rejected"
  /\ waitPhase = "idle"
  /\ waitOpen = FALSE
  /\ waitStamp = 0
  /\ waitRev = 0
  /\ waitStored = 0
  /\ waitListed = 0
  /\ waitAdvanced = FALSE
  /\ waitGateError = "none"
  /\ waitExample = "none"
  /\ waitDeadline = "none"
  /\ waitTarget = "none"
  /\ waitReason = "none"
  /\ waitEvidence = "none"
  /\ waitSkip = FALSE
  )

ProbeWaitListRejected == ~(
  /\ component = "wait"
  /\ waitKind = "store"
  /\ waitCase = "list_bad_row"
  /\ waitResult = "rejected"
  /\ waitPhase = "rejected"
  /\ waitOpen = FALSE
  /\ waitStamp = 0
  /\ waitRev = 0
  /\ waitStored = 0
  /\ waitListed = 0
  /\ waitAdvanced = FALSE
  /\ waitGateError = "none"
  /\ waitExample = "none"
  /\ waitDeadline = "none"
  /\ waitTarget = "none"
  /\ waitReason = "none"
  /\ waitEvidence = "none"
  /\ waitSkip = FALSE
  )

ProbeRegisterMissingWatchExample == ~(
  /\ component = "wait"
  /\ waitKind = "register"
  /\ waitCase = "defaults_missing_watch_command"
  /\ waitResult = "rejected"
  /\ waitPhase = "idle"
  /\ waitOpen = FALSE
  /\ waitStamp = 0
  /\ waitRev = 0
  /\ waitStored = 0
  /\ waitListed = 0
  /\ waitAdvanced = FALSE
  /\ waitGateError = "missing_watch_args"
  /\ waitExample = "watch_changed"
  /\ waitDeadline = "none"
  /\ waitTarget = "none"
  /\ waitReason = "none"
  /\ waitEvidence = "none"
  /\ waitSkip = FALSE
  )

ProbeRegisterMatchAnyExample == ~(
  /\ component = "wait"
  /\ waitKind = "register"
  /\ waitCase = "defaults_match_without_pattern"
  /\ waitResult = "rejected"
  /\ waitPhase = "idle"
  /\ waitOpen = FALSE
  /\ waitStamp = 0
  /\ waitRev = 0
  /\ waitStored = 0
  /\ waitListed = 0
  /\ waitAdvanced = FALSE
  /\ waitGateError = "ambiguous_watch"
  /\ waitExample = "watch_any"
  /\ waitDeadline = "none"
  /\ waitTarget = "none"
  /\ waitReason = "none"
  /\ waitEvidence = "none"
  /\ waitSkip = FALSE
  )

ProbeRegisterPRExampleOK == ~(
  /\ component = "wait"
  /\ waitKind = "register"
  /\ waitCase = "defaults_pr_example_ok"
  /\ waitResult = "accepted"
  /\ waitPhase = "idle"
  /\ waitOpen = FALSE
  /\ waitStamp = 0
  /\ waitRev = 0
  /\ waitStored = 0
  /\ waitListed = 0
  /\ waitAdvanced = FALSE
  /\ waitGateError = "none"
  /\ waitExample = "none"
  /\ waitDeadline = "two_hours"
  /\ waitTarget = "none"
  /\ waitReason = "none"
  /\ waitEvidence = "none"
  /\ waitSkip = FALSE
  )

ProbeRegisterDeployExample == ~(
  /\ component = "wait"
  /\ waitKind = "register"
  /\ waitCase = "defaults_deploy_missing_fields"
  /\ waitResult = "rejected"
  /\ waitPhase = "idle"
  /\ waitOpen = FALSE
  /\ waitStamp = 0
  /\ waitRev = 0
  /\ waitStored = 0
  /\ waitListed = 0
  /\ waitAdvanced = FALSE
  /\ waitGateError = "deploy_missing"
  /\ waitExample = "deploy"
  /\ waitDeadline = "none"
  /\ waitTarget = "none"
  /\ waitReason = "none"
  /\ waitEvidence = "none"
  /\ waitSkip = FALSE
  )

ProbeParkExplicit == ~(
  /\ component = "wait"
  /\ waitKind = "park"
  /\ waitCase = "explicit_until"
  /\ waitResult = "ok"
  /\ waitPhase = "idle"
  /\ waitOpen = FALSE
  /\ waitStamp = 0
  /\ waitRev = 0
  /\ waitStored = 0
  /\ waitListed = 0
  /\ waitAdvanced = FALSE
  /\ waitGateError = "none"
  /\ waitExample = "none"
  /\ waitDeadline = "explicit"
  /\ waitTarget = "background_task:job1"
  /\ waitReason = "short"
  /\ waitEvidence = "raw"
  /\ waitSkip = FALSE
  )

ProbeParkDefault == ~(
  /\ component = "wait"
  /\ waitKind = "park"
  /\ waitCase = "empty_uses_default"
  /\ waitResult = "ok"
  /\ waitPhase = "idle"
  /\ waitOpen = FALSE
  /\ waitStamp = 0
  /\ waitRev = 0
  /\ waitStored = 0
  /\ waitListed = 0
  /\ waitAdvanced = FALSE
  /\ waitGateError = "none"
  /\ waitExample = "none"
  /\ waitDeadline = "default"
  /\ waitTarget = "background_task:job1"
  /\ waitReason = "short"
  /\ waitEvidence = "raw"
  /\ waitSkip = FALSE
  )

ProbeParkClipped == ~(
  /\ component = "wait"
  /\ waitKind = "park"
  /\ waitCase = "clipped_reason"
  /\ waitResult = "ok"
  /\ waitPhase = "idle"
  /\ waitOpen = FALSE
  /\ waitStamp = 0
  /\ waitRev = 0
  /\ waitStored = 0
  /\ waitListed = 0
  /\ waitAdvanced = FALSE
  /\ waitGateError = "none"
  /\ waitExample = "none"
  /\ waitDeadline = "explicit"
  /\ waitTarget = "background_task:job1"
  /\ waitReason = "clipped"
  /\ waitEvidence = "raw"
  /\ waitSkip = FALSE
  )

ProbeParkInvalidError == ~(
  /\ component = "wait"
  /\ waitKind = "park"
  /\ waitCase = "invalid_until"
  /\ waitResult = "error"
  /\ waitPhase = "idle"
  /\ waitOpen = FALSE
  /\ waitStamp = 0
  /\ waitRev = 0
  /\ waitStored = 0
  /\ waitListed = 0
  /\ waitAdvanced = FALSE
  /\ waitGateError = "none"
  /\ waitExample = "none"
  /\ waitDeadline = "none"
  /\ waitTarget = "none"
  /\ waitReason = "none"
  /\ waitEvidence = "none"
  /\ waitSkip = FALSE
  )

ProbeAdmitOK == ~(
  /\ component = "wait"
  /\ waitKind = "admit"
  /\ waitCase = "admit_ok"
  /\ waitResult = "accepted"
  /\ waitPhase = "idle"
  /\ waitOpen = FALSE
  /\ waitStamp = 0
  /\ waitRev = 0
  /\ waitStored = 0
  /\ waitListed = 0
  /\ waitAdvanced = FALSE
  /\ waitGateError = "none"
  /\ waitExample = "none"
  /\ waitDeadline = "none"
  /\ waitTarget = "none"
  /\ waitReason = "none"
  /\ waitEvidence = "none"
  /\ waitSkip = FALSE
  )

ProbeAdmitMixedRejected == ~(
  /\ component = "wait"
  /\ waitKind = "admit"
  /\ waitCase = "mixed"
  /\ waitResult = "rejected"
  /\ waitPhase = "idle"
  /\ waitOpen = FALSE
  /\ waitStamp = 0
  /\ waitRev = 0
  /\ waitStored = 0
  /\ waitListed = 0
  /\ waitAdvanced = FALSE
  /\ waitGateError = "none"
  /\ waitExample = "none"
  /\ waitDeadline = "none"
  /\ waitTarget = "none"
  /\ waitReason = "none"
  /\ waitEvidence = "none"
  /\ waitSkip = FALSE
  )

ProbeHitCompletedOK == ~(
  /\ component = "wait"
  /\ waitKind = "hit"
  /\ waitCase = "completed_proof_ok"
  /\ waitResult = "hit"
  /\ waitPhase = "idle"
  /\ waitOpen = FALSE
  /\ waitStamp = 0
  /\ waitRev = 0
  /\ waitStored = 0
  /\ waitListed = 0
  /\ waitAdvanced = FALSE
  /\ waitGateError = "none"
  /\ waitExample = "none"
  /\ waitDeadline = "none"
  /\ waitTarget = "none"
  /\ waitReason = "none"
  /\ waitEvidence = "none"
  /\ waitSkip = FALSE
  )

ProbeHitProofMismatchRejected == ~(
  /\ component = "wait"
  /\ waitKind = "hit"
  /\ waitCase = "completed_proof_mismatch"
  /\ waitResult = "rejected"
  /\ waitPhase = "idle"
  /\ waitOpen = FALSE
  /\ waitStamp = 0
  /\ waitRev = 0
  /\ waitStored = 0
  /\ waitListed = 0
  /\ waitAdvanced = FALSE
  /\ waitGateError = "none"
  /\ waitExample = "none"
  /\ waitDeadline = "none"
  /\ waitTarget = "none"
  /\ waitReason = "none"
  /\ waitEvidence = "none"
  /\ waitSkip = FALSE
  )

ProbeReceiveOK == ~(
  /\ component = "wait"
  /\ waitKind = "receive"
  /\ waitCase = "receive_ok"
  /\ waitResult = "accepted"
  /\ waitPhase = "idle"
  /\ waitOpen = FALSE
  /\ waitStamp = 0
  /\ waitRev = 0
  /\ waitStored = 0
  /\ waitListed = 0
  /\ waitAdvanced = FALSE
  /\ waitGateError = "none"
  /\ waitExample = "none"
  /\ waitDeadline = "none"
  /\ waitTarget = "none"
  /\ waitReason = "none"
  /\ waitEvidence = "none"
  /\ waitSkip = FALSE
  )

ProbeReceiveConflictRejected == ~(
  /\ component = "wait"
  /\ waitKind = "receive"
  /\ waitCase = "replay_conflict"
  /\ waitResult = "rejected"
  /\ waitPhase = "idle"
  /\ waitOpen = FALSE
  /\ waitStamp = 0
  /\ waitRev = 0
  /\ waitStored = 0
  /\ waitListed = 0
  /\ waitAdvanced = FALSE
  /\ waitGateError = "none"
  /\ waitExample = "none"
  /\ waitDeadline = "none"
  /\ waitTarget = "none"
  /\ waitReason = "none"
  /\ waitEvidence = "none"
  /\ waitSkip = FALSE
  )

ProbeReceiveStaleEventRejected == ~(
  /\ component = "wait"
  /\ waitKind = "receive"
  /\ waitCase = "stale_event"
  /\ waitResult = "rejected"
  /\ waitPhase = "idle"
  /\ waitOpen = FALSE
  /\ waitStamp = 0
  /\ waitRev = 0
  /\ waitStored = 0
  /\ waitListed = 0
  /\ waitAdvanced = FALSE
  /\ waitGateError = "none"
  /\ waitExample = "none"
  /\ waitDeadline = "none"
  /\ waitTarget = "none"
  /\ waitReason = "none"
  /\ waitEvidence = "none"
  /\ waitSkip = FALSE
  )

ProbeSweepErrorSkip == ~(
  /\ component = "wait"
  /\ waitKind = "sweep"
  /\ waitCase = "error_skip"
  /\ waitResult = "error"
  /\ waitPhase = "idle"
  /\ waitOpen = FALSE
  /\ waitStamp = 0
  /\ waitRev = 0
  /\ waitStored = 0
  /\ waitListed = 0
  /\ waitAdvanced = FALSE
  /\ waitGateError = "none"
  /\ waitExample = "none"
  /\ waitDeadline = "none"
  /\ waitTarget = "none"
  /\ waitReason = "none"
  /\ waitEvidence = "none"
  /\ waitSkip = TRUE
  )

ProbeCompleteResume == ~(
  /\ component = "wait"
  /\ waitKind = "complete"
  /\ waitCase = "resume_registered"
  /\ waitResult = "accepted"
  /\ waitPhase = "idle"
  /\ waitOpen = FALSE
  /\ waitStamp = 0
  /\ waitRev = 0
  /\ waitStored = 0
  /\ waitListed = 0
  /\ waitAdvanced = FALSE
  /\ waitGateError = "none"
  /\ waitExample = "none"
  /\ waitDeadline = "none"
  /\ waitTarget = "none"
  /\ waitReason = "none"
  /\ waitEvidence = "none"
  /\ waitSkip = FALSE
  )

ProbeShadowAllowed == ~(
  /\ component = "turn"
  /\ turnKind = "shadow"
  /\ turnCase = "mode_shadow_allowed"
  /\ turnShadowResult = TRUE
  /\ turnOutcome = "none"
  /\ turnPattern = "none"
  /\ turnRoundsDistinct = FALSE
  /\ turnEvidenceDistinct = FALSE
  /\ turnRedacted = FALSE
  /\ turnOwnerText = "none"
  /\ turnOwnerStarter = FALSE
  /\ turnOwnerAllowed = FALSE
  )

ProbeShadowProjectOutFalse == ~(
  /\ component = "turn"
  /\ turnKind = "shadow"
  /\ turnCase = "mode_shadow_project_out"
  /\ turnShadowResult = FALSE
  /\ turnOutcome = "none"
  /\ turnPattern = "none"
  /\ turnRoundsDistinct = FALSE
  /\ turnEvidenceDistinct = FALSE
  /\ turnRedacted = FALSE
  /\ turnOwnerText = "none"
  /\ turnOwnerStarter = FALSE
  /\ turnOwnerAllowed = FALSE
  )

ProbeTurnRepeatedConclusion == ~(
  /\ component = "turn"
  /\ turnKind = "turn"
  /\ turnCase = "repeated_conclusion"
  /\ turnShadowResult = FALSE
  /\ turnOutcome = "published"
  /\ turnPattern = "repeated_conclusion"
  /\ turnRoundsDistinct = TRUE
  /\ turnEvidenceDistinct = TRUE
  /\ turnRedacted = TRUE
  /\ turnOwnerText = "none"
  /\ turnOwnerStarter = FALSE
  /\ turnOwnerAllowed = FALSE
  )

ProbeTurnTodoWritePromise == ~(
  /\ component = "turn"
  /\ turnKind = "turn"
  /\ turnCase = "todo_write_promise"
  /\ turnShadowResult = FALSE
  /\ turnOutcome = "published"
  /\ turnPattern = "repeated_promise_unfulfilled"
  /\ turnRoundsDistinct = TRUE
  /\ turnEvidenceDistinct = TRUE
  /\ turnRedacted = TRUE
  /\ turnOwnerText = "none"
  /\ turnOwnerStarter = FALSE
  /\ turnOwnerAllowed = FALSE
  )

ProbeTurnSameActionSameResult == ~(
  /\ component = "turn"
  /\ turnKind = "turn"
  /\ turnCase = "same_action_same_result"
  /\ turnShadowResult = FALSE
  /\ turnOutcome = "published"
  /\ turnPattern = "same_action_same_result"
  /\ turnRoundsDistinct = TRUE
  /\ turnEvidenceDistinct = TRUE
  /\ turnRedacted = TRUE
  /\ turnOwnerText = "none"
  /\ turnOwnerStarter = FALSE
  /\ turnOwnerAllowed = FALSE
  )

ProbeTurnModeOffNoPublish == ~(
  /\ component = "turn"
  /\ turnKind = "turn"
  /\ turnCase = "mode_off_no_publish"
  /\ turnShadowResult = FALSE
  /\ turnOutcome = "no_sample"
  /\ turnPattern = "none"
  /\ turnRoundsDistinct = FALSE
  /\ turnEvidenceDistinct = FALSE
  /\ turnRedacted = FALSE
  /\ turnOwnerText = "none"
  /\ turnOwnerStarter = FALSE
  /\ turnOwnerAllowed = FALSE
  )

ProbeTurnCounterOnlyNoPublish == ~(
  /\ component = "turn"
  /\ turnKind = "turn"
  /\ turnCase = "counter_only"
  /\ turnShadowResult = FALSE
  /\ turnOutcome = "no_sample"
  /\ turnPattern = "none"
  /\ turnRoundsDistinct = FALSE
  /\ turnEvidenceDistinct = FALSE
  /\ turnRedacted = FALSE
  /\ turnOwnerText = "none"
  /\ turnOwnerStarter = FALSE
  /\ turnOwnerAllowed = FALSE
  )

ProbeTurnUnclosedNoPublish == ~(
  /\ component = "turn"
  /\ turnKind = "turn"
  /\ turnCase = "unclosed_tool_use"
  /\ turnShadowResult = FALSE
  /\ turnOutcome = "no_sample"
  /\ turnPattern = "none"
  /\ turnRoundsDistinct = FALSE
  /\ turnEvidenceDistinct = FALSE
  /\ turnRedacted = FALSE
  /\ turnOwnerText = "none"
  /\ turnOwnerStarter = FALSE
  /\ turnOwnerAllowed = FALSE
  )

ProbeTurnStoreError == ~(
  /\ component = "turn"
  /\ turnKind = "turn"
  /\ turnCase = "store_missing_error"
  /\ turnShadowResult = FALSE
  /\ turnOutcome = "error"
  /\ turnPattern = "none"
  /\ turnRoundsDistinct = FALSE
  /\ turnEvidenceDistinct = FALSE
  /\ turnRedacted = FALSE
  /\ turnOwnerText = "none"
  /\ turnOwnerStarter = FALSE
  /\ turnOwnerAllowed = FALSE
  )

ProbeOwnerTextHello == ~(
  /\ component = "turn"
  /\ turnKind = "ownertext"
  /\ turnCase = "valid_hello"
  /\ turnShadowResult = FALSE
  /\ turnOutcome = "none"
  /\ turnPattern = "none"
  /\ turnRoundsDistinct = FALSE
  /\ turnEvidenceDistinct = FALSE
  /\ turnRedacted = FALSE
  /\ turnOwnerText = "hello"
  /\ turnOwnerStarter = FALSE
  /\ turnOwnerAllowed = FALSE
  )

ProbeOwnerStarterQueuedOnlyFalse == ~(
  /\ component = "turn"
  /\ turnKind = "starter"
  /\ turnCase = "owner_queued_only"
  /\ turnShadowResult = FALSE
  /\ turnOutcome = "none"
  /\ turnPattern = "none"
  /\ turnRoundsDistinct = FALSE
  /\ turnEvidenceDistinct = FALSE
  /\ turnRedacted = FALSE
  /\ turnOwnerText = "none"
  /\ turnOwnerStarter = FALSE
  /\ turnOwnerAllowed = FALSE
  )

ProbeOwnerAllowedPrefix == ~(
  /\ component = "turn"
  /\ turnKind = "allowed"
  /\ turnCase = "prefix_match"
  /\ turnShadowResult = FALSE
  /\ turnOutcome = "none"
  /\ turnPattern = "none"
  /\ turnRoundsDistinct = FALSE
  /\ turnEvidenceDistinct = FALSE
  /\ turnRedacted = FALSE
  /\ turnOwnerText = "none"
  /\ turnOwnerStarter = FALSE
  /\ turnOwnerAllowed = TRUE
  )

ProbeOwnerAllowedQueuedFalse == ~(
  /\ component = "turn"
  /\ turnKind = "allowed"
  /\ turnCase = "queued_only_false"
  /\ turnShadowResult = FALSE
  /\ turnOutcome = "none"
  /\ turnPattern = "none"
  /\ turnRoundsDistinct = FALSE
  /\ turnEvidenceDistinct = FALSE
  /\ turnRedacted = FALSE
  /\ turnOwnerText = "none"
  /\ turnOwnerStarter = FALSE
  /\ turnOwnerAllowed = FALSE
  )

ProbeClassMain == ~(
  /\ component = "settled"
  /\ settledKind = "class"
  /\ settledCase = "main_match"
  /\ settledClass = "main"
  /\ settledOwn = FALSE
  /\ settledEligible = FALSE
  /\ settledCriteria = "none"
  /\ settledSinceFound = FALSE
  /\ settledSinceKind = "none"
  /\ settledObserveOutcome = "none"
  )

ProbeClassLeader == ~(
  /\ component = "settled"
  /\ settledKind = "class"
  /\ settledCase = "leader"
  /\ settledClass = "leader"
  /\ settledOwn = FALSE
  /\ settledEligible = FALSE
  /\ settledCriteria = "none"
  /\ settledSinceFound = FALSE
  /\ settledSinceKind = "none"
  /\ settledObserveOutcome = "none"
  )

ProbeClassScheduled == ~(
  /\ component = "settled"
  /\ settledKind = "class"
  /\ settledCase = "task_conversation"
  /\ settledClass = "scheduled"
  /\ settledOwn = FALSE
  /\ settledEligible = FALSE
  /\ settledCriteria = "none"
  /\ settledSinceFound = FALSE
  /\ settledSinceKind = "none"
  /\ settledObserveOutcome = "none"
  )

ProbeClassOther == ~(
  /\ component = "settled"
  /\ settledKind = "class"
  /\ settledCase = "other"
  /\ settledClass = "other"
  /\ settledOwn = FALSE
  /\ settledEligible = FALSE
  /\ settledCriteria = "none"
  /\ settledSinceFound = FALSE
  /\ settledSinceKind = "none"
  /\ settledObserveOutcome = "none"
  )

ProbeOwnOneActive == ~(
  /\ component = "settled"
  /\ settledKind = "own"
  /\ settledCase = "one_active_match"
  /\ settledClass = "none"
  /\ settledOwn = TRUE
  /\ settledEligible = FALSE
  /\ settledCriteria = "none"
  /\ settledSinceFound = FALSE
  /\ settledSinceKind = "none"
  /\ settledObserveOutcome = "none"
  )

ProbeOwnTwoActiveFalse == ~(
  /\ component = "settled"
  /\ settledKind = "own"
  /\ settledCase = "two_active_both_match"
  /\ settledClass = "none"
  /\ settledOwn = FALSE
  /\ settledEligible = FALSE
  /\ settledCriteria = "none"
  /\ settledSinceFound = FALSE
  /\ settledSinceKind = "none"
  /\ settledObserveOutcome = "none"
  )

ProbeEligibleOK == ~(
  /\ component = "settled"
  /\ settledKind = "eligible"
  /\ settledCase = "eligible_ok"
  /\ settledClass = "none"
  /\ settledOwn = FALSE
  /\ settledEligible = TRUE
  /\ settledCriteria = "none"
  /\ settledSinceFound = FALSE
  /\ settledSinceKind = "none"
  /\ settledObserveOutcome = "none"
  )

ProbeEligibleWaitStateFalse == ~(
  /\ component = "settled"
  /\ settledKind = "eligible"
  /\ settledCase = "wait_state_present"
  /\ settledClass = "none"
  /\ settledOwn = FALSE
  /\ settledEligible = FALSE
  /\ settledCriteria = "none"
  /\ settledSinceFound = FALSE
  /\ settledSinceKind = "none"
  /\ settledObserveOutcome = "none"
  )

ProbeCriteriaDoneWhen == ~(
  /\ component = "settled"
  /\ settledKind = "criteria"
  /\ settledCase = "done_when_present"
  /\ settledClass = "none"
  /\ settledOwn = FALSE
  /\ settledEligible = FALSE
  /\ settledCriteria = "done_when_true"
  /\ settledSinceFound = FALSE
  /\ settledSinceKind = "none"
  /\ settledObserveOutcome = "none"
  )

ProbeSinceReviewLater == ~(
  /\ component = "settled"
  /\ settledKind = "since"
  /\ settledCase = "review_later"
  /\ settledClass = "none"
  /\ settledOwn = FALSE
  /\ settledEligible = FALSE
  /\ settledCriteria = "none"
  /\ settledSinceFound = TRUE
  /\ settledSinceKind = "review"
  /\ settledObserveOutcome = "none"
  )

ProbeObserveTurn == ~(
  /\ component = "settled"
  /\ settledKind = "observe"
  /\ settledCase = "followed_observe_ok"
  /\ settledClass = "none"
  /\ settledOwn = FALSE
  /\ settledEligible = FALSE
  /\ settledCriteria = "none"
  /\ settledSinceFound = FALSE
  /\ settledSinceKind = "none"
  /\ settledObserveOutcome = "turn_called"
  )

ProbeObserveNewerNoTurn == ~(
  /\ component = "settled"
  /\ settledKind = "observe"
  /\ settledCase = "not_followed_observe_newer_no_turn"
  /\ settledClass = "none"
  /\ settledOwn = FALSE
  /\ settledEligible = FALSE
  /\ settledCriteria = "none"
  /\ settledSinceFound = FALSE
  /\ settledSinceKind = "none"
  /\ settledObserveOutcome = "items_only"
  )

ProbeEvValidHeaderMatch == ~(
  /\ component = "evidence"
  /\ evidencePhase = "evidence"
  /\ evidenceCase = "valid_header_match"
  /\ evidenceOutcome = "valid"
  /\ evidenceMatch = "matched"
  /\ evidenceHasServed = TRUE
  /\ evidenceHasRequest = TRUE
  /\ evidenceTargetKind = "none"
  /\ evidenceRecordKey = "none"
  /\ evidenceRecordAction = "none"
  /\ evidenceBlocked = FALSE
  /\ evidenceUnavailable = FALSE
  )

ProbeEvValidPartialUnknown == ~(
  /\ component = "evidence"
  /\ evidencePhase = "evidence"
  /\ evidenceCase = "valid_partial_reply"
  /\ evidenceOutcome = "valid"
  /\ evidenceMatch = "unknown"
  /\ evidenceHasServed = TRUE
  /\ evidenceHasRequest = TRUE
  /\ evidenceTargetKind = "none"
  /\ evidenceRecordKey = "none"
  /\ evidenceRecordAction = "none"
  /\ evidenceBlocked = FALSE
  /\ evidenceUnavailable = FALSE
  )

ProbeEvValidWrongRequestNoServed == ~(
  /\ component = "evidence"
  /\ evidencePhase = "evidence"
  /\ evidenceCase = "valid_wrong_request"
  /\ evidenceOutcome = "valid"
  /\ evidenceMatch = "unknown"
  /\ evidenceHasServed = FALSE
  /\ evidenceHasRequest = TRUE
  /\ evidenceTargetKind = "none"
  /\ evidenceRecordKey = "none"
  /\ evidenceRecordAction = "none"
  /\ evidenceBlocked = FALSE
  /\ evidenceUnavailable = FALSE
  )

ProbeEvInvalidTodoEmpty == ~(
  /\ component = "evidence"
  /\ evidencePhase = "evidence"
  /\ evidenceCase = "invalid_todo_empty"
  /\ evidenceOutcome = "invalid"
  /\ evidenceMatch = "none"
  /\ evidenceHasServed = FALSE
  /\ evidenceHasRequest = FALSE
  /\ evidenceTargetKind = "none"
  /\ evidenceRecordKey = "none"
  /\ evidenceRecordAction = "none"
  /\ evidenceBlocked = FALSE
  /\ evidenceUnavailable = FALSE
  )

ProbeEvMatchExact == ~(
  /\ component = "evidence"
  /\ evidencePhase = "match"
  /\ evidenceCase = "exact"
  /\ evidenceOutcome = "none"
  /\ evidenceMatch = "matched"
  /\ evidenceHasServed = FALSE
  /\ evidenceHasRequest = FALSE
  /\ evidenceTargetKind = "none"
  /\ evidenceRecordKey = "none"
  /\ evidenceRecordAction = "none"
  /\ evidenceBlocked = FALSE
  /\ evidenceUnavailable = FALSE
  )

ProbeEvMatchModelDiffMismatch == ~(
  /\ component = "evidence"
  /\ evidencePhase = "match"
  /\ evidenceCase = "model_diff"
  /\ evidenceOutcome = "none"
  /\ evidenceMatch = "mismatch"
  /\ evidenceHasServed = FALSE
  /\ evidenceHasRequest = FALSE
  /\ evidenceTargetKind = "none"
  /\ evidenceRecordKey = "none"
  /\ evidenceRecordAction = "none"
  /\ evidenceBlocked = FALSE
  /\ evidenceUnavailable = FALSE
  )

ProbeStartTargetNoRunNil == ~(
  /\ component = "evidence"
  /\ evidencePhase = "starttarget"
  /\ evidenceCase = "no_run_or_handoff"
  /\ evidenceOutcome = "none"
  /\ evidenceMatch = "none"
  /\ evidenceHasServed = FALSE
  /\ evidenceHasRequest = FALSE
  /\ evidenceTargetKind = "nil"
  /\ evidenceRecordKey = "none"
  /\ evidenceRecordAction = "none"
  /\ evidenceBlocked = FALSE
  /\ evidenceUnavailable = FALSE
  )

ProbeStartTargetEnabledReceipt == ~(
  /\ component = "evidence"
  /\ evidencePhase = "starttarget"
  /\ evidenceCase = "usage_enabled_no_op"
  /\ evidenceOutcome = "none"
  /\ evidenceMatch = "none"
  /\ evidenceHasServed = FALSE
  /\ evidenceHasRequest = FALSE
  /\ evidenceTargetKind = "filled"
  /\ evidenceRecordKey = "none"
  /\ evidenceRecordAction = "none"
  /\ evidenceBlocked = FALSE
  /\ evidenceUnavailable = FALSE
  )

ProbeStartTargetReplayEmpty == ~(
  /\ component = "evidence"
  /\ evidencePhase = "starttarget"
  /\ evidenceCase = "usage_enabled_replay_op"
  /\ evidenceOutcome = "none"
  /\ evidenceMatch = "none"
  /\ evidenceHasServed = FALSE
  /\ evidenceHasRequest = FALSE
  /\ evidenceTargetKind = "empty"
  /\ evidenceRecordKey = "none"
  /\ evidenceRecordAction = "none"
  /\ evidenceBlocked = FALSE
  /\ evidenceUnavailable = FALSE
  )

ProbeRecordStartDefaultKey == ~(
  /\ component = "evidence"
  /\ evidencePhase = "record"
  /\ evidenceCase = "start_default_key"
  /\ evidenceOutcome = "recorded"
  /\ evidenceMatch = "none"
  /\ evidenceHasServed = FALSE
  /\ evidenceHasRequest = FALSE
  /\ evidenceTargetKind = "none"
  /\ evidenceRecordKey = "start_key"
  /\ evidenceRecordAction = "start"
  /\ evidenceBlocked = FALSE
  /\ evidenceUnavailable = FALSE
  )

ProbeRecordReplacementOK == ~(
  /\ component = "evidence"
  /\ evidencePhase = "record"
  /\ evidenceCase = "replacement_ok"
  /\ evidenceOutcome = "recorded"
  /\ evidenceMatch = "none"
  /\ evidenceHasServed = FALSE
  /\ evidenceHasRequest = FALSE
  /\ evidenceTargetKind = "none"
  /\ evidenceRecordKey = "quality_next_key"
  /\ evidenceRecordAction = "quality_next"
  /\ evidenceBlocked = FALSE
  /\ evidenceUnavailable = FALSE
  )

ProbeRecordStartNoRunSkipped == ~(
  /\ component = "evidence"
  /\ evidencePhase = "record"
  /\ evidenceCase = "start_no_run"
  /\ evidenceOutcome = "skipped"
  /\ evidenceMatch = "none"
  /\ evidenceHasServed = FALSE
  /\ evidenceHasRequest = FALSE
  /\ evidenceTargetKind = "none"
  /\ evidenceRecordKey = "none"
  /\ evidenceRecordAction = "none"
  /\ evidenceBlocked = FALSE
  /\ evidenceUnavailable = FALSE
  )

ProbeRetryWrongActionUnchanged == ~(
  /\ component = "evidence"
  /\ evidencePhase = "retry"
  /\ evidenceCase = "retry_wrong_action"
  /\ evidenceOutcome = "unchanged"
  /\ evidenceMatch = "none"
  /\ evidenceHasServed = FALSE
  /\ evidenceHasRequest = FALSE
  /\ evidenceTargetKind = "none"
  /\ evidenceRecordKey = "none"
  /\ evidenceRecordAction = "none"
  /\ evidenceBlocked = FALSE
  /\ evidenceUnavailable = FALSE
  )

ProbeBindGateDuplicateRejected == ~(
  /\ component = "evidence"
  /\ evidencePhase = "bindgate"
  /\ evidenceCase = "recovered_duplicate"
  /\ evidenceOutcome = "rejected"
  /\ evidenceMatch = "none"
  /\ evidenceHasServed = FALSE
  /\ evidenceHasRequest = FALSE
  /\ evidenceTargetKind = "none"
  /\ evidenceRecordKey = "none"
  /\ evidenceRecordAction = "none"
  /\ evidenceBlocked = FALSE
  /\ evidenceUnavailable = FALSE
  )

ProbeTransferStaleRequirementsBlocked == ~(
  /\ component = "evidence"
  /\ evidencePhase = "transfer"
  /\ evidenceCase = "stale_requirements_blocked"
  /\ evidenceOutcome = "rejected"
  /\ evidenceMatch = "none"
  /\ evidenceHasServed = FALSE
  /\ evidenceHasRequest = FALSE
  /\ evidenceTargetKind = "none"
  /\ evidenceRecordKey = "none"
  /\ evidenceRecordAction = "none"
  /\ evidenceBlocked = TRUE
  /\ evidenceUnavailable = FALSE
  )

ProbeTransferCompetingOneWinner == ~(
  /\ component = "evidence"
  /\ evidencePhase = "transfer"
  /\ evidenceCase = "competing_one_winner"
  /\ evidenceOutcome = "accepted"
  /\ evidenceMatch = "none"
  /\ evidenceHasServed = FALSE
  /\ evidenceHasRequest = FALSE
  /\ evidenceTargetKind = "none"
  /\ evidenceRecordKey = "none"
  /\ evidenceRecordAction = "none"
  /\ evidenceBlocked = TRUE
  /\ evidenceUnavailable = FALSE
  )

ProbeTransferLateReversalBlocked == ~(
  /\ component = "evidence"
  /\ evidencePhase = "transfer"
  /\ evidenceCase = "late_reversal_blocked"
  /\ evidenceOutcome = "rejected"
  /\ evidenceMatch = "none"
  /\ evidenceHasServed = FALSE
  /\ evidenceHasRequest = FALSE
  /\ evidenceTargetKind = "none"
  /\ evidenceRecordKey = "none"
  /\ evidenceRecordAction = "none"
  /\ evidenceBlocked = TRUE
  /\ evidenceUnavailable = FALSE
  )

ProbeTransferUnavailable == ~(
  /\ component = "evidence"
  /\ evidencePhase = "transfer"
  /\ evidenceCase = "recovered_handoff_unavailable"
  /\ evidenceOutcome = "unavailable"
  /\ evidenceMatch = "none"
  /\ evidenceHasServed = FALSE
  /\ evidenceHasRequest = FALSE
  /\ evidenceTargetKind = "none"
  /\ evidenceRecordKey = "none"
  /\ evidenceRecordAction = "none"
  /\ evidenceBlocked = FALSE
  /\ evidenceUnavailable = TRUE
  )

ProbeRulesEmptyCount == ~(
  /\ component = "rules"
  /\ rulesCase = "empty_count"
  /\ rulesOutcome = "rejected"
  /\ rulesReason = "no_rules"
  )

ProbeRulesTooMany == ~(
  /\ component = "rules"
  /\ rulesCase = "too_many"
  /\ rulesOutcome = "rejected"
  /\ rulesReason = "too_many"
  )

ProbeRulesUnknownClass == ~(
  /\ component = "rules"
  /\ rulesCase = "unknown_class"
  /\ rulesOutcome = "rejected"
  /\ rulesReason = "bad_class"
  )

ProbeRulesUnknownAction == ~(
  /\ component = "rules"
  /\ rulesCase = "unknown_action"
  /\ rulesOutcome = "rejected"
  /\ rulesReason = "unknown_action"
  )

ProbeRulesExpiryRequiredMissing == ~(
  /\ component = "rules"
  /\ rulesCase = "expiry_required_missing"
  /\ rulesOutcome = "rejected"
  /\ rulesReason = "expiry_required"
  )

ProbeRulesExpiryTooFarExtension == ~(
  /\ component = "rules"
  /\ rulesCase = "expiry_too_far_extension"
  /\ rulesOutcome = "rejected"
  /\ rulesReason = "expiry_too_far"
  )

ProbeRulesExpiryFarOwnerOK == ~(
  /\ component = "rules"
  /\ rulesCase = "expiry_far_owner_ok"
  /\ rulesOutcome = "accepted"
  /\ rulesReason = "none"
  )

ProbeRulesValidSingle == ~(
  /\ component = "rules"
  /\ rulesCase = "valid_single"
  /\ rulesOutcome = "accepted"
  /\ rulesReason = "none"
  )
(* PROBES_END *)

====
