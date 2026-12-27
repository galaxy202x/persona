------------------------------ MODULE ScheduleRuntimeU1 ------------------------------
(* Bounded TLA+ model of the scheduled-task runtime and DST next-fire state
   machine in server/internal/assistant/schedule (issue #40625, Wave 7).

   The model selects one of five disjoint components in Init so the bounded
   state space is the sum of the machines rather than their product:

     lifecycle  planDue / Started / DisabledTransition / editTask / Rearm /
                scheduled wait claim / dispatchKernel permission / DeleteTaskFrom /
                RunTaskNow (once completion, interval re-arm, claim and fire
                exclusivity, pause/resume/delete/manual-run fencing)
     retry      schedulebackoff.Apply / Active / Delay / ClampNext and
                RetryCancelled (deterministic backoff and automatic retry
                cancellation across delete, pause/resume, re-arm, newer run)
     cas        mergeTasksDelta / mergeRunsDelta revision CAS and
                verifyDispatch / commitDue stale rejection
     settle     ScheduleRun.settle / recordedPhase / phaseOvertaken terminal
                phase progression and immutability
     calendar   Task.Next daily/cron next-fire around spring-forward and
                fall-back transitions (daily once, skipped-time shift,
                repeated hour first pass)

   Strict = TRUE models the current Go guards. Strict = FALSE is the ablation
   that lets a stale claimed occurrence fire after a manual run moved the
   occurrence-start anchor and must be caught by TLC.

   Time is abstracted to bounded integer slots. No wall-clock timer, SQL
   transaction or goroutine interleaving is modeled. *)

EXTENDS Naturals, FiniteSets, TLC

CONSTANT Strict

VARIABLES
  component,
  (* lifecycle *)
  lClock, lRepeat, lEnabled, lDeleted, lAt, lLastRun, lPhase, lOccurrence,
  lClaimedSet, lFiredSet, lClaimCount, lFiredCount, lPlanAnchor, lPlanAt,
  (* retry *)
  rClock, rRepeat, rEnabled, rDeleted, rFails, rBackoffUntil, rFailClock,
  rAdmitted, rAdmittedAt, rRetryState, rRetries, rFailures, rLaterRunAt,
  rLaterEvidence, rLaterProven,
  (* cas *)
  cStoreRev, cWriterRev, cWrites, cStoreTitle, cBaseTitle, cStoreStatus,
  cBaseStatus, cTargetStatus, cTitleEdited, cStaleMerges, cLoaded,
  cStaleRejects,
  (* settle *)
  sPhase, sSeen,
  (* calendar *)
  kZone, kMode, kRule, kLastFire, kNextFire, kFireCount, kFiredSlots,
  kFiredDays

vars == <<component,
          lClock, lRepeat, lEnabled, lDeleted, lAt, lLastRun, lPhase,
          lOccurrence, lClaimedSet, lFiredSet, lClaimCount, lFiredCount,
          lPlanAnchor, lPlanAt,
          rClock, rRepeat, rEnabled, rDeleted, rFails, rBackoffUntil,
          rFailClock, rAdmitted, rAdmittedAt, rRetryState, rRetries,
          rFailures, rLaterRunAt, rLaterEvidence, rLaterProven,
          cStoreRev, cWriterRev, cWrites, cStoreTitle, cBaseTitle, cStoreStatus,
          cBaseStatus, cTargetStatus, cTitleEdited, cStaleMerges, cLoaded,
          cStaleRejects,
          sPhase, sSeen,
          kZone, kMode, kRule, kLastFire, kNextFire, kFireCount, kFiredSlots,
          kFiredDays>>

(* ---------------------------------------------------------------------------
   Neutral component states and frame operators
   --------------------------------------------------------------------------- *)

LNeutral ==
  /\ lClock = 0 /\ lRepeat = "interval" /\ lEnabled = FALSE
  /\ lDeleted = FALSE /\ lAt = 0 /\ lLastRun = 0 /\ lPhase = "idle"
  /\ lOccurrence = 0 /\ lClaimedSet = {} /\ lFiredSet = {}
  /\ lClaimCount = 0 /\ lFiredCount = 0 /\ lPlanAnchor = 0 /\ lPlanAt = 0

RNeutral ==
  /\ rClock = 0 /\ rRepeat = "interval" /\ rEnabled = FALSE
  /\ rDeleted = FALSE /\ rFails = 0 /\ rBackoffUntil = 0 /\ rFailClock = 0
  /\ rAdmitted = FALSE /\ rAdmittedAt = 0 /\ rRetryState = "none"
  /\ rRetries = 0 /\ rFailures = 0 /\ rLaterRunAt = 0
  /\ rLaterEvidence = "none" /\ rLaterProven = FALSE

CNeutral ==
  /\ cStoreRev = 0 /\ cWriterRev = 0 /\ cWrites = 0
  /\ cStoreTitle = "v1" /\ cBaseTitle = "v1"
  /\ cStoreStatus = "none" /\ cBaseStatus = "none"
  /\ cTargetStatus = "none" /\ cTitleEdited = FALSE
  /\ cStaleMerges = 0 /\ cLoaded = TRUE /\ cStaleRejects = 0

SNeutral ==
  /\ sPhase = "accepted" /\ sSeen = {}

KNeutral ==
  /\ kZone = "UTC" /\ kMode = "plain" /\ kRule = "daily"
  /\ kLastFire = 0 /\ kNextFire = 0 /\ kFireCount = 0
  /\ kFiredSlots = {} /\ kFiredDays = {}

FrameLifecycle ==
  /\ lClock' = lClock /\ lRepeat' = lRepeat /\ lEnabled' = lEnabled
  /\ lDeleted' = lDeleted /\ lAt' = lAt /\ lLastRun' = lLastRun
  /\ lPhase' = lPhase /\ lOccurrence' = lOccurrence
  /\ lClaimedSet' = lClaimedSet /\ lFiredSet' = lFiredSet
  /\ lClaimCount' = lClaimCount /\ lFiredCount' = lFiredCount
  /\ lPlanAnchor' = lPlanAnchor /\ lPlanAt' = lPlanAt

FrameRetry ==
  /\ rClock' = rClock /\ rRepeat' = rRepeat /\ rEnabled' = rEnabled
  /\ rDeleted' = rDeleted /\ rFails' = rFails
  /\ rBackoffUntil' = rBackoffUntil /\ rFailClock' = rFailClock
  /\ rAdmitted' = rAdmitted /\ rAdmittedAt' = rAdmittedAt
  /\ rRetryState' = rRetryState /\ rRetries' = rRetries
  /\ rFailures' = rFailures /\ rLaterRunAt' = rLaterRunAt
  /\ rLaterEvidence' = rLaterEvidence /\ rLaterProven' = rLaterProven

FrameCAS ==
  /\ cStoreRev' = cStoreRev /\ cWriterRev' = cWriterRev
  /\ cWrites' = cWrites /\ cStoreTitle' = cStoreTitle
  /\ cBaseTitle' = cBaseTitle /\ cStoreStatus' = cStoreStatus
  /\ cBaseStatus' = cBaseStatus /\ cTargetStatus' = cTargetStatus
  /\ cTitleEdited' = cTitleEdited /\ cStaleMerges' = cStaleMerges
  /\ cLoaded' = cLoaded /\ cStaleRejects' = cStaleRejects

FrameSettle ==
  /\ sPhase' = sPhase /\ sSeen' = sSeen

FrameCalendar ==
  /\ kZone' = kZone /\ kMode' = kMode /\ kRule' = kRule
  /\ kLastFire' = kLastFire /\ kNextFire' = kNextFire
  /\ kFireCount' = kFireCount /\ kFiredSlots' = kFiredSlots
  /\ kFiredDays' = kFiredDays

FramesExceptLifecycle ==
  /\ component' = component
  /\ FrameRetry /\ FrameCAS /\ FrameSettle /\ FrameCalendar
FramesExceptRetry ==
  /\ component' = component
  /\ FrameLifecycle /\ FrameCAS /\ FrameSettle /\ FrameCalendar
FramesExceptCAS ==
  /\ component' = component
  /\ FrameLifecycle /\ FrameRetry /\ FrameSettle /\ FrameCalendar
FramesExceptSettle ==
  /\ component' = component
  /\ FrameLifecycle /\ FrameRetry /\ FrameCAS /\ FrameCalendar
FramesExceptCalendar ==
  /\ component' = component
  /\ FrameLifecycle /\ FrameRetry /\ FrameCAS /\ FrameSettle

(* ---------------------------------------------------------------------------
   Pure specification helpers mirroring production rules
   --------------------------------------------------------------------------- *)

Min(a, b) == IF a <= b THEN a ELSE b

LModeOk(rep, en) == IF rep = "once" THEN ~en ELSE en

LIntervalNext(at, now) == IF at + 1 > now THEN at + 1 ELSE now + 1

RBackoffDelay(n) == IF n <= 1 THEN 1 ELSE 2

RetryLaterBlocks ==
  rLaterProven \* true once any proving newer row followed the failure

KDay(rule, slot) ==
  IF rule = "daily"
  THEN (CASE slot = 2 -> 1
             [] slot = 3 -> 2
             [] slot = 4 -> 3
             [] OTHER -> 0)
  ELSE 0

KSlotValid(mode, slot) ==
  /\ slot \in 1..4
  /\ (slot /= 4 \/ mode = "plain")

(* ---------------------------------------------------------------------------
   Init
   --------------------------------------------------------------------------- *)

LifecycleInit ==
  /\ lClock = 0
  /\ lRepeat \in {"once", "interval"}
  /\ lEnabled = TRUE
  /\ lDeleted = FALSE
  /\ lAt = 1
  /\ lLastRun = 0
  /\ lPhase = "idle"
  /\ lOccurrence = 0
  /\ lClaimedSet = {}
  /\ lFiredSet = {}
  /\ lClaimCount = 0
  /\ lFiredCount = 0
  /\ lPlanAnchor = 0
  /\ lPlanAt = 0

RetryInit ==
  /\ rClock = 0
  /\ rRepeat \in {"once", "interval"}
  /\ rEnabled = TRUE
  /\ rDeleted = FALSE
  /\ rFails = 0
  /\ rBackoffUntil = 0
  /\ rFailClock = 0
  /\ rAdmitted = FALSE
  /\ rAdmittedAt = 0
  /\ rRetryState = "none"
  /\ rRetries = 0
  /\ rFailures = 0
  /\ rLaterRunAt = 0
  /\ rLaterEvidence = "none"
  /\ rLaterProven = FALSE

CASInit ==
  CNeutral

SettleInit ==
  SNeutral

CalendarInit ==
  /\ kZone \in {"America/New_York", "Europe/London", "Australia/Sydney",
                "Asia/Shanghai", "UTC"}
  /\ kMode \in {"plain", "spring", "fall"}
  /\ (kZone \in {"Asia/Shanghai", "UTC"} => kMode = "plain")
  /\ kRule \in {"daily", "cron30"}
  /\ kLastFire = 0
  /\ kNextFire = 1
  /\ kFireCount = 0
  /\ kFiredSlots = {}
  /\ kFiredDays = {}

Init ==
  \/ /\ component = "lifecycle"
     /\ LifecycleInit /\ RNeutral /\ CNeutral /\ SNeutral /\ KNeutral
  \/ /\ component = "retry"
     /\ LNeutral /\ RetryInit /\ CNeutral /\ SNeutral /\ KNeutral
  \/ /\ component = "cas"
     /\ LNeutral /\ RNeutral /\ CASInit /\ SNeutral /\ KNeutral
  \/ /\ component = "settle"
     /\ LNeutral /\ RNeutral /\ CNeutral /\ SettleInit /\ KNeutral
  \/ /\ component = "calendar"
     /\ LNeutral /\ RNeutral /\ CNeutral /\ SNeutral /\ CalendarInit

(* ---------------------------------------------------------------------------
   Lifecycle component (planDue, claims, fire, settle, pause/resume/re-arm,
   delete, manual run, stale drop)
   --------------------------------------------------------------------------- *)

LTick ==
  /\ component = "lifecycle"
  /\ lClock < 3
  /\ lClock' = lClock + 1
  /\ UNCHANGED <<lRepeat, lEnabled, lDeleted, lAt, lLastRun, lPhase,
                  lOccurrence, lClaimedSet, lFiredSet, lClaimCount,
                  lFiredCount, lPlanAnchor, lPlanAt>>
  /\ FramesExceptLifecycle

LPlanDue ==
  /\ component = "lifecycle"
  /\ lEnabled
  /\ ~lDeleted
  /\ lPhase \in {"idle", "done", "failed"}
  /\ lAt <= lClock
  /\ lOccurrence < 2
  /\ lOccurrence' = lOccurrence + 1
  /\ lPhase' = "pending"
  /\ lLastRun' = lClock
  /\ lPlanAnchor' = lClock
  /\ lPlanAt' = lAt
  /\ lEnabled' = IF lRepeat = "once" THEN FALSE ELSE TRUE \* once admission consumes enabled
  /\ lAt' = IF lRepeat = "once" THEN lAt ELSE LIntervalNext(lAt, lClock) \* interval advances next fire
  /\ UNCHANGED <<lClock, lRepeat, lDeleted, lClaimedSet, lFiredSet,
                 lClaimCount, lFiredCount>>
  /\ FramesExceptLifecycle

LClaimOccurrence ==
  /\ component = "lifecycle"
  /\ lPhase = "pending" \* only one claim per planned occurrence
  /\ ~lDeleted
  /\ LModeOk(lRepeat, lEnabled)
  /\ lLastRun = lPlanAnchor
  /\ (lRepeat /= "once" \/ lAt = lPlanAt)
  /\ lPhase' = "claimed"
  /\ lClaimedSet' = lClaimedSet \cup {lOccurrence}
  /\ lClaimCount' = Min(3, lClaimCount + 1)
  /\ UNCHANGED <<lClock, lRepeat, lEnabled, lDeleted, lAt, lLastRun,
                 lOccurrence, lFiredSet, lFiredCount, lPlanAnchor, lPlanAt>>
  /\ FramesExceptLifecycle

LFireOccurrence ==
  /\ component = "lifecycle"
  /\ lPhase = "claimed"
  /\ lOccurrence \in lClaimedSet
  /\ lOccurrence \notin lFiredSet \* fire each claimed occurrence once
  /\ LModeOk(lRepeat, lEnabled) \* permission checks enabled and once mode
  /\ ~lDeleted
  /\ (~Strict \/ lLastRun = lPlanAnchor) \* strict occurrence-start anchor fence
  /\ (lRepeat /= "once" \/ lAt = lPlanAt)
  /\ lFiredSet' = lFiredSet \cup {lOccurrence}
  /\ lFiredCount' = Min(3, lFiredCount + 1)
  /\ UNCHANGED <<lClock, lRepeat, lEnabled, lDeleted, lAt, lLastRun, lPhase,
                 lOccurrence, lClaimedSet, lClaimCount, lPlanAnchor, lPlanAt>>
  /\ FramesExceptLifecycle

LSettleOK ==
  /\ component = "lifecycle"
  /\ lPhase = "claimed"
  /\ lOccurrence \in lFiredSet \* settle only a fired occurrence
  /\ lPhase' = "done"
  /\ UNCHANGED <<lClock, lRepeat, lEnabled, lDeleted, lAt, lLastRun,
                 lOccurrence, lClaimedSet, lFiredSet, lClaimCount,
                 lFiredCount, lPlanAnchor, lPlanAt>>
  /\ FramesExceptLifecycle

LSettleFail ==
  /\ component = "lifecycle"
  /\ lPhase = "claimed"
  /\ lOccurrence \in lFiredSet
  /\ lPhase' = "failed"
  /\ UNCHANGED <<lClock, lRepeat, lEnabled, lDeleted, lAt, lLastRun,
                 lOccurrence, lClaimedSet, lFiredSet, lClaimCount,
                 lFiredCount, lPlanAnchor, lPlanAt>>
  /\ FramesExceptLifecycle

LPause ==
  /\ component = "lifecycle"
  /\ lEnabled
  /\ ~lDeleted
  /\ ~(lPhase = "claimed" /\ lOccurrence \in lFiredSet)
  /\ lEnabled' = FALSE
  /\ UNCHANGED <<lClock, lRepeat, lDeleted, lAt, lLastRun, lPhase,
                 lOccurrence, lClaimedSet, lFiredSet, lClaimCount,
                 lFiredCount, lPlanAnchor, lPlanAt>>
  /\ FramesExceptLifecycle

LResume ==
  /\ component = "lifecycle"
  /\ ~lEnabled
  /\ ~lDeleted
  /\ ~(lPhase = "claimed" /\ lOccurrence \in lFiredSet)
  /\ (lRepeat = "interval"
      \/ (lRepeat = "once" /\ lLastRun = 0 /\ lPhase = "idle"))
  /\ lEnabled' = TRUE
  /\ UNCHANGED <<lClock, lRepeat, lDeleted, lAt, lLastRun, lPhase,
                 lOccurrence, lClaimedSet, lFiredSet, lClaimCount,
                 lFiredCount, lPlanAnchor, lPlanAt>>
  /\ FramesExceptLifecycle

LReArmOnce ==
  /\ component = "lifecycle"
  /\ lRepeat = "once"
  /\ ~lEnabled
  /\ ~lDeleted
  /\ lLastRun > 0
  /\ lPhase \in {"done", "failed"}
  /\ lOccurrence < 2
  /\ lClock < 3
  /\ lEnabled' = TRUE
  /\ lAt' = lClock + 1
  /\ lPhase' = "idle"
  /\ UNCHANGED <<lClock, lRepeat, lDeleted, lLastRun, lOccurrence,
                 lClaimedSet, lFiredSet, lClaimCount, lFiredCount,
                 lPlanAnchor, lPlanAt>>
  /\ FramesExceptLifecycle

LDelete ==
  /\ component = "lifecycle"
  /\ ~lDeleted
  /\ ~(lPhase = "claimed" /\ lOccurrence \in lFiredSet)
  /\ lDeleted' = TRUE
  /\ lEnabled' = FALSE
  /\ lPhase' = "idle" \* delete clears the pending phase
  /\ UNCHANGED <<lClock, lRepeat, lAt, lLastRun, lOccurrence, lClaimedSet,
                 lFiredSet, lClaimCount, lFiredCount, lPlanAnchor, lPlanAt>>
  /\ FramesExceptLifecycle

LManualRun ==
  /\ component = "lifecycle"
  /\ ~lDeleted
  /\ lPhase \in {"pending", "claimed"}
  /\ lOccurrence \notin lFiredSet
  /\ lClock > lPlanAnchor
  /\ lLastRun' = lClock
  /\ lEnabled' = IF lRepeat = "once" THEN FALSE ELSE lEnabled
  /\ lAt' = IF lRepeat = "interval" /\ ~(lAt > lClock) THEN lClock + 1 ELSE lAt \* manual run advances a due interval
  /\ UNCHANGED <<lClock, lRepeat, lDeleted, lPhase, lOccurrence,
                 lClaimedSet, lFiredSet, lClaimCount, lFiredCount,
                 lPlanAnchor, lPlanAt>>
  /\ FramesExceptLifecycle

LDropStale ==
  /\ component = "lifecycle"
  /\ lPhase \in {"pending", "claimed"}
  /\ lOccurrence \notin lFiredSet
  /\ ( ~LModeOk(lRepeat, lEnabled)
       \/ lLastRun /= lPlanAnchor
       \/ lDeleted
       \/ (lRepeat = "once" /\ lAt /= lPlanAt) )
  /\ lPhase' = "idle"
  /\ UNCHANGED <<lClock, lRepeat, lEnabled, lDeleted, lAt, lLastRun,
                 lOccurrence, lClaimedSet, lFiredSet, lClaimCount,
                 lFiredCount, lPlanAnchor, lPlanAt>>
  /\ FramesExceptLifecycle

(* ---------------------------------------------------------------------------
   Retry component (schedulebackoff and RetryCancelled)
   --------------------------------------------------------------------------- *)

RTick ==
  /\ component = "retry"
  /\ rClock < 3
  /\ rClock' = rClock + 1
  /\ UNCHANGED <<rRepeat, rEnabled, rDeleted, rFails, rBackoffUntil,
                  rFailClock, rAdmitted, rAdmittedAt, rRetryState, rRetries,
                  rFailures, rLaterRunAt, rLaterEvidence, rLaterProven>>
  /\ FramesExceptRetry

RFailRun ==
  /\ component = "retry"
  /\ rRetryState \in {"none", "pending"}
  /\ ~rDeleted \* only a live task can record a failure
  /\ rFailures < 2
  /\ rFails < 2
  /\ rFails' = rFails + 1 \* consecutive deterministic failures
  /\ rFailures' = rFailures + 1
  /\ rFailClock' = rClock
  /\ rBackoffUntil' = rClock + RBackoffDelay(rFails + 1) \* exponential backoff deadline
  /\ rAdmitted' = FALSE
  /\ rRetryState' = "pending"
  /\ rLaterRunAt' = rClock
  /\ rLaterEvidence' = "none"
  /\ rLaterProven' = FALSE
  /\ rEnabled' = IF rRepeat = "once" THEN FALSE ELSE rEnabled
  /\ UNCHANGED <<rClock, rRepeat, rDeleted, rAdmittedAt, rRetries>>
  /\ FramesExceptRetry

RAdmitAfterBackoff ==
  /\ component = "retry"
  /\ ~rDeleted \* deleted task cannot be admitted
  /\ rFails > 0
  /\ rRetryState = "pending"
  /\ rClock >= rBackoffUntil \* wait for the backoff deadline
  /\ rAdmitted' = TRUE
  /\ rAdmittedAt' = rClock
  /\ UNCHANGED <<rClock, rRepeat, rEnabled, rDeleted, rFails,
                 rBackoffUntil, rFailClock, rRetryState, rRetries,
                 rFailures, rLaterRunAt, rLaterEvidence, rLaterProven>>
  /\ FramesExceptRetry

RSettleOK ==
  /\ component = "retry"
  /\ rRetryState = "pending"
  /\ rAdmitted
  /\ rFails' = 0
  /\ rBackoffUntil' = 0
  /\ rFailClock' = 0
  /\ rAdmitted' = FALSE
  /\ rAdmittedAt' = 0
  /\ rRetryState' = "none"
  /\ rLaterRunAt' = 0
  /\ rLaterEvidence' = "none"
  /\ rLaterProven' = FALSE
  /\ UNCHANGED <<rClock, rRepeat, rEnabled, rDeleted, rRetries, rFailures>>
  /\ FramesExceptRetry

RPause ==
  /\ component = "retry"
  /\ rEnabled
  /\ ~rDeleted
  /\ rRetryState \in {"none", "pending"}
  /\ rEnabled' = FALSE
  /\ UNCHANGED <<rClock, rRepeat, rDeleted, rFails, rBackoffUntil,
                 rFailClock, rAdmitted, rAdmittedAt, rRetryState,
                 rRetries, rFailures, rLaterRunAt, rLaterEvidence, rLaterProven>>
  /\ FramesExceptRetry

RResume ==
  /\ component = "retry"
  /\ ~rEnabled
  /\ ~rDeleted
  /\ rRepeat = "interval"
  /\ rRetryState \in {"none", "pending"}
  /\ rEnabled' = TRUE
  /\ rFails' = 0
  /\ rBackoffUntil' = 0
  /\ rFailClock' = 0
  /\ rAdmitted' = FALSE
  /\ rAdmittedAt' = 0
  /\ UNCHANGED <<rClock, rRepeat, rDeleted, rRetryState, rRetries,
                 rFailures, rLaterRunAt, rLaterEvidence, rLaterProven>>
  /\ FramesExceptRetry

RReArmOnce ==
  /\ component = "retry"
  /\ rRepeat = "once"
  /\ ~rEnabled
  /\ ~rDeleted
  /\ rRetryState \in {"none", "pending"}
  /\ rClock < 3
  /\ rEnabled' = TRUE
  /\ rFails' = 0
  /\ rBackoffUntil' = 0
  /\ rFailClock' = 0
  /\ rAdmitted' = FALSE
  /\ rAdmittedAt' = 0
  /\ UNCHANGED <<rClock, rRepeat, rDeleted, rRetryState, rRetries,
                 rFailures, rLaterRunAt, rLaterEvidence, rLaterProven>>
  /\ FramesExceptRetry

RDelete ==
  /\ component = "retry"
  /\ ~rDeleted
  /\ rRetryState \in {"none", "pending"}
  /\ rDeleted' = TRUE
  /\ rEnabled' = FALSE
  /\ UNCHANGED <<rClock, rRepeat, rFails, rBackoffUntil, rFailClock,
                 rAdmitted, rAdmittedAt, rRetryState, rRetries,
                 rFailures, rLaterRunAt, rLaterEvidence, rLaterProven>>
  /\ FramesExceptRetry

RLaterRun ==
  /\ component = "retry"
  /\ rRetryState = "pending"
  /\ rClock > rFailClock
  /\ rLaterRunAt' = rClock
  /\ \E ev \in {"skipped", "unproven", "session", "delivery_unknown"} :
       (rLaterEvidence' = ev
        /\ rLaterProven' = (rLaterProven \/ (ev \in {"session", "delivery_unknown"}))) \* proof never downgrades across newer rows
  /\ UNCHANGED <<rClock, rRepeat, rEnabled, rDeleted, rFails,
                 rBackoffUntil, rFailClock, rAdmitted, rAdmittedAt,
                 rRetryState, rRetries, rFailures>>
  /\ FramesExceptRetry

RRetryAttempt ==
  /\ component = "retry"
  /\ rRetryState = "pending" \* only a pending retry may dispatch
  /\ rRetries < 2
  /\ ~rDeleted \* deleted task cannot retry
  /\ (rAdmitted /\ rClock >= rBackoffUntil) \* retry waits for backoff admission and deadline
  /\ ~RetryLaterBlocks \* no proven newer run after the failure
  /\ (IF rRepeat = "once" THEN ~rEnabled ELSE rEnabled) \* live task mode permits retry
  /\ rRetryState' = "done"
  /\ rRetries' = rRetries + 1
  /\ UNCHANGED <<rClock, rRepeat, rEnabled, rDeleted, rFails,
                 rBackoffUntil, rFailClock, rAdmitted, rAdmittedAt,
                 rFailures, rLaterRunAt, rLaterEvidence, rLaterProven>>
  /\ FramesExceptRetry

RCancelRetry ==
  /\ component = "retry"
  /\ rRetryState = "pending"
  /\ (rDeleted \* cancelled when deleted, proven newer run or wrong mode
      \/ RetryLaterBlocks \* a proven newer run since the failure
      \/ (IF rRepeat = "once" THEN rEnabled ELSE ~rEnabled))
  /\ rRetryState' = "cancelled"
  /\ UNCHANGED <<rClock, rRepeat, rEnabled, rDeleted, rFails,
                 rBackoffUntil, rFailClock, rAdmitted, rAdmittedAt,
                 rRetries, rFailures, rLaterRunAt, rLaterEvidence, rLaterProven>>
  /\ FramesExceptRetry

(* ---------------------------------------------------------------------------
   CAS component (mergeTasksDelta / mergeRunsDelta / stale verify)
   --------------------------------------------------------------------------- *)

CLoadWriter ==
  /\ component = "cas"
  /\ cLoaded
  /\ cWriterRev' = cStoreRev
  /\ cBaseTitle' = cStoreTitle
  /\ cBaseStatus' = cStoreStatus
  /\ cTargetStatus' = "none"
  /\ UNCHANGED <<cStoreRev, cWrites, cStoreTitle, cStoreStatus,
                 cTitleEdited, cStaleMerges, cLoaded, cStaleRejects>>
  /\ FramesExceptCAS

CConcurrentTitleEdit ==
  /\ component = "cas"
  /\ cLoaded
  /\ cStoreTitle = "v1"
  /\ cStoreRev < 2
  /\ cStoreTitle' = "v2"
  /\ cTitleEdited' = TRUE
  /\ cStoreRev' = cStoreRev + 1 \* concurrent edit advances the row revision
  /\ cWrites' = cWrites + 1 \* concurrent edit counts as an accepted write
  /\ UNCHANGED <<cWriterRev, cBaseTitle, cStoreStatus, cBaseStatus,
                 cTargetStatus, cStaleMerges, cLoaded, cStaleRejects>>
  /\ FramesExceptCAS

CStageStatus ==
  /\ component = "cas"
  /\ cLoaded
  /\ cTargetStatus = "none"
  /\ cTargetStatus' \in {"ok", "failed"}
  /\ UNCHANGED <<cStoreRev, cWriterRev, cWrites, cStoreTitle, cBaseTitle,
                 cStoreStatus, cBaseStatus, cTitleEdited, cStaleMerges,
                 cLoaded, cStaleRejects>>
  /\ FramesExceptCAS

CDirectCommit ==
  /\ component = "cas"
  /\ cLoaded
  /\ cWriterRev = cStoreRev \* direct commit requires a fresh revision
  /\ cTargetStatus /= "none"
  /\ cStoreRev < 2
  /\ cStoreTitle' = cBaseTitle
  /\ cStoreStatus' = cTargetStatus
  /\ cStoreRev' = cStoreRev + 1
  /\ cWrites' = cWrites + 1
  /\ cWriterRev' = cStoreRev + 1
  /\ cBaseStatus' = cTargetStatus
  /\ cTargetStatus' = "none"
  /\ UNCHANGED <<cBaseTitle, cTitleEdited, cStaleMerges, cLoaded,
                 cStaleRejects>>
  /\ FramesExceptCAS

CStaleReplay ==
  /\ component = "cas"
  /\ cLoaded
  /\ cWriterRev < cStoreRev
  /\ cTargetStatus /= "none"
  /\ cStoreRev < 2
  /\ cStoreTitle' = cStoreTitle \* replay preserves the fresh title
  /\ cStoreStatus' = cTargetStatus
  /\ cStoreRev' = cStoreRev + 1
  /\ cWrites' = cWrites + 1 \* replay commit counts as an accepted write
  /\ cWriterRev' = cStoreRev + 1
  /\ cBaseTitle' = cStoreTitle
  /\ cBaseStatus' = cTargetStatus
  /\ cTargetStatus' = "none"
  /\ cStaleMerges' = Min(2, cStaleMerges + 1)
  /\ UNCHANGED <<cTitleEdited, cLoaded, cStaleRejects>>
  /\ FramesExceptCAS

CVerifyStale ==
  /\ component = "cas"
  /\ cLoaded
  /\ cWriterRev < cStoreRev \* only a stale snapshot is rejected
  /\ cLoaded' = FALSE \* conflict marks the schedule unloaded
  /\ cStaleRejects' = Min(2, cStaleRejects + 1)
  /\ UNCHANGED <<cStoreRev, cWriterRev, cWrites, cStoreTitle, cBaseTitle,
                 cStoreStatus, cBaseStatus, cTargetStatus, cTitleEdited,
                 cStaleMerges>>
  /\ FramesExceptCAS

CReload ==
  /\ component = "cas"
  /\ ~cLoaded
  /\ cLoaded' = TRUE
  /\ cWriterRev' = cStoreRev
  /\ cBaseTitle' = cStoreTitle
  /\ cBaseStatus' = cStoreStatus
  /\ cTargetStatus' = "none"
  /\ UNCHANGED <<cStoreRev, cWrites, cStoreTitle, cStoreStatus,
                 cTitleEdited, cStaleMerges, cStaleRejects>>
  /\ FramesExceptCAS

(* ---------------------------------------------------------------------------
   Settle component (ScheduleRun.settle and terminal phase immutability)
   --------------------------------------------------------------------------- *)

SProgressRunning ==
  /\ component = "settle"
  /\ sPhase = "accepted" \* running only from accepted
  /\ sPhase' = "running"
  /\ UNCHANGED <<sSeen>>
  /\ FramesExceptSettle

SMarkUnconfirmed ==
  /\ component = "settle"
  /\ sPhase \in {"accepted", "running"}
  /\ sPhase' = "unconfirmed"
  /\ UNCHANGED <<sSeen>>
  /\ FramesExceptSettle

SFinishSuccess ==
  /\ component = "settle"
  /\ sPhase \in {"accepted", "running", "unconfirmed"}
  /\ sPhase' = "succeeded"
  /\ sSeen' = sSeen \cup {"succeeded"} \* record the terminal outcome
  /\ FramesExceptSettle

SFinishFailure ==
  /\ component = "settle"
  /\ sPhase \in {"accepted", "running", "unconfirmed"} \* only nonterminal runs may finish failed
  /\ sPhase' = "failed"
  /\ sSeen' = sSeen \cup {"failed"}
  /\ FramesExceptSettle

SSkipRun ==
  /\ component = "settle"
  /\ sPhase \in {"accepted", "running"}
  /\ sPhase' = "skipped"
  /\ sSeen' = sSeen \cup {"skipped"}
  /\ FramesExceptSettle

(* ---------------------------------------------------------------------------
   Calendar component (daily/cron next-fire across DST)
   --------------------------------------------------------------------------- *)

KFireDaily ==
  /\ component = "calendar"
  /\ kRule = "daily"
  /\ kNextFire /= 0
  /\ KSlotValid(kMode, kNextFire) \* only valid candidate slots fire
  /\ kLastFire' = kNextFire
  /\ kFireCount' = Min(4, kFireCount + 1)
  /\ kFiredSlots' = kFiredSlots \cup {kNextFire}
  /\ kFiredDays' = kFiredDays \cup {KDay(kRule, kNextFire)} \* daily civil-day accounting
  /\ kNextFire' = IF kNextFire >= 4 THEN 0 ELSE IF kNextFire = 3 /\ ~KSlotValid(kMode, 4) THEN 0 ELSE kNextFire + 1 \* daily next chain
  /\ UNCHANGED <<kZone, kMode, kRule>>
  /\ FramesExceptCalendar

KFireCron30 ==
  /\ component = "calendar"
  /\ kRule = "cron30"
  /\ kNextFire /= 0
  /\ KSlotValid(kMode, kNextFire) \* only valid candidate slots fire
  /\ kLastFire' = kNextFire
  /\ kFireCount' = Min(4, kFireCount + 1)
  /\ kFiredSlots' = kFiredSlots \cup {kNextFire}
  /\ kFiredDays' = kFiredDays \cup {KDay(kRule, kNextFire)}
  /\ kNextFire' = IF kNextFire >= 4 THEN 0 ELSE IF kNextFire = 3 /\ ~KSlotValid(kMode, 4) THEN 0 ELSE kNextFire + 1 \* cron next chain
  /\ UNCHANGED <<kZone, kMode, kRule>>
  /\ FramesExceptCalendar

(* ---------------------------------------------------------------------------
   Next
   --------------------------------------------------------------------------- *)

Idle == UNCHANGED vars

Next ==
  \/ LTick
  \/ LPlanDue
  \/ LClaimOccurrence
  \/ LFireOccurrence
  \/ LSettleOK
  \/ LSettleFail
  \/ LPause
  \/ LResume
  \/ LReArmOnce
  \/ LDelete
  \/ LManualRun
  \/ LDropStale
  \/ RTick
  \/ RFailRun
  \/ RAdmitAfterBackoff
  \/ RSettleOK
  \/ RPause
  \/ RResume
  \/ RReArmOnce
  \/ RDelete
  \/ RLaterRun
  \/ RRetryAttempt
  \/ RCancelRetry
  \/ CLoadWriter
  \/ CConcurrentTitleEdit
  \/ CStageStatus
  \/ CDirectCommit
  \/ CStaleReplay
  \/ CVerifyStale
  \/ CReload
  \/ SProgressRunning
  \/ SMarkUnconfirmed
  \/ SFinishSuccess
  \/ SFinishFailure
  \/ SSkipRun
  \/ KFireDaily
  \/ KFireCron30
  \/ Idle

NormalNext ==
  \/ LTick
  \/ LPlanDue
  \/ LClaimOccurrence
  \/ LFireOccurrence
  \/ LSettleOK
  \/ LPause
  \/ LResume
  \/ LReArmOnce
  \/ RTick
  \/ RFailRun
  \/ RAdmitAfterBackoff
  \/ RSettleOK
  \/ RRetryAttempt
  \/ CLoadWriter
  \/ CStageStatus
  \/ CDirectCommit
  \/ SProgressRunning
  \/ SMarkUnconfirmed
  \/ SFinishSuccess
  \/ KFireDaily
  \/ KFireCron30
  \/ Idle

(* ---------------------------------------------------------------------------
   Safety invariants
   --------------------------------------------------------------------------- *)

TypeOK ==
  /\ component \in {"lifecycle", "retry", "cas", "settle", "calendar"}
  /\ lClock \in 0..3
  /\ lRepeat \in {"once", "interval"}
  /\ lEnabled \in BOOLEAN
  /\ lDeleted \in BOOLEAN
  /\ lAt \in 0..4
  /\ lLastRun \in 0..3
  /\ lPhase \in {"idle", "pending", "claimed", "done", "failed"}
  /\ lOccurrence \in 0..2
  /\ lClaimedSet \subseteq 1..2
  /\ lFiredSet \subseteq 1..2
  /\ lClaimCount \in 0..3
  /\ lFiredCount \in 0..3
  /\ lPlanAnchor \in 0..3
  /\ lPlanAt \in 0..4
  /\ rClock \in 0..3
  /\ rRepeat \in {"once", "interval"}
  /\ rEnabled \in BOOLEAN
  /\ rDeleted \in BOOLEAN
  /\ rFails \in 0..2
  /\ rBackoffUntil \in 0..5
  /\ rFailClock \in 0..3
  /\ rAdmitted \in BOOLEAN
  /\ rAdmittedAt \in 0..3
  /\ rRetryState \in {"none", "pending", "done", "cancelled"}
  /\ rRetries \in 0..2
  /\ rFailures \in 0..2
  /\ rLaterRunAt \in 0..3
  /\ rLaterEvidence \in {"none", "skipped", "unproven", "session", "delivery_unknown"}
  /\ rLaterProven \in BOOLEAN
  /\ cStoreRev \in 0..2
  /\ cWriterRev \in 0..2
  /\ cWrites \in 0..2
  /\ cStoreTitle \in {"v1", "v2"}
  /\ cBaseTitle \in {"v1", "v2"}
  /\ cStoreStatus \in {"none", "ok", "failed"}
  /\ cBaseStatus \in {"none", "ok", "failed"}
  /\ cTargetStatus \in {"none", "ok", "failed"}
  /\ cTitleEdited \in BOOLEAN
  /\ cStaleMerges \in 0..2
  /\ cLoaded \in BOOLEAN
  /\ cStaleRejects \in 0..2
  /\ sPhase \in {"accepted", "running", "unconfirmed", "succeeded",
                 "failed", "skipped"}
  /\ sSeen \subseteq {"succeeded", "failed", "skipped"}
  /\ kZone \in {"America/New_York", "Europe/London", "Australia/Sydney",
                "Asia/Shanghai", "UTC"}
  /\ kMode \in {"plain", "spring", "fall"}
  /\ kRule \in {"daily", "cron30"}
  /\ kLastFire \in 0..4
  /\ kNextFire \in 0..4
  /\ kFireCount \in 0..4
  /\ kFiredSlots \subseteq 1..4
  /\ kFiredDays \subseteq 0..3

FireSafe ==
  /\ lClaimCount = Cardinality(lClaimedSet)
  /\ lFiredCount = Cardinality(lFiredSet)
  /\ lFiredSet \subseteq lClaimedSet
  /\ lClaimedSet \subseteq 1..lOccurrence
  /\ lOccurrence <= 2

ProgressSafe ==
  /\ ((lRepeat = "interval" /\ lOccurrence > 0) => lAt > lLastRun)
  /\ (lPhase \in {"done", "failed"} => lOccurrence \in lFiredSet)

OneShotSafe ==
  (lRepeat = "once" /\ lPhase \in {"pending", "claimed", "done", "failed"})
    => ~lEnabled

FenceSafe ==
  /\ ((lPhase = "claimed" /\ lOccurrence \in lFiredSet) =>
        (~lDeleted
         /\ lLastRun = lPlanAnchor
         /\ LModeOk(lRepeat, lEnabled)
         /\ (lRepeat /= "once" \/ lAt = lPlanAt)))
  /\ (lDeleted => (~lEnabled /\ lPhase = "idle"))

BackoffSafe ==
  /\ (rFails = 0 => (rBackoffUntil = 0 /\ rFailClock = 0))
  /\ (rFails > 0 => rBackoffUntil > rFailClock)
  /\ (rFails > 0 => rBackoffUntil = rFailClock + RBackoffDelay(rFails))
  /\ (rAdmitted => rAdmittedAt >= rBackoffUntil)
  /\ (rAdmitted => rFails > 0)

RetryDoneSafe ==
  (rRetryState = "done") =>
    (~rDeleted
     /\ rAdmitted /\ rClock >= rBackoffUntil
     /\ ~rLaterProven
     /\ (IF rRepeat = "once" THEN ~rEnabled ELSE rEnabled))

RetryCancelledSafe ==
  (rRetryState = "cancelled") =>
    (rDeleted
     \/ rLaterProven
     \/ (IF rRepeat = "once" THEN rEnabled ELSE ~rEnabled))

RetryCountSafe ==
  /\ rRetries <= rFailures
  /\ rRetries <= 2
  /\ rFailures <= 2

RevisionSafe ==
  /\ cStoreRev = cWrites
  /\ cWriterRev <= cStoreRev
  /\ cStoreRev <= 2

MergeSafe ==
  /\ (cTitleEdited => cStoreTitle = "v2")
  /\ (cStaleMerges > 0 => cStoreStatus /= "none")

StaleTickSafe ==
  /\ (cLoaded = FALSE => (cWriterRev < cStoreRev /\ cStaleRejects > 0))
  /\ ~(cStaleRejects > 0 /\ cWriterRev < cStoreRev /\ cLoaded = TRUE)

TerminalSafe ==
  /\ Cardinality(sSeen) <= 1
  /\ (sPhase \in {"accepted", "running", "unconfirmed"} => sSeen = {})
  /\ (sPhase \in {"succeeded", "failed", "skipped"} => sSeen = {sPhase})

CalendarSafe ==
  /\ (kLastFire > 0 => (kNextFire = 0 \/ kNextFire > kLastFire))
  /\ kFireCount = Cardinality(kFiredSlots)
  /\ (kRule = "daily" => kFireCount = Cardinality(kFiredDays))
  /\ (kNextFire /= 0 => KSlotValid(kMode, kNextFire))
  /\ (\A s \in kFiredSlots : KSlotValid(kMode, s))

AllSafe ==
  /\ TypeOK
  /\ FireSafe
  /\ ProgressSafe
  /\ OneShotSafe
  /\ FenceSafe
  /\ BackoffSafe
  /\ RetryDoneSafe
  /\ RetryCancelledSafe
  /\ RetryCountSafe
  /\ RevisionSafe
  /\ MergeSafe
  /\ StaleTickSafe
  /\ TerminalSafe
  /\ CalendarSafe

(* ---------------------------------------------------------------------------
   Reachability probe predicates (each is the negated partial target)
   --------------------------------------------------------------------------- *)

ProbeOncePlanned ==
  ~(component = "lifecycle" /\ lRepeat = "once" /\ lPhase = "pending"
    /\ lEnabled = FALSE /\ lOccurrence = 1 /\ lAt = 1 /\ lLastRun = 1
    /\ lClock = 1 /\ lClaimCount = 0 /\ lFiredCount = 0)

ProbeOnceFired ==
  ~(component = "lifecycle" /\ lRepeat = "once" /\ lPhase = "claimed"
    /\ lEnabled = FALSE /\ lOccurrence = 1 /\ lAt = 1 /\ lLastRun = 1
    /\ lClock = 1 /\ lClaimCount = 1 /\ lFiredCount = 1)

ProbeOnceCompleted ==
  ~(component = "lifecycle" /\ lRepeat = "once" /\ lPhase = "done"
    /\ lEnabled = FALSE /\ lOccurrence = 1 /\ lAt = 1 /\ lLastRun = 1
    /\ lClock = 1 /\ lClaimCount = 1 /\ lFiredCount = 1)

ProbeOnceRearmed ==
  ~(component = "lifecycle" /\ lRepeat = "once" /\ lPhase = "idle"
    /\ lEnabled = TRUE /\ lOccurrence = 1 /\ lAt = 2 /\ lLastRun = 1
    /\ lClock = 1 /\ lClaimCount = 1 /\ lFiredCount = 1)

ProbeIntervalReplanned ==
  ~(component = "lifecycle" /\ lRepeat = "interval" /\ lPhase = "pending"
    /\ lEnabled = TRUE /\ lOccurrence = 2 /\ lAt = 3 /\ lLastRun = 2
    /\ lClock = 2 /\ lClaimCount = 1 /\ lFiredCount = 1)

ProbeIntervalPaused ==
  ~(component = "lifecycle" /\ lRepeat = "interval" /\ lPhase = "pending"
    /\ lEnabled = FALSE /\ lOccurrence = 1 /\ lAt = 2 /\ lLastRun = 1
    /\ lClock = 1 /\ lClaimCount = 0 /\ lFiredCount = 0)

ProbeManualRunFenced ==
  ~(component = "lifecycle" /\ lRepeat = "interval" /\ lPhase = "claimed"
    /\ lEnabled = TRUE /\ lOccurrence = 1 /\ lAt = 3 /\ lLastRun = 2
    /\ lPlanAnchor = 1 /\ lClock = 2 /\ lClaimCount = 1
    /\ lFiredCount = 0)

ProbeStaleDropped ==
  ~(component = "lifecycle" /\ lRepeat = "interval" /\ lPhase = "idle"
    /\ lDeleted = FALSE /\ lEnabled = FALSE /\ lOccurrence = 1 /\ lAt = 2
    /\ lLastRun = 1 /\ lClock = 1 /\ lClaimCount = 0 /\ lFiredCount = 0)

ProbeTaskDeleted ==
  ~(component = "lifecycle" /\ lRepeat = "interval" /\ lPhase = "idle"
    /\ lDeleted = TRUE /\ lEnabled = FALSE /\ lOccurrence = 1
    /\ lAt = 2 /\ lLastRun = 1 /\ lClock = 1)

ProbeRetryBackedOff ==
  ~(component = "retry" /\ rFails = 1 /\ rBackoffUntil = 1
    /\ rFailClock = 0 /\ rRetryState = "pending" /\ rAdmitted = FALSE
    /\ rRetries = 0 /\ rFailures = 1)

ProbeRetryAdmitted ==
  ~(component = "retry" /\ rFails = 1 /\ rBackoffUntil = 1
    /\ rFailClock = 0 /\ rRetryState = "pending" /\ rAdmitted = TRUE
    /\ rAdmittedAt = 1 /\ rClock = 1)

ProbeRetryDone ==
  ~(component = "retry" /\ rRepeat = "interval" /\ rRetryState = "done"
    /\ rEnabled = TRUE /\ rDeleted = FALSE /\ rRetries = 1
    /\ rFailures = 1 /\ rClock = 1 /\ rAdmitted = TRUE
    /\ rAdmittedAt = 1 /\ rBackoffUntil = 1)

ProbeRetryCancelledDeleted ==
  ~(component = "retry" /\ rRetryState = "cancelled" /\ rDeleted = TRUE
    /\ rEnabled = FALSE /\ rRetries = 0 /\ rFailures = 1)

ProbeRetryCancelledRearmed ==
  ~(component = "retry" /\ rRepeat = "once" /\ rRetryState = "cancelled"
    /\ rDeleted = FALSE /\ rEnabled = TRUE /\ rRetries = 0
    /\ rFailures = 1)

ProbeRetryResetResumed ==
  ~(component = "retry" /\ rRepeat = "interval" /\ rRetryState = "pending"
    /\ rEnabled = TRUE /\ rDeleted = FALSE /\ rFails = 0
    /\ rBackoffUntil = 0 /\ rFailClock = 0 /\ rAdmitted = FALSE
    /\ rFailures = 1)

ProbeRetryLaterSkipped ==
  ~(component = "retry" /\ rRetryState = "pending" /\ rClock = 1
    /\ rLaterRunAt = 1 /\ rLaterEvidence = "skipped"
    /\ rLaterProven = FALSE /\ rRetries = 0 /\ rFailures = 1)

ProbeRetryLaterOverwrite ==
  ~(component = "retry" /\ rRetryState = "cancelled" /\ rClock = 1
    /\ rFailClock = 0 /\ rBackoffUntil = 1 /\ rAdmitted = FALSE
    /\ rLaterRunAt = 1 /\ rLaterEvidence = "skipped"
    /\ rLaterProven = TRUE /\ rRetries = 0 /\ rFailures = 1)

ProbeFreshCommitted ==
  ~(component = "cas" /\ cStoreTitle = "v1" /\ cStoreStatus = "ok"
    /\ cStoreRev = 1 /\ cWrites = 1 /\ cWriterRev = 1
    /\ cTargetStatus = "none" /\ cTitleEdited = FALSE
    /\ cLoaded = TRUE /\ cStaleMerges = 0)

ProbeStaleMerged ==
  ~(component = "cas" /\ cStoreTitle = "v2" /\ cBaseTitle = "v2"
    /\ cStoreStatus = "ok" /\ cBaseStatus = "ok" /\ cStoreRev = 2
    /\ cWrites = 2 /\ cWriterRev = 2 /\ cTargetStatus = "none"
    /\ cTitleEdited = TRUE /\ cStaleMerges = 1 /\ cLoaded = TRUE)

ProbeStaleVerified ==
  ~(component = "cas" /\ cLoaded = FALSE /\ cStaleRejects = 1
    /\ cStoreRev = 1 /\ cWriterRev = 0 /\ cStoreTitle = "v2")

ProbeStaleReloaded ==
  ~(component = "cas" /\ cLoaded = TRUE /\ cWriterRev = 1
    /\ cStoreRev = 1 /\ cBaseTitle = "v2" /\ cTargetStatus = "none"
    /\ cStaleRejects = 1)

ProbeSettleRunning ==
  ~(component = "settle" /\ sPhase = "running")

ProbeSettleSucceeded ==
  ~(component = "settle" /\ sPhase = "succeeded")

ProbeSpringGapFired ==
  ~(component = "calendar" /\ kZone = "America/New_York"
    /\ kMode = "spring" /\ kRule = "daily" /\ kFireCount = 1
    /\ kLastFire = 1 /\ kNextFire = 2)

ProbeFallCronStarted ==
  ~(component = "calendar" /\ kZone = "America/New_York"
    /\ kMode = "fall" /\ kRule = "cron30" /\ kFireCount = 1
    /\ kLastFire = 1 /\ kNextFire = 2)

ProbeDailyThreeFiresDone ==
  ~(component = "calendar" /\ kZone = "UTC" /\ kMode = "plain"
    /\ kRule = "daily" /\ kLastFire = 3 /\ kNextFire = 4
    /\ kFireCount = 3)

ProbeDailyFourthFiresDone ==
  ~(component = "calendar" /\ kZone = "UTC" /\ kMode = "plain"
    /\ kRule = "daily" /\ kLastFire = 4 /\ kNextFire = 0
    /\ kFireCount = 4)

================================================================================
