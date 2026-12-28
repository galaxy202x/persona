------------------------------ MODULE LarkSyncU1 ------------------------------
(* Bounded TLA+ model of the larksync package boundaries in
   server/internal/modules/lark/larksync:

     service_switch.go   HandOver, TakeBack, attend, accountsFor,
                         tellMessages told cursor, follow health/order,
                         pre-tenure rollback, interrupted resume
     service_store.go    runStore.Commit refusing late commits after a
                         tenure change (ErrNotOwner / errNoBinding)
     service_run.go      per-binding runtime claim/release, holdRuns,
                         beginRun/markRevoked generation fencing, commitMu
                         against cursor deletion, removed-during-run cursor
                         cleanup, tryDropRuntime pins, finishRun stale
                         AuthorizedAt guard, single-flight accessToken
                         refresh, unsaved rotated token durability,
                         zero-expiry refresh-only-when-refused,
                         invalid_grant fail-closed, keepGrants 5m backoff,
                         remind 14/7/1 dedup and expiry, tickOnce gates,
                         due priority, KBKick clean-only
     service_connector.go Changes outbox pagination, Status rollup,
                         bindingSyncHealth/bindingHealth reconnect and
                         disabled projection, observe/endFailure/failedSteps
                         partial-run recovery and stepUnknown overflow
     service.go          botScopesVerified and clearDegradedIfVerified
     service_auth.go     pending auth expiry and cleanup, browser callback
                         state/owner checks, device poll terminal outcomes,
                         adopt enable rules
     service_register.go registration begin/poll terminal outcomes
     meeting_grant.go    OwnerToken scope check, AskOwner join/replace,
                         forwarded-page owner rejection, not-daily-enabled
                         meeting grant, last-waiter polling stop

   The model selects one of five disjoint components in Init so the
   reachable state space is the sum of the component machines rather than
   their product. Strict = TRUE models the current Go guards; Strict = FALSE
   is the ablation that lets HandOver commit despite a digest mismatch and
   must be caught by TLC through TenureSafe.

   The state space is bounded: each component selects a closed case from a
   finite set, counters are small bounded integers, and the always enabled
   Idle action keeps every terminal state live. *)

EXTENDS Integers, TLC

CONSTANT Strict

VARIABLES
  component,
  (* tenure: service_switch.go + service_store.go *)
  tnPhase, tnCase, tnOwner, tnGen, tnHeld, tnExtRunning, tnAccounts,
  tnDigestOK, tnRemoved, tnMsgSeq, tnToldGen, tnToldSeq, tnBaseSeq,
  tnEmitted, tnRunState, tnRunGen, tnCommitted, tnHostHealth, tnRunHealth,
  tnHealthAfter, tnChatAt, tnFullAt, tnFollowOrder, tnFollowed,
  tnSeqVal, tnSeqCalled, tnTheirsSeq,
  (* runtime: service_run.go bindingRuntime + service_routes.go revoke *)
  rtPhase, rtCase, rtMode, rtActiveRuns, rtHeld, rtRevoked, rtGen, rtRunGen,
  rtPendingDelete, rtRefreshActive, rtCursors, rtCommitRefused, rtHealth,
  rtBinding, rtDropped, rtCommitMu,
  (* token: service_run.go accessToken/keepGrants/remind *)
  tkPhase, tkCase, tkRefreshActive, tkRefreshAttempts, tkWaiters, tkToken,
  tkPersisted, tkUnsaved, tkHealth, tkGrantAttempts, tkGrantRetry,
  tkRemindDays, tkRemindedFor, tkPushes,
  (* sched: service_run.go tickOnce/observe + service_connector.go + service.go *)
  scPhase, scCase, scRuns, scMode, scPruned, scKick, scClean, scCursor,
  scNext, scMore, scPages, scStatus, scEnabled, scReauth, scHealth,
  scFullState, scIncState, scIncremental, scDisabled, scFailed,
  scActiveFailure, scStageState, scPartial, scCompleted,
  scIncActiveFailure, scIncFailed, scApproval, scVerified, scScopesOK,
  scHasAuthorized,
  (* auth: service_auth.go + service_register.go + meeting_grant.go *)
  auPhase, auCase, auPending, auExpired, auAccepted, auBound, auPollResult,
  auInterval, auScope, auGrantScopes, auNeedsReauth, auTokenOK,
  auLinkShared, auWaiters, auKept, auEnabled, auPolling, auReg,
  auRegPending, auRegInterval, auRegTerminal, auAppID, auRegion, auApproval,
  auScopedGrant, auHasRun

Components == {"tenure", "runtime", "token", "sched", "auth"}

TenureVars == <<tnPhase, tnCase, tnOwner, tnGen, tnHeld, tnExtRunning,
  tnAccounts, tnDigestOK, tnRemoved, tnMsgSeq, tnToldGen, tnToldSeq,
  tnBaseSeq, tnEmitted, tnRunState, tnRunGen, tnCommitted, tnHostHealth,
  tnRunHealth, tnHealthAfter, tnChatAt, tnFullAt, tnFollowOrder, tnFollowed,
  tnSeqVal, tnSeqCalled, tnTheirsSeq>>

RuntimeVars == <<rtPhase, rtCase, rtMode, rtActiveRuns, rtHeld, rtRevoked,
  rtGen, rtRunGen, rtPendingDelete, rtRefreshActive, rtCursors,
  rtCommitRefused, rtHealth, rtBinding, rtDropped, rtCommitMu>>

TokenVars == <<tkPhase, tkCase, tkRefreshActive, tkRefreshAttempts,
  tkWaiters, tkToken, tkPersisted, tkUnsaved, tkHealth, tkGrantAttempts,
  tkGrantRetry, tkRemindDays, tkRemindedFor, tkPushes>>

SchedVars == <<scPhase, scCase, scRuns, scMode, scPruned, scKick, scClean,
  scCursor, scNext, scMore, scPages, scStatus, scEnabled, scReauth,
  scHealth, scFullState, scIncState, scIncremental, scDisabled, scFailed,
  scActiveFailure, scStageState, scPartial, scCompleted, scIncActiveFailure,
  scIncFailed, scApproval, scVerified, scScopesOK, scHasAuthorized>>

AuthVars == <<auPhase, auCase, auPending, auExpired, auAccepted, auBound,
  auPollResult, auInterval, auScope, auGrantScopes, auNeedsReauth,
  auTokenOK, auLinkShared, auWaiters, auKept, auEnabled, auPolling, auReg,
  auRegPending, auRegInterval, auRegTerminal, auAppID, auRegion, auApproval,
  auScopedGrant, auHasRun>>

vars == <<component, TenureVars, RuntimeVars, TokenVars, SchedVars, AuthVars>>

(* ---------------------------------------------------------------------------
   Closed case vocabularies
   --------------------------------------------------------------------------- *)

TenureRefuseCases == {"member", "other_app", "unmigrated", "size"}
TenureVerifyCases == {"match", "mismatch"}
AttendAccountCases == {"same", "removed"}

RuntimeRefreshDoneCases == {"deleted", "delete_failed"}

TokenRemindDays == {"none", "14", "14_7", "14_7_1"}

SchedOutboxCases == {"page1", "done"}

AuthPollCases == {"pending", "slowdown", "done", "denied", "retry", "rejected"}

(* ---------------------------------------------------------------------------
   Component neutral states (also the Init state of each component)
   --------------------------------------------------------------------------- *)

TenureNeutral ==
  /\ tnPhase = "idle" /\ tnCase = "none" /\ tnOwner = "builtin"
  /\ tnGen = 0 /\ tnHeld = FALSE /\ tnExtRunning = FALSE
  /\ tnAccounts = 0 /\ tnDigestOK = TRUE /\ tnRemoved = FALSE
  /\ tnMsgSeq = 0 /\ tnToldGen = 0 /\ tnToldSeq = 0 /\ tnBaseSeq = 0
  /\ tnEmitted = 0 /\ tnRunState = "none" /\ tnRunGen = 0
  /\ tnCommitted = FALSE /\ tnHostHealth = "ok" /\ tnRunHealth = "ok"
  /\ tnHealthAfter = "ok" /\ tnChatAt = 0 /\ tnFullAt = 0
  /\ tnFollowOrder = "none" /\ tnFollowed = FALSE
  /\ tnSeqVal = 1 /\ tnSeqCalled = FALSE /\ tnTheirsSeq = 0

RuntimeNeutral ==
  /\ rtPhase = "idle" /\ rtCase = "none" /\ rtMode = "none"
  /\ rtActiveRuns = 0 /\ rtHeld = FALSE /\ rtRevoked = FALSE
  /\ rtGen = 0 /\ rtRunGen = 0 /\ rtPendingDelete = FALSE
  /\ rtRefreshActive = 0 /\ rtCursors = "present"
  /\ rtCommitRefused = FALSE /\ rtHealth = "ok"
  /\ rtBinding = "present" /\ rtDropped = FALSE /\ rtCommitMu = "free"

TokenNeutral ==
  /\ tkPhase = "idle" /\ tkCase = "none" /\ tkRefreshActive = 0
  /\ tkRefreshAttempts = 0 /\ tkWaiters = 0 /\ tkToken = "old"
  /\ tkPersisted = TRUE /\ tkUnsaved = FALSE /\ tkHealth = "ok"
  /\ tkGrantAttempts = 0 /\ tkGrantRetry = FALSE
  /\ tkRemindDays = "none" /\ tkRemindedFor = "none" /\ tkPushes = 0

SchedNeutral ==
  /\ scPhase = "idle" /\ scCase = "none" /\ scRuns = 0 /\ scMode = "none"
  /\ scPruned = FALSE /\ scKick = FALSE /\ scClean = FALSE
  /\ scCursor = 0 /\ scNext = 0 /\ scMore = FALSE /\ scPages = 0
  /\ scStatus = "none" /\ scEnabled = 0 /\ scReauth = 0
  /\ scHealth = "none" /\ scFullState = "none" /\ scIncState = "none"
  /\ scIncremental = FALSE /\ scDisabled = FALSE
  /\ scFailed = "none" /\ scActiveFailure = FALSE /\ scStageState = "none"
  /\ scPartial = FALSE /\ scCompleted = "none"
  /\ scIncActiveFailure = FALSE /\ scIncFailed = "none"
  /\ scApproval = "none" /\ scVerified = FALSE /\ scScopesOK = FALSE
  /\ scHasAuthorized = FALSE

AuthNeutral ==
  /\ auPhase = "idle" /\ auCase = "none" /\ auPending = FALSE
  /\ auExpired = FALSE /\ auAccepted = FALSE /\ auBound = FALSE
  /\ auPollResult = "none" /\ auInterval = 0 /\ auScope = "none"
  /\ auGrantScopes = "none" /\ auNeedsReauth = FALSE /\ auTokenOK = FALSE
  /\ auLinkShared = FALSE /\ auWaiters = 0 /\ auKept = FALSE
  /\ auEnabled = FALSE /\ auPolling = FALSE /\ auReg = "none"
  /\ auRegPending = FALSE /\ auRegInterval = 0 /\ auRegTerminal = FALSE
  /\ auAppID = "none" /\ auRegion = "none" /\ auApproval = "none"
  /\ auScopedGrant = FALSE /\ auHasRun = FALSE

Init ==
  /\ component \in Components
  /\ TenureNeutral /\ RuntimeNeutral /\ TokenNeutral /\ SchedNeutral
  /\ AuthNeutral

(* ---------------------------------------------------------------------------
   Frame operators: every variable of the other components is held.
   --------------------------------------------------------------------------- *)

FramesExceptTenure ==
  /\ component' = component
  /\ UNCHANGED RuntimeVars
  /\ UNCHANGED TokenVars
  /\ UNCHANGED SchedVars
  /\ UNCHANGED AuthVars

FramesExceptRuntime ==
  /\ component' = component
  /\ UNCHANGED TenureVars
  /\ UNCHANGED TokenVars
  /\ UNCHANGED SchedVars
  /\ UNCHANGED AuthVars

FramesExceptToken ==
  /\ component' = component
  /\ UNCHANGED TenureVars
  /\ UNCHANGED RuntimeVars
  /\ UNCHANGED SchedVars
  /\ UNCHANGED AuthVars

FramesExceptSched ==
  /\ component' = component
  /\ UNCHANGED TenureVars
  /\ UNCHANGED RuntimeVars
  /\ UNCHANGED TokenVars
  /\ UNCHANGED AuthVars

FramesExceptAuth ==
  /\ component' = component
  /\ UNCHANGED TenureVars
  /\ UNCHANGED RuntimeVars
  /\ UNCHANGED TokenVars
  /\ UNCHANGED SchedVars

(* ---------------------------------------------------------------------------
   tenure actions
   --------------------------------------------------------------------------- *)
ExtStoreRow ==
  /\ component = "tenure"
  /\ tnPhase \in {"idle", "handed_over", "attended"}
  /\ tnMsgSeq < 3
  /\ tnMsgSeq' = tnMsgSeq + 1
  /\ UNCHANGED <<tnPhase, tnCase, tnOwner, tnGen, tnHeld, tnExtRunning,
       tnAccounts, tnDigestOK, tnRemoved, tnToldGen, tnToldSeq, tnBaseSeq,
       tnEmitted, tnRunState, tnRunGen, tnCommitted, tnHostHealth,
       tnRunHealth, tnHealthAfter, tnChatAt, tnFullAt, tnFollowOrder,
       tnFollowed>>
  /\ UNCHANGED <<tnSeqVal, tnSeqCalled, tnTheirsSeq>>
  /\ FramesExceptTenure

HandOverRefuse(c) ==
  /\ component = "tenure"
  /\ tnPhase = "idle"
  /\ tnRunState = "none"
  /\ tnPhase' = "refused"
  /\ tnCase' = c
  /\ tnOwner' = "builtin"
  /\ tnHeld' = FALSE
  /\ tnExtRunning' = FALSE
  /\ tnAccounts' = 0
  /\ tnDigestOK' = TRUE
  /\ tnRemoved' = FALSE
  /\ tnCommitted' = FALSE
  /\ UNCHANGED <<tnGen, tnMsgSeq, tnToldGen, tnToldSeq, tnBaseSeq,
       tnEmitted, tnRunState, tnRunGen, tnHostHealth, tnRunHealth,
       tnHealthAfter, tnChatAt, tnFullAt, tnFollowOrder, tnFollowed>>
  /\ UNCHANGED <<tnSeqVal, tnSeqCalled, tnTheirsSeq>>
  /\ FramesExceptTenure

HandOverRefuseRunning ==
  /\ component = "tenure"
  /\ tnPhase = "idle"
  /\ tnRunState = "active"
  /\ tnPhase' = "refused"
  /\ tnCase' = "running"
  /\ tnOwner' = "builtin"
  /\ tnHeld' = FALSE
  /\ tnExtRunning' = FALSE
  /\ tnAccounts' = 0
  /\ tnDigestOK' = TRUE
  /\ tnRemoved' = FALSE
  /\ tnCommitted' = FALSE
  /\ UNCHANGED <<tnGen, tnMsgSeq, tnToldGen, tnToldSeq, tnBaseSeq,
       tnEmitted, tnRunState, tnRunGen, tnHostHealth, tnRunHealth,
       tnHealthAfter, tnChatAt, tnFullAt, tnFollowOrder, tnFollowed>>
  /\ UNCHANGED <<tnSeqVal, tnSeqCalled, tnTheirsSeq>>
  /\ FramesExceptTenure

HandOverBegin ==
  /\ component = "tenure"
  /\ tnPhase = "idle"
  /\ tnRunState /= "active" \* holdRuns refuses an active run
  /\ tnRunState /= "fenced"
  /\ ~tnHeld
  /\ tnPhase' = "copying"
  /\ tnCase' = "begin"
  /\ tnHeld' = TRUE
  /\ tnExtRunning' = FALSE
  /\ tnAccounts' = 0
  /\ tnDigestOK' = TRUE
  /\ tnRemoved' = FALSE
  /\ tnRunState' = IF tnRunState = "committed" THEN "none" ELSE tnRunState
  /\ tnCommitted' = FALSE
  /\ UNCHANGED <<tnOwner, tnGen, tnMsgSeq, tnToldGen, tnToldSeq, tnBaseSeq,
       tnEmitted, tnRunGen, tnHostHealth, tnRunHealth, tnHealthAfter,
       tnChatAt, tnFullAt, tnFollowOrder, tnFollowed>>
  /\ UNCHANGED <<tnSeqVal, tnSeqCalled, tnTheirsSeq>>
  /\ FramesExceptTenure

RunBegin ==
  /\ component = "tenure"
  /\ tnPhase = "idle"
  /\ tnRunState \in {"none", "committed"}
  /\ ~tnHeld
  /\ tnRunState' = "active"
  /\ tnRunGen' = tnGen
  /\ tnCommitted' = FALSE
  /\ tnCase' = "run_begin"
  /\ UNCHANGED <<tnPhase, tnOwner, tnGen, tnHeld, tnExtRunning, tnAccounts,
       tnDigestOK, tnRemoved, tnMsgSeq, tnToldGen, tnToldSeq, tnBaseSeq,
       tnEmitted, tnHostHealth, tnRunHealth, tnHealthAfter, tnChatAt,
       tnFullAt, tnFollowOrder, tnFollowed>>
  /\ UNCHANGED <<tnSeqVal, tnSeqCalled, tnTheirsSeq>>
  /\ FramesExceptTenure

RunCommitOK ==
  /\ component = "tenure"
  /\ tnPhase = "idle"
  /\ tnRunState = "active"
  /\ tnOwner = "builtin"
  /\ tnGen = tnRunGen
  /\ tnRunState' = "committed"
  /\ tnCommitted' = TRUE
  /\ tnCase' = "run_committed"
  /\ UNCHANGED <<tnPhase, tnOwner, tnGen, tnHeld, tnExtRunning, tnAccounts,
       tnDigestOK, tnRemoved, tnMsgSeq, tnToldGen, tnToldSeq, tnBaseSeq,
       tnEmitted, tnRunGen, tnHostHealth, tnRunHealth, tnHealthAfter,
       tnChatAt, tnFullAt, tnFollowOrder, tnFollowed>>
  /\ UNCHANGED <<tnSeqVal, tnSeqCalled, tnTheirsSeq>>
  /\ FramesExceptTenure

FenceTenure ==
  /\ component = "tenure"
  /\ tnPhase = "idle"
  /\ tnRunState = "active"
  /\ tnOwner = "builtin"
  /\ tnPhase' = "fenced"
  /\ tnRunState' = "fenced"
  /\ tnOwner' = "extension"
  /\ tnGen' = tnGen + 1
  /\ tnExtRunning' = TRUE
  /\ tnAccounts' = 1
  /\ tnCommitted' = FALSE
  /\ tnCase' = "external_fence"
  /\ UNCHANGED <<tnHeld, tnDigestOK, tnRemoved, tnMsgSeq, tnToldGen,
       tnToldSeq, tnBaseSeq, tnEmitted, tnRunGen, tnHostHealth,
       tnRunHealth, tnHealthAfter, tnChatAt, tnFullAt, tnFollowOrder,
       tnFollowed>>
  /\ UNCHANGED <<tnSeqVal, tnSeqCalled, tnTheirsSeq>>
  /\ FramesExceptTenure

RunCommitLate ==
  /\ component = "tenure"
  /\ tnPhase = "fenced"
  /\ tnRunState = "fenced"
  /\ tnPhase' = "late_refused"
  /\ tnRunState' = "late_refused"
  /\ tnCommitted' = FALSE \* late commit refused after tenure move
  /\ tnCase' = "late_refused"
  /\ UNCHANGED <<tnOwner, tnGen, tnHeld, tnExtRunning, tnAccounts,
       tnDigestOK, tnRemoved, tnMsgSeq, tnToldGen, tnToldSeq, tnBaseSeq,
       tnEmitted, tnRunGen, tnHostHealth, tnRunHealth, tnHealthAfter,
       tnChatAt, tnFullAt, tnFollowOrder, tnFollowed>>
  /\ UNCHANGED <<tnSeqVal, tnSeqCalled, tnTheirsSeq>>
  /\ FramesExceptTenure

HandOverVerify(c) ==
  /\ component = "tenure"
  /\ tnPhase = "copying"
  /\ tnDigestOK' = (c = "match")
  /\ tnCase' = IF c = "match" THEN "verify_match" ELSE "verify_mismatch"
  /\ UNCHANGED <<tnPhase, tnOwner, tnGen, tnHeld, tnExtRunning, tnAccounts,
       tnRemoved, tnMsgSeq, tnToldGen, tnToldSeq, tnBaseSeq, tnEmitted,
       tnRunState, tnRunGen, tnCommitted, tnHostHealth, tnRunHealth,
       tnHealthAfter, tnChatAt, tnFullAt, tnFollowOrder, tnFollowed>>
  /\ UNCHANGED <<tnSeqVal, tnSeqCalled, tnTheirsSeq>>
  /\ FramesExceptTenure

HandOverCopyFail ==
  /\ component = "tenure"
  /\ tnPhase = "copying"
  /\ ~tnDigestOK
  /\ tnPhase' = "refused"
  /\ tnCase' = "digest_changed"
  /\ tnOwner' = "builtin"
  /\ tnHeld' = FALSE
  /\ tnExtRunning' = TRUE \* restart extension after failed copy
  /\ tnAccounts' = 0
  /\ tnRemoved' = FALSE
  /\ tnCommitted' = FALSE
  /\ UNCHANGED <<tnGen, tnDigestOK, tnMsgSeq, tnToldGen, tnToldSeq,
       tnBaseSeq, tnEmitted, tnRunState, tnRunGen, tnHostHealth,
       tnRunHealth, tnHealthAfter, tnChatAt, tnFullAt, tnFollowOrder,
       tnFollowed>>
  /\ UNCHANGED <<tnSeqVal, tnSeqCalled, tnTheirsSeq>>
  /\ FramesExceptTenure

HandOverLostTenure ==
  /\ component = "tenure"
  /\ tnPhase = "copying"
  /\ tnDigestOK
  /\ tnPhase' = "refused"
  /\ tnCase' = "not_owner"
  /\ tnOwner' = "extension" \* concurrent winner already moved owner
  /\ tnGen' = tnGen + 1 \* concurrent winner advanced generation
  /\ tnHeld' = FALSE
  /\ tnExtRunning' = TRUE
  /\ tnAccounts' = 0
  /\ tnCommitted' = FALSE
  /\ UNCHANGED <<tnDigestOK, tnRemoved, tnMsgSeq, tnToldGen, tnToldSeq,
       tnBaseSeq, tnEmitted, tnRunState, tnRunGen, tnHostHealth,
       tnRunHealth, tnHealthAfter, tnChatAt, tnFullAt, tnFollowOrder,
       tnFollowed, tnSeqVal, tnSeqCalled, tnTheirsSeq>>
  /\ FramesExceptTenure

HandOverCommit ==
  /\ component = "tenure"
  /\ tnPhase = "copying"
  /\ (~Strict \/ tnDigestOK) \* digest must match before tenure moves
  /\ tnPhase' = "handover_saved"
  /\ tnCase' = "tenure_saved"
  /\ tnOwner' = "extension"
  /\ tnGen' = tnGen + 1
  /\ tnHeld' = FALSE
  /\ tnExtRunning' = FALSE
  /\ tnAccounts' = 0
  /\ UNCHANGED <<tnDigestOK, tnRemoved, tnMsgSeq, tnToldGen, tnToldSeq,
       tnBaseSeq, tnEmitted, tnRunState, tnRunGen, tnCommitted,
       tnHostHealth, tnRunHealth, tnHealthAfter, tnChatAt, tnFullAt,
       tnFollowOrder, tnFollowed>>
  /\ UNCHANGED <<tnSeqVal, tnSeqCalled, tnTheirsSeq>>
  /\ FramesExceptTenure

HandOverResume ==
  /\ component = "tenure"
  /\ tnPhase = "handover_saved"
  /\ tnOwner = "extension"
  /\ ~tnExtRunning
  /\ tnPhase' = "handed_over"
  /\ tnCase' = "resumed"
  /\ tnExtRunning' = TRUE
  /\ tnAccounts' = 1
  /\ tnToldGen' = tnGen
  /\ tnToldSeq' = tnMsgSeq \* begin telling at last stored
  /\ tnBaseSeq' = tnMsgSeq
  /\ tnEmitted' = 0
  /\ tnTheirsSeq' = IF tnSeqCalled THEN tnSeqVal ELSE 0
  /\ UNCHANGED <<tnOwner, tnGen, tnHeld, tnDigestOK, tnRemoved, tnMsgSeq,
       tnRunState, tnRunGen, tnCommitted, tnHostHealth, tnRunHealth,
       tnHealthAfter, tnChatAt, tnFullAt, tnFollowOrder, tnFollowed,
       tnSeqVal, tnSeqCalled>>
  /\ FramesExceptTenure

TellStep ==
  /\ component = "tenure"
  /\ tnPhase \in {"handed_over", "attended"}
  /\ tnToldGen = tnGen
  /\ tnToldSeq < tnMsgSeq
  /\ tnEmitted' = IF tnEmitted + (tnMsgSeq - tnToldSeq) <= 3 THEN tnEmitted + (tnMsgSeq - tnToldSeq) ELSE 3
  /\ tnToldSeq' = tnMsgSeq \* advance told cursor once
  /\ UNCHANGED <<tnPhase, tnCase, tnOwner, tnGen, tnHeld, tnExtRunning,
       tnAccounts, tnDigestOK, tnRemoved, tnMsgSeq, tnToldGen, tnBaseSeq,
       tnRunState, tnRunGen, tnCommitted, tnHostHealth, tnRunHealth,
       tnHealthAfter, tnChatAt, tnFullAt, tnFollowOrder, tnFollowed>>
  /\ UNCHANGED <<tnSeqVal, tnSeqCalled, tnTheirsSeq>>
  /\ FramesExceptTenure

FollowReauth ==
  /\ component = "tenure"
  /\ tnPhase = "handed_over"
  /\ ~tnFollowed
  /\ tnFollowed' = TRUE
  /\ tnHostHealth' = "needs_reauth"
  /\ tnRunHealth' = "ok"
  /\ tnHealthAfter' = "needs_reauth" \* host reauth preserved
  /\ tnChatAt' = 1
  /\ tnFullAt' = 2
  /\ tnFollowOrder' = "chat_first"
  /\ UNCHANGED <<tnPhase, tnCase, tnOwner, tnGen, tnHeld, tnExtRunning,
       tnAccounts, tnDigestOK, tnRemoved, tnMsgSeq, tnToldGen, tnToldSeq,
       tnBaseSeq, tnEmitted, tnRunState, tnRunGen, tnCommitted>>
  /\ UNCHANGED <<tnSeqVal, tnSeqCalled, tnTheirsSeq>>
  /\ FramesExceptTenure

FollowFullFirst ==
  /\ component = "tenure"
  /\ tnPhase = "handed_over"
  /\ ~tnFollowed
  /\ tnFollowed' = TRUE
  /\ tnHostHealth' = "ok"
  /\ tnRunHealth' = "ok"
  /\ tnHealthAfter' = "ok"
  /\ tnChatAt' = 2
  /\ tnFullAt' = 1
  /\ tnFollowOrder' = "full_first" \* full before chat
  /\ UNCHANGED <<tnPhase, tnCase, tnOwner, tnGen, tnHeld, tnExtRunning,
       tnAccounts, tnDigestOK, tnRemoved, tnMsgSeq, tnToldGen, tnToldSeq,
       tnBaseSeq, tnEmitted, tnRunState, tnRunGen, tnCommitted>>
  /\ UNCHANGED <<tnSeqVal, tnSeqCalled, tnTheirsSeq>>
  /\ FramesExceptTenure

FollowChatFirst ==
  /\ component = "tenure"
  /\ tnPhase = "handed_over"
  /\ ~tnFollowed
  /\ tnFollowed' = TRUE
  /\ tnHostHealth' = "ok"
  /\ tnRunHealth' = "ok"
  /\ tnHealthAfter' = "ok"
  /\ tnChatAt' = 1
  /\ tnFullAt' = 2
  /\ tnFollowOrder' = "chat_first" \* chat before full
  /\ UNCHANGED <<tnPhase, tnCase, tnOwner, tnGen, tnHeld, tnExtRunning,
       tnAccounts, tnDigestOK, tnRemoved, tnMsgSeq, tnToldGen, tnToldSeq,
       tnBaseSeq, tnEmitted, tnRunState, tnRunGen, tnCommitted>>
  /\ UNCHANGED <<tnSeqVal, tnSeqCalled, tnTheirsSeq>>
  /\ FramesExceptTenure

FollowSkip ==
  /\ component = "tenure"
  /\ tnPhase = "handed_over"
  /\ ~tnFollowed
  /\ tnFollowed' = FALSE
  /\ tnHostHealth' = "ok"
  /\ tnRunHealth' = "needs_reauth"
  /\ tnHealthAfter' = "ok" \* stale grant skipped
  /\ tnChatAt' = 2
  /\ tnFullAt' = 1
  /\ tnFollowOrder' = "none"
  /\ UNCHANGED <<tnPhase, tnCase, tnOwner, tnGen, tnHeld, tnExtRunning,
       tnAccounts, tnDigestOK, tnRemoved, tnMsgSeq, tnToldGen, tnToldSeq,
       tnBaseSeq, tnEmitted, tnRunState, tnRunGen, tnCommitted>>
  /\ UNCHANGED <<tnSeqVal, tnSeqCalled, tnTheirsSeq>>
  /\ FramesExceptTenure

AttendAccounts(c) ==
  /\ component = "tenure"
  /\ tnPhase = "handed_over"
  /\ tnPhase' = "attended"
  /\ tnAccounts' = 1
  /\ tnExtRunning' = TRUE
  /\ tnRemoved' = (c = "removed") \* mark removed extension account
  /\ tnCase' = IF c = "same" THEN "attend_same" ELSE "attend_removed"
  /\ UNCHANGED <<tnOwner, tnGen, tnHeld, tnDigestOK, tnMsgSeq, tnToldGen,
       tnToldSeq, tnBaseSeq, tnEmitted, tnRunState, tnRunGen, tnCommitted,
       tnHostHealth, tnRunHealth, tnHealthAfter, tnChatAt, tnFullAt,
       tnFollowOrder, tnFollowed>>
  /\ UNCHANGED <<tnSeqVal, tnSeqCalled, tnTheirsSeq>>
  /\ FramesExceptTenure

TakeBackBegin ==
  /\ component = "tenure"
  /\ tnPhase \in {"handed_over", "attended"}
  /\ tnOwner = "extension"
  /\ tnExtRunning
  /\ tnPhase' = "takeback_stopped"
  /\ tnExtRunning' = FALSE
  /\ tnAccounts' = 0
  /\ tnRemoved' = FALSE
  /\ tnDigestOK' = TRUE
  /\ tnToldSeq' = tnMsgSeq \* takeback drains told cursor
  /\ tnEmitted' = IF tnEmitted + (tnMsgSeq - tnToldSeq) <= 3 THEN tnEmitted + (tnMsgSeq - tnToldSeq) ELSE 3
  /\ tnCase' = "takeback_stopped"
  /\ UNCHANGED <<tnOwner, tnGen, tnHeld, tnMsgSeq, tnToldGen, tnBaseSeq,
       tnRunState, tnRunGen, tnCommitted, tnHostHealth, tnRunHealth,
       tnHealthAfter, tnChatAt, tnFullAt, tnFollowOrder, tnFollowed>>
  /\ UNCHANGED <<tnSeqVal, tnSeqCalled, tnTheirsSeq>>
  /\ FramesExceptTenure

TakeBackVerify(c) ==
  /\ component = "tenure"
  /\ tnPhase = "takeback_stopped"
  /\ tnDigestOK' = (c = "match")
  /\ tnCase' = IF c = "match" THEN "tb_verify_match" ELSE "tb_verify_mismatch"
  /\ UNCHANGED <<tnPhase, tnOwner, tnGen, tnHeld, tnExtRunning, tnAccounts,
       tnRemoved, tnMsgSeq, tnToldGen, tnToldSeq, tnBaseSeq, tnEmitted,
       tnRunState, tnRunGen, tnCommitted, tnHostHealth, tnRunHealth,
       tnHealthAfter, tnChatAt, tnFullAt, tnFollowOrder, tnFollowed>>
  /\ UNCHANGED <<tnSeqVal, tnSeqCalled, tnTheirsSeq>>
  /\ FramesExceptTenure

TakeBackFail ==
  /\ component = "tenure"
  /\ tnPhase = "takeback_stopped"
  /\ ~tnDigestOK
  /\ tnPhase' = "takeback_resting"
  /\ tnOwner' = "extension" \* takeback failure keeps extension owner
  /\ tnExtRunning' = FALSE
  /\ tnAccounts' = 0
  /\ tnCase' = "takeback_digest_mismatch"
  /\ UNCHANGED <<tnGen, tnHeld, tnDigestOK, tnRemoved, tnMsgSeq, tnToldGen,
       tnToldSeq, tnBaseSeq, tnEmitted, tnRunState, tnRunGen, tnCommitted,
       tnHostHealth, tnRunHealth, tnHealthAfter, tnChatAt, tnFullAt,
       tnFollowOrder, tnFollowed>>
  /\ UNCHANGED <<tnSeqVal, tnSeqCalled, tnTheirsSeq>>
  /\ FramesExceptTenure

TakeBackCommit ==
  /\ component = "tenure"
  /\ tnPhase = "takeback_stopped"
  /\ tnDigestOK
  /\ tnPhase' = "taken_back"
  /\ tnOwner' = "builtin"
  /\ tnGen' = tnGen + 1
  /\ tnExtRunning' = TRUE \* token-only extension restarted
  /\ tnAccounts' = 0
  /\ tnSeqVal' = IF (tnSeqVal < tnTheirsSeq \/ (tnSeqVal = tnTheirsSeq /\ ~tnSeqCalled)) THEN tnTheirsSeq ELSE tnSeqVal \* seq setval advance
  /\ tnSeqCalled' = IF (tnSeqVal < tnTheirsSeq \/ (tnSeqVal = tnTheirsSeq /\ ~tnSeqCalled)) THEN TRUE ELSE tnSeqCalled \* seq called flag
  /\ tnCase' = "takeback_committed"
  /\ UNCHANGED <<tnHeld, tnDigestOK, tnRemoved, tnMsgSeq, tnToldGen,
       tnToldSeq, tnBaseSeq, tnEmitted, tnRunState, tnRunGen, tnCommitted,
       tnHostHealth, tnRunHealth, tnHealthAfter, tnChatAt, tnFullAt,
       tnFollowOrder, tnFollowed, tnTheirsSeq>>
  /\ FramesExceptTenure

AttendEmpty ==
  /\ component = "tenure"
  /\ tnPhase = "takeback_resting"
  /\ tnPhase' = "attended_empty"
  /\ tnExtRunning' = FALSE \* empty accounts never restart extension
  /\ tnAccounts' = 0
  /\ tnOwner' = "extension"
  /\ tnCase' = "attend_empty_no_restart"
  /\ UNCHANGED <<tnGen, tnHeld, tnDigestOK, tnRemoved, tnMsgSeq, tnToldGen,
       tnToldSeq, tnBaseSeq, tnEmitted, tnRunState, tnRunGen, tnCommitted,
       tnHostHealth, tnRunHealth, tnHealthAfter, tnChatAt, tnFullAt,
       tnFollowOrder, tnFollowed>>
  /\ UNCHANGED <<tnSeqVal, tnSeqCalled, tnTheirsSeq>>
  /\ FramesExceptTenure

(* ---------------------------------------------------------------------------
   runtime actions
   --------------------------------------------------------------------------- *)

HoldRuns ==
  /\ component = "runtime"
  /\ rtPhase = "idle"
  /\ ~rtHeld
  /\ rtHeld' = TRUE
  /\ rtCase' = "held"
  /\ UNCHANGED <<rtPhase, rtMode, rtActiveRuns, rtRevoked, rtGen, rtRunGen,
       rtPendingDelete, rtRefreshActive, rtCursors, rtCommitRefused,
       rtHealth, rtBinding, rtDropped>>
  /\ UNCHANGED <<rtCommitMu>>
  /\ FramesExceptRuntime

ReleaseHeld ==
  /\ component = "runtime"
  /\ rtPhase = "idle"
  /\ rtHeld
  /\ rtHeld' = FALSE
  /\ rtCase' = "released"
  /\ UNCHANGED <<rtPhase, rtMode, rtActiveRuns, rtRevoked, rtGen, rtRunGen,
       rtPendingDelete, rtRefreshActive, rtCursors, rtCommitRefused,
       rtHealth, rtBinding, rtDropped>>
  /\ UNCHANGED <<rtCommitMu>>
  /\ FramesExceptRuntime

ClaimFull ==
  /\ component = "runtime"
  /\ rtPhase = "idle"
  /\ ~rtHeld \* claim refuses while held
  /\ rtPhase' = "running"
  /\ rtMode' = "full"
  /\ rtActiveRuns' = IF rtActiveRuns < 2 THEN rtActiveRuns + 1 ELSE 2
  /\ rtRunGen' = rtGen
  /\ rtCase' = "claim_full"
  /\ UNCHANGED <<rtHeld, rtRevoked, rtGen, rtPendingDelete,
       rtRefreshActive, rtCursors, rtCommitRefused, rtHealth, rtBinding,
       rtDropped>>
  /\ UNCHANGED <<rtCommitMu>>
  /\ FramesExceptRuntime

ClaimIM ==
  /\ component = "runtime"
  /\ rtPhase = "idle" \* claim only from idle
  /\ ~rtHeld
  /\ rtPhase' = "running"
  /\ rtMode' = "im"
  /\ rtActiveRuns' = IF rtActiveRuns < 2 THEN rtActiveRuns + 1 ELSE 2
  /\ rtRunGen' = rtGen
  /\ rtCase' = "claim_im"
  /\ UNCHANGED <<rtHeld, rtRevoked, rtGen, rtPendingDelete,
       rtRefreshActive, rtCursors, rtCommitRefused, rtHealth, rtBinding,
       rtDropped>>
  /\ UNCHANGED <<rtCommitMu>>
  /\ FramesExceptRuntime

ClaimConflict ==
  /\ component = "runtime"
  /\ rtPhase = "running"
  /\ rtPhase' = "mode_conflict"
  /\ rtCase' = "conflict_err_running"
  /\ UNCHANGED <<rtMode, rtActiveRuns, rtHeld, rtRevoked, rtGen, rtRunGen,
       rtPendingDelete, rtRefreshActive, rtCursors, rtCommitRefused,
       rtHealth, rtBinding, rtDropped>>
  /\ UNCHANGED <<rtCommitMu>>
  /\ FramesExceptRuntime

ClaimWhileHeld ==
  /\ component = "runtime"
  /\ rtPhase = "idle"
  /\ rtHeld
  /\ rtPhase' = "held_blocked"
  /\ rtActiveRuns' = 0
  /\ rtCase' = "claim_err_held"
  /\ UNCHANGED <<rtMode, rtHeld, rtRevoked, rtGen, rtRunGen,
       rtPendingDelete, rtRefreshActive, rtCursors, rtCommitRefused,
       rtHealth, rtBinding, rtDropped>>
  /\ UNCHANGED <<rtCommitMu>>
  /\ FramesExceptRuntime

CommitOK ==
  /\ component = "runtime"
  /\ rtPhase = "running"
  /\ ~rtRevoked
  /\ rtGen = rtRunGen
  /\ rtPhase' = "committed"
  /\ rtActiveRuns' = 0
  /\ rtCommitRefused' = FALSE
  /\ rtCursors' = "present"
  /\ rtCase' = "commit_ok"
  /\ UNCHANGED <<rtMode, rtHeld, rtRevoked, rtGen, rtRunGen,
       rtPendingDelete, rtRefreshActive, rtHealth, rtBinding, rtDropped>>
  /\ UNCHANGED <<rtCommitMu>>
  /\ FramesExceptRuntime

Revoke ==
  /\ component = "runtime"
  /\ rtPhase = "running"
  /\ rtPhase' = "revoked"
  /\ rtRevoked' = TRUE
  /\ rtGen' = rtGen + 1
  /\ rtPendingDelete' = TRUE
  /\ rtCase' = "revoked_mid_run"
  /\ UNCHANGED <<rtMode, rtActiveRuns, rtHeld, rtRunGen, rtRefreshActive,
       rtCursors, rtCommitRefused, rtHealth, rtBinding, rtDropped>>
  /\ UNCHANGED <<rtCommitMu>>
  /\ FramesExceptRuntime

CommitRevoked ==
  /\ component = "runtime"
  /\ rtPhase = "revoked"
  /\ rtGen /= rtRunGen
  /\ rtPhase' = "refused"
  /\ rtActiveRuns' = 0
  /\ rtCommitRefused' = TRUE
  /\ rtCursors' = "present" \* revoked run never writes cursors
  /\ rtCase' = "revoked_commit_refused"
  /\ UNCHANGED <<rtMode, rtHeld, rtRevoked, rtGen, rtRunGen,
       rtPendingDelete, rtRefreshActive, rtHealth, rtBinding, rtDropped>>
  /\ UNCHANGED <<rtCommitMu>>
  /\ FramesExceptRuntime

AbortRevoked ==
  /\ component = "runtime"
  /\ rtPhase = "revoked"
  /\ rtPhase' = "refused"
  /\ rtActiveRuns' = 0
  /\ rtCommitRefused' = FALSE
  /\ rtCursors' = "present"
  /\ rtCase' = "revoked_run_aborted"
  /\ UNCHANGED <<rtMode, rtHeld, rtRevoked, rtGen, rtRunGen,
       rtPendingDelete, rtRefreshActive, rtHealth, rtBinding, rtDropped>>
  /\ UNCHANGED <<rtCommitMu>>
  /\ FramesExceptRuntime

RenewGrant ==
  /\ component = "runtime"
  /\ rtPhase = "running"
  /\ rtPhase' = "renewed"
  /\ rtCase' = "grant_renewed"
  /\ UNCHANGED <<rtMode, rtActiveRuns, rtHeld, rtRevoked, rtGen, rtRunGen,
       rtPendingDelete, rtRefreshActive, rtCursors, rtCommitRefused,
       rtHealth, rtBinding, rtDropped>>
  /\ UNCHANGED <<rtCommitMu>>
  /\ FramesExceptRuntime

FinishStale ==
  /\ component = "runtime"
  /\ rtPhase = "renewed"
  /\ ~rtRevoked
  /\ rtGen = rtRunGen
  /\ rtPhase' = "finished_stale"
  /\ rtActiveRuns' = 0
  /\ rtHealth' = "ok" \* stale grant does not overwrite health
  /\ rtCase' = "stale_authorized_at_skipped"
  /\ UNCHANGED <<rtMode, rtHeld, rtRevoked, rtGen, rtRunGen,
       rtPendingDelete, rtRefreshActive, rtCursors, rtCommitRefused,
       rtBinding, rtDropped>>
  /\ UNCHANGED <<rtCommitMu>>
  /\ FramesExceptRuntime

FinishOK ==
  /\ component = "runtime"
  /\ rtPhase = "running"
  /\ ~rtRevoked
  /\ rtPhase' = "finished_ok"
  /\ rtActiveRuns' = 0
  /\ rtHealth' = "scope_missing"
  /\ rtCase' = "finish_applied"
  /\ UNCHANGED <<rtMode, rtHeld, rtRevoked, rtGen, rtRunGen,
       rtPendingDelete, rtRefreshActive, rtCursors, rtCommitRefused,
       rtBinding, rtDropped>>
  /\ UNCHANGED <<rtCommitMu>>
  /\ FramesExceptRuntime

RemoveDuringRun ==
  /\ component = "runtime"
  /\ rtPhase = "running"
  /\ rtBinding = "present"
  /\ rtBinding' = "removed"
  /\ rtCase' = "removed_mid_run"
  /\ UNCHANGED <<rtPhase, rtMode, rtActiveRuns, rtHeld, rtRevoked, rtGen,
       rtRunGen, rtPendingDelete, rtRefreshActive, rtCursors,
       rtCommitRefused, rtHealth, rtDropped>>
  /\ UNCHANGED <<rtCommitMu>>
  /\ FramesExceptRuntime

FinishRunGone ==
  /\ component = "runtime"
  /\ rtPhase = "running"
  /\ rtBinding = "removed"
  /\ ~rtRevoked
  /\ rtPhase' = "gone_check"
  /\ rtActiveRuns' = 0
  /\ rtCase' = "gone_removed"
  /\ UNCHANGED <<rtMode, rtHeld, rtRevoked, rtGen, rtRunGen,
       rtPendingDelete, rtRefreshActive, rtCursors, rtCommitRefused,
       rtHealth, rtBinding, rtDropped>>
  /\ UNCHANGED <<rtCommitMu>>
  /\ FramesExceptRuntime

ReauthorizeDuringGone ==
  /\ component = "runtime"
  /\ rtPhase = "gone_check"
  /\ rtBinding = "removed"
  /\ rtBinding' = "reauthorized"
  /\ rtCursors' = "reauthorized"
  /\ rtCase' = "reauthorized_before_cleanup"
  /\ UNCHANGED <<rtPhase, rtMode, rtActiveRuns, rtHeld, rtRevoked, rtGen,
       rtRunGen, rtPendingDelete, rtRefreshActive, rtCommitRefused,
       rtHealth, rtDropped>>
  /\ UNCHANGED <<rtCommitMu>>
  /\ FramesExceptRuntime

GoneDeleteCursors ==
  /\ component = "runtime"
  /\ rtPhase = "gone_check"
  /\ rtBinding = "removed" \* only delete while still absent
  /\ rtPhase' = "gone_deleted"
  /\ rtCursors' = "deleted"
  /\ rtCase' = "cursors_deleted"
  /\ UNCHANGED <<rtMode, rtActiveRuns, rtHeld, rtRevoked, rtGen, rtRunGen,
       rtPendingDelete, rtRefreshActive, rtCommitRefused, rtHealth,
       rtBinding, rtDropped>>
  /\ UNCHANGED <<rtCommitMu>>
  /\ FramesExceptRuntime

GoneSkipDelete ==
  /\ component = "runtime"
  /\ rtPhase = "gone_check"
  /\ rtBinding = "reauthorized"
  /\ rtPhase' = "gone_reauth"
  /\ rtCursors' = "reauthorized"
  /\ rtCase' = "cursors_kept_for_reauth"
  /\ UNCHANGED <<rtMode, rtActiveRuns, rtHeld, rtRevoked, rtGen, rtRunGen,
       rtPendingDelete, rtRefreshActive, rtCommitRefused, rtHealth,
       rtBinding, rtDropped>>
  /\ UNCHANGED <<rtCommitMu>>
  /\ FramesExceptRuntime

DeleteBinding ==
  /\ component = "runtime"
  /\ rtPhase = "idle"
  /\ ~rtHeld
  /\ rtActiveRuns = 0
  /\ ~rtRevoked
  /\ rtPhase' = "deleting"
  /\ rtRevoked' = TRUE
  /\ rtGen' = rtGen + 1
  /\ rtPendingDelete' = TRUE
  /\ rtCursors' = "present"
  /\ rtActiveRuns' = 0
  /\ rtCase' = "delete_started"
  /\ UNCHANGED <<rtMode, rtHeld, rtRunGen, rtRefreshActive,
       rtCommitRefused, rtHealth, rtBinding, rtDropped, rtCommitMu>>
  /\ FramesExceptRuntime

DeleteCursors ==
  /\ component = "runtime"
  /\ rtPhase = "deleting"
  /\ rtPendingDelete
  /\ rtRefreshActive = 0
  /\ rtPhase' = "deleted"
  /\ rtCursors' = "deleted"
  /\ rtPendingDelete' = FALSE
  /\ rtCase' = "cursors_deleted_ok"
  /\ UNCHANGED <<rtMode, rtActiveRuns, rtHeld, rtRevoked, rtGen, rtRunGen,
       rtRefreshActive, rtCommitRefused, rtHealth, rtBinding, rtDropped>>
  /\ UNCHANGED <<rtCommitMu>>
  /\ FramesExceptRuntime

DeleteCursorsFail ==
  /\ component = "runtime"
  /\ rtPhase = "deleting"
  /\ rtPendingDelete
  /\ rtRefreshActive = 0
  /\ rtPhase' = "delete_failed"
  /\ rtCursors' = "present"
  /\ rtPendingDelete' = FALSE \* delete error clears pending unconditionally
  /\ rtCase' = "delete_error_cleared"
  /\ UNCHANGED <<rtMode, rtActiveRuns, rtHeld, rtRevoked, rtGen, rtRunGen,
       rtRefreshActive, rtCommitRefused, rtHealth, rtBinding, rtDropped,
       rtCommitMu>>
  /\ FramesExceptRuntime

TryDropPending ==
  /\ component = "runtime"
  /\ rtPhase = "deleting"
  /\ rtRevoked
  /\ rtPhase' = "deleting_blocked"
  /\ rtDropped' = FALSE \* pending cursor delete pins runtime
  /\ rtCase' = "drop_blocked_pending"
  /\ UNCHANGED <<rtMode, rtActiveRuns, rtHeld, rtRevoked, rtGen, rtRunGen,
       rtPendingDelete, rtRefreshActive, rtCursors, rtCommitRefused,
       rtHealth, rtBinding>>
  /\ UNCHANGED <<rtCommitMu>>
  /\ FramesExceptRuntime

RefreshPinBegin ==
  /\ component = "runtime"
  /\ rtPhase = "idle"
  /\ ~rtHeld
  /\ rtActiveRuns = 0
  /\ rtPhase' = "refreshing"
  /\ rtRefreshActive' = 1
  /\ rtCase' = "refresh_active"
  /\ UNCHANGED <<rtMode, rtActiveRuns, rtHeld, rtRevoked, rtGen, rtRunGen,
       rtPendingDelete, rtCursors, rtCommitRefused, rtHealth, rtBinding,
       rtDropped>>
  /\ UNCHANGED <<rtCommitMu>>
  /\ FramesExceptRuntime

RevokeDuringRefresh ==
  /\ component = "runtime"
  /\ rtPhase = "refreshing"
  /\ rtPhase' = "refresh_pinned"
  /\ rtRevoked' = TRUE
  /\ rtGen' = rtGen + 1
  /\ rtPendingDelete' = TRUE
  /\ rtCursors' = "present"
  /\ rtRefreshActive' = 1
  /\ rtCase' = "revoked_while_refreshing"
  /\ UNCHANGED <<rtMode, rtActiveRuns, rtHeld, rtRunGen, rtCommitRefused,
       rtHealth, rtBinding, rtDropped>>
  /\ UNCHANGED <<rtCommitMu>>
  /\ FramesExceptRuntime

DeleteCursorsUnderRefresh ==
  /\ component = "runtime"
  /\ rtPhase = "refresh_pinned"
  /\ rtPendingDelete
  /\ rtPhase' = "refresh_deleted"
  /\ rtCursors' = "deleted"
  /\ rtPendingDelete' = FALSE
  /\ rtCase' = "cursors_deleted_refresh_active"
  /\ UNCHANGED <<rtMode, rtActiveRuns, rtHeld, rtRevoked, rtGen, rtRunGen,
       rtRefreshActive, rtCommitRefused, rtHealth, rtBinding, rtDropped>>
  /\ UNCHANGED <<rtCommitMu>>
  /\ FramesExceptRuntime

TryDropRefresh ==
  /\ component = "runtime"
  /\ rtPhase = "refresh_deleted"
  /\ rtPhase' = "refresh_blocked"
  /\ rtDropped' = FALSE \* active refresh pins runtime
  /\ rtCase' = "drop_blocked_refresh"
  /\ UNCHANGED <<rtMode, rtActiveRuns, rtHeld, rtRevoked, rtGen, rtRunGen,
       rtPendingDelete, rtRefreshActive, rtCursors, rtCommitRefused,
       rtHealth, rtBinding>>
  /\ UNCHANGED <<rtCommitMu>>
  /\ FramesExceptRuntime

ReleaseRefresh ==
  /\ component = "runtime"
  /\ rtPhase = "refresh_blocked"
  /\ rtPhase' = "deleted"
  /\ rtRefreshActive' = 0
  /\ rtCase' = "refresh_released"
  /\ UNCHANGED <<rtMode, rtActiveRuns, rtHeld, rtRevoked, rtGen, rtRunGen,
       rtPendingDelete, rtCursors, rtCommitRefused, rtHealth, rtBinding,
       rtDropped>>
  /\ UNCHANGED <<rtCommitMu>>
  /\ FramesExceptRuntime

TryDropAllowed ==
  /\ component = "runtime"
  /\ rtPhase \in {"deleted", "delete_failed", "deleting_run_refused", "refused", "deleted_running", "deleted_running_blocked"}
  /\ rtRevoked
  /\ ~rtPendingDelete
  /\ rtActiveRuns = 0
  /\ rtRefreshActive = 0
  /\ rtCommitMu = "free"
  /\ rtPhase' = "dropped"
  /\ rtDropped' = TRUE
  /\ rtCase' = "runtime_dropped"
  /\ UNCHANGED <<rtMode, rtActiveRuns, rtHeld, rtRevoked, rtGen, rtRunGen,
       rtPendingDelete, rtRefreshActive, rtCursors, rtCommitRefused,
       rtHealth, rtBinding, rtCommitMu>>
  /\ FramesExceptRuntime


(* ---------------------------------------------------------------------------
   token actions
   --------------------------------------------------------------------------- *)

RefreshBegin ==
  /\ component = "token"
  /\ tkPhase = "idle"
  /\ tkPhase' = "refreshing"
  /\ tkRefreshActive' = 1
  /\ tkRefreshAttempts' = 1
  /\ tkWaiters' = 0
  /\ tkToken' = "old"
  /\ tkPersisted' = TRUE
  /\ tkCase' = "refresh_started"
  /\ UNCHANGED <<tkUnsaved, tkHealth, tkGrantAttempts, tkGrantRetry,
       tkRemindDays, tkRemindedFor, tkPushes>>
  /\ FramesExceptToken

RefreshSecondCaller ==
  /\ component = "token"
  /\ tkPhase = "refreshing"
  /\ tkPhase' = "singleflight_queued"
  /\ tkWaiters' = 1 \* second caller joins waiters
  /\ tkRefreshActive' = 2 \* second caller shares single-flight
  /\ tkCase' = "second_caller_queued"
  /\ UNCHANGED <<tkRefreshAttempts, tkToken, tkPersisted, tkUnsaved,
       tkHealth, tkGrantAttempts, tkGrantRetry, tkRemindDays,
       tkRemindedFor, tkPushes>>
  /\ FramesExceptToken

RefreshSaved ==
  /\ component = "token"
  /\ tkPhase \in {"refreshing", "singleflight_queued"}
  /\ tkPhase' = "rotated_saved"
  /\ tkToken' = "new"
  /\ tkPersisted' = TRUE \* rotated token saved before handed out
  /\ tkRefreshActive' = 0 \* refresh releases active count
  /\ tkWaiters' = 0
  /\ tkCase' = "saved_rotated"
  /\ UNCHANGED <<tkRefreshAttempts, tkUnsaved, tkHealth, tkGrantAttempts,
       tkGrantRetry, tkRemindDays, tkRemindedFor, tkPushes>>
  /\ FramesExceptToken

SecondReadsNew ==
  /\ component = "token"
  /\ tkPhase = "rotated_saved"
  /\ tkPhase' = "singleflight_done"
  /\ tkRefreshAttempts' = tkRefreshAttempts \* waiter reuses saved token
  /\ tkCase' = "second_reads_saved_no_refresh"
  /\ UNCHANGED <<tkRefreshActive, tkWaiters, tkToken, tkPersisted,
       tkUnsaved, tkHealth, tkGrantAttempts, tkGrantRetry, tkRemindDays,
       tkRemindedFor, tkPushes>>
  /\ FramesExceptToken

SaveFailsTransient ==
  /\ component = "token"
  /\ tkPhase = "refreshing"
  /\ tkPhase' = "unsaved_transient"
  /\ tkToken' = "new"
  /\ tkPersisted' = FALSE
  /\ tkUnsaved' = TRUE \* transient save failure keeps rotated token
  /\ tkRefreshActive' = 0
  /\ tkCase' = "transient_save_failed_kept"
  /\ UNCHANGED <<tkRefreshAttempts, tkWaiters, tkHealth, tkGrantAttempts,
       tkGrantRetry, tkRemindDays, tkRemindedFor, tkPushes>>
  /\ FramesExceptToken

FlushUnsavedOK ==
  /\ component = "token"
  /\ tkPhase = "unsaved_transient"
  /\ tkPhase' = "flush_saved"
  /\ tkUnsaved' = FALSE
  /\ tkPersisted' = TRUE \* flush saves rotated token
  /\ tkToken' = "new"
  /\ tkCase' = "flush_first_ok"
  /\ UNCHANGED <<tkRefreshActive, tkRefreshAttempts, tkWaiters, tkHealth,
       tkGrantAttempts, tkGrantRetry, tkRemindDays, tkRemindedFor,
       tkPushes>>
  /\ FramesExceptToken

FlushUnsavedTransientFail ==
  /\ component = "token"
  /\ tkPhase = "unsaved_transient"
  /\ tkPhase' = "flush_failed"
  /\ tkUnsaved' = TRUE
  /\ tkPersisted' = FALSE
  /\ tkToken' = "new"
  /\ tkRefreshAttempts' = tkRefreshAttempts \* flush failure never refreshes again
  /\ tkCase' = "flush_retry_failed"
  /\ UNCHANGED <<tkRefreshActive, tkWaiters, tkHealth, tkGrantAttempts,
       tkGrantRetry, tkRemindDays, tkRemindedFor, tkPushes>>
  /\ FramesExceptToken

FlushUnsavedDiscard ==
  /\ component = "token"
  /\ tkPhase = "unsaved_transient"
  /\ tkPhase' = "flush_discarded"
  /\ tkUnsaved' = FALSE \* only errNoBinding discards unsaved token
  /\ tkPersisted' = FALSE
  /\ tkToken' = "old"
  /\ tkCase' = "binding_gone_discarded"
  /\ UNCHANGED <<tkRefreshActive, tkRefreshAttempts, tkWaiters, tkHealth,
       tkGrantAttempts, tkGrantRetry, tkRemindDays, tkRemindedFor,
       tkPushes>>
  /\ FramesExceptToken

FlushContinue ==
  /\ component = "token"
  /\ tkPhase = "flush_saved"
  /\ tkPhase' = "flush_done"
  /\ tkToken' = "new"
  /\ tkPersisted' = TRUE \* read continues with saved token
  /\ tkUnsaved' = FALSE
  /\ tkCase' = "read_after_flush"
  /\ UNCHANGED <<tkRefreshActive, tkRefreshAttempts, tkWaiters, tkHealth,
       tkGrantAttempts, tkGrantRetry, tkRemindDays, tkRemindedFor,
       tkPushes>>
  /\ FramesExceptToken

ZeroFresh ==
  /\ component = "token"
  /\ tkPhase = "idle"
  /\ tkPhase' = "zero_fresh"
  /\ tkRefreshAttempts' = 0 \* zero expiry fresh does not refresh
  /\ tkToken' = "old"
  /\ tkCase' = "zero_expiry_not_refused"
  /\ UNCHANGED <<tkRefreshActive, tkWaiters, tkPersisted, tkUnsaved,
       tkHealth, tkGrantAttempts, tkGrantRetry, tkRemindDays,
       tkRemindedFor, tkPushes>>
  /\ FramesExceptToken

ZeroRefreshed ==
  /\ component = "token"
  /\ tkPhase \in {"idle", "zero_fresh"}
  /\ tkPhase' = "zero_refreshed"
  /\ tkRefreshAttempts' = 1 \* zero expiry refreshes only when refused
  /\ tkToken' = "new"
  /\ tkPersisted' = TRUE
  /\ tkCase' = "zero_expiry_refused_refresh"
  /\ UNCHANGED <<tkRefreshActive, tkWaiters, tkUnsaved, tkHealth,
       tkGrantAttempts, tkGrantRetry, tkRemindDays, tkRemindedFor,
       tkPushes>>
  /\ FramesExceptToken

InvalidGrant ==
  /\ component = "token"
  /\ tkPhase = "idle"
  /\ tkPhase' = "needs_reauth"
  /\ tkHealth' = "needs_reauth" \* invalid grant fails closed to reauth
  /\ tkRefreshAttempts' = 1
  /\ tkRefreshActive' = 0
  /\ tkToken' = "old"
  /\ tkPersisted' = TRUE
  /\ tkCase' = "invalid_grant_refused"
  /\ UNCHANGED <<tkWaiters, tkUnsaved, tkGrantAttempts, tkGrantRetry,
       tkRemindDays, tkRemindedFor, tkPushes>>
  /\ FramesExceptToken

ReauthCallRefused ==
  /\ component = "token"
  /\ tkPhase = "needs_reauth"
  /\ tkPhase' = "reauth_fail_closed"
  /\ tkHealth' = "needs_reauth"
  /\ tkRefreshAttempts' = tkRefreshAttempts \* needs_reauth never retries refresh
  /\ tkRefreshActive' = 0
  /\ tkCase' = "needs_reauth_no_refresh"
  /\ UNCHANGED <<tkWaiters, tkToken, tkPersisted, tkUnsaved,
       tkGrantAttempts, tkGrantRetry, tkRemindDays, tkRemindedFor,
       tkPushes>>
  /\ FramesExceptToken

GrantRefreshFail ==
  /\ component = "token"
  /\ tkPhase = "idle"
  /\ tkPhase' = "grant_fail"
  /\ tkGrantAttempts' = 1
  /\ tkGrantRetry' = TRUE \* failed grant refresh starts 5m backoff
  /\ tkCase' = "grant_refresh_failed_backoff"
  /\ UNCHANGED <<tkRefreshActive, tkRefreshAttempts, tkWaiters, tkToken,
       tkPersisted, tkUnsaved, tkHealth, tkRemindDays, tkRemindedFor,
       tkPushes>>
  /\ FramesExceptToken

GrantEarlySkip ==
  /\ component = "token"
  /\ tkPhase = "grant_fail"
  /\ tkPhase' = "grant_skipped"
  /\ tkGrantAttempts' = 1 \* retry before backoff is skipped
  /\ tkGrantRetry' = TRUE
  /\ tkCase' = "grant_retry_not_due_skipped"
  /\ UNCHANGED <<tkRefreshActive, tkRefreshAttempts, tkWaiters, tkToken,
       tkPersisted, tkUnsaved, tkHealth, tkRemindDays, tkRemindedFor,
       tkPushes>>
  /\ FramesExceptToken

GrantRetryAfter ==
  /\ component = "token"
  /\ tkPhase \in {"grant_fail", "grant_skipped"}
  /\ tkPhase' = "grant_retried"
  /\ tkGrantAttempts' = 2
  /\ tkGrantRetry' = FALSE \* retry after backoff clears wait
  /\ tkToken' = "new"
  /\ tkPersisted' = TRUE
  /\ tkCase' = "grant_retry_after_backoff"
  /\ UNCHANGED <<tkRefreshActive, tkRefreshAttempts, tkWaiters, tkUnsaved,
       tkHealth, tkRemindDays, tkRemindedFor, tkPushes>>
  /\ FramesExceptToken

RemindDay14 ==
  /\ component = "token"
  /\ tkPhase = "idle"
  /\ tkPhase' = "remind_day14"
  /\ tkRemindDays' = "14"
  /\ tkRemindedFor' = "new_end" \* reminder keyed by authorization end
  /\ tkPushes' = 1
  /\ tkHealth' = "ok"
  /\ tkCase' = "remind_14"
  /\ UNCHANGED <<tkRefreshActive, tkRefreshAttempts, tkWaiters, tkToken,
       tkPersisted, tkUnsaved, tkGrantAttempts, tkGrantRetry>>
  /\ FramesExceptToken

RemindDedup ==
  /\ component = "token"
  /\ tkPhase = "remind_day14"
  /\ tkPhase' = "remind_dedup"
  /\ tkRemindDays' = "14"
  /\ tkRemindedFor' = "new_end"
  /\ tkPushes' = 1 \* same authorization end reminds once
  /\ tkCase' = "same_day_dedup"
  /\ UNCHANGED <<tkRefreshActive, tkRefreshAttempts, tkWaiters, tkToken,
       tkPersisted, tkUnsaved, tkHealth, tkGrantAttempts, tkGrantRetry>>
  /\ FramesExceptToken

RemindDay7 ==
  /\ component = "token"
  /\ tkPhase \in {"remind_day14", "remind_dedup"}
  /\ tkPhase' = "remind_day7"
  /\ tkRemindDays' = "14_7"
  /\ tkRemindedFor' = "new_end"
  /\ tkPushes' = 2 \* day seven reminder counted
  /\ tkCase' = "remind_7"
  /\ UNCHANGED <<tkRefreshActive, tkRefreshAttempts, tkWaiters, tkToken,
       tkPersisted, tkUnsaved, tkHealth, tkGrantAttempts, tkGrantRetry>>
  /\ FramesExceptToken

RemindDay1 ==
  /\ component = "token"
  /\ tkPhase = "remind_day7"
  /\ tkPhase' = "remind_day1"
  /\ tkRemindDays' = "14_7_1"
  /\ tkRemindedFor' = "new_end"
  /\ tkPushes' = 3 \* day one reminder counted
  /\ tkCase' = "remind_1"
  /\ UNCHANGED <<tkRefreshActive, tkRefreshAttempts, tkWaiters, tkToken,
       tkPersisted, tkUnsaved, tkHealth, tkGrantAttempts, tkGrantRetry>>
  /\ FramesExceptToken

RemindRekey ==
  /\ component = "token"
  /\ tkPhase = "remind_day1"
  /\ tkPhase' = "remind_rekeyed"
  /\ tkRemindedFor' = "new_end"
  /\ tkRemindDays' = "none" \* moved authorization end resets reminders
  /\ tkPushes' = 3
  /\ tkCase' = "authorization_end_moved_reset"
  /\ UNCHANGED <<tkRefreshActive, tkRefreshAttempts, tkWaiters, tkToken,
       tkPersisted, tkUnsaved, tkHealth, tkGrantAttempts, tkGrantRetry>>
  /\ FramesExceptToken

RemindExpired ==
  /\ component = "token"
  /\ tkPhase = "idle"
  /\ tkPhase' = "remind_expired"
  /\ tkHealth' = "needs_reauth" \* ended authorization requires reauth
  /\ tkPushes' = 0
  /\ tkCase' = "authorization_ended_reauth"
  /\ UNCHANGED <<tkRefreshActive, tkRefreshAttempts, tkWaiters, tkToken,
       tkPersisted, tkUnsaved, tkGrantAttempts, tkGrantRetry, tkRemindDays,
       tkRemindedFor>>
  /\ FramesExceptToken

(* ---------------------------------------------------------------------------
   sched actions
   --------------------------------------------------------------------------- *)

TickMember ==
  /\ component = "sched"
  /\ scPhase = "idle"
  /\ scPhase' = "member_skip"
  /\ scRuns' = 0 \* member hub runs nothing
  /\ scCase' = "member_no_runs"
  /\ UNCHANGED <<scMode, scPruned, scKick, scClean, scCursor, scNext,
       scMore, scPages, scStatus, scEnabled, scReauth, scHealth,
       scFullState, scIncState, scIncremental, scDisabled, scFailed,
       scActiveFailure, scStageState, scPartial, scCompleted,
       scIncActiveFailure, scIncFailed, scApproval, scVerified, scScopesOK,
       scHasAuthorized>>
  /\ FramesExceptSched

TickExtension ==
  /\ component = "sched"
  /\ scPhase = "idle"
  /\ scPhase' = "extension_attend"
  /\ scRuns' = 0
  /\ scPruned' = FALSE
  /\ scCase' = "extension_keeps_grants_attends"
  /\ UNCHANGED <<scMode, scKick, scClean, scCursor, scNext, scMore,
       scPages, scStatus, scEnabled, scReauth, scHealth, scFullState,
       scIncState, scIncremental, scDisabled, scFailed, scActiveFailure,
       scStageState, scPartial, scCompleted, scIncActiveFailure,
       scIncFailed, scApproval, scVerified, scScopesOK, scHasAuthorized>>
  /\ FramesExceptSched

TickStart ==
  /\ component = "sched"
  /\ scPhase = "idle"
  /\ scPhase' = "tick_ready"
  /\ scRuns' = 0
  /\ scPruned' = FALSE
  /\ scMode' = "none"
  /\ scCase' = "builtin_ready"
  /\ UNCHANGED <<scKick, scClean, scCursor, scNext, scMore, scPages,
       scStatus, scEnabled, scReauth, scHealth, scFullState, scIncState,
       scIncremental, scDisabled, scFailed, scActiveFailure, scStageState,
       scPartial, scCompleted, scIncActiveFailure, scIncFailed, scApproval,
       scVerified, scScopesOK, scHasAuthorized>>
  /\ FramesExceptSched

PruneOutbox ==
  /\ component = "sched"
  /\ scPhase = "tick_ready"
  /\ scPhase' = "pruned"
  /\ scPruned' = TRUE
  /\ scCase' = "outbox_pruned"
  /\ UNCHANGED <<scRuns, scMode, scKick, scClean, scCursor, scNext, scMore,
       scPages, scStatus, scEnabled, scReauth, scHealth, scFullState,
       scIncState, scIncremental, scDisabled, scFailed, scActiveFailure,
       scStageState, scPartial, scCompleted, scIncActiveFailure,
       scIncFailed, scApproval, scVerified, scScopesOK, scHasAuthorized>>
  /\ FramesExceptSched

PruneNotDue ==
  /\ component = "sched"
  /\ scPhase = "tick_ready"
  /\ scPhase' = "prune_skipped"
  /\ scPruned' = FALSE
  /\ scCase' = "prune_interval_not_due"
  /\ UNCHANGED <<scRuns, scMode, scKick, scClean, scCursor, scNext, scMore,
       scPages, scStatus, scEnabled, scReauth, scHealth, scFullState,
       scIncState, scIncremental, scDisabled, scFailed, scActiveFailure,
       scStageState, scPartial, scCompleted, scIncActiveFailure,
       scIncFailed, scApproval, scVerified, scScopesOK, scHasAuthorized>>
  /\ FramesExceptSched

DueFull ==
  /\ component = "sched"
  /\ scPhase \in {"pruned", "prune_skipped", "prune_error"}
  /\ scPhase' = "due_full"
  /\ scRuns' = 1
  /\ scMode' = "full"
  /\ scCase' = "full_due"
  /\ UNCHANGED <<scPruned, scKick, scClean, scCursor, scNext, scMore,
       scPages, scStatus, scEnabled, scReauth, scHealth, scFullState,
       scIncState, scIncremental, scDisabled, scFailed, scActiveFailure,
       scStageState, scPartial, scCompleted, scIncActiveFailure,
       scIncFailed, scApproval, scVerified, scScopesOK, scHasAuthorized>>
  /\ FramesExceptSched

DueIM ==
  /\ component = "sched"
  /\ scPhase \in {"pruned", "prune_skipped", "prune_error"}
  /\ scPhase' = "due_im"
  /\ scRuns' = 1
  /\ scMode' = "im"
  /\ scCase' = "im_due"
  /\ UNCHANGED <<scPruned, scKick, scClean, scCursor, scNext, scMore,
       scPages, scStatus, scEnabled, scReauth, scHealth, scFullState,
       scIncState, scIncremental, scDisabled, scFailed, scActiveFailure,
       scStageState, scPartial, scCompleted, scIncActiveFailure,
       scIncFailed, scApproval, scVerified, scScopesOK, scHasAuthorized>>
  /\ FramesExceptSched

DueBoth ==
  /\ component = "sched"
  /\ scPhase \in {"pruned", "prune_skipped", "prune_error"}
  /\ scPhase' = "due_both"
  /\ scRuns' = 1
  /\ scMode' = "full" \* full run has priority over IM poll
  /\ scCase' = "full_before_im_priority"
  /\ UNCHANGED <<scPruned, scKick, scClean, scCursor, scNext, scMore,
       scPages, scStatus, scEnabled, scReauth, scHealth, scFullState,
       scIncState, scIncremental, scDisabled, scFailed, scActiveFailure,
       scStageState, scPartial, scCompleted, scIncActiveFailure,
       scIncFailed, scApproval, scVerified, scScopesOK, scHasAuthorized>>
  /\ FramesExceptSched

DueIMSkip ==
  /\ component = "sched"
  /\ scPhase \in {"pruned", "prune_skipped", "prune_error"}
  /\ scPhase' = "im_skipped"
  /\ scRuns' = 0 \* no IM run when disabled or not full tier
  /\ scMode' = "none"
  /\ scCase' = "im_disabled_or_not_full_tier"
  /\ UNCHANGED <<scPruned, scKick, scClean, scCursor, scNext, scMore,
       scPages, scStatus, scEnabled, scReauth, scHealth, scFullState,
       scIncState, scIncremental, scDisabled, scFailed, scActiveFailure,
       scStageState, scPartial, scCompleted, scIncActiveFailure,
       scIncFailed, scApproval, scVerified, scScopesOK, scHasAuthorized>>
  /\ FramesExceptSched

RunCleanKick ==
  /\ component = "sched"
  /\ scPhase \in {"due_full", "due_im", "due_both"}
  /\ scPhase' = "run_clean_kicked"
  /\ scClean' = TRUE
  /\ scKick' = TRUE
  /\ scCase' = "clean_run_kicks_kb"
  /\ UNCHANGED <<scRuns, scMode, scPruned, scCursor, scNext, scMore,
       scPages, scStatus, scEnabled, scReauth, scHealth, scFullState,
       scIncState, scIncremental, scDisabled, scFailed, scActiveFailure,
       scStageState, scPartial, scCompleted, scIncActiveFailure,
       scIncFailed, scApproval, scVerified, scScopesOK, scHasAuthorized>>
  /\ FramesExceptSched

RunFailedNoKick ==
  /\ component = "sched"
  /\ scPhase \in {"due_full", "due_im", "due_both"}
  /\ scPhase' = "run_failed_nokick"
  /\ scClean' = FALSE
  /\ scKick' = FALSE \* failed or partial run never kicks KB
  /\ scCase' = "failed_run_no_kick"
  /\ UNCHANGED <<scRuns, scMode, scPruned, scCursor, scNext, scMore,
       scPages, scStatus, scEnabled, scReauth, scHealth, scFullState,
       scIncState, scIncremental, scDisabled, scFailed, scActiveFailure,
       scStageState, scPartial, scCompleted, scIncActiveFailure,
       scIncFailed, scApproval, scVerified, scScopesOK, scHasAuthorized>>
  /\ FramesExceptSched

RunCleanNoKick ==
  /\ component = "sched"
  /\ scPhase \in {"due_full", "due_im", "due_both"}
  /\ scPhase' = "run_clean_nokick"
  /\ scClean' = TRUE
  /\ scKick' = FALSE
  /\ scCase' = "clean_run_no_rows"
  /\ UNCHANGED <<scRuns, scMode, scPruned, scCursor, scNext, scMore,
       scPages, scStatus, scEnabled, scReauth, scHealth, scFullState,
       scIncState, scIncremental, scDisabled, scFailed, scActiveFailure,
       scStageState, scPartial, scCompleted, scIncActiveFailure,
       scIncFailed, scApproval, scVerified, scScopesOK, scHasAuthorized>>
  /\ FramesExceptSched

ChangesFirst ==
  /\ component = "sched"
  /\ scPhase = "idle"
  /\ scPhase' = "outbox_page1"
  /\ scCursor' = 0
  /\ scNext' = 2
  /\ scMore' = TRUE
  /\ scPages' = 1
  /\ scCase' = "first_outbox_page"
  /\ UNCHANGED <<scRuns, scMode, scPruned, scKick, scClean, scStatus,
       scEnabled, scReauth, scHealth, scFullState, scIncState,
       scIncremental, scDisabled, scFailed, scActiveFailure, scStageState,
       scPartial, scCompleted, scIncActiveFailure, scIncFailed, scApproval,
       scVerified, scScopesOK, scHasAuthorized>>
  /\ FramesExceptSched

ChangesSecond ==
  /\ component = "sched"
  /\ scPhase = "outbox_page1"
  /\ scPhase' = "outbox_done"
  /\ scCursor' = 2
  /\ scNext' = 2 \* last outbox page advances cursor
  /\ scMore' = FALSE
  /\ scPages' = 2
  /\ scCase' = "last_outbox_page"
  /\ UNCHANGED <<scRuns, scMode, scPruned, scKick, scClean, scStatus,
       scEnabled, scReauth, scHealth, scFullState, scIncState,
       scIncremental, scDisabled, scFailed, scActiveFailure, scStageState,
       scPartial, scCompleted, scIncActiveFailure, scIncFailed, scApproval,
       scVerified, scScopesOK, scHasAuthorized>>
  /\ FramesExceptSched

ChangesEmpty ==
  /\ component = "sched"
  /\ scPhase = "idle"
  /\ scPhase' = "outbox_empty"
  /\ scCursor' = 0
  /\ scNext' = 0 \* empty outbox page keeps cursor
  /\ scMore' = FALSE
  /\ scPages' = 1
  /\ scCase' = "empty_outbox_keeps_cursor"
  /\ UNCHANGED <<scRuns, scMode, scPruned, scKick, scClean, scStatus,
       scEnabled, scReauth, scHealth, scFullState, scIncState,
       scIncremental, scDisabled, scFailed, scActiveFailure, scStageState,
       scPartial, scCompleted, scIncActiveFailure, scIncFailed, scApproval,
       scVerified, scScopesOK, scHasAuthorized>>
  /\ FramesExceptSched

StatusNoBindings ==
  /\ component = "sched"
  /\ scPhase = "idle"
  /\ scPhase' = "status_not_configured"
  /\ scStatus' = "not_configured" \* no enabled bindings is not configured
  /\ scEnabled' = 0
  /\ scReauth' = 0
  /\ scCase' = "status_no_bindings"
  /\ UNCHANGED <<scRuns, scMode, scPruned, scKick, scClean, scCursor,
       scNext, scMore, scPages, scHealth, scFullState, scIncState,
       scIncremental, scDisabled, scFailed, scActiveFailure, scStageState,
       scPartial, scCompleted, scIncActiveFailure, scIncFailed, scApproval,
       scVerified, scScopesOK, scHasAuthorized>>
  /\ FramesExceptSched

StatusAllReauth ==
  /\ component = "sched"
  /\ scPhase = "idle"
  /\ scPhase' = "status_not_signed_in"
  /\ scStatus' = "not_signed_in" \* every enabled binding needs reauth
  /\ scEnabled' = 1
  /\ scReauth' = 1
  /\ scCase' = "status_all_reauth"
  /\ UNCHANGED <<scRuns, scMode, scPruned, scKick, scClean, scCursor,
       scNext, scMore, scPages, scHealth, scFullState, scIncState,
       scIncremental, scDisabled, scFailed, scActiveFailure, scStageState,
       scPartial, scCompleted, scIncActiveFailure, scIncFailed, scApproval,
       scVerified, scScopesOK, scHasAuthorized>>
  /\ FramesExceptSched

StatusSomeOK ==
  /\ component = "sched"
  /\ scPhase = "idle"
  /\ scPhase' = "status_ok"
  /\ scStatus' = "ok" \* any usable binding keeps connector OK
  /\ scEnabled' = 1
  /\ scReauth' = 0
  /\ scCase' = "status_some_ok"
  /\ UNCHANGED <<scRuns, scMode, scPruned, scKick, scClean, scCursor,
       scNext, scMore, scPages, scHealth, scFullState, scIncState,
       scIncremental, scDisabled, scFailed, scActiveFailure, scStageState,
       scPartial, scCompleted, scIncActiveFailure, scIncFailed, scApproval,
       scVerified, scScopesOK, scHasAuthorized>>
  /\ FramesExceptSched

HealthDisabled ==
  /\ component = "sched"
  /\ scPhase = "idle"
  /\ scPhase' = "health_disabled"
  /\ scDisabled' = TRUE
  /\ scFullState' = "disabled"
  /\ scIncState' = "none"
  /\ scHealth' = "ok"
  /\ scCase' = "disabled_binding_disabled"
  /\ UNCHANGED <<scRuns, scMode, scPruned, scKick, scClean, scCursor,
       scNext, scMore, scPages, scStatus, scEnabled, scReauth,
       scIncremental, scFailed, scActiveFailure, scStageState, scPartial,
       scCompleted, scIncActiveFailure, scIncFailed, scApproval,
       scVerified, scScopesOK, scHasAuthorized>>
  /\ FramesExceptSched

HealthReauth ==
  /\ component = "sched"
  /\ scPhase = "idle"
  /\ scPhase' = "health_reauth"
  /\ scHealth' = "needs_reauth"
  /\ scFullState' = "reconnect"
  /\ scIncState' = "reconnect"
  /\ scIncremental' = TRUE
  /\ scCase' = "reauth_both_stages_reconnect"
  /\ UNCHANGED <<scRuns, scMode, scPruned, scKick, scClean, scCursor,
       scNext, scMore, scPages, scStatus, scEnabled, scReauth, scDisabled,
       scFailed, scActiveFailure, scStageState, scPartial, scCompleted,
       scIncActiveFailure, scIncFailed, scApproval, scVerified, scScopesOK,
       scHasAuthorized>>
  /\ FramesExceptSched

HealthIMOffDisabled ==
  /\ component = "sched"
  /\ scPhase = "idle"
  /\ scPhase' = "health_im_disabled"
  /\ scHealth' = "ok"
  /\ scFullState' = "ok"
  /\ scIncState' = "disabled" \* non-incremental binding disables IM stage
  /\ scIncremental' = FALSE
  /\ scCase' = "im_off_incremental_disabled"
  /\ UNCHANGED <<scRuns, scMode, scPruned, scKick, scClean, scCursor,
       scNext, scMore, scPages, scStatus, scEnabled, scReauth, scDisabled,
       scFailed, scActiveFailure, scStageState, scPartial, scCompleted,
       scIncActiveFailure, scIncFailed, scApproval, scVerified, scScopesOK,
       scHasAuthorized>>
  /\ FramesExceptSched

HealthIMOn ==
  /\ component = "sched"
  /\ scPhase = "idle"
  /\ scPhase' = "health_im_on"
  /\ scHealth' = "ok"
  /\ scFullState' = "ok"
  /\ scIncState' = "ok"
  /\ scIncremental' = TRUE
  /\ scCase' = "im_enabled_stage_active"
  /\ UNCHANGED <<scRuns, scMode, scPruned, scKick, scClean, scCursor,
       scNext, scMore, scPages, scStatus, scEnabled, scReauth, scDisabled,
       scFailed, scActiveFailure, scStageState, scPartial, scCompleted,
       scIncActiveFailure, scIncFailed, scApproval, scVerified, scScopesOK,
       scHasAuthorized>>
  /\ FramesExceptSched

HealthReconnectKept ==
  /\ component = "sched"
  /\ scPhase = "idle"
  /\ scPhase' = "health_reconnect_kept"
  /\ scHealth' = "needs_reauth"
  /\ scFullState' = "reconnect"
  /\ scIncState' = "reconnect" \* reconnect survives disabled IM stage
  /\ scIncremental' = FALSE
  /\ scCase' = "reconnect_not_disabled"
  /\ UNCHANGED <<scRuns, scMode, scPruned, scKick, scClean, scCursor,
       scNext, scMore, scPages, scStatus, scEnabled, scReauth, scDisabled,
       scFailed, scActiveFailure, scStageState, scPartial, scCompleted,
       scIncActiveFailure, scIncFailed, scApproval, scVerified, scScopesOK,
       scHasAuthorized>>
  /\ FramesExceptSched

StartFailing ==
  /\ component = "sched"
  /\ scPhase = "idle"
  /\ scPhase' = "run_failing"
  /\ scActiveFailure' = TRUE
  /\ scStageState' = "failing"
  /\ scFailed' = "step1_step2"
  /\ scPartial' = FALSE
  /\ scCompleted' = "none"
  /\ scIncActiveFailure' = TRUE
  /\ scIncFailed' = "step1"
  /\ scCase' = "full_and_im_failed"
  /\ UNCHANGED <<scRuns, scMode, scPruned, scKick, scClean, scCursor,
       scNext, scMore, scPages, scStatus, scEnabled, scReauth, scHealth,
       scFullState, scIncState, scIncremental, scDisabled, scApproval,
       scVerified, scScopesOK, scHasAuthorized>>
  /\ FramesExceptSched

PartialStillFails ==
  /\ component = "sched"
  /\ scPhase = "run_failing"
  /\ scPhase' = "partial_failing"
  /\ scPartial' = TRUE
  /\ scCompleted' = "step1"
  /\ scFailed' = "step2"
  /\ scActiveFailure' = TRUE
  /\ scStageState' = "failing"
  /\ scCase' = "partial_leaves_step2_failed"
  /\ UNCHANGED <<scRuns, scMode, scPruned, scKick, scClean, scCursor,
       scNext, scMore, scPages, scStatus, scEnabled, scReauth, scHealth,
       scFullState, scIncState, scIncremental, scDisabled,
       scIncActiveFailure, scIncFailed, scApproval, scVerified, scScopesOK,
       scHasAuthorized>>
  /\ FramesExceptSched

PartialRecovers ==
  /\ component = "sched"
  /\ scPhase = "partial_failing"
  /\ scPhase' = "partial_recovered"
  /\ scPartial' = TRUE
  /\ scCompleted' = "step2"
  /\ scFailed' = "none"
  /\ scActiveFailure' = FALSE \* partial success ends failure when no step left
  /\ scStageState' = "ok"
  /\ scCase' = "partial_completes_last_failed_step"
  /\ UNCHANGED <<scRuns, scMode, scPruned, scKick, scClean, scCursor,
       scNext, scMore, scPages, scStatus, scEnabled, scReauth, scHealth,
       scFullState, scIncState, scIncremental, scDisabled,
       scIncActiveFailure, scIncFailed, scApproval, scVerified, scScopesOK,
       scHasAuthorized>>
  /\ FramesExceptSched

FullClean ==
  /\ component = "sched"
  /\ scPhase = "run_failing"
  /\ scPhase' = "full_clean"
  /\ scActiveFailure' = FALSE
  /\ scStageState' = "ok"
  /\ scFailed' = "none"
  /\ scIncActiveFailure' = FALSE
  /\ scIncFailed' = "none" \* clean full run clears incremental failure too
  /\ scPartial' = FALSE
  /\ scCompleted' = "both"
  /\ scCase' = "full_clean_clears_both_stages"
  /\ UNCHANGED <<scRuns, scMode, scPruned, scKick, scClean, scCursor,
       scNext, scMore, scPages, scStatus, scEnabled, scReauth, scHealth,
       scFullState, scIncState, scIncremental, scDisabled, scApproval,
       scVerified, scScopesOK, scHasAuthorized>>
  /\ FramesExceptSched

StageOK ==
  /\ component = "sched"
  /\ scPhase = "idle"
  /\ scPhase' = "stage_ok"
  /\ scActiveFailure' = FALSE
  /\ scStageState' = "ok"
  /\ scFailed' = "none"
  /\ scIncActiveFailure' = FALSE
  /\ scIncFailed' = "none"
  /\ scCase' = "stage_healthy"
  /\ UNCHANGED <<scRuns, scMode, scPruned, scKick, scClean, scCursor,
       scNext, scMore, scPages, scStatus, scEnabled, scReauth, scHealth,
       scFullState, scIncState, scIncremental, scDisabled, scPartial,
       scCompleted, scApproval, scVerified, scScopesOK, scHasAuthorized>>
  /\ FramesExceptSched

PartialNoop ==
  /\ component = "sched"
  /\ scPhase = "stage_ok"
  /\ scPhase' = "partial_noop"
  /\ scPartial' = TRUE
  /\ scCompleted' = "step1"
  /\ scFailed' = "none"
  /\ scActiveFailure' = FALSE
  /\ scStageState' = "ok"
  /\ scCase' = "partial_without_failure_changes_nothing"
  /\ UNCHANGED <<scRuns, scMode, scPruned, scKick, scClean, scCursor,
       scNext, scMore, scPages, scStatus, scEnabled, scReauth, scHealth,
       scFullState, scIncState, scIncremental, scDisabled,
       scIncActiveFailure, scIncFailed, scApproval, scVerified, scScopesOK,
       scHasAuthorized>>
  /\ FramesExceptSched

StepsOverflow ==
  /\ component = "sched"
  /\ scPhase = "idle"
  /\ scPhase' = "steps_overflow"
  /\ scFailed' = "unknown" \* overflow collapses failed steps to unknown
  /\ scActiveFailure' = TRUE
  /\ scStageState' = "failing"
  /\ scPartial' = FALSE
  /\ scCompleted' = "none"
  /\ scCase' = "too_many_failed_steps_collapse_unknown"
  /\ UNCHANGED <<scRuns, scMode, scPruned, scKick, scClean, scCursor,
       scNext, scMore, scPages, scStatus, scEnabled, scReauth, scHealth,
       scFullState, scIncState, scIncremental, scDisabled,
       scIncActiveFailure, scIncFailed, scApproval, scVerified, scScopesOK,
       scHasAuthorized>>
  /\ FramesExceptSched

LegacyUnknown ==
  /\ component = "sched"
  /\ scPhase = "idle"
  /\ scPhase' = "legacy_unknown"
  /\ scActiveFailure' = TRUE
  /\ scStageState' = "failing"
  /\ scFailed' = "unknown"
  /\ scPartial' = FALSE
  /\ scCompleted' = "none"
  /\ scCase' = "legacy_unknown_failed_step"
  /\ UNCHANGED <<scRuns, scMode, scPruned, scKick, scClean, scCursor,
       scNext, scMore, scPages, scStatus, scEnabled, scReauth, scHealth,
       scFullState, scIncState, scIncremental, scDisabled,
       scIncActiveFailure, scIncFailed, scApproval, scVerified, scScopesOK,
       scHasAuthorized>>
  /\ FramesExceptSched

LegacyUnknownPartial ==
  /\ component = "sched"
  /\ scPhase = "legacy_unknown"
  /\ scPhase' = "legacy_unknown_partial"
  /\ scPartial' = TRUE
  /\ scCompleted' = "step1"
  /\ scFailed' = "unknown"
  /\ scActiveFailure' = TRUE
  /\ scStageState' = "failing"
  /\ scCase' = "legacy_unknown_kept_after_partial"
  /\ UNCHANGED <<scRuns, scMode, scPruned, scKick, scClean, scCursor,
       scNext, scMore, scPages, scStatus, scEnabled, scReauth, scHealth,
       scFullState, scIncState, scIncremental, scDisabled,
       scIncActiveFailure, scIncFailed, scApproval, scVerified, scScopesOK,
       scHasAuthorized>>
  /\ FramesExceptSched

DegradedCleared ==
  /\ component = "sched"
  /\ scPhase = "idle"
  /\ scPhase' = "degraded_cleared"
  /\ scApproval' = "ready"
  /\ scVerified' = TRUE
  /\ scScopesOK' = TRUE
  /\ scHasAuthorized' = TRUE
  /\ scCase' = "degraded_cleared_when_verified"
  /\ UNCHANGED <<scRuns, scMode, scPruned, scKick, scClean, scCursor,
       scNext, scMore, scPages, scStatus, scEnabled, scReauth, scHealth,
       scFullState, scIncState, scIncremental, scDisabled, scFailed,
       scActiveFailure, scStageState, scPartial, scCompleted,
       scIncActiveFailure, scIncFailed>>
  /\ FramesExceptSched

DegradedKept ==
  /\ component = "sched"
  /\ scPhase = "idle"
  /\ scPhase' = "degraded_kept"
  /\ scApproval' = "degraded"
  /\ scVerified' = FALSE
  /\ scScopesOK' = FALSE
  /\ scHasAuthorized' = TRUE
  /\ scCase' = "degraded_kept_missing_scope"
  /\ UNCHANGED <<scRuns, scMode, scPruned, scKick, scClean, scCursor,
       scNext, scMore, scPages, scStatus, scEnabled, scReauth, scHealth,
       scFullState, scIncState, scIncremental, scDisabled, scFailed,
       scActiveFailure, scStageState, scPartial, scCompleted,
       scIncActiveFailure, scIncFailed>>
  /\ FramesExceptSched

AwaitingKept ==
  /\ component = "sched"
  /\ scPhase = "idle"
  /\ scPhase' = "awaiting_kept"
  /\ scApproval' = "awaiting" \* awaiting approval not promoted automatically
  /\ scVerified' = TRUE
  /\ scScopesOK' = TRUE
  /\ scHasAuthorized' = TRUE
  /\ scCase' = "awaiting_untouched_by_verified"
  /\ UNCHANGED <<scRuns, scMode, scPruned, scKick, scClean, scCursor,
       scNext, scMore, scPages, scStatus, scEnabled, scReauth, scHealth,
       scFullState, scIncState, scIncremental, scDisabled, scFailed,
       scActiveFailure, scStageState, scPartial, scCompleted,
       scIncActiveFailure, scIncFailed>>
  /\ FramesExceptSched

DegradedNoAuth ==
  /\ component = "sched"
  /\ scPhase = "idle"
  /\ scPhase' = "degraded_noauth"
  /\ scApproval' = "degraded" \* no authorized binding cannot verify scopes
  /\ scVerified' = FALSE
  /\ scScopesOK' = FALSE \* no authorized binding cannot verify scopes
  /\ scHasAuthorized' = FALSE
  /\ scCase' = "degraded_kept_without_authorized_binding"
  /\ UNCHANGED <<scRuns, scMode, scPruned, scKick, scClean, scCursor,
       scNext, scMore, scPages, scStatus, scEnabled, scReauth, scHealth,
       scFullState, scIncState, scIncremental, scDisabled, scFailed,
       scActiveFailure, scStageState, scPartial, scCompleted,
       scIncActiveFailure, scIncFailed>>
  /\ FramesExceptSched


(* ---------------------------------------------------------------------------
   auth actions
   --------------------------------------------------------------------------- *)

PendingKeptFresh ==
  /\ component = "auth"
  /\ auPhase = "idle"
  /\ auPhase' = "pending_kept"
  /\ auPending' = TRUE
  /\ auExpired' = FALSE
  /\ auCase' = "fresh_pending_kept"
  /\ UNCHANGED <<auAccepted, auBound, auPollResult, auInterval, auScope,
       auGrantScopes, auNeedsReauth, auTokenOK, auLinkShared, auWaiters,
       auKept, auEnabled, auPolling, auReg, auRegPending, auRegInterval,
       auRegTerminal, auAppID, auRegion, auApproval>>
  /\ UNCHANGED <<auScopedGrant, auHasRun>>
  /\ FramesExceptAuth

PendingPrunedExpired ==
  /\ component = "auth"
  /\ auPhase = "idle"
  /\ auPhase' = "pending_pruned"
  /\ auPending' = FALSE
  /\ auExpired' = TRUE
  /\ auCase' = "expired_pending_pruned"
  /\ UNCHANGED <<auAccepted, auBound, auPollResult, auInterval, auScope,
       auGrantScopes, auNeedsReauth, auTokenOK, auLinkShared, auWaiters,
       auKept, auEnabled, auPolling, auReg, auRegPending, auRegInterval,
       auRegTerminal, auAppID, auRegion, auApproval>>
  /\ UNCHANGED <<auScopedGrant, auHasRun>>
  /\ FramesExceptAuth

DeviceExpired ==
  /\ component = "auth"
  /\ auPhase = "idle"
  /\ auPhase' = "device_expired"
  /\ auPending' = FALSE
  /\ auPollResult' = "expired"
  /\ auCase' = "device_authorization_expired_dropped"
  /\ UNCHANGED <<auExpired, auAccepted, auBound, auInterval, auScope,
       auGrantScopes, auNeedsReauth, auTokenOK, auLinkShared, auWaiters,
       auKept, auEnabled, auPolling, auReg, auRegPending, auRegInterval,
       auRegTerminal, auAppID, auRegion, auApproval>>
  /\ UNCHANGED <<auScopedGrant, auHasRun>>
  /\ FramesExceptAuth

CallbackRejected ==
  /\ component = "auth"
  /\ auPhase = "idle"
  /\ auPhase' = "callback_rejected"
  /\ auPending' = TRUE
  /\ auAccepted' = FALSE
  /\ auCase' = "state_mismatch_rejected"
  /\ UNCHANGED <<auExpired, auBound, auPollResult, auInterval, auScope,
       auGrantScopes, auNeedsReauth, auTokenOK, auLinkShared, auWaiters,
       auKept, auEnabled, auPolling, auReg, auRegPending, auRegInterval,
       auRegTerminal, auAppID, auRegion, auApproval>>
  /\ UNCHANGED <<auScopedGrant, auHasRun>>
  /\ FramesExceptAuth

CallbackExpired ==
  /\ component = "auth"
  /\ auPhase = "idle"
  /\ auPhase' = "callback_expired"
  /\ auPending' = TRUE
  /\ auAccepted' = FALSE
  /\ auCase' = "pending_auth_expired_rejected"
  /\ UNCHANGED <<auExpired, auBound, auPollResult, auInterval, auScope,
       auGrantScopes, auNeedsReauth, auTokenOK, auLinkShared, auWaiters,
       auKept, auEnabled, auPolling, auReg, auRegPending, auRegInterval,
       auRegTerminal, auAppID, auRegion, auApproval>>
  /\ UNCHANGED <<auScopedGrant, auHasRun>>
  /\ FramesExceptAuth

CallbackWrongOwner ==
  /\ component = "auth"
  /\ auPhase /= "callback_wrong_owner"
  /\ auScopedGrant \* scoped grant owner check
  /\ auPhase' = "callback_wrong_owner"
  /\ auPending' = FALSE \* wrong owner grant dropped
  /\ auAccepted' = FALSE
  /\ auCase' = "scoped_grant_wrong_owner_dropped"
  /\ UNCHANGED <<auExpired, auBound, auPollResult, auInterval, auScope,
       auGrantScopes, auNeedsReauth, auTokenOK, auLinkShared, auWaiters,
       auKept, auEnabled, auPolling, auReg, auRegPending, auRegInterval,
       auRegTerminal, auAppID, auRegion, auApproval, auScopedGrant,
       auHasRun>>
  /\ FramesExceptAuth

CallbackOK ==
  /\ component = "auth"
  /\ auPhase = "idle"
  /\ auPhase' = "callback_ok"
  /\ auPending' = FALSE
  /\ auAccepted' = TRUE
  /\ auEnabled' = TRUE \* ordinary oauth adopt enables binding
  /\ auScopedGrant' = FALSE
  /\ auHasRun' = FALSE
  /\ auCase' = "adopted_browser_callback"
  /\ UNCHANGED <<auExpired, auBound, auPollResult, auInterval, auScope,
       auGrantScopes, auNeedsReauth, auTokenOK, auLinkShared, auWaiters,
       auKept, auPolling, auReg, auRegPending, auRegInterval,
       auRegTerminal, auAppID, auRegion, auApproval>>
  /\ FramesExceptAuth

PollPending ==
  /\ component = "auth"
  /\ auPhase = "idle"
  /\ auPhase' = "poll_pending"
  /\ auPending' = TRUE
  /\ auPollResult' = "pending"
  /\ auInterval' = 5
  /\ auCase' = "device_pending_wait"
  /\ UNCHANGED <<auExpired, auAccepted, auBound, auScope, auGrantScopes,
       auNeedsReauth, auTokenOK, auLinkShared, auWaiters, auKept,
       auEnabled, auPolling, auReg, auRegPending, auRegInterval,
       auRegTerminal, auAppID, auRegion, auApproval>>
  /\ UNCHANGED <<auScopedGrant, auHasRun>>
  /\ FramesExceptAuth

PollSlowDown ==
  /\ component = "auth"
  /\ auPhase = "idle"
  /\ auPhase' = "poll_slowdown"
  /\ auPending' = TRUE
  /\ auPollResult' = "slowdown"
  /\ auInterval' = 10 \* slow_down increases poll interval
  /\ auCase' = "device_slowdown_interval_grows"
  /\ UNCHANGED <<auExpired, auAccepted, auBound, auScope, auGrantScopes,
       auNeedsReauth, auTokenOK, auLinkShared, auWaiters, auKept,
       auEnabled, auPolling, auReg, auRegPending, auRegInterval,
       auRegTerminal, auAppID, auRegion, auApproval>>
  /\ UNCHANGED <<auScopedGrant, auHasRun>>
  /\ FramesExceptAuth

PollDone ==
  /\ component = "auth"
  /\ auPhase = "idle"
  /\ auPhase' = "poll_done"
  /\ auPending' = FALSE
  /\ auBound' = TRUE
  /\ auPollResult' = "done"
  /\ auEnabled' = TRUE \* ordinary device adopt enables binding
  /\ auScopedGrant' = FALSE
  /\ auHasRun' = FALSE
  /\ auCase' = "device_done_adopted"
  /\ UNCHANGED <<auExpired, auAccepted, auInterval, auScope, auGrantScopes,
       auNeedsReauth, auTokenOK, auLinkShared, auWaiters, auKept,
       auPolling, auReg, auRegPending, auRegInterval, auRegTerminal,
       auAppID, auRegion, auApproval>>
  /\ FramesExceptAuth

PollDenied ==
  /\ component = "auth"
  /\ auPhase = "idle"
  /\ auPhase' = "poll_denied"
  /\ auPending' = FALSE
  /\ auBound' = FALSE
  /\ auPollResult' = "denied"
  /\ auCase' = "device_denied_dropped"
  /\ UNCHANGED <<auExpired, auAccepted, auInterval, auScope, auGrantScopes,
       auNeedsReauth, auTokenOK, auLinkShared, auWaiters, auKept,
       auEnabled, auPolling, auReg, auRegPending, auRegInterval,
       auRegTerminal, auAppID, auRegion, auApproval>>
  /\ UNCHANGED <<auScopedGrant, auHasRun>>
  /\ FramesExceptAuth

PollNetwork ==
  /\ component = "auth"
  /\ auPhase = "idle"
  /\ auPhase' = "poll_network"
  /\ auPending' = TRUE
  /\ auPollResult' = "retry"
  /\ auInterval' = 5
  /\ auCase' = "network_error_retry_pending"
  /\ UNCHANGED <<auExpired, auAccepted, auBound, auScope, auGrantScopes,
       auNeedsReauth, auTokenOK, auLinkShared, auWaiters, auKept,
       auEnabled, auPolling, auReg, auRegPending, auRegInterval,
       auRegTerminal, auAppID, auRegion, auApproval>>
  /\ UNCHANGED <<auScopedGrant, auHasRun>>
  /\ FramesExceptAuth

PollRejected ==
  /\ component = "auth"
  /\ auPhase = "idle"
  /\ auPhase' = "poll_rejected"
  /\ auPending' = TRUE
  /\ auBound' = FALSE
  /\ auPollResult' = "rejected"
  /\ auCase' = "wrong_mode_poll_rejected"
  /\ UNCHANGED <<auExpired, auAccepted, auInterval, auScope, auGrantScopes,
       auNeedsReauth, auTokenOK, auLinkShared, auWaiters, auKept,
       auEnabled, auPolling, auReg, auRegPending, auRegInterval,
       auRegTerminal, auAppID, auRegion, auApproval>>
  /\ UNCHANGED <<auScopedGrant, auHasRun>>
  /\ FramesExceptAuth

OwnerTokenOK ==
  /\ component = "auth"
  /\ auPhase = "idle"
  /\ auPhase' = "owner_token_ok"
  /\ auScope' = "meeting"
  /\ auGrantScopes' = "meeting"
  /\ auNeedsReauth' = FALSE
  /\ auTokenOK' = TRUE
  /\ auCase' = "scope_present_returns_token"
  /\ UNCHANGED <<auPending, auExpired, auAccepted, auBound, auPollResult,
       auInterval, auLinkShared, auWaiters, auKept, auEnabled, auPolling,
       auReg, auRegPending, auRegInterval, auRegTerminal, auAppID,
       auRegion, auApproval>>
  /\ UNCHANGED <<auScopedGrant, auHasRun>>
  /\ FramesExceptAuth

OwnerTokenMissing ==
  /\ component = "auth"
  /\ auPhase = "idle"
  /\ auPhase' = "owner_token_missing"
  /\ auScope' = "calendar"
  /\ auGrantScopes' = "meeting"
  /\ auNeedsReauth' = FALSE
  /\ auTokenOK' = FALSE
  /\ auCase' = "scope_missing_asks_owner"
  /\ UNCHANGED <<auPending, auExpired, auAccepted, auBound, auPollResult,
       auInterval, auLinkShared, auWaiters, auKept, auEnabled, auPolling,
       auReg, auRegPending, auRegInterval, auRegTerminal, auAppID,
       auRegion, auApproval>>
  /\ UNCHANGED <<auScopedGrant, auHasRun>>
  /\ FramesExceptAuth

OwnerTokenReauth ==
  /\ component = "auth"
  /\ auPhase = "idle"
  /\ auPhase' = "owner_token_reauth"
  /\ auScope' = "meeting"
  /\ auGrantScopes' = "meeting"
  /\ auNeedsReauth' = TRUE
  /\ auTokenOK' = FALSE
  /\ auCase' = "needs_reauth_asks_owner"
  /\ UNCHANGED <<auPending, auExpired, auAccepted, auBound, auPollResult,
       auInterval, auLinkShared, auWaiters, auKept, auEnabled, auPolling,
       auReg, auRegPending, auRegInterval, auRegTerminal, auAppID,
       auRegion, auApproval>>
  /\ UNCHANGED <<auScopedGrant, auHasRun>>
  /\ FramesExceptAuth

AskJoined ==
  /\ component = "auth"
  /\ auPhase = "ask_started"
  /\ auPhase' = "ask_joined"
  /\ auPending' = TRUE
  /\ auLinkShared' = TRUE \* covered pending ask shares its page
  /\ auWaiters' = 2
  /\ auKept' = FALSE
  /\ auEnabled' = FALSE
  /\ auPolling' = TRUE
  /\ auCase' = "covered_pending_ask_joined"
  /\ UNCHANGED <<auExpired, auAccepted, auBound, auPollResult, auInterval,
       auScope, auGrantScopes, auNeedsReauth, auTokenOK, auReg,
       auRegPending, auRegInterval, auRegTerminal, auAppID, auRegion,
       auApproval, auScopedGrant, auHasRun>>
  /\ FramesExceptAuth

AskReplaced ==
  /\ component = "auth"
  /\ auPhase = "ask_joined"
  /\ auPhase' = "ask_replaced"
  /\ auPending' = TRUE
  /\ auLinkShared' = FALSE
  /\ auWaiters' = 3 \* covering ask moves older waiters
  /\ auKept' = FALSE
  /\ auEnabled' = FALSE
  /\ auPolling' = TRUE
  /\ auCase' = "covering_ask_replaces_older_moves_waiters"
  /\ UNCHANGED <<auExpired, auAccepted, auBound, auPollResult, auInterval,
       auScope, auGrantScopes, auNeedsReauth, auTokenOK, auReg,
       auRegPending, auRegInterval, auRegTerminal, auAppID, auRegion,
       auApproval, auScopedGrant, auHasRun>>
  /\ FramesExceptAuth

AskNotCovered ==
  /\ component = "auth"
  /\ auPhase = "ask_started"
  /\ auPhase' = "ask_not_covered"
  /\ auPending' = TRUE
  /\ auLinkShared' = FALSE \* incomplete scope set does not share page
  /\ auWaiters' = 1
  /\ auKept' = FALSE
  /\ auEnabled' = FALSE
  /\ auPolling' = TRUE
  /\ auCase' = "incomplete_scope_set_not_shared"
  /\ UNCHANGED <<auExpired, auAccepted, auBound, auPollResult, auInterval,
       auScope, auGrantScopes, auNeedsReauth, auTokenOK, auReg,
       auRegPending, auRegInterval, auRegTerminal, auAppID, auRegion,
       auApproval, auScopedGrant, auHasRun>>
  /\ FramesExceptAuth

AskWrongOwner ==
  /\ component = "auth"
  /\ auPhase \in {"ask_started", "ask_joined", "ask_replaced"}
  /\ auPhase' = "ask_wrong_owner"
  /\ auPending' = FALSE
  /\ auKept' = FALSE \* forwarded page grant not kept
  /\ auWaiters' = 0
  /\ auEnabled' = FALSE
  /\ auPolling' = FALSE
  /\ auLinkShared' = FALSE
  /\ auCase' = "other_owner_grant_not_kept"
  /\ UNCHANGED <<auExpired, auAccepted, auBound, auPollResult, auInterval,
       auScope, auGrantScopes, auNeedsReauth, auTokenOK, auReg,
       auRegPending, auRegInterval, auRegTerminal, auAppID, auRegion,
       auApproval, auScopedGrant, auHasRun>>
  /\ FramesExceptAuth

AskDone ==
  /\ component = "auth"
  /\ auPhase \in {"ask_started", "ask_joined", "ask_replaced"}
  /\ auPhase' = "ask_done"
  /\ auPending' = FALSE
  /\ auKept' = TRUE
  /\ auWaiters' = 0
  /\ auEnabled' = FALSE \* meeting grant not enabled for daily sync
  /\ auPolling' = FALSE
  /\ auLinkShared' = FALSE
  /\ auCase' = "owner_authorized_not_daily_synced"
  /\ UNCHANGED <<auExpired, auAccepted, auBound, auPollResult, auInterval,
       auScope, auGrantScopes, auNeedsReauth, auTokenOK, auReg,
       auRegPending, auRegInterval, auRegTerminal, auAppID, auRegion,
       auApproval, auScopedGrant, auHasRun>>
  /\ FramesExceptAuth

AskExpired ==
  /\ component = "auth"
  /\ auPhase \in {"ask_started", "ask_joined", "ask_replaced"}
  /\ auPhase' = "ask_expired"
  /\ auPending' = FALSE
  /\ auKept' = FALSE
  /\ auWaiters' = 0
  /\ auEnabled' = FALSE
  /\ auPolling' = FALSE
  /\ auLinkShared' = FALSE
  /\ auCase' = "owner_ask_expired_dropped"
  /\ UNCHANGED <<auExpired, auAccepted, auBound, auPollResult, auInterval,
       auScope, auGrantScopes, auNeedsReauth, auTokenOK, auReg,
       auRegPending, auRegInterval, auRegTerminal, auAppID, auRegion,
       auApproval, auScopedGrant, auHasRun>>
  /\ FramesExceptAuth

AskStopped ==
  /\ component = "auth"
  /\ auPhase = "ask_replaced"
  /\ auPhase' = "ask_stopped"
  /\ auPending' = TRUE
  /\ auPolling' = FALSE \* last waiter stops polling keeps pending
  /\ auWaiters' = 0
  /\ auKept' = FALSE
  /\ auEnabled' = FALSE
  /\ auLinkShared' = FALSE
  /\ auCase' = "last_waiter_stops_polling_keeps_pending"
  /\ UNCHANGED <<auExpired, auAccepted, auBound, auPollResult, auInterval,
       auScope, auGrantScopes, auNeedsReauth, auTokenOK, auReg,
       auRegPending, auRegInterval, auRegTerminal, auAppID, auRegion,
       auApproval, auScopedGrant, auHasRun>>
  /\ FramesExceptAuth

RegBegin ==
  /\ component = "auth"
  /\ auPhase = "idle"
  /\ auPhase' = "reg_begun"
  /\ auRegPending' = TRUE
  /\ auReg' = "pending"
  /\ auRegInterval' = 5
  /\ auRegTerminal' = FALSE
  /\ auAppID' = "none"
  /\ auRegion' = "feishu"
  /\ auCase' = "registration_begun"
  /\ UNCHANGED <<auPending, auExpired, auAccepted, auBound, auPollResult,
       auInterval, auScope, auGrantScopes, auNeedsReauth, auTokenOK,
       auLinkShared, auWaiters, auKept, auEnabled, auPolling, auApproval>>
  /\ UNCHANGED <<auScopedGrant, auHasRun>>
  /\ FramesExceptAuth

RegPending ==
  /\ component = "auth"
  /\ auPhase = "reg_begun"
  /\ auPhase' = "reg_pending"
  /\ auRegPending' = TRUE
  /\ auReg' = "pending"
  /\ auRegInterval' = 5
  /\ auCase' = "registration_pending"
  /\ UNCHANGED <<auPending, auExpired, auAccepted, auBound, auPollResult,
       auInterval, auScope, auGrantScopes, auNeedsReauth, auTokenOK,
       auLinkShared, auWaiters, auKept, auEnabled, auPolling,
       auRegTerminal, auAppID, auRegion, auApproval>>
  /\ UNCHANGED <<auScopedGrant, auHasRun>>
  /\ FramesExceptAuth

RegSlowDown ==
  /\ component = "auth"
  /\ auPhase = "reg_begun"
  /\ auPhase' = "reg_slowdown"
  /\ auRegPending' = TRUE
  /\ auReg' = "slowdown"
  /\ auRegInterval' = 10 \* registration slow_down grows interval
  /\ auCase' = "registration_slowdown_interval_grows"
  /\ UNCHANGED <<auPending, auExpired, auAccepted, auBound, auPollResult,
       auInterval, auScope, auGrantScopes, auNeedsReauth, auTokenOK,
       auLinkShared, auWaiters, auKept, auEnabled, auPolling,
       auRegTerminal, auAppID, auRegion, auApproval>>
  /\ UNCHANGED <<auScopedGrant, auHasRun>>
  /\ FramesExceptAuth

RegRegionSwitch ==
  /\ component = "auth"
  /\ auPhase = "reg_begun"
  /\ auPhase' = "reg_region"
  /\ auRegPending' = TRUE
  /\ auReg' = "region_switch"
  /\ auRegInterval' = 5
  /\ auRegion' = "lark" \* tenant on other cloud switches region
  /\ auCase' = "registration_region_switched_to_lark"
  /\ UNCHANGED <<auPending, auExpired, auAccepted, auBound, auPollResult,
       auInterval, auScope, auGrantScopes, auNeedsReauth, auTokenOK,
       auLinkShared, auWaiters, auKept, auEnabled, auPolling,
       auRegTerminal, auAppID, auApproval>>
  /\ UNCHANGED <<auScopedGrant, auHasRun>>
  /\ FramesExceptAuth

RegDone ==
  /\ component = "auth"
  /\ auPhase = "reg_begun"
  /\ auPhase' = "reg_done"
  /\ auRegPending' = FALSE
  /\ auReg' = "done"
  /\ auRegTerminal' = FALSE
  /\ auAppID' = "app1" \* confirmed registration keeps app
  /\ auApproval' = "ready"
  /\ auCase' = "registration_done_app_ready"
  /\ UNCHANGED <<auPending, auExpired, auAccepted, auBound, auPollResult,
       auInterval, auScope, auGrantScopes, auNeedsReauth, auTokenOK,
       auLinkShared, auWaiters, auKept, auEnabled, auPolling,
       auRegInterval, auRegion>>
  /\ UNCHANGED <<auScopedGrant, auHasRun>>
  /\ FramesExceptAuth

RegFailed ==
  /\ component = "auth"
  /\ auPhase = "reg_begun"
  /\ auPhase' = "reg_failed"
  /\ auRegPending' = TRUE
  /\ auReg' = "failed"
  /\ auRegTerminal' = TRUE
  /\ auAppID' = "none"
  /\ auCase' = "registration_failed_terminal_kept"
  /\ UNCHANGED <<auPending, auExpired, auAccepted, auBound, auPollResult,
       auInterval, auScope, auGrantScopes, auNeedsReauth, auTokenOK,
       auLinkShared, auWaiters, auKept, auEnabled, auPolling,
       auRegInterval, auRegion, auApproval>>
  /\ UNCHANGED <<auScopedGrant, auHasRun>>
  /\ FramesExceptAuth

RegExpired ==
  /\ component = "auth"
  /\ auPhase = "reg_begun"
  /\ auPhase' = "reg_expired"
  /\ auRegPending' = TRUE
  /\ auReg' = "expired"
  /\ auRegTerminal' = TRUE
  /\ auAppID' = "none"
  /\ auCase' = "registration_expired_terminal_kept"
  /\ UNCHANGED <<auPending, auExpired, auAccepted, auBound, auPollResult,
       auInterval, auScope, auGrantScopes, auNeedsReauth, auTokenOK,
       auLinkShared, auWaiters, auKept, auEnabled, auPolling,
       auRegInterval, auRegion, auApproval>>
  /\ UNCHANGED <<auScopedGrant, auHasRun>>
  /\ FramesExceptAuth

RegDenied ==
  /\ component = "auth"
  /\ auPhase = "reg_begun"
  /\ auPhase' = "reg_denied"
  /\ auRegPending' = TRUE
  /\ auReg' = "denied"
  /\ auRegTerminal' = TRUE
  /\ auAppID' = "none"
  /\ auCase' = "registration_denied_terminal_kept"
  /\ UNCHANGED <<auPending, auExpired, auAccepted, auBound, auPollResult,
       auInterval, auScope, auGrantScopes, auNeedsReauth, auTokenOK,
       auLinkShared, auWaiters, auKept, auEnabled, auPolling,
       auRegInterval, auRegion, auApproval>>
  /\ UNCHANGED <<auScopedGrant, auHasRun>>
  /\ FramesExceptAuth

RegFailedKept ==
  /\ component = "auth"
  /\ auPhase = "reg_failed"
  /\ auPhase' = "reg_failed_kept"
  /\ auRegPending' = TRUE \* terminal registration kept until owner restarts
  /\ auReg' = "failed"
  /\ auRegTerminal' = TRUE
  /\ auAppID' = "none"
  /\ auCase' = "terminal_failure_kept_until_restart"
  /\ UNCHANGED <<auPending, auExpired, auAccepted, auBound, auPollResult,
       auInterval, auScope, auGrantScopes, auNeedsReauth, auTokenOK,
       auLinkShared, auWaiters, auKept, auEnabled, auPolling,
       auRegInterval, auRegion, auApproval>>
  /\ UNCHANGED <<auScopedGrant, auHasRun>>
  /\ FramesExceptAuth

RegAlreadyDone ==
  /\ component = "auth"
  /\ auPhase = "idle"
  /\ auPhase' = "reg_already_done"
  /\ auRegPending' = FALSE
  /\ auReg' = "none"
  /\ auRegTerminal' = FALSE
  /\ auAppID' = "app1"
  /\ auCase' = "registration_already_present_done"
  /\ UNCHANGED <<auPending, auExpired, auAccepted, auBound, auPollResult,
       auInterval, auScope, auGrantScopes, auNeedsReauth, auTokenOK,
       auLinkShared, auWaiters, auKept, auEnabled, auPolling,
       auRegInterval, auRegion, auApproval>>
  /\ UNCHANGED <<auScopedGrant, auHasRun>>
  /\ FramesExceptAuth

ExtWriteSeq ==
  /\ component = "tenure"
  /\ tnPhase \in {"handed_over", "attended"}
  /\ tnTheirsSeq < 2
  /\ tnTheirsSeq' = tnTheirsSeq + 1 \* extension writes next outbox row
  /\ UNCHANGED <<tnPhase, tnCase, tnOwner, tnGen, tnHeld, tnExtRunning,
       tnAccounts, tnDigestOK, tnRemoved, tnMsgSeq, tnToldGen, tnToldSeq,
       tnBaseSeq, tnEmitted, tnRunState, tnRunGen, tnCommitted,
       tnHostHealth, tnRunHealth, tnHealthAfter, tnChatAt, tnFullAt,
       tnFollowOrder, tnFollowed, tnSeqVal, tnSeqCalled>>
  /\ FramesExceptTenure

ReauthorizeAfterDelete ==
  /\ component = "runtime"
  /\ rtPhase = "delete_failed"
  /\ ~rtPendingDelete
  /\ rtPhase' = "idle"
  /\ rtRevoked' = FALSE
  /\ rtGen' = 0
  /\ rtRunGen' = 0
  /\ rtCursors' = "present"
  /\ rtCase' = "reauthorized_after_delete_fail"
  /\ UNCHANGED <<rtMode, rtActiveRuns, rtHeld, rtPendingDelete,
       rtRefreshActive, rtCommitRefused, rtHealth, rtBinding, rtDropped,
       rtCommitMu>>
  /\ FramesExceptRuntime

ReauthorizeDropped ==
  /\ component = "runtime"
  /\ rtPhase = "dropped"
  /\ rtDropped
  /\ rtRevoked
  /\ ~rtPendingDelete
  /\ rtActiveRuns = 0
  /\ rtRefreshActive = 0
  /\ rtCommitMu = "free"
  /\ rtPhase' = "idle"
  /\ rtDropped' = FALSE
  /\ rtRevoked' = FALSE
  /\ rtGen' = 0
  /\ rtRunGen' = 0
  /\ rtMode' = "none"
  /\ rtCursors' = "present"
  /\ rtBinding' = "present"
  /\ rtCase' = "reauthorized_after_drop"
  /\ UNCHANGED <<rtActiveRuns, rtHeld, rtPendingDelete, rtRefreshActive,
       rtCommitRefused, rtHealth, rtCommitMu>>
  /\ FramesExceptRuntime

DeleteWhileRunning ==
  /\ component = "runtime"
  /\ rtPhase = "running"
  /\ rtActiveRuns = 1
  /\ rtPhase' = "deleting_running"
  /\ rtRevoked' = TRUE
  /\ rtGen' = rtGen + 1
  /\ rtPendingDelete' = TRUE
  /\ rtBinding' = "removed"
  /\ rtCase' = "delete_while_running"
  /\ UNCHANGED <<rtMode, rtActiveRuns, rtHeld, rtRunGen, rtRefreshActive,
       rtCursors, rtCommitRefused, rtHealth, rtDropped, rtCommitMu>>
  /\ FramesExceptRuntime

RunCommitLocksMu ==
  /\ component = "runtime"
  /\ rtPhase = "deleting_running"
  /\ rtCommitMu = "free"
  /\ rtPhase' = "deleting_run_commit"
  /\ rtCommitMu' = "run"
  /\ rtCase' = "run_holds_commit_mu"
  /\ UNCHANGED <<rtMode, rtActiveRuns, rtHeld, rtRevoked, rtGen, rtRunGen,
       rtPendingDelete, rtRefreshActive, rtCursors, rtCommitRefused,
       rtHealth, rtBinding, rtDropped>>
  /\ FramesExceptRuntime

CommitRevokedWhileDeleting ==
  /\ component = "runtime"
  /\ rtPhase = "deleting_run_commit"
  /\ rtCommitMu = "run"
  /\ rtRevoked
  /\ rtGen /= rtRunGen
  /\ rtPhase' = "deleting_run_refused"
  /\ rtCommitMu' = "free"
  /\ rtActiveRuns' = 0
  /\ rtCommitRefused' = TRUE \* revoked run commit refused while deleting
  /\ rtCursors' = "present" \* revoked commit leaves cursors untouched during delete
  /\ rtCase' = "revoked_commit_refused_while_deleting"
  /\ UNCHANGED <<rtMode, rtHeld, rtRevoked, rtGen, rtRunGen,
       rtPendingDelete, rtRefreshActive, rtHealth, rtBinding, rtDropped>>
  /\ FramesExceptRuntime

ForgetAfterRunRefused ==
  /\ component = "runtime"
  /\ rtPhase = "deleting_run_refused"
  /\ rtPendingDelete
  /\ rtPhase' = "deleted"
  /\ rtCursors' = "deleted"
  /\ rtPendingDelete' = FALSE
  /\ rtCase' = "forget_deleted_cursors_after_refusal"
  /\ UNCHANGED <<rtMode, rtActiveRuns, rtHeld, rtRevoked, rtGen, rtRunGen,
       rtRefreshActive, rtCommitRefused, rtHealth, rtBinding, rtDropped,
       rtCommitMu>>
  /\ FramesExceptRuntime

ForgetLocksMu ==
  /\ component = "runtime"
  /\ rtPhase = "deleting_running"
  /\ rtCommitMu = "free"
  /\ rtPhase' = "deleting_forget"
  /\ rtCommitMu' = "forget"
  /\ rtCase' = "forget_holds_commit_mu"
  /\ UNCHANGED <<rtMode, rtActiveRuns, rtHeld, rtRevoked, rtGen, rtRunGen,
       rtPendingDelete, rtRefreshActive, rtCursors, rtCommitRefused,
       rtHealth, rtBinding, rtDropped>>
  /\ FramesExceptRuntime

ForgetDeletesWhileRunning ==
  /\ component = "runtime"
  /\ rtPhase = "deleting_forget"
  /\ rtCommitMu = "forget"
  /\ rtPendingDelete
  /\ rtPhase' = "deleted_running"
  /\ rtCommitMu' = "free"
  /\ rtCursors' = "deleted"
  /\ rtPendingDelete' = FALSE
  /\ rtCase' = "forget_deleted_cursors_while_running"
  /\ UNCHANGED <<rtMode, rtActiveRuns, rtHeld, rtRevoked, rtGen, rtRunGen,
       rtRefreshActive, rtCommitRefused, rtHealth, rtBinding, rtDropped>>
  /\ FramesExceptRuntime

TryDropActiveRun ==
  /\ component = "runtime"
  /\ rtPhase = "deleted_running"
  /\ rtActiveRuns > 0
  /\ rtPhase' = "deleted_running_blocked"
  /\ rtDropped' = FALSE \* active run pins runtime
  /\ rtCase' = "drop_blocked_active_run"
  /\ UNCHANGED <<rtMode, rtActiveRuns, rtHeld, rtRevoked, rtGen, rtRunGen,
       rtPendingDelete, rtRefreshActive, rtCursors, rtCommitRefused,
       rtHealth, rtBinding, rtCommitMu>>
  /\ FramesExceptRuntime

RunCommitAfterForget ==
  /\ component = "runtime"
  /\ rtPhase \in {"deleted_running", "deleted_running_blocked"}
  /\ rtRevoked
  /\ rtGen /= rtRunGen
  /\ rtPhase' = "refused"
  /\ rtCommitMu' = "free"
  /\ rtActiveRuns' = 0
  /\ rtCommitRefused' = TRUE
  /\ rtCursors' = "deleted" \* revoked run never rewrites deleted cursors
  /\ rtCase' = "revoked_commit_refused_after_delete"
  /\ UNCHANGED <<rtMode, rtHeld, rtRevoked, rtGen, rtRunGen,
       rtPendingDelete, rtRefreshActive, rtHealth, rtBinding, rtDropped>>
  /\ FramesExceptRuntime

PruneError ==
  /\ component = "sched"
  /\ scPhase = "tick_ready"
  /\ scPhase' = "prune_error"
  /\ scPruned' = FALSE \* prune error leaves prune flag clear
  /\ scCase' = "outbox_prune_failed"
  /\ UNCHANGED <<scRuns, scMode, scKick, scClean, scCursor, scNext, scMore,
       scPages, scStatus, scEnabled, scReauth, scHealth, scFullState,
       scIncState, scIncremental, scDisabled, scFailed, scActiveFailure,
       scStageState, scPartial, scCompleted, scIncActiveFailure,
       scIncFailed, scApproval, scVerified, scScopesOK, scHasAuthorized>>
  /\ FramesExceptSched

PendingScopedStarted ==
  /\ component = "auth"
  /\ auPhase = "idle"
  /\ auPhase' = "pending_scoped"
  /\ auPending' = TRUE
  /\ auScopedGrant' = TRUE \* scoped grant pending started
  /\ auHasRun' = FALSE
  /\ auCase' = "scoped_pending_started"
  /\ UNCHANGED <<auExpired, auAccepted, auBound, auPollResult, auInterval,
       auScope, auGrantScopes, auNeedsReauth, auTokenOK, auLinkShared,
       auWaiters, auKept, auEnabled, auPolling, auReg, auRegPending,
       auRegInterval, auRegTerminal, auAppID, auRegion, auApproval>>
  /\ FramesExceptAuth

AskStarted ==
  /\ component = "auth"
  /\ auPhase = "idle"
  /\ auPhase' = "ask_started"
  /\ auPending' = TRUE
  /\ auLinkShared' = FALSE
  /\ auWaiters' = 1
  /\ auKept' = FALSE
  /\ auEnabled' = FALSE
  /\ auPolling' = TRUE
  /\ auCase' = "owner_ask_started"
  /\ UNCHANGED <<auExpired, auAccepted, auBound, auPollResult, auInterval,
       auScope, auGrantScopes, auNeedsReauth, auTokenOK, auReg,
       auRegPending, auRegInterval, auRegTerminal, auAppID, auRegion,
       auApproval, auScopedGrant, auHasRun>>
  /\ FramesExceptAuth

AdoptNewEnabled ==
  /\ component = "auth"
  /\ auPhase = "idle"
  /\ auPhase' = "adopt_new_enabled"
  /\ auPending' = FALSE
  /\ auBound' = TRUE
  /\ auEnabled' = TRUE \* new adopt enables binding
  /\ auScopedGrant' = FALSE
  /\ auHasRun' = FALSE
  /\ auCase' = "adopted_new_enabled"
  /\ UNCHANGED <<auExpired, auAccepted, auPollResult, auInterval, auScope,
       auGrantScopes, auNeedsReauth, auTokenOK, auLinkShared, auWaiters,
       auKept, auPolling, auReg, auRegPending, auRegInterval,
       auRegTerminal, auAppID, auRegion, auApproval>>
  /\ FramesExceptAuth

AdoptNeverRunEnabled ==
  /\ component = "auth"
  /\ auPhase = "idle"
  /\ auPhase' = "adopt_never_run_enabled"
  /\ auPending' = FALSE
  /\ auBound' = TRUE
  /\ auEnabled' = TRUE \* disabled never-run binding reenabled
  /\ auScopedGrant' = FALSE
  /\ auHasRun' = FALSE
  /\ auCase' = "disabled_never_run_reenabled"
  /\ UNCHANGED <<auExpired, auAccepted, auPollResult, auInterval, auScope,
       auGrantScopes, auNeedsReauth, auTokenOK, auLinkShared, auWaiters,
       auKept, auPolling, auReg, auRegPending, auRegInterval,
       auRegTerminal, auAppID, auRegion, auApproval>>
  /\ FramesExceptAuth

AdoptAlreadyRunDisabled ==
  /\ component = "auth"
  /\ auPhase = "idle"
  /\ auPhase' = "adopt_already_run_disabled"
  /\ auPending' = FALSE
  /\ auBound' = TRUE
  /\ auEnabled' = FALSE \* disabled binding that already ran stays disabled
  /\ auScopedGrant' = FALSE
  /\ auHasRun' = TRUE
  /\ auCase' = "disabled_already_run_not_reenabled"
  /\ UNCHANGED <<auExpired, auAccepted, auPollResult, auInterval, auScope,
       auGrantScopes, auNeedsReauth, auTokenOK, auLinkShared, auWaiters,
       auKept, auPolling, auReg, auRegPending, auRegInterval,
       auRegTerminal, auAppID, auRegion, auApproval>>
  /\ FramesExceptAuth

Idle == UNCHANGED vars

Next ==
  \/ Idle
  \/ ExtStoreRow
  \/ \E c \in {"member", "other_app", "unmigrated", "size"} : HandOverRefuse(c)
  \/ HandOverRefuseRunning
  \/ HandOverBegin
  \/ RunBegin
  \/ RunCommitOK
  \/ FenceTenure
  \/ RunCommitLate
  \/ \E c \in {"match", "mismatch"} : HandOverVerify(c)
  \/ HandOverCopyFail
  \/ HandOverLostTenure
  \/ HandOverCommit
  \/ HandOverResume
  \/ TellStep
  \/ FollowReauth
  \/ FollowFullFirst
  \/ FollowChatFirst
  \/ FollowSkip
  \/ \E c \in {"same", "removed"} : AttendAccounts(c)
  \/ TakeBackBegin
  \/ \E c \in {"match", "mismatch"} : TakeBackVerify(c)
  \/ TakeBackFail
  \/ TakeBackCommit
  \/ AttendEmpty
  \/ HoldRuns
  \/ ReleaseHeld
  \/ ClaimFull
  \/ ClaimIM
  \/ ClaimConflict
  \/ ClaimWhileHeld
  \/ CommitOK
  \/ Revoke
  \/ CommitRevoked
  \/ AbortRevoked
  \/ RenewGrant
  \/ FinishStale
  \/ FinishOK
  \/ RemoveDuringRun
  \/ FinishRunGone
  \/ ReauthorizeDuringGone
  \/ GoneDeleteCursors
  \/ GoneSkipDelete
  \/ DeleteBinding
  \/ DeleteCursors
  \/ DeleteCursorsFail
  \/ TryDropPending
  \/ RefreshPinBegin
  \/ RevokeDuringRefresh
  \/ DeleteCursorsUnderRefresh
  \/ TryDropRefresh
  \/ ReleaseRefresh
  \/ TryDropAllowed
  \/ RefreshBegin
  \/ RefreshSecondCaller
  \/ RefreshSaved
  \/ SecondReadsNew
  \/ SaveFailsTransient
  \/ FlushUnsavedOK
  \/ FlushUnsavedTransientFail
  \/ FlushUnsavedDiscard
  \/ FlushContinue
  \/ ZeroFresh
  \/ ZeroRefreshed
  \/ InvalidGrant
  \/ ReauthCallRefused
  \/ GrantRefreshFail
  \/ GrantEarlySkip
  \/ GrantRetryAfter
  \/ RemindDay14
  \/ RemindDedup
  \/ RemindDay7
  \/ RemindDay1
  \/ RemindRekey
  \/ RemindExpired
  \/ TickMember
  \/ TickExtension
  \/ TickStart
  \/ PruneOutbox
  \/ PruneNotDue
  \/ DueFull
  \/ DueIM
  \/ DueBoth
  \/ DueIMSkip
  \/ RunCleanKick
  \/ RunFailedNoKick
  \/ RunCleanNoKick
  \/ ChangesFirst
  \/ ChangesSecond
  \/ ChangesEmpty
  \/ StatusNoBindings
  \/ StatusAllReauth
  \/ StatusSomeOK
  \/ HealthDisabled
  \/ HealthReauth
  \/ HealthIMOffDisabled
  \/ HealthIMOn
  \/ HealthReconnectKept
  \/ StartFailing
  \/ PartialStillFails
  \/ PartialRecovers
  \/ FullClean
  \/ StageOK
  \/ PartialNoop
  \/ StepsOverflow
  \/ LegacyUnknown
  \/ LegacyUnknownPartial
  \/ DegradedCleared
  \/ DegradedKept
  \/ AwaitingKept
  \/ DegradedNoAuth
  \/ PendingKeptFresh
  \/ PendingPrunedExpired
  \/ DeviceExpired
  \/ CallbackRejected
  \/ CallbackExpired
  \/ CallbackWrongOwner
  \/ CallbackOK
  \/ PollPending
  \/ PollSlowDown
  \/ PollDone
  \/ PollDenied
  \/ PollNetwork
  \/ PollRejected
  \/ OwnerTokenOK
  \/ OwnerTokenMissing
  \/ OwnerTokenReauth
  \/ AskJoined
  \/ AskReplaced
  \/ AskNotCovered
  \/ AskWrongOwner
  \/ AskDone
  \/ AskExpired
  \/ AskStopped
  \/ RegBegin
  \/ RegPending
  \/ RegSlowDown
  \/ RegRegionSwitch
  \/ RegDone
  \/ RegFailed
  \/ RegExpired
  \/ RegDenied
  \/ RegFailedKept
  \/ RegAlreadyDone
  \/ ExtWriteSeq
  \/ ReauthorizeAfterDelete
  \/ ReauthorizeDropped
  \/ DeleteWhileRunning
  \/ RunCommitLocksMu
  \/ CommitRevokedWhileDeleting
  \/ ForgetAfterRunRefused
  \/ ForgetLocksMu
  \/ ForgetDeletesWhileRunning
  \/ TryDropActiveRun
  \/ RunCommitAfterForget
  \/ PruneError
  \/ PendingScopedStarted
  \/ AskStarted
  \/ AdoptNewEnabled
  \/ AdoptNeverRunEnabled
  \/ AdoptAlreadyRunDisabled

NormalNext ==
  \/ Idle
  \/ ExtStoreRow
  \/ HandOverBegin
  \/ \E c \in {"match"} : HandOverVerify(c)
  \/ HandOverCommit
  \/ HandOverResume
  \/ ExtWriteSeq
  \/ TellStep
  \/ FollowFullFirst
  \/ \E c \in {"same"} : AttendAccounts(c)
  \/ TakeBackBegin
  \/ \E c \in {"match"} : TakeBackVerify(c)
  \/ TakeBackCommit
  \/ RunBegin
  \/ RunCommitOK
  \/ ClaimFull
  \/ CommitOK
  \/ RefreshBegin
  \/ RefreshSecondCaller
  \/ RefreshSaved
  \/ SecondReadsNew
  \/ ZeroFresh
  \/ ZeroRefreshed
  \/ GrantRefreshFail
  \/ GrantRetryAfter
  \/ RemindDay14
  \/ RemindDedup
  \/ RemindDay7
  \/ RemindDay1
  \/ RemindRekey
  \/ TickStart
  \/ PruneOutbox
  \/ DueFull
  \/ DueBoth
  \/ RunCleanKick
  \/ ChangesFirst
  \/ ChangesSecond
  \/ StatusSomeOK
  \/ HealthIMOn
  \/ HealthReauth
  \/ StageOK
  \/ PartialNoop
  \/ DegradedCleared
  \/ AwaitingKept
  \/ HealthReconnectKept
  \/ PendingKeptFresh
  \/ PendingScopedStarted
  \/ CallbackOK
  \/ PollPending
  \/ PollDone
  \/ PollNetwork
  \/ OwnerTokenOK
  \/ AskStarted
  \/ AskJoined
  \/ AskReplaced
  \/ AskNotCovered
  \/ AskDone
  \/ AskExpired
  \/ AskStopped
  \/ RegBegin
  \/ RegPending
  \/ RegDone
  \/ RegAlreadyDone
  \/ AskWrongOwner
  \/ CallbackRejected
  \/ CallbackExpired
  \/ CallbackWrongOwner
  \/ PollDenied
  \/ PollRejected
  \/ PollSlowDown
  \/ OwnerTokenMissing
  \/ OwnerTokenReauth
  \/ AdoptNewEnabled
  \/ AdoptNeverRunEnabled
  \/ AdoptAlreadyRunDisabled

TypeOK ==
  /\ component \in Components
  /\ tnPhase \in {"attended", "attended_empty", "copying", "fenced", "handed_over", "handover_saved", "idle", "late_refused", "refused", "takeback_resting", "takeback_stopped", "taken_back"}
  /\ tnCase \in {"attend_empty_no_restart", "attend_removed", "attend_same", "begin", "digest_changed", "external_fence", "late_refused", "match", "member", "none", "not_owner", "other_app", "resumed", "run_begin", "run_committed", "running", "same", "size", "takeback_committed", "takeback_digest_mismatch", "takeback_stopped", "tb_verify_match", "tb_verify_mismatch", "tenure_saved", "unmigrated", "verify_match", "verify_mismatch"}
  /\ tnOwner \in {"builtin", "extension"}
  /\ tnGen \in 0..2
  /\ tnHeld \in BOOLEAN
  /\ tnExtRunning \in BOOLEAN
  /\ tnAccounts \in 0..1
  /\ tnDigestOK \in BOOLEAN
  /\ tnRemoved \in BOOLEAN
  /\ tnMsgSeq \in 0..3
  /\ tnToldGen \in 0..2
  /\ tnToldSeq \in 0..3
  /\ tnBaseSeq \in 0..3
  /\ tnEmitted \in 0..3
  /\ tnRunState \in {"active", "committed", "fenced", "late_refused", "none"}
  /\ tnRunGen \in 0..2
  /\ tnCommitted \in BOOLEAN
  /\ tnHostHealth \in {"needs_reauth", "ok"}
  /\ tnRunHealth \in {"needs_reauth", "ok"}
  /\ tnHealthAfter \in {"needs_reauth", "ok"}
  /\ tnChatAt \in 0..2
  /\ tnFullAt \in 0..2
  /\ tnFollowOrder \in {"chat_first", "full_first", "none"}
  /\ tnFollowed \in BOOLEAN
  /\ tnSeqVal \in 1..2
  /\ tnSeqCalled \in BOOLEAN
  /\ tnTheirsSeq \in 0..2
  /\ rtPhase \in {"committed", "delete_failed", "deleted", "deleted_running", "deleted_running_blocked", "deleting", "deleting_blocked", "deleting_forget", "deleting_run_commit", "deleting_run_refused", "deleting_running", "dropped", "finished_ok", "finished_stale", "gone_check", "gone_deleted", "gone_reauth", "held_blocked", "idle", "mode_conflict", "refresh_blocked", "refresh_deleted", "refresh_pinned", "refreshing", "refused", "renewed", "revoked", "running"}
  /\ rtCase \in {"claim_err_held", "claim_full", "claim_im", "commit_ok", "conflict_err_running", "cursors_deleted", "cursors_deleted_ok", "cursors_deleted_refresh_active", "cursors_kept_for_reauth", "delete_error_cleared", "delete_started", "delete_while_running", "drop_blocked_active_run", "drop_blocked_pending", "drop_blocked_refresh", "finish_applied", "forget_deleted_cursors_after_refusal", "forget_deleted_cursors_while_running", "forget_holds_commit_mu", "gone_removed", "grant_renewed", "held", "none", "reauthorized_after_delete_fail", "reauthorized_after_drop", "reauthorized_before_cleanup", "refresh_active", "refresh_released", "released", "removed_mid_run", "revoked_commit_refused", "revoked_commit_refused_after_delete", "revoked_commit_refused_while_deleting", "revoked_mid_run", "revoked_run_aborted", "revoked_while_refreshing", "run_holds_commit_mu", "runtime_dropped", "stale_authorized_at_skipped"}
  /\ rtMode \in {"full", "im", "none"}
  /\ rtActiveRuns \in 0..2
  /\ rtHeld \in BOOLEAN
  /\ rtRevoked \in BOOLEAN
  /\ rtGen \in 0..1
  /\ rtRunGen \in 0..1
  /\ rtPendingDelete \in BOOLEAN
  /\ rtRefreshActive \in 0..1
  /\ rtCursors \in {"deleted", "present", "reauthorized", "stale_written"}
  /\ rtCommitRefused \in BOOLEAN
  /\ rtHealth \in {"ok", "scope_missing"}
  /\ rtBinding \in {"present", "reauthorized", "removed"}
  /\ rtDropped \in BOOLEAN
  /\ rtCommitMu \in {"forget", "free", "run"}
  /\ tkPhase \in {"flush_discarded", "flush_done", "flush_failed", "flush_saved", "grant_fail", "grant_retried", "grant_skipped", "idle", "needs_reauth", "reauth_fail_closed", "refreshing", "remind_day1", "remind_day14", "remind_day7", "remind_dedup", "remind_expired", "remind_rekeyed", "rotated_saved", "singleflight_done", "singleflight_queued", "unsaved_transient", "zero_fresh", "zero_refreshed"}
  /\ tkCase \in {"authorization_end_moved_reset", "authorization_ended_reauth", "binding_gone_discarded", "flush_first_ok", "flush_retry_failed", "grant_refresh_failed_backoff", "grant_retry_after_backoff", "grant_retry_not_due_skipped", "invalid_grant_refused", "needs_reauth_no_refresh", "none", "read_after_flush", "refresh_started", "remind_1", "remind_14", "remind_7", "same_day_dedup", "saved_rotated", "second_caller_queued", "second_reads_saved_no_refresh", "transient_save_failed_kept", "zero_expiry_not_refused", "zero_expiry_refused_refresh"}
  /\ tkRefreshActive \in 0..2
  /\ tkRefreshAttempts \in 0..2
  /\ tkWaiters \in 0..1
  /\ tkToken \in {"new", "old"}
  /\ tkPersisted \in BOOLEAN
  /\ tkUnsaved \in BOOLEAN
  /\ tkHealth \in {"needs_reauth", "ok"}
  /\ tkGrantAttempts \in 0..2
  /\ tkGrantRetry \in BOOLEAN
  /\ tkRemindDays \in {"14", "14_7", "14_7_1", "none"}
  /\ tkRemindedFor \in {"new_end", "none"}
  /\ tkPushes \in 0..3
  /\ scPhase \in {"awaiting_kept", "degraded_cleared", "degraded_kept", "degraded_noauth", "due_both", "due_full", "due_im", "extension_attend", "full_clean", "health_disabled", "health_im_disabled", "health_im_on", "health_reauth", "health_reconnect_kept", "idle", "im_skipped", "legacy_unknown", "legacy_unknown_partial", "member_skip", "outbox_done", "outbox_empty", "outbox_page1", "partial_failing", "partial_noop", "partial_recovered", "prune_error", "prune_skipped", "pruned", "run_clean_kicked", "run_clean_nokick", "run_failed_nokick", "run_failing", "stage_ok", "status_not_configured", "status_not_signed_in", "status_ok", "steps_overflow", "tick_ready"}
  /\ scCase \in {"awaiting_untouched_by_verified", "builtin_ready", "clean_run_kicks_kb", "clean_run_no_rows", "degraded_cleared_when_verified", "degraded_kept_missing_scope", "degraded_kept_without_authorized_binding", "disabled_binding_disabled", "empty_outbox_keeps_cursor", "extension_keeps_grants_attends", "failed_run_no_kick", "first_outbox_page", "full_and_im_failed", "full_before_im_priority", "full_clean_clears_both_stages", "full_due", "im_disabled_or_not_full_tier", "im_due", "im_enabled_stage_active", "im_off_incremental_disabled", "last_outbox_page", "legacy_unknown_failed_step", "legacy_unknown_kept_after_partial", "member_no_runs", "none", "outbox_prune_failed", "outbox_pruned", "partial_completes_last_failed_step", "partial_leaves_step2_failed", "partial_without_failure_changes_nothing", "prune_interval_not_due", "reauth_both_stages_reconnect", "reconnect_not_disabled", "stage_healthy", "status_all_reauth", "status_no_bindings", "status_some_ok", "too_many_failed_steps_collapse_unknown"}
  /\ scRuns \in 0..1
  /\ scMode \in {"full", "im", "none"}
  /\ scPruned \in BOOLEAN
  /\ scKick \in BOOLEAN
  /\ scClean \in BOOLEAN
  /\ scCursor \in 0..2
  /\ scNext \in 0..2
  /\ scMore \in BOOLEAN
  /\ scPages \in 0..2
  /\ scStatus \in {"none", "not_configured", "not_signed_in", "ok"}
  /\ scEnabled \in 0..2
  /\ scReauth \in 0..2
  /\ scHealth \in {"needs_reauth", "none", "ok"}
  /\ scFullState \in {"disabled", "none", "ok", "reconnect"}
  /\ scIncState \in {"disabled", "none", "ok", "reconnect"}
  /\ scIncremental \in BOOLEAN
  /\ scDisabled \in BOOLEAN
  /\ scFailed \in {"none", "step1_step2", "step2", "unknown"}
  /\ scActiveFailure \in BOOLEAN
  /\ scStageState \in {"failing", "none", "ok"}
  /\ scPartial \in BOOLEAN
  /\ scCompleted \in {"both", "none", "step1", "step2"}
  /\ scIncActiveFailure \in BOOLEAN
  /\ scIncFailed \in {"none", "step1"}
  /\ scApproval \in {"awaiting", "degraded", "none", "ready"}
  /\ scVerified \in BOOLEAN
  /\ scScopesOK \in BOOLEAN
  /\ scHasAuthorized \in BOOLEAN
  /\ auPhase \in {"adopt_already_run_disabled", "adopt_never_run_enabled", "adopt_new_enabled", "ask_done", "ask_expired", "ask_joined", "ask_not_covered", "ask_replaced", "ask_started", "ask_stopped", "ask_wrong_owner", "callback_expired", "callback_ok", "callback_rejected", "callback_wrong_owner", "device_expired", "idle", "owner_token_missing", "owner_token_ok", "owner_token_reauth", "pending_kept", "pending_pruned", "pending_scoped", "poll_denied", "poll_done", "poll_network", "poll_pending", "poll_rejected", "poll_slowdown", "reg_already_done", "reg_begun", "reg_denied", "reg_done", "reg_expired", "reg_failed", "reg_failed_kept", "reg_pending", "reg_region", "reg_slowdown"}
  /\ auCase \in {"adopted_browser_callback", "adopted_new_enabled", "covered_pending_ask_joined", "covering_ask_replaces_older_moves_waiters", "device_authorization_expired_dropped", "device_denied_dropped", "device_done_adopted", "device_pending_wait", "device_slowdown_interval_grows", "disabled_already_run_not_reenabled", "disabled_never_run_reenabled", "expired_pending_pruned", "fresh_pending_kept", "incomplete_scope_set_not_shared", "last_waiter_stops_polling_keeps_pending", "needs_reauth_asks_owner", "network_error_retry_pending", "none", "other_owner_grant_not_kept", "owner_ask_expired_dropped", "owner_ask_started", "owner_authorized_not_daily_synced", "pending_auth_expired_rejected", "registration_already_present_done", "registration_begun", "registration_denied_terminal_kept", "registration_done_app_ready", "registration_expired_terminal_kept", "registration_failed_terminal_kept", "registration_pending", "registration_region_switched_to_lark", "registration_slowdown_interval_grows", "scope_missing_asks_owner", "scope_present_returns_token", "scoped_grant_wrong_owner_dropped", "scoped_pending_started", "state_mismatch_rejected", "terminal_failure_kept_until_restart", "wrong_mode_poll_rejected"}
  /\ auPending \in BOOLEAN
  /\ auExpired \in BOOLEAN
  /\ auAccepted \in BOOLEAN
  /\ auBound \in BOOLEAN
  /\ auPollResult \in {"denied", "done", "expired", "none", "pending", "rejected", "retry", "slowdown"}
  /\ auInterval \in {0, 5, 10}
  /\ auScope \in {"calendar", "meeting", "none"}
  /\ auGrantScopes \in {"meeting", "none"}
  /\ auNeedsReauth \in BOOLEAN
  /\ auTokenOK \in BOOLEAN
  /\ auLinkShared \in BOOLEAN
  /\ auWaiters \in 0..3
  /\ auKept \in BOOLEAN
  /\ auEnabled \in BOOLEAN
  /\ auPolling \in BOOLEAN
  /\ auReg \in {"denied", "done", "expired", "failed", "none", "pending", "region_switch", "slowdown"}
  /\ auRegPending \in BOOLEAN
  /\ auRegInterval \in {0, 5, 10}
  /\ auRegTerminal \in BOOLEAN
  /\ auAppID \in {"app1", "none"}
  /\ auRegion \in {"feishu", "lark", "none"}
  /\ auApproval \in {"none", "ready"}
  /\ auScopedGrant \in BOOLEAN
  /\ auHasRun \in BOOLEAN
TenureSafe ==
  (component /= "tenure") \/
  /\ ((tnPhase = "idle") => (tnOwner = "builtin" /\ ~tnHeld /\ ~tnExtRunning /\ tnAccounts = 0 /\ tnDigestOK /\ ~tnRemoved))
  /\ ((tnPhase = "refused" /\ tnCase /= "not_owner") => (tnOwner = "builtin" /\ ~tnHeld /\ tnAccounts = 0 /\ ((tnCase = "digest_changed") => tnExtRunning) /\ ((tnCase /= "digest_changed") => ~tnExtRunning) /\ ((tnCase = "running") => tnRunState = "active") /\ ((tnCase /= "running") => tnRunState = "none")))
  /\ ((tnPhase = "refused" /\ tnCase = "not_owner") => (tnOwner = "extension" /\ tnGen = 1 /\ tnDigestOK /\ tnExtRunning /\ ~tnHeld /\ tnAccounts = 0 /\ tnRunState = "none"))
  /\ ((tnPhase = "copying") => (tnOwner = "builtin" /\ tnHeld /\ ~tnExtRunning /\ tnAccounts = 0 /\ tnRunState /= "active" /\ tnRunState /= "fenced"))
  /\ ((tnPhase = "handover_saved") => (tnOwner = "extension" /\ tnGen = 1 /\ ~tnHeld /\ ~tnExtRunning /\ tnAccounts = 0 /\ tnDigestOK /\ tnRunState /= "active" /\ tnRunState /= "fenced"))
  /\ ((tnPhase \in {"handed_over", "attended"}) => (tnOwner = "extension" /\ tnGen = 1 /\ ~tnHeld /\ tnExtRunning /\ tnAccounts = 1 /\ tnDigestOK /\ tnRunState /= "active" /\ tnRunState /= "fenced" /\ tnToldGen = tnGen /\ tnToldSeq = tnBaseSeq + tnEmitted /\ tnToldSeq <= tnMsgSeq /\ tnBaseSeq <= tnMsgSeq /\ tnEmitted <= tnMsgSeq - tnBaseSeq))
  /\ ((tnPhase \in {"handed_over", "attended"}) => ((tnFollowed => (tnChatAt > 0 /\ tnFullAt > 0 /\ (tnChatAt < tnFullAt => tnFollowOrder = "chat_first") /\ (tnFullAt < tnChatAt => tnFollowOrder = "full_first") /\ (tnHostHealth = "needs_reauth" => tnHealthAfter = "needs_reauth") /\ (tnHostHealth = "ok" => tnHealthAfter = "ok"))) /\ (~tnFollowed => tnHealthAfter = tnHostHealth)))
  /\ ((tnPhase = "attended") => ((tnCase = "attend_same" \/ tnCase = "attend_removed") /\ ((tnCase = "attend_removed") => tnRemoved) /\ ((tnCase = "attend_same") => ~tnRemoved)))
  /\ ((tnPhase = "takeback_stopped") => (tnOwner = "extension" /\ ~tnExtRunning /\ tnAccounts = 0 /\ tnToldGen = tnGen /\ tnToldSeq = tnBaseSeq + tnEmitted /\ tnToldSeq = tnMsgSeq))
  /\ ((tnPhase = "takeback_resting") => (tnOwner = "extension" /\ ~tnExtRunning /\ tnAccounts = 0 /\ tnCase = "takeback_digest_mismatch"))
  /\ ((tnPhase = "taken_back") => (tnOwner = "builtin" /\ tnGen = 2 /\ tnExtRunning /\ tnAccounts = 0 /\ ((IF tnSeqCalled THEN tnSeqVal ELSE 0) = tnTheirsSeq) /\ tnSeqVal >= tnTheirsSeq))
  /\ ((tnPhase = "attended_empty") => (tnOwner = "extension" /\ ~tnExtRunning /\ tnAccounts = 0 /\ tnCase = "attend_empty_no_restart"))
  /\ ((tnPhase = "fenced") => (tnOwner = "extension" /\ tnRunState = "fenced" /\ ~tnCommitted /\ tnExtRunning /\ tnGen = 1))
  /\ ((tnPhase = "late_refused") => (tnOwner = "extension" /\ tnRunState = "late_refused" /\ ~tnCommitted /\ tnCase = "late_refused"))
  /\ ((tnRunState = "active") => ((tnPhase = "idle" \/ (tnPhase = "refused" /\ tnCase = "running")) /\ tnOwner = "builtin" /\ ~tnHeld))
  /\ ((tnRunState = "committed") => (tnPhase = "idle" /\ tnCommitted))
  /\ ((tnRunState = "fenced") => (tnPhase = "fenced"))
  /\ ((tnRunState = "late_refused") => (tnPhase = "late_refused" /\ ~tnCommitted))

RuntimeSafe ==
  (component /= "runtime") \/
  /\ (rtActiveRuns <= 1)
  /\ (rtActiveRuns > 0 => ~rtHeld)
  /\ (rtCursors /= "stale_written")
  /\ (rtBinding = "reauthorized" => rtCursors = "reauthorized")
  /\ ((rtPhase /= "deleting_run_commit" /\ rtPhase /= "deleting_forget") => rtCommitMu = "free")
  /\ ((rtPhase = "idle") => (~rtRevoked /\ ~rtPendingDelete /\ rtActiveRuns = 0 /\ rtRefreshActive = 0 /\ rtCommitMu = "free" /\ rtBinding = "present" /\ ~rtDropped))
  /\ (rtDropped => (rtPhase = "dropped" /\ rtRevoked /\ ~rtPendingDelete /\ rtActiveRuns = 0 /\ rtRefreshActive = 0 /\ rtCommitMu = "free"))
  /\ ((rtPhase = "held_blocked") => (rtHeld /\ rtActiveRuns = 0 /\ rtCase = "claim_err_held"))
  /\ ((rtPhase = "running") => (rtActiveRuns = 1 /\ ~rtHeld /\ ~rtRevoked /\ rtMode /= "none" /\ rtGen = rtRunGen /\ rtCase \in {"claim_full", "claim_im", "removed_mid_run"}))
  /\ ((rtPhase = "renewed") => (rtActiveRuns = 1 /\ ~rtRevoked /\ rtGen = rtRunGen /\ rtCase = "grant_renewed"))
  /\ ((rtPhase = "committed") => (rtActiveRuns = 0 /\ ~rtCommitRefused /\ rtCase = "commit_ok"))
  /\ ((rtPhase = "revoked") => (rtRevoked /\ rtGen /= rtRunGen /\ rtPendingDelete /\ rtActiveRuns = 1 /\ rtCase = "revoked_mid_run"))
  /\ ((rtPhase = "refused") => (((rtCase = "revoked_commit_refused") => (rtCommitRefused /\ rtActiveRuns = 0 /\ rtCursors = "present" /\ rtRevoked /\ rtGen /= rtRunGen /\ rtPendingDelete)) /\ ((rtCase = "revoked_run_aborted") => (~rtCommitRefused /\ rtActiveRuns = 0 /\ rtCursors = "present")) /\ ((rtCase = "revoked_commit_refused_after_delete") => (rtCommitRefused /\ rtActiveRuns = 0 /\ rtCursors = "deleted" /\ rtRevoked /\ rtGen /= rtRunGen /\ ~rtPendingDelete /\ rtBinding = "removed"))))
  /\ ((rtPhase = "mode_conflict") => (rtActiveRuns = 1 /\ rtMode /= "none" /\ rtCase = "conflict_err_running"))
  /\ ((rtPhase = "deleting") => (rtRevoked /\ rtPendingDelete /\ rtCursors = "present" /\ rtActiveRuns = 0 /\ rtCommitMu = "free" /\ rtBinding = "present"))
  /\ ((rtPhase = "delete_failed") => (rtRevoked /\ ~rtPendingDelete /\ rtCursors = "present" /\ rtActiveRuns = 0 /\ rtCommitMu = "free" /\ rtCase = "delete_error_cleared"))
  /\ ((rtPhase = "deleted") => (rtRevoked /\ ~rtPendingDelete /\ rtCursors = "deleted" /\ rtActiveRuns = 0 /\ rtCommitMu = "free"))
  /\ ((rtPhase = "deleting_running") => (rtRevoked /\ rtPendingDelete /\ rtCursors = "present" /\ rtActiveRuns = 1 /\ rtBinding = "removed" /\ rtCommitMu = "free" /\ rtCase = "delete_while_running"))
  /\ ((rtPhase = "deleting_run_commit") => (rtRevoked /\ rtPendingDelete /\ rtCursors = "present" /\ rtActiveRuns = 1 /\ rtBinding = "removed" /\ rtCommitMu = "run" /\ rtCase = "run_holds_commit_mu"))
  /\ ((rtPhase = "deleting_run_refused") => (rtRevoked /\ rtPendingDelete /\ rtCursors = "present" /\ rtActiveRuns = 0 /\ rtBinding = "removed" /\ rtCommitMu = "free" /\ rtCommitRefused /\ rtGen /= rtRunGen /\ rtCase = "revoked_commit_refused_while_deleting"))
  /\ ((rtPhase = "deleting_forget") => (rtRevoked /\ rtPendingDelete /\ rtCursors = "present" /\ rtActiveRuns = 1 /\ rtBinding = "removed" /\ rtCommitMu = "forget" /\ rtCase = "forget_holds_commit_mu"))
  /\ ((rtPhase = "deleted_running") => (rtRevoked /\ ~rtPendingDelete /\ rtCursors = "deleted" /\ rtActiveRuns = 1 /\ rtBinding = "removed" /\ rtCommitMu = "free" /\ rtCase = "forget_deleted_cursors_while_running"))
  /\ ((rtPhase = "deleted_running_blocked") => (rtRevoked /\ ~rtPendingDelete /\ rtCursors = "deleted" /\ rtActiveRuns = 1 /\ rtBinding = "removed" /\ rtCommitMu = "free" /\ ~rtDropped /\ rtCase = "drop_blocked_active_run"))
  /\ ((rtPhase = "refreshing") => (rtRefreshActive = 1 /\ ~rtRevoked /\ rtActiveRuns = 0))
  /\ ((rtPhase = "refresh_pinned") => (rtRefreshActive = 1 /\ rtRevoked /\ rtPendingDelete /\ rtCursors = "present" /\ rtActiveRuns = 0))
  /\ ((rtPhase = "refresh_deleted") => (rtRefreshActive = 1 /\ rtRevoked /\ ~rtPendingDelete /\ rtCursors = "deleted" /\ rtActiveRuns = 0))
  /\ ((rtPhase = "refresh_blocked") => (rtRefreshActive = 1 /\ ~rtDropped /\ rtRevoked /\ ~rtPendingDelete /\ rtCursors = "deleted" /\ rtActiveRuns = 0))
  /\ ((rtPhase = "gone_check") => (~rtRevoked /\ rtActiveRuns = 0 /\ rtBinding \in {"removed", "reauthorized"}))
  /\ ((rtPhase = "gone_deleted") => (rtBinding = "removed" /\ rtCursors = "deleted" /\ rtActiveRuns = 0))
  /\ ((rtPhase = "gone_reauth") => (rtBinding = "reauthorized" /\ rtCursors = "reauthorized" /\ rtActiveRuns = 0))
  /\ ((rtPhase = "finished_stale") => (rtHealth = "ok" /\ rtActiveRuns = 0 /\ rtCase = "stale_authorized_at_skipped"))
  /\ ((rtPhase = "finished_ok") => (rtHealth = "scope_missing" /\ rtActiveRuns = 0))
  /\ ((rtPhase = "dropped") => (rtDropped /\ rtRevoked /\ ~rtPendingDelete /\ rtActiveRuns = 0 /\ rtRefreshActive = 0 /\ rtCommitMu = "free"))
  /\ ((rtPhase = "deleting_blocked") => (~rtDropped /\ rtPendingDelete /\ rtRevoked /\ rtCommitMu = "free"))

TokenSafe ==
  (component /= "token") \/
  /\ (tkRefreshActive > 0 => tkPhase \in {"refreshing", "singleflight_queued"})
  /\ (tkUnsaved => tkPhase \in {"unsaved_transient", "flush_failed"})
  /\ ((tkPhase = "singleflight_queued") => (tkRefreshAttempts = 1 /\ tkRefreshActive = 2 /\ tkWaiters = 1))
  /\ ((tkPhase = "rotated_saved") => (tkPersisted /\ tkToken = "new" /\ tkRefreshAttempts = 1 /\ tkRefreshActive = 0))
  /\ ((tkPhase = "singleflight_done") => (tkRefreshAttempts = 1 /\ tkToken = "new" /\ tkPersisted /\ ~tkUnsaved))
  /\ ((tkPhase \in {"unsaved_transient", "flush_failed"}) => (tkUnsaved /\ ~tkPersisted /\ tkToken = "new" /\ tkRefreshAttempts = 1 /\ tkRefreshActive = 0))
  /\ ((tkPhase = "flush_saved") => (~tkUnsaved /\ tkPersisted /\ tkToken = "new" /\ tkRefreshAttempts = 1))
  /\ ((tkPhase = "flush_discarded") => (~tkUnsaved /\ ~tkPersisted /\ tkToken = "old" /\ tkRefreshAttempts = 1))
  /\ ((tkPhase = "flush_done") => (tkPersisted /\ ~tkUnsaved /\ tkRefreshAttempts = 1))
  /\ ((tkPhase = "zero_fresh") => (tkRefreshAttempts = 0 /\ tkToken = "old"))
  /\ ((tkPhase = "zero_refreshed") => (tkRefreshAttempts = 1 /\ tkToken = "new" /\ tkPersisted))
  /\ ((tkPhase = "needs_reauth") => (tkHealth = "needs_reauth" /\ tkRefreshAttempts = 1))
  /\ ((tkPhase = "reauth_fail_closed") => (tkHealth = "needs_reauth" /\ tkRefreshAttempts = 1 /\ tkRefreshActive = 0))
  /\ ((tkPhase = "grant_fail") => (tkGrantAttempts = 1 /\ tkGrantRetry))
  /\ ((tkPhase = "grant_skipped") => (tkGrantAttempts = 1 /\ tkGrantRetry))
  /\ ((tkPhase = "grant_retried") => (tkGrantAttempts = 2 /\ ~tkGrantRetry))
  /\ ((tkPhase = "remind_day14") => (tkPushes = 1 /\ tkRemindDays = "14" /\ tkRemindedFor = "new_end"))
  /\ ((tkPhase = "remind_dedup") => (tkPushes = 1 /\ tkRemindDays = "14"))
  /\ ((tkPhase = "remind_day7") => (tkPushes = 2 /\ tkRemindDays = "14_7"))
  /\ ((tkPhase = "remind_day1") => (tkPushes = 3 /\ tkRemindDays = "14_7_1"))
  /\ ((tkPhase = "remind_rekeyed") => (tkRemindDays = "none"))
  /\ ((tkPhase = "remind_expired") => (tkHealth = "needs_reauth" /\ tkPushes = 0))

SchedSafe ==
  (component /= "sched") \/
  /\ ((scPhase = "member_skip") => (scRuns = 0 /\ scMode = "none"))
  /\ ((scPhase = "extension_attend") => (scRuns = 0 /\ ~scPruned))
  /\ ((scPhase = "tick_ready") => (scRuns = 0 /\ ~scPruned /\ scMode = "none"))
  /\ ((scPhase = "pruned") => (scPruned))
  /\ ((scPhase = "prune_skipped") => (~scPruned))
  /\ ((scPhase = "prune_error") => (~scPruned))
  /\ ((scPhase = "due_full") => (scRuns = 1 /\ scMode = "full"))
  /\ ((scPhase = "due_im") => (scRuns = 1 /\ scMode = "im"))
  /\ ((scPhase = "due_both") => (scRuns = 1 /\ scMode = "full"))
  /\ ((scPhase = "im_skipped") => (scRuns = 0 /\ scMode = "none"))
  /\ ((scPhase = "run_clean_kicked") => (scClean /\ scKick /\ scRuns = 1))
  /\ ((scPhase = "run_failed_nokick") => (~scClean /\ ~scKick))
  /\ ((scPhase = "run_clean_nokick") => (scClean /\ ~scKick))
  /\ ((scPhase = "outbox_page1") => (scCursor = 0 /\ scNext = 2 /\ scMore /\ scPages = 1 /\ scNext >= scCursor))
  /\ ((scPhase = "outbox_done") => (scCursor = 2 /\ scNext = 2 /\ ~scMore /\ scPages = 2 /\ scNext >= scCursor))
  /\ ((scPhase = "outbox_empty") => (scCursor = 0 /\ scNext = 0 /\ ~scMore /\ scNext = scCursor))
  /\ ((scPhase = "status_not_configured") => (scStatus = "not_configured" /\ scEnabled = 0 /\ scReauth = 0))
  /\ ((scPhase = "status_not_signed_in") => (scStatus = "not_signed_in" /\ scEnabled = 1 /\ scReauth = 1 /\ scReauth = scEnabled))
  /\ ((scPhase = "status_ok") => (scStatus = "ok" /\ scEnabled = 1 /\ scReauth = 0 /\ scReauth < scEnabled))
  /\ ((scPhase = "health_disabled") => (scDisabled /\ scFullState = "disabled" /\ scIncState = "none" /\ ~scIncremental))
  /\ ((scPhase = "health_reauth") => (scHealth = "needs_reauth" /\ scFullState = "reconnect" /\ scIncState = "reconnect"))
  /\ ((scPhase = "health_im_disabled") => (scHealth = "ok" /\ scFullState = "ok" /\ scIncState = "disabled" /\ ~scIncremental))
  /\ ((scPhase = "health_im_on") => (scHealth = "ok" /\ scFullState = "ok" /\ scIncState = "ok" /\ scIncremental))
  /\ ((scPhase = "health_reconnect_kept") => (scHealth = "needs_reauth" /\ scFullState = "reconnect" /\ scIncState = "reconnect" /\ ~scIncremental))
  /\ ((scPhase = "run_failing") => (scActiveFailure /\ scStageState = "failing" /\ scFailed = "step1_step2" /\ scIncActiveFailure /\ scIncFailed = "step1"))
  /\ ((scPhase = "partial_failing") => (scActiveFailure /\ scStageState = "failing" /\ scFailed = "step2" /\ scPartial))
  /\ ((scPhase = "partial_recovered") => (~scActiveFailure /\ scStageState = "ok" /\ scFailed = "none" /\ scPartial))
  /\ ((scPhase = "full_clean") => (~scActiveFailure /\ scStageState = "ok" /\ scFailed = "none" /\ ~scIncActiveFailure /\ scIncFailed = "none"))
  /\ ((scPhase = "stage_ok") => (~scActiveFailure /\ scStageState = "ok" /\ scFailed = "none" /\ ~scIncActiveFailure /\ scIncFailed = "none"))
  /\ ((scPhase = "partial_noop") => (~scActiveFailure /\ scStageState = "ok" /\ scFailed = "none" /\ scPartial))
  /\ ((scPhase = "steps_overflow") => (scFailed = "unknown" /\ scActiveFailure))
  /\ ((scPhase = "legacy_unknown") => (scFailed = "unknown" /\ scActiveFailure /\ ~scPartial))
  /\ ((scPhase = "legacy_unknown_partial") => (scFailed = "unknown" /\ scActiveFailure /\ scPartial))
  /\ ((scPhase = "degraded_cleared") => (scApproval = "ready" /\ scVerified /\ scScopesOK /\ scHasAuthorized))
  /\ ((scPhase = "degraded_kept") => (scApproval = "degraded" /\ ~scVerified /\ ~scScopesOK /\ scHasAuthorized))
  /\ ((scPhase = "awaiting_kept") => (scApproval = "awaiting" /\ scVerified))
  /\ ((scPhase = "degraded_noauth") => (scApproval = "degraded" /\ ~scVerified /\ ~scScopesOK /\ ~scHasAuthorized))

AuthSafe ==
  (component /= "auth") \/
  /\ ((auPhase = "pending_kept") => (auPending /\ ~auExpired))
  /\ ((auPhase = "pending_pruned") => (~auPending /\ auExpired))
  /\ ((auPhase = "device_expired") => (~auPending /\ auPollResult = "expired"))
  /\ ((auPhase = "pending_scoped") => (auPending /\ auScopedGrant /\ ~auHasRun))
  /\ ((auPhase = "callback_rejected") => (~auAccepted /\ auPending))
  /\ ((auPhase = "callback_expired") => (~auAccepted /\ auPending))
  /\ ((auPhase = "callback_wrong_owner") => (~auPending /\ ~auAccepted /\ auScopedGrant))
  /\ ((auPhase = "callback_ok") => (~auPending /\ auAccepted /\ auEnabled /\ ~auScopedGrant))
  /\ ((auPhase = "poll_pending") => (auPending /\ auPollResult = "pending"))
  /\ ((auPhase = "poll_slowdown") => (auPending /\ auInterval = 10 /\ auPollResult = "slowdown"))
  /\ ((auPhase = "poll_done") => (~auPending /\ auBound /\ auPollResult = "done" /\ auEnabled /\ ~auScopedGrant))
  /\ ((auPhase = "poll_denied") => (~auPending /\ ~auBound /\ auPollResult = "denied"))
  /\ ((auPhase = "poll_network") => (auPending /\ auPollResult = "retry"))
  /\ ((auPhase = "poll_rejected") => (~auBound /\ auPollResult = "rejected"))
  /\ ((auPhase = "owner_token_ok") => (auTokenOK /\ ~auNeedsReauth /\ auScope = "meeting" /\ auGrantScopes = "meeting"))
  /\ ((auPhase = "owner_token_missing") => (~auTokenOK /\ auScope = "calendar" /\ auGrantScopes = "meeting"))
  /\ ((auPhase = "owner_token_reauth") => (~auTokenOK /\ auNeedsReauth))
  /\ ((auPhase = "ask_started") => (auPending /\ auPolling /\ auWaiters = 1 /\ ~auLinkShared /\ ~auKept /\ ~auEnabled))
  /\ ((auPhase = "ask_joined") => (auPending /\ auLinkShared /\ auWaiters = 2 /\ auPolling))
  /\ ((auPhase = "ask_replaced") => (auPending /\ auWaiters = 3 /\ ~auLinkShared /\ auPolling))
  /\ ((auPhase = "ask_not_covered") => (auPending /\ ~auLinkShared /\ auPolling))
  /\ ((auPhase = "ask_wrong_owner") => (~auPending /\ ~auKept))
  /\ ((auPhase = "ask_done") => (auKept /\ ~auEnabled /\ ~auPending))
  /\ ((auPhase = "ask_expired") => (~auPending /\ ~auKept))
  /\ ((auPhase = "ask_stopped") => (auPending /\ ~auPolling /\ auWaiters = 0))
  /\ ((auPhase = "adopt_new_enabled") => (auBound /\ auEnabled /\ ~auHasRun /\ ~auScopedGrant /\ ~auPending))
  /\ ((auPhase = "adopt_never_run_enabled") => (auBound /\ auEnabled /\ ~auHasRun /\ ~auScopedGrant /\ ~auPending))
  /\ ((auPhase = "adopt_already_run_disabled") => (auBound /\ ~auEnabled /\ auHasRun /\ ~auScopedGrant /\ ~auPending))
  /\ ((auPhase = "reg_begun") => (auRegPending /\ auRegInterval = 5 /\ auReg = "pending" /\ ~auRegTerminal))
  /\ ((auPhase = "reg_pending") => (auRegPending /\ auRegInterval = 5 /\ auReg = "pending"))
  /\ ((auPhase = "reg_slowdown") => (auRegPending /\ auRegInterval = 10 /\ auReg = "slowdown"))
  /\ ((auPhase = "reg_region") => (auRegPending /\ auRegion = "lark" /\ auReg = "region_switch"))
  /\ ((auPhase = "reg_done") => (~auRegPending /\ auReg = "done" /\ auAppID = "app1"))
  /\ ((auPhase = "reg_failed") => (auRegPending /\ auRegTerminal /\ auReg = "failed" /\ auAppID = "none"))
  /\ ((auPhase = "reg_expired") => (auRegPending /\ auRegTerminal /\ auReg = "expired"))
  /\ ((auPhase = "reg_denied") => (auRegPending /\ auRegTerminal /\ auReg = "denied"))
  /\ ((auPhase = "reg_failed_kept") => (auRegPending /\ auRegTerminal))
  /\ ((auPhase = "reg_already_done") => (~auRegPending /\ auAppID = "app1"))

AllSafe ==
  /\ TypeOK
  /\ TenureSafe
  /\ RuntimeSafe
  /\ TokenSafe
  /\ SchedSafe
  /\ AuthSafe

(* PROBES_BEGIN *)
ProbeHandOverRefusedDigestRollback == ~(
  /\ component = "tenure"
  /\ tnPhase = "refused"
  /\ tnCase = "digest_changed"
  /\ tnOwner = "builtin"
  /\ tnGen = 0
  /\ tnHeld = FALSE
  /\ tnExtRunning = TRUE
  /\ tnAccounts = 0
  /\ tnDigestOK = FALSE
  /\ tnRemoved = FALSE
  /\ tnMsgSeq = 0
  /\ tnToldGen = 0
  /\ tnToldSeq = 0
  /\ tnBaseSeq = 0
  /\ tnEmitted = 0
  /\ tnRunState = "none"
  /\ tnRunGen = 0
  /\ tnCommitted = FALSE
  /\ tnHostHealth = "ok"
  /\ tnRunHealth = "ok"
  /\ tnHealthAfter = "ok"
  /\ tnChatAt = 0
  /\ tnFullAt = 0
  /\ tnFollowOrder = "none"
  /\ tnFollowed = FALSE
  /\ tnSeqVal = 1
  /\ tnSeqCalled = FALSE
  /\ tnTheirsSeq = 0
  )

ProbeHandOverRefusedRunning == ~(
  /\ component = "tenure"
  /\ tnPhase = "refused"
  /\ tnCase = "running"
  /\ tnOwner = "builtin"
  /\ tnGen = 0
  /\ tnHeld = FALSE
  /\ tnExtRunning = FALSE
  /\ tnAccounts = 0
  /\ tnDigestOK = TRUE
  /\ tnRemoved = FALSE
  /\ tnMsgSeq = 0
  /\ tnToldGen = 0
  /\ tnToldSeq = 0
  /\ tnBaseSeq = 0
  /\ tnEmitted = 0
  /\ tnRunState = "active"
  /\ tnRunGen = 0
  /\ tnCommitted = FALSE
  /\ tnHostHealth = "ok"
  /\ tnRunHealth = "ok"
  /\ tnHealthAfter = "ok"
  /\ tnChatAt = 0
  /\ tnFullAt = 0
  /\ tnFollowOrder = "none"
  /\ tnFollowed = FALSE
  /\ tnSeqVal = 1
  /\ tnSeqCalled = FALSE
  /\ tnTheirsSeq = 0
  )

ProbeHandedOver == ~(
  /\ component = "tenure"
  /\ tnPhase = "handed_over"
  /\ tnCase = "resumed"
  /\ tnOwner = "extension"
  /\ tnGen = 1
  /\ tnHeld = FALSE
  /\ tnExtRunning = TRUE
  /\ tnAccounts = 1
  /\ tnDigestOK = TRUE
  /\ tnRemoved = FALSE
  /\ tnMsgSeq = 0
  /\ tnToldGen = 1
  /\ tnToldSeq = 0
  /\ tnBaseSeq = 0
  /\ tnEmitted = 0
  /\ tnRunState = "none"
  /\ tnRunGen = 0
  /\ tnCommitted = FALSE
  /\ tnHostHealth = "ok"
  /\ tnRunHealth = "ok"
  /\ tnHealthAfter = "ok"
  /\ tnChatAt = 0
  /\ tnFullAt = 0
  /\ tnFollowOrder = "none"
  /\ tnFollowed = FALSE
  /\ tnSeqVal = 1
  /\ tnSeqCalled = FALSE
  /\ tnTheirsSeq = 0
  )

ProbeTellAdvanced == ~(
  /\ component = "tenure"
  /\ tnPhase = "handed_over"
  /\ tnCase = "resumed"
  /\ tnOwner = "extension"
  /\ tnGen = 1
  /\ tnHeld = FALSE
  /\ tnExtRunning = TRUE
  /\ tnAccounts = 1
  /\ tnDigestOK = TRUE
  /\ tnRemoved = FALSE
  /\ tnMsgSeq = 2
  /\ tnToldGen = 1
  /\ tnToldSeq = 2
  /\ tnBaseSeq = 1
  /\ tnEmitted = 1
  /\ tnRunState = "none"
  /\ tnRunGen = 0
  /\ tnCommitted = FALSE
  /\ tnHostHealth = "ok"
  /\ tnRunHealth = "ok"
  /\ tnHealthAfter = "ok"
  /\ tnChatAt = 0
  /\ tnFullAt = 0
  /\ tnFollowOrder = "none"
  /\ tnFollowed = FALSE
  /\ tnSeqVal = 1
  /\ tnSeqCalled = FALSE
  /\ tnTheirsSeq = 0
  )

ProbeAttendedRemoved == ~(
  /\ component = "tenure"
  /\ tnPhase = "attended"
  /\ tnCase = "attend_removed"
  /\ tnOwner = "extension"
  /\ tnGen = 1
  /\ tnHeld = FALSE
  /\ tnExtRunning = TRUE
  /\ tnAccounts = 1
  /\ tnDigestOK = TRUE
  /\ tnRemoved = TRUE
  /\ tnMsgSeq = 0
  /\ tnToldGen = 1
  /\ tnToldSeq = 0
  /\ tnBaseSeq = 0
  /\ tnEmitted = 0
  /\ tnRunState = "none"
  /\ tnRunGen = 0
  /\ tnCommitted = FALSE
  /\ tnHostHealth = "ok"
  /\ tnRunHealth = "ok"
  /\ tnHealthAfter = "ok"
  /\ tnChatAt = 0
  /\ tnFullAt = 0
  /\ tnFollowOrder = "none"
  /\ tnFollowed = FALSE
  /\ tnSeqVal = 1
  /\ tnSeqCalled = FALSE
  /\ tnTheirsSeq = 0
  )

ProbeAttendedFollowReauth == ~(
  /\ component = "tenure"
  /\ tnPhase = "attended"
  /\ tnCase = "attend_same"
  /\ tnOwner = "extension"
  /\ tnGen = 1
  /\ tnHeld = FALSE
  /\ tnExtRunning = TRUE
  /\ tnAccounts = 1
  /\ tnDigestOK = TRUE
  /\ tnRemoved = FALSE
  /\ tnMsgSeq = 0
  /\ tnToldGen = 1
  /\ tnToldSeq = 0
  /\ tnBaseSeq = 0
  /\ tnEmitted = 0
  /\ tnRunState = "none"
  /\ tnRunGen = 0
  /\ tnCommitted = FALSE
  /\ tnHostHealth = "needs_reauth"
  /\ tnRunHealth = "ok"
  /\ tnHealthAfter = "needs_reauth"
  /\ tnChatAt = 1
  /\ tnFullAt = 2
  /\ tnFollowOrder = "chat_first"
  /\ tnFollowed = TRUE
  /\ tnSeqVal = 1
  /\ tnSeqCalled = FALSE
  /\ tnTheirsSeq = 0
  )

ProbeTakeBackResting == ~(
  /\ component = "tenure"
  /\ tnPhase = "takeback_resting"
  /\ tnCase = "takeback_digest_mismatch"
  /\ tnOwner = "extension"
  /\ tnGen = 1
  /\ tnHeld = FALSE
  /\ tnExtRunning = FALSE
  /\ tnAccounts = 0
  /\ tnDigestOK = FALSE
  /\ tnRemoved = FALSE
  /\ tnMsgSeq = 0
  /\ tnToldGen = 1
  /\ tnToldSeq = 0
  /\ tnBaseSeq = 0
  /\ tnEmitted = 0
  /\ tnRunState = "none"
  /\ tnRunGen = 0
  /\ tnCommitted = FALSE
  /\ tnHostHealth = "ok"
  /\ tnRunHealth = "ok"
  /\ tnHealthAfter = "ok"
  /\ tnChatAt = 0
  /\ tnFullAt = 0
  /\ tnFollowOrder = "none"
  /\ tnFollowed = FALSE
  /\ tnSeqVal = 1
  /\ tnSeqCalled = FALSE
  /\ tnTheirsSeq = 0
  )

ProbeTakenBack == ~(
  /\ component = "tenure"
  /\ tnPhase = "taken_back"
  /\ tnCase = "takeback_committed"
  /\ tnOwner = "builtin"
  /\ tnGen = 2
  /\ tnHeld = FALSE
  /\ tnExtRunning = TRUE
  /\ tnAccounts = 0
  /\ tnDigestOK = TRUE
  /\ tnRemoved = FALSE
  /\ tnMsgSeq = 0
  /\ tnToldGen = 1
  /\ tnToldSeq = 0
  /\ tnBaseSeq = 0
  /\ tnEmitted = 0
  /\ tnRunState = "none"
  /\ tnRunGen = 0
  /\ tnCommitted = FALSE
  /\ tnHostHealth = "ok"
  /\ tnRunHealth = "ok"
  /\ tnHealthAfter = "ok"
  /\ tnChatAt = 0
  /\ tnFullAt = 0
  /\ tnFollowOrder = "none"
  /\ tnFollowed = FALSE
  /\ tnSeqVal = 1
  /\ tnSeqCalled = FALSE
  /\ tnTheirsSeq = 0
  )

ProbeAttendedEmpty == ~(
  /\ component = "tenure"
  /\ tnPhase = "attended_empty"
  /\ tnCase = "attend_empty_no_restart"
  /\ tnOwner = "extension"
  /\ tnGen = 1
  /\ tnHeld = FALSE
  /\ tnExtRunning = FALSE
  /\ tnAccounts = 0
  /\ tnDigestOK = FALSE
  /\ tnRemoved = FALSE
  /\ tnMsgSeq = 0
  /\ tnToldGen = 1
  /\ tnToldSeq = 0
  /\ tnBaseSeq = 0
  /\ tnEmitted = 0
  /\ tnRunState = "none"
  /\ tnRunGen = 0
  /\ tnCommitted = FALSE
  /\ tnHostHealth = "ok"
  /\ tnRunHealth = "ok"
  /\ tnHealthAfter = "ok"
  /\ tnChatAt = 0
  /\ tnFullAt = 0
  /\ tnFollowOrder = "none"
  /\ tnFollowed = FALSE
  /\ tnSeqVal = 1
  /\ tnSeqCalled = FALSE
  /\ tnTheirsSeq = 0
  )

ProbeLateRefused == ~(
  /\ component = "tenure"
  /\ tnPhase = "late_refused"
  /\ tnCase = "late_refused"
  /\ tnOwner = "extension"
  /\ tnGen = 1
  /\ tnHeld = FALSE
  /\ tnExtRunning = TRUE
  /\ tnAccounts = 1
  /\ tnDigestOK = TRUE
  /\ tnRemoved = FALSE
  /\ tnMsgSeq = 0
  /\ tnToldGen = 0
  /\ tnToldSeq = 0
  /\ tnBaseSeq = 0
  /\ tnEmitted = 0
  /\ tnRunState = "late_refused"
  /\ tnRunGen = 0
  /\ tnCommitted = FALSE
  /\ tnHostHealth = "ok"
  /\ tnRunHealth = "ok"
  /\ tnHealthAfter = "ok"
  /\ tnChatAt = 0
  /\ tnFullAt = 0
  /\ tnFollowOrder = "none"
  /\ tnFollowed = FALSE
  /\ tnSeqVal = 1
  /\ tnSeqCalled = FALSE
  /\ tnTheirsSeq = 0
  )

ProbeRevokedCommitRefused == ~(
  /\ component = "runtime"
  /\ rtPhase = "refused"
  /\ rtCase = "revoked_commit_refused"
  /\ rtMode = "full"
  /\ rtActiveRuns = 0
  /\ rtHeld = FALSE
  /\ rtRevoked = TRUE
  /\ rtGen = 1
  /\ rtRunGen = 0
  /\ rtPendingDelete = TRUE
  /\ rtRefreshActive = 0
  /\ rtCursors = "present"
  /\ rtCommitRefused = TRUE
  /\ rtHealth = "ok"
  /\ rtBinding = "present"
  /\ rtDropped = FALSE
  /\ rtCommitMu = "free"
  )

ProbeGoneReauth == ~(
  /\ component = "runtime"
  /\ rtPhase = "gone_reauth"
  /\ rtCase = "cursors_kept_for_reauth"
  /\ rtMode = "full"
  /\ rtActiveRuns = 0
  /\ rtHeld = FALSE
  /\ rtRevoked = FALSE
  /\ rtGen = 0
  /\ rtRunGen = 0
  /\ rtPendingDelete = FALSE
  /\ rtRefreshActive = 0
  /\ rtCursors = "reauthorized"
  /\ rtCommitRefused = FALSE
  /\ rtHealth = "ok"
  /\ rtBinding = "reauthorized"
  /\ rtDropped = FALSE
  /\ rtCommitMu = "free"
  )

ProbeStaleFinished == ~(
  /\ component = "runtime"
  /\ rtPhase = "finished_stale"
  /\ rtCase = "stale_authorized_at_skipped"
  /\ rtMode = "full"
  /\ rtActiveRuns = 0
  /\ rtHeld = FALSE
  /\ rtRevoked = FALSE
  /\ rtGen = 0
  /\ rtRunGen = 0
  /\ rtPendingDelete = FALSE
  /\ rtRefreshActive = 0
  /\ rtCursors = "present"
  /\ rtCommitRefused = FALSE
  /\ rtHealth = "ok"
  /\ rtBinding = "present"
  /\ rtDropped = FALSE
  /\ rtCommitMu = "free"
  )

ProbeDropped == ~(
  /\ component = "runtime"
  /\ rtPhase = "dropped"
  /\ rtCase = "runtime_dropped"
  /\ rtMode = "none"
  /\ rtActiveRuns = 0
  /\ rtHeld = FALSE
  /\ rtRevoked = TRUE
  /\ rtGen = 1
  /\ rtRunGen = 0
  /\ rtPendingDelete = FALSE
  /\ rtRefreshActive = 0
  /\ rtCursors = "deleted"
  /\ rtCommitRefused = FALSE
  /\ rtHealth = "ok"
  /\ rtBinding = "present"
  /\ rtDropped = TRUE
  /\ rtCommitMu = "free"
  )

ProbeDropBlockedPending == ~(
  /\ component = "runtime"
  /\ rtPhase = "deleting_blocked"
  /\ rtCase = "drop_blocked_pending"
  /\ rtMode = "none"
  /\ rtActiveRuns = 0
  /\ rtHeld = FALSE
  /\ rtRevoked = TRUE
  /\ rtGen = 1
  /\ rtRunGen = 0
  /\ rtPendingDelete = TRUE
  /\ rtRefreshActive = 0
  /\ rtCursors = "present"
  /\ rtCommitRefused = FALSE
  /\ rtHealth = "ok"
  /\ rtBinding = "present"
  /\ rtDropped = FALSE
  /\ rtCommitMu = "free"
  )

ProbeDropBlockedRefresh == ~(
  /\ component = "runtime"
  /\ rtPhase = "refresh_blocked"
  /\ rtCase = "drop_blocked_refresh"
  /\ rtMode = "none"
  /\ rtActiveRuns = 0
  /\ rtHeld = FALSE
  /\ rtRevoked = TRUE
  /\ rtGen = 1
  /\ rtRunGen = 0
  /\ rtPendingDelete = FALSE
  /\ rtRefreshActive = 1
  /\ rtCursors = "deleted"
  /\ rtCommitRefused = FALSE
  /\ rtHealth = "ok"
  /\ rtBinding = "present"
  /\ rtDropped = FALSE
  /\ rtCommitMu = "free"
  )

ProbeDeleteFailed == ~(
  /\ component = "runtime"
  /\ rtPhase = "delete_failed"
  /\ rtCase = "delete_error_cleared"
  /\ rtMode = "none"
  /\ rtActiveRuns = 0
  /\ rtHeld = FALSE
  /\ rtRevoked = TRUE
  /\ rtGen = 1
  /\ rtRunGen = 0
  /\ rtPendingDelete = FALSE
  /\ rtRefreshActive = 0
  /\ rtCursors = "present"
  /\ rtCommitRefused = FALSE
  /\ rtHealth = "ok"
  /\ rtBinding = "present"
  /\ rtDropped = FALSE
  /\ rtCommitMu = "free"
  )

ProbeModeConflict == ~(
  /\ component = "runtime"
  /\ rtPhase = "mode_conflict"
  /\ rtCase = "conflict_err_running"
  /\ rtMode = "full"
  /\ rtActiveRuns = 1
  /\ rtHeld = FALSE
  /\ rtRevoked = FALSE
  /\ rtGen = 0
  /\ rtRunGen = 0
  /\ rtPendingDelete = FALSE
  /\ rtRefreshActive = 0
  /\ rtCursors = "present"
  /\ rtCommitRefused = FALSE
  /\ rtHealth = "ok"
  /\ rtBinding = "present"
  /\ rtDropped = FALSE
  /\ rtCommitMu = "free"
  )

ProbeSingleFlightDone == ~(
  /\ component = "token"
  /\ tkPhase = "singleflight_done"
  /\ tkCase = "second_reads_saved_no_refresh"
  /\ tkRefreshActive = 0
  /\ tkRefreshAttempts = 1
  /\ tkWaiters = 0
  /\ tkToken = "new"
  /\ tkPersisted = TRUE
  /\ tkUnsaved = FALSE
  /\ tkHealth = "ok"
  /\ tkGrantAttempts = 0
  /\ tkGrantRetry = FALSE
  /\ tkRemindDays = "none"
  /\ tkRemindedFor = "none"
  /\ tkPushes = 0
  )

ProbeUnsavedTransient == ~(
  /\ component = "token"
  /\ tkPhase = "unsaved_transient"
  /\ tkCase = "transient_save_failed_kept"
  /\ tkRefreshActive = 0
  /\ tkRefreshAttempts = 1
  /\ tkWaiters = 0
  /\ tkToken = "new"
  /\ tkPersisted = FALSE
  /\ tkUnsaved = TRUE
  /\ tkHealth = "ok"
  /\ tkGrantAttempts = 0
  /\ tkGrantRetry = FALSE
  /\ tkRemindDays = "none"
  /\ tkRemindedFor = "none"
  /\ tkPushes = 0
  )

ProbeFlushFailed == ~(
  /\ component = "token"
  /\ tkPhase = "flush_failed"
  /\ tkCase = "flush_retry_failed"
  /\ tkRefreshActive = 0
  /\ tkRefreshAttempts = 1
  /\ tkWaiters = 0
  /\ tkToken = "new"
  /\ tkPersisted = FALSE
  /\ tkUnsaved = TRUE
  /\ tkHealth = "ok"
  /\ tkGrantAttempts = 0
  /\ tkGrantRetry = FALSE
  /\ tkRemindDays = "none"
  /\ tkRemindedFor = "none"
  /\ tkPushes = 0
  )

ProbeFlushDiscarded == ~(
  /\ component = "token"
  /\ tkPhase = "flush_discarded"
  /\ tkCase = "binding_gone_discarded"
  /\ tkRefreshActive = 0
  /\ tkRefreshAttempts = 1
  /\ tkWaiters = 0
  /\ tkToken = "old"
  /\ tkPersisted = FALSE
  /\ tkUnsaved = FALSE
  /\ tkHealth = "ok"
  /\ tkGrantAttempts = 0
  /\ tkGrantRetry = FALSE
  /\ tkRemindDays = "none"
  /\ tkRemindedFor = "none"
  /\ tkPushes = 0
  )

ProbeZeroFresh == ~(
  /\ component = "token"
  /\ tkPhase = "zero_fresh"
  /\ tkCase = "zero_expiry_not_refused"
  /\ tkRefreshActive = 0
  /\ tkRefreshAttempts = 0
  /\ tkWaiters = 0
  /\ tkToken = "old"
  /\ tkPersisted = TRUE
  /\ tkUnsaved = FALSE
  /\ tkHealth = "ok"
  /\ tkGrantAttempts = 0
  /\ tkGrantRetry = FALSE
  /\ tkRemindDays = "none"
  /\ tkRemindedFor = "none"
  /\ tkPushes = 0
  )

ProbeZeroRefreshed == ~(
  /\ component = "token"
  /\ tkPhase = "zero_refreshed"
  /\ tkCase = "zero_expiry_refused_refresh"
  /\ tkRefreshActive = 0
  /\ tkRefreshAttempts = 1
  /\ tkWaiters = 0
  /\ tkToken = "new"
  /\ tkPersisted = TRUE
  /\ tkUnsaved = FALSE
  /\ tkHealth = "ok"
  /\ tkGrantAttempts = 0
  /\ tkGrantRetry = FALSE
  /\ tkRemindDays = "none"
  /\ tkRemindedFor = "none"
  /\ tkPushes = 0
  )

ProbeReauthFailClosed == ~(
  /\ component = "token"
  /\ tkPhase = "reauth_fail_closed"
  /\ tkCase = "needs_reauth_no_refresh"
  /\ tkRefreshActive = 0
  /\ tkRefreshAttempts = 1
  /\ tkWaiters = 0
  /\ tkToken = "old"
  /\ tkPersisted = TRUE
  /\ tkUnsaved = FALSE
  /\ tkHealth = "needs_reauth"
  /\ tkGrantAttempts = 0
  /\ tkGrantRetry = FALSE
  /\ tkRemindDays = "none"
  /\ tkRemindedFor = "none"
  /\ tkPushes = 0
  )

ProbeGrantSkipped == ~(
  /\ component = "token"
  /\ tkPhase = "grant_skipped"
  /\ tkCase = "grant_retry_not_due_skipped"
  /\ tkRefreshActive = 0
  /\ tkRefreshAttempts = 0
  /\ tkWaiters = 0
  /\ tkToken = "old"
  /\ tkPersisted = TRUE
  /\ tkUnsaved = FALSE
  /\ tkHealth = "ok"
  /\ tkGrantAttempts = 1
  /\ tkGrantRetry = TRUE
  /\ tkRemindDays = "none"
  /\ tkRemindedFor = "none"
  /\ tkPushes = 0
  )

ProbeRemindDay1 == ~(
  /\ component = "token"
  /\ tkPhase = "remind_day1"
  /\ tkCase = "remind_1"
  /\ tkRefreshActive = 0
  /\ tkRefreshAttempts = 0
  /\ tkWaiters = 0
  /\ tkToken = "old"
  /\ tkPersisted = TRUE
  /\ tkUnsaved = FALSE
  /\ tkHealth = "ok"
  /\ tkGrantAttempts = 0
  /\ tkGrantRetry = FALSE
  /\ tkRemindDays = "14_7_1"
  /\ tkRemindedFor = "new_end"
  /\ tkPushes = 3
  )

ProbeRemindExpired == ~(
  /\ component = "token"
  /\ tkPhase = "remind_expired"
  /\ tkCase = "authorization_ended_reauth"
  /\ tkRefreshActive = 0
  /\ tkRefreshAttempts = 0
  /\ tkWaiters = 0
  /\ tkToken = "old"
  /\ tkPersisted = TRUE
  /\ tkUnsaved = FALSE
  /\ tkHealth = "needs_reauth"
  /\ tkGrantAttempts = 0
  /\ tkGrantRetry = FALSE
  /\ tkRemindDays = "none"
  /\ tkRemindedFor = "none"
  /\ tkPushes = 0
  )

ProbeTickMember == ~(
  /\ component = "sched"
  /\ scPhase = "member_skip"
  /\ scCase = "member_no_runs"
  /\ scRuns = 0
  /\ scMode = "none"
  /\ scPruned = FALSE
  /\ scKick = FALSE
  /\ scClean = FALSE
  /\ scCursor = 0
  /\ scNext = 0
  /\ scMore = FALSE
  /\ scPages = 0
  /\ scStatus = "none"
  /\ scEnabled = 0
  /\ scReauth = 0
  /\ scHealth = "none"
  /\ scFullState = "none"
  /\ scIncState = "none"
  /\ scIncremental = FALSE
  /\ scDisabled = FALSE
  /\ scFailed = "none"
  /\ scActiveFailure = FALSE
  /\ scStageState = "none"
  /\ scPartial = FALSE
  /\ scCompleted = "none"
  /\ scIncActiveFailure = FALSE
  /\ scIncFailed = "none"
  /\ scApproval = "none"
  /\ scVerified = FALSE
  /\ scScopesOK = FALSE
  /\ scHasAuthorized = FALSE
  )

ProbeDueBoth == ~(
  /\ component = "sched"
  /\ scPhase = "due_both"
  /\ scCase = "full_before_im_priority"
  /\ scRuns = 1
  /\ scMode = "full"
  /\ scPruned = TRUE
  /\ scKick = FALSE
  /\ scClean = FALSE
  /\ scCursor = 0
  /\ scNext = 0
  /\ scMore = FALSE
  /\ scPages = 0
  /\ scStatus = "none"
  /\ scEnabled = 0
  /\ scReauth = 0
  /\ scHealth = "none"
  /\ scFullState = "none"
  /\ scIncState = "none"
  /\ scIncremental = FALSE
  /\ scDisabled = FALSE
  /\ scFailed = "none"
  /\ scActiveFailure = FALSE
  /\ scStageState = "none"
  /\ scPartial = FALSE
  /\ scCompleted = "none"
  /\ scIncActiveFailure = FALSE
  /\ scIncFailed = "none"
  /\ scApproval = "none"
  /\ scVerified = FALSE
  /\ scScopesOK = FALSE
  /\ scHasAuthorized = FALSE
  )

ProbeRunFailedNoKick == ~(
  /\ component = "sched"
  /\ scPhase = "run_failed_nokick"
  /\ scCase = "failed_run_no_kick"
  /\ scRuns = 1
  /\ scMode = "full"
  /\ scPruned = TRUE
  /\ scKick = FALSE
  /\ scClean = FALSE
  /\ scCursor = 0
  /\ scNext = 0
  /\ scMore = FALSE
  /\ scPages = 0
  /\ scStatus = "none"
  /\ scEnabled = 0
  /\ scReauth = 0
  /\ scHealth = "none"
  /\ scFullState = "none"
  /\ scIncState = "none"
  /\ scIncremental = FALSE
  /\ scDisabled = FALSE
  /\ scFailed = "none"
  /\ scActiveFailure = FALSE
  /\ scStageState = "none"
  /\ scPartial = FALSE
  /\ scCompleted = "none"
  /\ scIncActiveFailure = FALSE
  /\ scIncFailed = "none"
  /\ scApproval = "none"
  /\ scVerified = FALSE
  /\ scScopesOK = FALSE
  /\ scHasAuthorized = FALSE
  )

ProbeOutboxDone == ~(
  /\ component = "sched"
  /\ scPhase = "outbox_done"
  /\ scCase = "last_outbox_page"
  /\ scRuns = 0
  /\ scMode = "none"
  /\ scPruned = FALSE
  /\ scKick = FALSE
  /\ scClean = FALSE
  /\ scCursor = 2
  /\ scNext = 2
  /\ scMore = FALSE
  /\ scPages = 2
  /\ scStatus = "none"
  /\ scEnabled = 0
  /\ scReauth = 0
  /\ scHealth = "none"
  /\ scFullState = "none"
  /\ scIncState = "none"
  /\ scIncremental = FALSE
  /\ scDisabled = FALSE
  /\ scFailed = "none"
  /\ scActiveFailure = FALSE
  /\ scStageState = "none"
  /\ scPartial = FALSE
  /\ scCompleted = "none"
  /\ scIncActiveFailure = FALSE
  /\ scIncFailed = "none"
  /\ scApproval = "none"
  /\ scVerified = FALSE
  /\ scScopesOK = FALSE
  /\ scHasAuthorized = FALSE
  )

ProbeStatusOK == ~(
  /\ component = "sched"
  /\ scPhase = "status_ok"
  /\ scCase = "status_some_ok"
  /\ scRuns = 0
  /\ scMode = "none"
  /\ scPruned = FALSE
  /\ scKick = FALSE
  /\ scClean = FALSE
  /\ scCursor = 0
  /\ scNext = 0
  /\ scMore = FALSE
  /\ scPages = 0
  /\ scStatus = "ok"
  /\ scEnabled = 1
  /\ scReauth = 0
  /\ scHealth = "none"
  /\ scFullState = "none"
  /\ scIncState = "none"
  /\ scIncremental = FALSE
  /\ scDisabled = FALSE
  /\ scFailed = "none"
  /\ scActiveFailure = FALSE
  /\ scStageState = "none"
  /\ scPartial = FALSE
  /\ scCompleted = "none"
  /\ scIncActiveFailure = FALSE
  /\ scIncFailed = "none"
  /\ scApproval = "none"
  /\ scVerified = FALSE
  /\ scScopesOK = FALSE
  /\ scHasAuthorized = FALSE
  )

ProbeHealthIMDisabled == ~(
  /\ component = "sched"
  /\ scPhase = "health_im_disabled"
  /\ scCase = "im_off_incremental_disabled"
  /\ scRuns = 0
  /\ scMode = "none"
  /\ scPruned = FALSE
  /\ scKick = FALSE
  /\ scClean = FALSE
  /\ scCursor = 0
  /\ scNext = 0
  /\ scMore = FALSE
  /\ scPages = 0
  /\ scStatus = "none"
  /\ scEnabled = 0
  /\ scReauth = 0
  /\ scHealth = "ok"
  /\ scFullState = "ok"
  /\ scIncState = "disabled"
  /\ scIncremental = FALSE
  /\ scDisabled = FALSE
  /\ scFailed = "none"
  /\ scActiveFailure = FALSE
  /\ scStageState = "none"
  /\ scPartial = FALSE
  /\ scCompleted = "none"
  /\ scIncActiveFailure = FALSE
  /\ scIncFailed = "none"
  /\ scApproval = "none"
  /\ scVerified = FALSE
  /\ scScopesOK = FALSE
  /\ scHasAuthorized = FALSE
  )

ProbePartialRecovered == ~(
  /\ component = "sched"
  /\ scPhase = "partial_recovered"
  /\ scCase = "partial_completes_last_failed_step"
  /\ scRuns = 0
  /\ scMode = "none"
  /\ scPruned = FALSE
  /\ scKick = FALSE
  /\ scClean = FALSE
  /\ scCursor = 0
  /\ scNext = 0
  /\ scMore = FALSE
  /\ scPages = 0
  /\ scStatus = "none"
  /\ scEnabled = 0
  /\ scReauth = 0
  /\ scHealth = "none"
  /\ scFullState = "none"
  /\ scIncState = "none"
  /\ scIncremental = FALSE
  /\ scDisabled = FALSE
  /\ scFailed = "none"
  /\ scActiveFailure = FALSE
  /\ scStageState = "ok"
  /\ scPartial = TRUE
  /\ scCompleted = "step2"
  /\ scIncActiveFailure = TRUE
  /\ scIncFailed = "step1"
  /\ scApproval = "none"
  /\ scVerified = FALSE
  /\ scScopesOK = FALSE
  /\ scHasAuthorized = FALSE
  )

ProbeFullClean == ~(
  /\ component = "sched"
  /\ scPhase = "full_clean"
  /\ scCase = "full_clean_clears_both_stages"
  /\ scRuns = 0
  /\ scMode = "none"
  /\ scPruned = FALSE
  /\ scKick = FALSE
  /\ scClean = FALSE
  /\ scCursor = 0
  /\ scNext = 0
  /\ scMore = FALSE
  /\ scPages = 0
  /\ scStatus = "none"
  /\ scEnabled = 0
  /\ scReauth = 0
  /\ scHealth = "none"
  /\ scFullState = "none"
  /\ scIncState = "none"
  /\ scIncremental = FALSE
  /\ scDisabled = FALSE
  /\ scFailed = "none"
  /\ scActiveFailure = FALSE
  /\ scStageState = "ok"
  /\ scPartial = FALSE
  /\ scCompleted = "both"
  /\ scIncActiveFailure = FALSE
  /\ scIncFailed = "none"
  /\ scApproval = "none"
  /\ scVerified = FALSE
  /\ scScopesOK = FALSE
  /\ scHasAuthorized = FALSE
  )

ProbeStepsOverflow == ~(
  /\ component = "sched"
  /\ scPhase = "steps_overflow"
  /\ scCase = "too_many_failed_steps_collapse_unknown"
  /\ scRuns = 0
  /\ scMode = "none"
  /\ scPruned = FALSE
  /\ scKick = FALSE
  /\ scClean = FALSE
  /\ scCursor = 0
  /\ scNext = 0
  /\ scMore = FALSE
  /\ scPages = 0
  /\ scStatus = "none"
  /\ scEnabled = 0
  /\ scReauth = 0
  /\ scHealth = "none"
  /\ scFullState = "none"
  /\ scIncState = "none"
  /\ scIncremental = FALSE
  /\ scDisabled = FALSE
  /\ scFailed = "unknown"
  /\ scActiveFailure = TRUE
  /\ scStageState = "failing"
  /\ scPartial = FALSE
  /\ scCompleted = "none"
  /\ scIncActiveFailure = FALSE
  /\ scIncFailed = "none"
  /\ scApproval = "none"
  /\ scVerified = FALSE
  /\ scScopesOK = FALSE
  /\ scHasAuthorized = FALSE
  )

ProbeAwaitingKept == ~(
  /\ component = "sched"
  /\ scPhase = "awaiting_kept"
  /\ scCase = "awaiting_untouched_by_verified"
  /\ scRuns = 0
  /\ scMode = "none"
  /\ scPruned = FALSE
  /\ scKick = FALSE
  /\ scClean = FALSE
  /\ scCursor = 0
  /\ scNext = 0
  /\ scMore = FALSE
  /\ scPages = 0
  /\ scStatus = "none"
  /\ scEnabled = 0
  /\ scReauth = 0
  /\ scHealth = "none"
  /\ scFullState = "none"
  /\ scIncState = "none"
  /\ scIncremental = FALSE
  /\ scDisabled = FALSE
  /\ scFailed = "none"
  /\ scActiveFailure = FALSE
  /\ scStageState = "none"
  /\ scPartial = FALSE
  /\ scCompleted = "none"
  /\ scIncActiveFailure = FALSE
  /\ scIncFailed = "none"
  /\ scApproval = "awaiting"
  /\ scVerified = TRUE
  /\ scScopesOK = TRUE
  /\ scHasAuthorized = TRUE
  )

ProbeCallbackWrongOwner == ~(
  /\ component = "auth"
  /\ auPhase = "callback_wrong_owner"
  /\ auCase = "scoped_grant_wrong_owner_dropped"
  /\ auPending = FALSE
  /\ auExpired = FALSE
  /\ auAccepted = FALSE
  /\ auBound = FALSE
  /\ auPollResult = "none"
  /\ auInterval = 0
  /\ auScope = "none"
  /\ auGrantScopes = "none"
  /\ auNeedsReauth = FALSE
  /\ auTokenOK = FALSE
  /\ auLinkShared = FALSE
  /\ auWaiters = 0
  /\ auKept = FALSE
  /\ auEnabled = FALSE
  /\ auPolling = FALSE
  /\ auReg = "none"
  /\ auRegPending = FALSE
  /\ auRegInterval = 0
  /\ auRegTerminal = FALSE
  /\ auAppID = "none"
  /\ auRegion = "none"
  /\ auApproval = "none"
  /\ auScopedGrant = TRUE
  /\ auHasRun = FALSE
  )

ProbePollSlowDown == ~(
  /\ component = "auth"
  /\ auPhase = "poll_slowdown"
  /\ auCase = "device_slowdown_interval_grows"
  /\ auPending = TRUE
  /\ auExpired = FALSE
  /\ auAccepted = FALSE
  /\ auBound = FALSE
  /\ auPollResult = "slowdown"
  /\ auInterval = 10
  /\ auScope = "none"
  /\ auGrantScopes = "none"
  /\ auNeedsReauth = FALSE
  /\ auTokenOK = FALSE
  /\ auLinkShared = FALSE
  /\ auWaiters = 0
  /\ auKept = FALSE
  /\ auEnabled = FALSE
  /\ auPolling = FALSE
  /\ auReg = "none"
  /\ auRegPending = FALSE
  /\ auRegInterval = 0
  /\ auRegTerminal = FALSE
  /\ auAppID = "none"
  /\ auRegion = "none"
  /\ auApproval = "none"
  /\ auScopedGrant = FALSE
  /\ auHasRun = FALSE
  )

ProbePollDone == ~(
  /\ component = "auth"
  /\ auPhase = "poll_done"
  /\ auCase = "device_done_adopted"
  /\ auPending = FALSE
  /\ auExpired = FALSE
  /\ auAccepted = FALSE
  /\ auBound = TRUE
  /\ auPollResult = "done"
  /\ auInterval = 0
  /\ auScope = "none"
  /\ auGrantScopes = "none"
  /\ auNeedsReauth = FALSE
  /\ auTokenOK = FALSE
  /\ auLinkShared = FALSE
  /\ auWaiters = 0
  /\ auKept = FALSE
  /\ auEnabled = TRUE
  /\ auPolling = FALSE
  /\ auReg = "none"
  /\ auRegPending = FALSE
  /\ auRegInterval = 0
  /\ auRegTerminal = FALSE
  /\ auAppID = "none"
  /\ auRegion = "none"
  /\ auApproval = "none"
  /\ auScopedGrant = FALSE
  /\ auHasRun = FALSE
  )

ProbeAskJoined == ~(
  /\ component = "auth"
  /\ auPhase = "ask_joined"
  /\ auCase = "covered_pending_ask_joined"
  /\ auPending = TRUE
  /\ auExpired = FALSE
  /\ auAccepted = FALSE
  /\ auBound = FALSE
  /\ auPollResult = "none"
  /\ auInterval = 0
  /\ auScope = "none"
  /\ auGrantScopes = "none"
  /\ auNeedsReauth = FALSE
  /\ auTokenOK = FALSE
  /\ auLinkShared = TRUE
  /\ auWaiters = 2
  /\ auKept = FALSE
  /\ auEnabled = FALSE
  /\ auPolling = TRUE
  /\ auReg = "none"
  /\ auRegPending = FALSE
  /\ auRegInterval = 0
  /\ auRegTerminal = FALSE
  /\ auAppID = "none"
  /\ auRegion = "none"
  /\ auApproval = "none"
  /\ auScopedGrant = FALSE
  /\ auHasRun = FALSE
  )

ProbeAskReplaced == ~(
  /\ component = "auth"
  /\ auPhase = "ask_replaced"
  /\ auCase = "covering_ask_replaces_older_moves_waiters"
  /\ auPending = TRUE
  /\ auExpired = FALSE
  /\ auAccepted = FALSE
  /\ auBound = FALSE
  /\ auPollResult = "none"
  /\ auInterval = 0
  /\ auScope = "none"
  /\ auGrantScopes = "none"
  /\ auNeedsReauth = FALSE
  /\ auTokenOK = FALSE
  /\ auLinkShared = FALSE
  /\ auWaiters = 3
  /\ auKept = FALSE
  /\ auEnabled = FALSE
  /\ auPolling = TRUE
  /\ auReg = "none"
  /\ auRegPending = FALSE
  /\ auRegInterval = 0
  /\ auRegTerminal = FALSE
  /\ auAppID = "none"
  /\ auRegion = "none"
  /\ auApproval = "none"
  /\ auScopedGrant = FALSE
  /\ auHasRun = FALSE
  )

ProbeAskNotCovered == ~(
  /\ component = "auth"
  /\ auPhase = "ask_not_covered"
  /\ auCase = "incomplete_scope_set_not_shared"
  /\ auPending = TRUE
  /\ auExpired = FALSE
  /\ auAccepted = FALSE
  /\ auBound = FALSE
  /\ auPollResult = "none"
  /\ auInterval = 0
  /\ auScope = "none"
  /\ auGrantScopes = "none"
  /\ auNeedsReauth = FALSE
  /\ auTokenOK = FALSE
  /\ auLinkShared = FALSE
  /\ auWaiters = 1
  /\ auKept = FALSE
  /\ auEnabled = FALSE
  /\ auPolling = TRUE
  /\ auReg = "none"
  /\ auRegPending = FALSE
  /\ auRegInterval = 0
  /\ auRegTerminal = FALSE
  /\ auAppID = "none"
  /\ auRegion = "none"
  /\ auApproval = "none"
  /\ auScopedGrant = FALSE
  /\ auHasRun = FALSE
  )

ProbeAskDone == ~(
  /\ component = "auth"
  /\ auPhase = "ask_done"
  /\ auCase = "owner_authorized_not_daily_synced"
  /\ auPending = FALSE
  /\ auExpired = FALSE
  /\ auAccepted = FALSE
  /\ auBound = FALSE
  /\ auPollResult = "none"
  /\ auInterval = 0
  /\ auScope = "none"
  /\ auGrantScopes = "none"
  /\ auNeedsReauth = FALSE
  /\ auTokenOK = FALSE
  /\ auLinkShared = FALSE
  /\ auWaiters = 0
  /\ auKept = TRUE
  /\ auEnabled = FALSE
  /\ auPolling = FALSE
  /\ auReg = "none"
  /\ auRegPending = FALSE
  /\ auRegInterval = 0
  /\ auRegTerminal = FALSE
  /\ auAppID = "none"
  /\ auRegion = "none"
  /\ auApproval = "none"
  /\ auScopedGrant = FALSE
  /\ auHasRun = FALSE
  )

ProbeAskStopped == ~(
  /\ component = "auth"
  /\ auPhase = "ask_stopped"
  /\ auCase = "last_waiter_stops_polling_keeps_pending"
  /\ auPending = TRUE
  /\ auExpired = FALSE
  /\ auAccepted = FALSE
  /\ auBound = FALSE
  /\ auPollResult = "none"
  /\ auInterval = 0
  /\ auScope = "none"
  /\ auGrantScopes = "none"
  /\ auNeedsReauth = FALSE
  /\ auTokenOK = FALSE
  /\ auLinkShared = FALSE
  /\ auWaiters = 0
  /\ auKept = FALSE
  /\ auEnabled = FALSE
  /\ auPolling = FALSE
  /\ auReg = "none"
  /\ auRegPending = FALSE
  /\ auRegInterval = 0
  /\ auRegTerminal = FALSE
  /\ auAppID = "none"
  /\ auRegion = "none"
  /\ auApproval = "none"
  /\ auScopedGrant = FALSE
  /\ auHasRun = FALSE
  )

ProbeRegDone == ~(
  /\ component = "auth"
  /\ auPhase = "reg_done"
  /\ auCase = "registration_done_app_ready"
  /\ auPending = FALSE
  /\ auExpired = FALSE
  /\ auAccepted = FALSE
  /\ auBound = FALSE
  /\ auPollResult = "none"
  /\ auInterval = 0
  /\ auScope = "none"
  /\ auGrantScopes = "none"
  /\ auNeedsReauth = FALSE
  /\ auTokenOK = FALSE
  /\ auLinkShared = FALSE
  /\ auWaiters = 0
  /\ auKept = FALSE
  /\ auEnabled = FALSE
  /\ auPolling = FALSE
  /\ auReg = "done"
  /\ auRegPending = FALSE
  /\ auRegInterval = 5
  /\ auRegTerminal = FALSE
  /\ auAppID = "app1"
  /\ auRegion = "feishu"
  /\ auApproval = "ready"
  /\ auScopedGrant = FALSE
  /\ auHasRun = FALSE
  )

ProbeRegFailedKept == ~(
  /\ component = "auth"
  /\ auPhase = "reg_failed_kept"
  /\ auCase = "terminal_failure_kept_until_restart"
  /\ auPending = FALSE
  /\ auExpired = FALSE
  /\ auAccepted = FALSE
  /\ auBound = FALSE
  /\ auPollResult = "none"
  /\ auInterval = 0
  /\ auScope = "none"
  /\ auGrantScopes = "none"
  /\ auNeedsReauth = FALSE
  /\ auTokenOK = FALSE
  /\ auLinkShared = FALSE
  /\ auWaiters = 0
  /\ auKept = FALSE
  /\ auEnabled = FALSE
  /\ auPolling = FALSE
  /\ auReg = "failed"
  /\ auRegPending = TRUE
  /\ auRegInterval = 5
  /\ auRegTerminal = TRUE
  /\ auAppID = "none"
  /\ auRegion = "feishu"
  /\ auApproval = "none"
  /\ auScopedGrant = FALSE
  /\ auHasRun = FALSE
  )

ProbeHandOverLostTenure == ~(
  /\ component = "tenure"
  /\ tnPhase = "refused"
  /\ tnCase = "not_owner"
  /\ tnOwner = "extension"
  /\ tnGen = 1
  /\ tnHeld = FALSE
  /\ tnExtRunning = TRUE
  /\ tnAccounts = 0
  /\ tnDigestOK = TRUE
  /\ tnRemoved = FALSE
  /\ tnMsgSeq = 0
  /\ tnToldGen = 0
  /\ tnToldSeq = 0
  /\ tnBaseSeq = 0
  /\ tnEmitted = 0
  /\ tnRunState = "none"
  /\ tnRunGen = 0
  /\ tnCommitted = FALSE
  /\ tnHostHealth = "ok"
  /\ tnRunHealth = "ok"
  /\ tnHealthAfter = "ok"
  /\ tnChatAt = 0
  /\ tnFullAt = 0
  /\ tnFollowOrder = "none"
  /\ tnFollowed = FALSE
  /\ tnSeqVal = 1
  /\ tnSeqCalled = FALSE
  /\ tnTheirsSeq = 0
  )

ProbeTakeBackSeqOurs0Theirs1 == ~(
  /\ component = "tenure"
  /\ tnPhase = "taken_back"
  /\ tnCase = "takeback_committed"
  /\ tnOwner = "builtin"
  /\ tnGen = 2
  /\ tnHeld = FALSE
  /\ tnExtRunning = TRUE
  /\ tnAccounts = 0
  /\ tnDigestOK = TRUE
  /\ tnRemoved = FALSE
  /\ tnMsgSeq = 0
  /\ tnToldGen = 1
  /\ tnToldSeq = 0
  /\ tnBaseSeq = 0
  /\ tnEmitted = 0
  /\ tnRunState = "none"
  /\ tnRunGen = 0
  /\ tnCommitted = FALSE
  /\ tnHostHealth = "ok"
  /\ tnRunHealth = "ok"
  /\ tnHealthAfter = "ok"
  /\ tnChatAt = 0
  /\ tnFullAt = 0
  /\ tnFollowOrder = "none"
  /\ tnFollowed = FALSE
  /\ tnSeqVal = 1
  /\ tnSeqCalled = TRUE
  /\ tnTheirsSeq = 1
  )

ProbeDeleteWhileRunningCommitRefused == ~(
  /\ component = "runtime"
  /\ rtPhase = "deleting_run_refused"
  /\ rtCase = "revoked_commit_refused_while_deleting"
  /\ rtMode = "full"
  /\ rtActiveRuns = 0
  /\ rtHeld = FALSE
  /\ rtRevoked = TRUE
  /\ rtGen = 1
  /\ rtRunGen = 0
  /\ rtPendingDelete = TRUE
  /\ rtRefreshActive = 0
  /\ rtCursors = "present"
  /\ rtCommitRefused = TRUE
  /\ rtHealth = "ok"
  /\ rtBinding = "removed"
  /\ rtDropped = FALSE
  /\ rtCommitMu = "free"
  )

ProbeDeleteWhileRunningForgetRefused == ~(
  /\ component = "runtime"
  /\ rtPhase = "refused"
  /\ rtCase = "revoked_commit_refused_after_delete"
  /\ rtMode = "full"
  /\ rtActiveRuns = 0
  /\ rtHeld = FALSE
  /\ rtRevoked = TRUE
  /\ rtGen = 1
  /\ rtRunGen = 0
  /\ rtPendingDelete = FALSE
  /\ rtRefreshActive = 0
  /\ rtCursors = "deleted"
  /\ rtCommitRefused = TRUE
  /\ rtHealth = "ok"
  /\ rtBinding = "removed"
  /\ rtDropped = FALSE
  /\ rtCommitMu = "free"
  )

ProbeDeleteWhileRunningDropped == ~(
  /\ component = "runtime"
  /\ rtPhase = "dropped"
  /\ rtCase = "runtime_dropped"
  /\ rtMode = "full"
  /\ rtActiveRuns = 0
  /\ rtHeld = FALSE
  /\ rtRevoked = TRUE
  /\ rtGen = 1
  /\ rtRunGen = 0
  /\ rtPendingDelete = FALSE
  /\ rtRefreshActive = 0
  /\ rtCursors = "deleted"
  /\ rtCommitRefused = TRUE
  /\ rtHealth = "ok"
  /\ rtBinding = "removed"
  /\ rtDropped = TRUE
  /\ rtCommitMu = "free"
  )

ProbeReauthorizedAfterDeleteDrop == ~(
  /\ component = "runtime"
  /\ rtPhase = "idle"
  /\ rtCase = "reauthorized_after_drop"
  /\ rtMode = "none"
  /\ rtActiveRuns = 0
  /\ rtHeld = FALSE
  /\ rtRevoked = FALSE
  /\ rtGen = 0
  /\ rtRunGen = 0
  /\ rtPendingDelete = FALSE
  /\ rtRefreshActive = 0
  /\ rtCursors = "present"
  /\ rtCommitRefused = FALSE
  /\ rtHealth = "ok"
  /\ rtBinding = "present"
  /\ rtDropped = FALSE
  /\ rtCommitMu = "free"
  )

ProbePruneNotDueDueBoth == ~(
  /\ component = "sched"
  /\ scPhase = "due_both"
  /\ scCase = "full_before_im_priority"
  /\ scRuns = 1
  /\ scMode = "full"
  /\ scPruned = FALSE
  /\ scKick = FALSE
  /\ scClean = FALSE
  /\ scCursor = 0
  /\ scNext = 0
  /\ scMore = FALSE
  /\ scPages = 0
  /\ scStatus = "none"
  /\ scEnabled = 0
  /\ scReauth = 0
  /\ scHealth = "none"
  /\ scFullState = "none"
  /\ scIncState = "none"
  /\ scIncremental = FALSE
  /\ scDisabled = FALSE
  /\ scFailed = "none"
  /\ scActiveFailure = FALSE
  /\ scStageState = "none"
  /\ scPartial = FALSE
  /\ scCompleted = "none"
  /\ scIncActiveFailure = FALSE
  /\ scIncFailed = "none"
  /\ scApproval = "none"
  /\ scVerified = FALSE
  /\ scScopesOK = FALSE
  /\ scHasAuthorized = FALSE
  )

ProbePruneErrorDueFull == ~(
  /\ component = "sched"
  /\ scPhase = "due_full"
  /\ scCase = "full_due"
  /\ scRuns = 1
  /\ scMode = "full"
  /\ scPruned = FALSE
  /\ scKick = FALSE
  /\ scClean = FALSE
  /\ scCursor = 0
  /\ scNext = 0
  /\ scMore = FALSE
  /\ scPages = 0
  /\ scStatus = "none"
  /\ scEnabled = 0
  /\ scReauth = 0
  /\ scHealth = "none"
  /\ scFullState = "none"
  /\ scIncState = "none"
  /\ scIncremental = FALSE
  /\ scDisabled = FALSE
  /\ scFailed = "none"
  /\ scActiveFailure = FALSE
  /\ scStageState = "none"
  /\ scPartial = FALSE
  /\ scCompleted = "none"
  /\ scIncActiveFailure = FALSE
  /\ scIncFailed = "none"
  /\ scApproval = "none"
  /\ scVerified = FALSE
  /\ scScopesOK = FALSE
  /\ scHasAuthorized = FALSE
  )

ProbeDueBothCleanKick == ~(
  /\ component = "sched"
  /\ scPhase = "run_clean_kicked"
  /\ scCase = "clean_run_kicks_kb"
  /\ scRuns = 1
  /\ scMode = "full"
  /\ scPruned = FALSE
  /\ scKick = TRUE
  /\ scClean = TRUE
  /\ scCursor = 0
  /\ scNext = 0
  /\ scMore = FALSE
  /\ scPages = 0
  /\ scStatus = "none"
  /\ scEnabled = 0
  /\ scReauth = 0
  /\ scHealth = "none"
  /\ scFullState = "none"
  /\ scIncState = "none"
  /\ scIncremental = FALSE
  /\ scDisabled = FALSE
  /\ scFailed = "none"
  /\ scActiveFailure = FALSE
  /\ scStageState = "none"
  /\ scPartial = FALSE
  /\ scCompleted = "none"
  /\ scIncActiveFailure = FALSE
  /\ scIncFailed = "none"
  /\ scApproval = "none"
  /\ scVerified = FALSE
  /\ scScopesOK = FALSE
  /\ scHasAuthorized = FALSE
  )

ProbeDegradedNoAuth == ~(
  /\ component = "sched"
  /\ scPhase = "degraded_noauth"
  /\ scCase = "degraded_kept_without_authorized_binding"
  /\ scRuns = 0
  /\ scMode = "none"
  /\ scPruned = FALSE
  /\ scKick = FALSE
  /\ scClean = FALSE
  /\ scCursor = 0
  /\ scNext = 0
  /\ scMore = FALSE
  /\ scPages = 0
  /\ scStatus = "none"
  /\ scEnabled = 0
  /\ scReauth = 0
  /\ scHealth = "none"
  /\ scFullState = "none"
  /\ scIncState = "none"
  /\ scIncremental = FALSE
  /\ scDisabled = FALSE
  /\ scFailed = "none"
  /\ scActiveFailure = FALSE
  /\ scStageState = "none"
  /\ scPartial = FALSE
  /\ scCompleted = "none"
  /\ scIncActiveFailure = FALSE
  /\ scIncFailed = "none"
  /\ scApproval = "degraded"
  /\ scVerified = FALSE
  /\ scScopesOK = FALSE
  /\ scHasAuthorized = FALSE
  )

ProbeCallbackOK == ~(
  /\ component = "auth"
  /\ auPhase = "callback_ok"
  /\ auCase = "adopted_browser_callback"
  /\ auPending = FALSE
  /\ auExpired = FALSE
  /\ auAccepted = TRUE
  /\ auBound = FALSE
  /\ auPollResult = "none"
  /\ auInterval = 0
  /\ auScope = "none"
  /\ auGrantScopes = "none"
  /\ auNeedsReauth = FALSE
  /\ auTokenOK = FALSE
  /\ auLinkShared = FALSE
  /\ auWaiters = 0
  /\ auKept = FALSE
  /\ auEnabled = TRUE
  /\ auPolling = FALSE
  /\ auReg = "none"
  /\ auRegPending = FALSE
  /\ auRegInterval = 0
  /\ auRegTerminal = FALSE
  /\ auAppID = "none"
  /\ auRegion = "none"
  /\ auApproval = "none"
  /\ auScopedGrant = FALSE
  /\ auHasRun = FALSE
  )

ProbeAskStarted == ~(
  /\ component = "auth"
  /\ auPhase = "ask_started"
  /\ auCase = "owner_ask_started"
  /\ auPending = TRUE
  /\ auExpired = FALSE
  /\ auAccepted = FALSE
  /\ auBound = FALSE
  /\ auPollResult = "none"
  /\ auInterval = 0
  /\ auScope = "none"
  /\ auGrantScopes = "none"
  /\ auNeedsReauth = FALSE
  /\ auTokenOK = FALSE
  /\ auLinkShared = FALSE
  /\ auWaiters = 1
  /\ auKept = FALSE
  /\ auEnabled = FALSE
  /\ auPolling = TRUE
  /\ auReg = "none"
  /\ auRegPending = FALSE
  /\ auRegInterval = 0
  /\ auRegTerminal = FALSE
  /\ auAppID = "none"
  /\ auRegion = "none"
  /\ auApproval = "none"
  /\ auScopedGrant = FALSE
  /\ auHasRun = FALSE
  )

ProbeAskWrongOwner == ~(
  /\ component = "auth"
  /\ auPhase = "ask_wrong_owner"
  /\ auCase = "other_owner_grant_not_kept"
  /\ auPending = FALSE
  /\ auExpired = FALSE
  /\ auAccepted = FALSE
  /\ auBound = FALSE
  /\ auPollResult = "none"
  /\ auInterval = 0
  /\ auScope = "none"
  /\ auGrantScopes = "none"
  /\ auNeedsReauth = FALSE
  /\ auTokenOK = FALSE
  /\ auLinkShared = FALSE
  /\ auWaiters = 0
  /\ auKept = FALSE
  /\ auEnabled = FALSE
  /\ auPolling = FALSE
  /\ auReg = "none"
  /\ auRegPending = FALSE
  /\ auRegInterval = 0
  /\ auRegTerminal = FALSE
  /\ auAppID = "none"
  /\ auRegion = "none"
  /\ auApproval = "none"
  /\ auScopedGrant = FALSE
  /\ auHasRun = FALSE
  )

ProbeAdoptNewEnabled == ~(
  /\ component = "auth"
  /\ auPhase = "adopt_new_enabled"
  /\ auCase = "adopted_new_enabled"
  /\ auPending = FALSE
  /\ auExpired = FALSE
  /\ auAccepted = FALSE
  /\ auBound = TRUE
  /\ auPollResult = "none"
  /\ auInterval = 0
  /\ auScope = "none"
  /\ auGrantScopes = "none"
  /\ auNeedsReauth = FALSE
  /\ auTokenOK = FALSE
  /\ auLinkShared = FALSE
  /\ auWaiters = 0
  /\ auKept = FALSE
  /\ auEnabled = TRUE
  /\ auPolling = FALSE
  /\ auReg = "none"
  /\ auRegPending = FALSE
  /\ auRegInterval = 0
  /\ auRegTerminal = FALSE
  /\ auAppID = "none"
  /\ auRegion = "none"
  /\ auApproval = "none"
  /\ auScopedGrant = FALSE
  /\ auHasRun = FALSE
  )

ProbeAdoptNeverRunEnabled == ~(
  /\ component = "auth"
  /\ auPhase = "adopt_never_run_enabled"
  /\ auCase = "disabled_never_run_reenabled"
  /\ auPending = FALSE
  /\ auExpired = FALSE
  /\ auAccepted = FALSE
  /\ auBound = TRUE
  /\ auPollResult = "none"
  /\ auInterval = 0
  /\ auScope = "none"
  /\ auGrantScopes = "none"
  /\ auNeedsReauth = FALSE
  /\ auTokenOK = FALSE
  /\ auLinkShared = FALSE
  /\ auWaiters = 0
  /\ auKept = FALSE
  /\ auEnabled = TRUE
  /\ auPolling = FALSE
  /\ auReg = "none"
  /\ auRegPending = FALSE
  /\ auRegInterval = 0
  /\ auRegTerminal = FALSE
  /\ auAppID = "none"
  /\ auRegion = "none"
  /\ auApproval = "none"
  /\ auScopedGrant = FALSE
  /\ auHasRun = FALSE
  )

ProbeAdoptAlreadyRunDisabled == ~(
  /\ component = "auth"
  /\ auPhase = "adopt_already_run_disabled"
  /\ auCase = "disabled_already_run_not_reenabled"
  /\ auPending = FALSE
  /\ auExpired = FALSE
  /\ auAccepted = FALSE
  /\ auBound = TRUE
  /\ auPollResult = "none"
  /\ auInterval = 0
  /\ auScope = "none"
  /\ auGrantScopes = "none"
  /\ auNeedsReauth = FALSE
  /\ auTokenOK = FALSE
  /\ auLinkShared = FALSE
  /\ auWaiters = 0
  /\ auKept = FALSE
  /\ auEnabled = FALSE
  /\ auPolling = FALSE
  /\ auReg = "none"
  /\ auRegPending = FALSE
  /\ auRegInterval = 0
  /\ auRegTerminal = FALSE
  /\ auAppID = "none"
  /\ auRegion = "none"
  /\ auApproval = "none"
  /\ auScopedGrant = FALSE
  /\ auHasRun = TRUE
  )

(* PROBES_END *)
====
