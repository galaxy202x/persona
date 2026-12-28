---- MODULE ApprovalWaitU2 ----
(* Bounded TLA+ model of the Web approval-wait lifecycle (docs/review/ux-invariants.md U2)
   and the pure matching functions exported by web/src/lib/approval-wait.ts and
   web/src/lib/approval-denied.ts.

   Modeled facts:
   * One permission card and two identical tool steps ("old" and "new") with
     the deterministic timestamp/order policy of resolveAwaitingCall.
   * assignAwaitingSteps: at most one step is waiting for the card; a card
     outside the requested session/machine scope is filtered out; a finished
     call is never waiting.
   * Card lifecycle: a pending card may settle (approved, denied, expired or
     superseded); a settled card never resurrects on reconnect.
   * resultIsApprovalDenied: a denial is recognized only from the structured
     outcome or from an error result carrying a denial prefix; a successful
     result quoting the sentence is not a denial.

   Strict = TRUE models the current scope guard. Strict = FALSE switches the
   scope fence off and must be caught by TLC.

   Every variable ranges over a finite set; there is no unbounded counter. *)

EXTENDS Naturals

CONSTANT Strict

CardStates == {"pending", "approved", "denied", "expired", "superseded"}
SettledStates == {"approved", "denied", "expired", "superseded"}
Scopes == {"in_scope", "other_session", "other_machine"}
CardKinds == {"command_only", "id_old", "id_new"}
AssignedSteps == {"none", "old", "new"}
ResultInputs == {"none", "outcome", "error_prefix", "error_no_prefix", "success_prefix", "plain_error"}

VARIABLES
  cardState,      (* pending | approved | denied | expired | superseded *)
  scope,          (* in_scope | other_session | other_machine *)
  cardKind,       (* command_only | id_old | id_new *)
  oldFinished,    (* the older identical call has a result *)
  newFinished,    (* the newer identical call has a result *)
  assigned,       (* step the card resolves to, even when finished; "none" *)
  waitingOld,     (* step "old" shows waiting *)
  waitingNew,     (* step "new" shows waiting *)
  everSettled,    (* the card has been settled at least once *)
  resultInput,    (* normalized result classification input; "none" *)
  denialDetected  (* resultIsApprovalDenied outcome *)

vars == <<cardState, scope, cardKind, oldFinished, newFinished, assigned,
          waitingOld, waitingNew, everSettled, resultInput, denialDetected>>

Init ==
  /\ cardState = "pending"
  /\ scope = "in_scope"
  /\ cardKind = "command_only"
  /\ oldFinished = FALSE
  /\ newFinished = FALSE
  /\ assigned = "none"
  /\ waitingOld = FALSE
  /\ waitingNew = FALSE
  /\ everSettled = FALSE
  /\ resultInput = "none"
  /\ denialDetected = FALSE

InitHappy == Init

(* Pure guards mirroring web/src/lib/approval-wait.ts and web/src/lib/approval-denied.ts. *)

InScope == IF Strict THEN scope = "in_scope" ELSE TRUE

(* Deterministic resolution: an out-of-scope or settled card claims no step;
   an ID card claims its exact step; a command-only card picks the newer
   identical call (latest at or before the card timestamp). *)
AssignedStep ==
  IF cardState # "pending" \/ ~InScope
  THEN "none"
  ELSE IF cardKind = "id_old" THEN "old"
  ELSE IF cardKind = "id_new" THEN "new"
  ELSE "new"

(* resultIsApprovalDenied: only the structured outcome or an error result with
   a denial prefix counts; a successful result quoting the prefix does not. *)
IsDenied(input) == (input = "outcome") \/ (input = "error_prefix")

(* ===========================================================================
   Assignment and lifecycle actions
   =========================================================================== *)

RecomputeCore ==
  /\ assigned' = AssignedStep
  /\ waitingOld' = ((AssignedStep = "old") /\ ~oldFinished)
  /\ waitingNew' = ((AssignedStep = "new") /\ ~newFinished)

Assign ==
  /\ RecomputeCore
  /\ UNCHANGED <<cardState, scope, cardKind, oldFinished, newFinished,
                 everSettled, resultInput, denialDetected>>

Recompute ==
  /\ RecomputeCore
  /\ UNCHANGED <<cardState, scope, cardKind, oldFinished, newFinished,
                 everSettled, resultInput, denialDetected>>

(* Remount or reconnect recomputes the assignment but keeps the card state. *)
Reconnect ==
  /\ RecomputeCore
  /\ cardState' = cardState
  /\ UNCHANGED <<scope, cardKind, oldFinished, newFinished,
                 everSettled, resultInput, denialDetected>>

SetScope(s) ==
  /\ s \in Scopes
  /\ scope' = s
  /\ assigned' = "none"
  /\ waitingOld' = FALSE
  /\ waitingNew' = FALSE
  /\ UNCHANGED <<cardState, cardKind, oldFinished, newFinished,
                 everSettled, resultInput, denialDetected>>

SetCardKind(k) ==
  /\ k \in CardKinds
  /\ cardKind' = k
  /\ assigned' = "none"
  /\ waitingOld' = FALSE
  /\ waitingNew' = FALSE
  /\ UNCHANGED <<cardState, scope, oldFinished, newFinished,
                 everSettled, resultInput, denialDetected>>

(* A live call receives its result: a finished call is never waiting, while
   the card stays pinned to the step it resolved to. *)
FinishOld ==
  /\ assigned = "old"
  /\ oldFinished = FALSE
  /\ oldFinished' = TRUE
  /\ waitingOld' = FALSE
  /\ UNCHANGED <<cardState, scope, cardKind, newFinished, assigned, waitingNew,
                 everSettled, resultInput, denialDetected>>

FinishNew ==
  /\ assigned = "new"
  /\ newFinished = FALSE
  /\ newFinished' = TRUE
  /\ waitingNew' = FALSE
  /\ UNCHANGED <<cardState, scope, cardKind, oldFinished, assigned, waitingOld,
                 everSettled, resultInput, denialDetected>>

(* Settle the card: it leaves the pending store and stops waiting. *)
Settle(s) ==
  /\ s \in SettledStates
  /\ cardState' = s
  /\ everSettled' = TRUE
  /\ assigned' = "none"
  /\ waitingOld' = FALSE
  /\ waitingNew' = FALSE
  /\ UNCHANGED <<scope, cardKind, oldFinished, newFinished, resultInput, denialDetected>>

(* Classify a tool result into the approval-denial predicate. *)
ClassifyResult(input) ==
  /\ input \in ResultInputs
  /\ resultInput' = input
  /\ denialDetected' = IsDenied(input)
  /\ UNCHANGED <<cardState, scope, cardKind, oldFinished, newFinished,
                 assigned, waitingOld, waitingNew, everSettled>>

(* Fresh session state after reset. *)
Reset ==
  /\ cardState' = "pending"
  /\ scope' = "in_scope"
  /\ cardKind' = "command_only"
  /\ oldFinished' = FALSE
  /\ newFinished' = FALSE
  /\ assigned' = "none"
  /\ waitingOld' = FALSE
  /\ waitingNew' = FALSE
  /\ everSettled' = FALSE
  /\ resultInput' = "none"
  /\ denialDetected' = FALSE

NormalNext ==
  \/ Assign
  \/ Recompute
  \/ Reconnect
  \/ (\E s \in Scopes : SetScope(s))
  \/ (\E k \in CardKinds : SetCardKind(k))
  \/ FinishOld
  \/ FinishNew
  \/ (\E s \in SettledStates : Settle(s))
  \/ (\E i \in ResultInputs : ClassifyResult(i))

FaultNext ==
  \/ Reset

Next == NormalNext \/ FaultNext

Spec == Init /\ [][Next]_vars

(* ===========================================================================
   U2 safety invariants
   =========================================================================== *)

(* A finished call never shows waiting and one card lights at most one step. *)
I1_AssignmentSafety ==
  /\ (oldFinished => waitingOld = FALSE)
  /\ (newFinished => waitingNew = FALSE)
  /\ ~(waitingOld /\ waitingNew)

(* Scope fencing: an out-of-scope card claims no step and lights no step. *)
I2_ScopeFenced ==
  /\ (assigned # "none") => (scope = "in_scope")
  /\ (waitingOld \/ waitingNew) => (scope = "in_scope")

(* A settled card never returns to pending and is never waiting. *)
I3_SettledNeverResurrects ==
  /\ (everSettled => cardState # "pending")
  /\ (cardState # "pending" => (assigned = "none" /\ waitingOld = FALSE /\ waitingNew = FALSE))

(* A denial is detected only from the structured outcome or an error prefix. *)
I4_DenialInputValid ==
  denialDetected => resultInput \in {"outcome", "error_prefix"}

AllSafe ==
  /\ I1_AssignmentSafety
  /\ I2_ScopeFenced
  /\ I3_SettledNeverResurrects
  /\ I4_DenialInputValid

(* ===========================================================================
   Reachability probes (negations so TLC's counterexample is the witness)
   =========================================================================== *)

ProbeCommandWaiting == ~(assigned = "new" /\ waitingNew = TRUE /\ waitingOld = FALSE)
ProbeIdOldWaiting   == ~(cardKind = "id_old" /\ assigned = "old" /\ waitingOld = TRUE)
ProbeOutOfScope     == ~(scope = "other_session" /\ assigned = "none" /\ waitingOld = FALSE /\ waitingNew = FALSE)
ProbeSettled        == ~(cardState = "approved" /\ everSettled = TRUE /\ assigned = "none")
ProbeFinishedPinned == ~(newFinished = TRUE /\ assigned = "new" /\ waitingNew = FALSE)
ProbeDeniedOutcome  == ~(resultInput = "outcome" /\ denialDetected = TRUE)

====
