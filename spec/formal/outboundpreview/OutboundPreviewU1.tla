---- MODULE OutboundPreviewU1 ----
(* Bounded L1 TLA+ model of the U1 outbound preview full-content visibility
   contract (docs/review/ux-invariants.md U1-V1 through U1-V7,
   docs/operations/dual-track-verification.md).

   Modeled facts:
   * An outward-eligibility flag, one of eight outward channels, one of fourteen
     entry surfaces and one of five clients plus the legacy client.
   * The canonical preview state absent | full | truncated; the body length in
     runes; explicit truncation metadata (reason and original runes); whether a
     card carries editable_text or sender_options.
   * Full-body visibility through in-card view or one explicit expand; an
     optional explicit full-body confirmation dialog for direct-send surfaces.
   * Entry paths card | quick | direct | open and send modes card | no_card |
     autonomous. Approval records one decision and binds the applied body text
     and revision to the displayed and submitted text.
   * Displayed/source/edited state: previewSource canonical | summary; edited
     and appliedText none | original | edited; card revision rev and submitted
     revision submittedRev; applied revision appliedRev.
   * Strict = TRUE models the contract guards. Strict = FALSE is the ablation
     that disables the visibility, quick-allow, direct-seen, truncation,
     revision and review-floor guards and must be caught by TLC.

   The model is a finite-domain abstraction, not a replacement for the Go and
   client tests or the cross-client fixtures in
   spec/fixtures/outbound-preview/u1/. *)

EXTENDS Integers, TLC

CONSTANT Strict

Channels == {"message_send", "larkx_send", "larkx_send_dm", "larkx_edit",
             "mail_send", "collab_send", "mcp_outward", "larkcli"}
Surfaces == {"notification", "lockscreen", "watch", "siri", "tray",
             "inbox_draft", "inbox_suggestion", "feed_message", "agents_list",
             "glass_needs_you", "overview", "spacepro", "xiaoyi_inline",
             "feishu_card"}
Clients == {"server", "web", "apple", "android", "harmony", "legacy"}
RuneCounts == {0, 120, 180, 200, 300, 400, 500, 800, 1200, 2500, 8000, 8001}
PreviewStates == {"absent", "full", "truncated"}
TruncationReasons == {"none", "transport_cap", "preview_cap", "summary_cap", "card_cap"}
Entries == {"card", "quick", "direct", "open"}
PreviewSources == {"canonical", "summary"}
SendModes == {"card", "no_card", "autonomous"}
AppliedTexts == {"none", "original", "edited"}
Revs == {"r1", "r2"}
SubmittedRevs == {"missing", "unknown", "r1", "r2"}
AppliedRevs == {"none", "missing", "unknown", "r1", "r2"}
Decisions == {"none", "approve", "deny"}
FoldThreshold == 200

VARIABLES
  channel, surface, client, bodyLen, previewState, truncationReason,
  originalRunes, requiresReview, outward, editable, senderOptions, shown,
  expanded, confirmedFull, entry, previewSource, sendMode, edited,
  appliedText, rev, submittedRev, appliedRev, decision, records

vars == <<channel, surface, client, bodyLen, previewState, truncationReason,
          originalRunes, requiresReview, outward, editable, senderOptions,
          shown, expanded, confirmedFull, entry, previewSource, sendMode,
          edited, appliedText, rev, submittedRev, appliedRev, decision,
          records>>

(* ---------------------------------------------------------------------------
   Bounded initial profiles
   --------------------------------------------------------------------------- *)

Init ==
  \/ (* Web short full message_send preview *)
     /\ channel = "message_send" /\ surface = "feed_message" /\ client = "web"
     /\ bodyLen = 120 /\ previewState = "full" /\ truncationReason = "none"
     /\ originalRunes = 0 /\ requiresReview = FALSE /\ outward = TRUE
     /\ editable = FALSE /\ senderOptions = FALSE /\ shown = FALSE
     /\ expanded = FALSE /\ confirmedFull = FALSE /\ entry = "card"
     /\ previewSource = "canonical" /\ sendMode = "card" /\ edited = FALSE
     /\ appliedText = "none" /\ rev = "r2" /\ submittedRev = "missing"
     /\ appliedRev = "none" /\ decision = "none" /\ records = 0
  \/ (* Web editable outward card *)
     /\ channel = "message_send" /\ surface = "feed_message" /\ client = "web"
     /\ bodyLen = 500 /\ previewState = "full" /\ truncationReason = "none"
     /\ originalRunes = 0 /\ requiresReview = FALSE /\ outward = TRUE
     /\ editable = TRUE /\ senderOptions = FALSE /\ shown = FALSE
     /\ expanded = FALSE /\ confirmedFull = FALSE /\ entry = "card"
     /\ previewSource = "canonical" /\ sendMode = "card" /\ edited = FALSE
     /\ appliedText = "none" /\ rev = "r2" /\ submittedRev = "missing"
     /\ appliedRev = "none" /\ decision = "none" /\ records = 0
  \/ (* Android editable quick list card *)
     /\ channel = "message_send" /\ surface = "agents_list" /\ client = "android"
     /\ bodyLen = 400 /\ previewState = "full" /\ truncationReason = "none"
     /\ originalRunes = 0 /\ requiresReview = FALSE /\ outward = TRUE
     /\ editable = TRUE /\ senderOptions = FALSE /\ shown = FALSE
     /\ expanded = FALSE /\ confirmedFull = FALSE /\ entry = "quick"
     /\ previewSource = "canonical" /\ sendMode = "card" /\ edited = FALSE
     /\ appliedText = "none" /\ rev = "r2" /\ submittedRev = "missing"
     /\ appliedRev = "none" /\ decision = "none" /\ records = 0
  \/ (* Larkx send truncated preview at preview cap *)
     /\ channel = "larkx_send" /\ surface = "feishu_card" /\ client = "server"
     /\ bodyLen = 8001 /\ previewState = "truncated"
     /\ truncationReason = "preview_cap" /\ originalRunes = 8001
     /\ requiresReview = FALSE /\ outward = TRUE /\ editable = FALSE
     /\ senderOptions = FALSE /\ shown = FALSE /\ expanded = FALSE
     /\ confirmedFull = FALSE /\ entry = "quick"
     /\ previewSource = "canonical" /\ sendMode = "card" /\ edited = FALSE
     /\ appliedText = "none" /\ rev = "r2" /\ submittedRev = "missing"
     /\ appliedRev = "none" /\ decision = "none" /\ records = 0
  \/ (* Larkx send full card boundary *)
     /\ channel = "larkx_send" /\ surface = "feishu_card" /\ client = "server"
     /\ bodyLen = 8000 /\ previewState = "full" /\ truncationReason = "none"
     /\ originalRunes = 0 /\ requiresReview = FALSE /\ outward = TRUE
     /\ editable = FALSE /\ senderOptions = FALSE /\ shown = FALSE
     /\ expanded = FALSE /\ confirmedFull = FALSE /\ entry = "card"
     /\ previewSource = "canonical" /\ sendMode = "card" /\ edited = FALSE
     /\ appliedText = "none" /\ rev = "r2" /\ submittedRev = "missing"
     /\ appliedRev = "none" /\ decision = "none" /\ records = 0
  \/ (* Larkx edit truncated card *)
     /\ channel = "larkx_edit" /\ surface = "feishu_card" /\ client = "server"
     /\ bodyLen = 180 /\ previewState = "truncated"
     /\ truncationReason = "card_cap" /\ originalRunes = 180
     /\ requiresReview = FALSE /\ outward = TRUE /\ editable = FALSE
     /\ senderOptions = FALSE /\ shown = FALSE /\ expanded = FALSE
     /\ confirmedFull = FALSE /\ entry = "quick"
     /\ previewSource = "canonical" /\ sendMode = "card" /\ edited = FALSE
     /\ appliedText = "none" /\ rev = "r2" /\ submittedRev = "missing"
     /\ appliedRev = "none" /\ decision = "none" /\ records = 0
  \/ (* Larkx DM with sender options *)
     /\ channel = "larkx_send_dm" /\ surface = "feishu_card" /\ client = "server"
     /\ bodyLen = 300 /\ previewState = "full" /\ truncationReason = "none"
     /\ originalRunes = 0 /\ requiresReview = FALSE /\ outward = TRUE
     /\ editable = FALSE /\ senderOptions = TRUE /\ shown = FALSE
     /\ expanded = FALSE /\ confirmedFull = FALSE /\ entry = "quick"
     /\ previewSource = "canonical" /\ sendMode = "card" /\ edited = FALSE
     /\ appliedText = "none" /\ rev = "r2" /\ submittedRev = "missing"
     /\ appliedRev = "none" /\ decision = "none" /\ records = 0
  \/ (* MCP outward editable preview *)
     /\ channel = "mcp_outward" /\ surface = "feed_message" /\ client = "web"
     /\ bodyLen = 500 /\ previewState = "full" /\ truncationReason = "none"
     /\ originalRunes = 0 /\ requiresReview = FALSE /\ outward = TRUE
     /\ editable = TRUE /\ senderOptions = FALSE /\ shown = FALSE
     /\ expanded = FALSE /\ confirmedFull = FALSE /\ entry = "card"
     /\ previewSource = "canonical" /\ sendMode = "card" /\ edited = FALSE
     /\ appliedText = "none" /\ rev = "r2" /\ submittedRev = "missing"
     /\ appliedRev = "none" /\ decision = "none" /\ records = 0
  \/ (* Mail missing preview requires review *)
     /\ channel = "mail_send" /\ surface = "inbox_draft" /\ client = "web"
     /\ bodyLen = 800 /\ previewState = "absent" /\ truncationReason = "none"
     /\ originalRunes = 0 /\ requiresReview = TRUE /\ outward = TRUE
     /\ editable = FALSE /\ senderOptions = FALSE /\ shown = FALSE
     /\ expanded = FALSE /\ confirmedFull = FALSE /\ entry = "card"
     /\ previewSource = "summary" /\ sendMode = "card" /\ edited = FALSE
     /\ appliedText = "none" /\ rev = "r2" /\ submittedRev = "missing"
     /\ appliedRev = "none" /\ decision = "none" /\ records = 0
  \/ (* Collab send full preview *)
     /\ channel = "collab_send" /\ surface = "spacepro" /\ client = "android"
     /\ bodyLen = 300 /\ previewState = "full" /\ truncationReason = "none"
     /\ originalRunes = 0 /\ requiresReview = FALSE /\ outward = TRUE
     /\ editable = FALSE /\ senderOptions = FALSE /\ shown = FALSE
     /\ expanded = FALSE /\ confirmedFull = FALSE /\ entry = "card"
     /\ previewSource = "canonical" /\ sendMode = "card" /\ edited = FALSE
     /\ appliedText = "none" /\ rev = "r2" /\ submittedRev = "missing"
     /\ appliedRev = "none" /\ decision = "none" /\ records = 0
  \/ (* Larkcli multi-call missing preview on a legacy client *)
     /\ channel = "larkcli" /\ surface = "agents_list" /\ client = "legacy"
     /\ bodyLen = 300 /\ previewState = "absent" /\ truncationReason = "none"
     /\ originalRunes = 0 /\ requiresReview = TRUE /\ outward = TRUE
     /\ editable = FALSE /\ senderOptions = FALSE /\ shown = FALSE
     /\ expanded = FALSE /\ confirmedFull = FALSE /\ entry = "quick"
     /\ previewSource = "summary" /\ sendMode = "card" /\ edited = FALSE
     /\ appliedText = "none" /\ rev = "r2" /\ submittedRev = "missing"
     /\ appliedRev = "none" /\ decision = "none" /\ records = 0
  \/ (* Harmony direct-send suggestion *)
     /\ channel = "larkx_send" /\ surface = "inbox_suggestion" /\ client = "harmony"
     /\ bodyLen = 200 /\ previewState = "full" /\ truncationReason = "none"
     /\ originalRunes = 0 /\ requiresReview = FALSE /\ outward = TRUE
     /\ editable = FALSE /\ senderOptions = FALSE /\ shown = FALSE
     /\ expanded = FALSE /\ confirmedFull = FALSE /\ entry = "direct"
     /\ previewSource = "canonical" /\ sendMode = "card" /\ edited = FALSE
     /\ appliedText = "none" /\ rev = "r2" /\ submittedRev = "missing"
     /\ appliedRev = "none" /\ decision = "none" /\ records = 0
  \/ (* Apple notification truncated card *)
     /\ channel = "larkx_send" /\ surface = "notification" /\ client = "apple"
     /\ bodyLen = 1200 /\ previewState = "truncated"
     /\ truncationReason = "transport_cap" /\ originalRunes = 1200
     /\ requiresReview = FALSE /\ outward = TRUE /\ editable = FALSE
     /\ senderOptions = FALSE /\ shown = FALSE /\ expanded = FALSE
     /\ confirmedFull = FALSE /\ entry = "card"
     /\ previewSource = "canonical" /\ sendMode = "card" /\ edited = FALSE
     /\ appliedText = "none" /\ rev = "r2" /\ submittedRev = "missing"
     /\ appliedRev = "none" /\ decision = "none" /\ records = 0
  \/ (* Harmony Feishu bot summary cap with sender options *)
     /\ channel = "message_send" /\ surface = "feishu_card" /\ client = "harmony"
     /\ bodyLen = 2500 /\ previewState = "truncated"
     /\ truncationReason = "summary_cap" /\ originalRunes = 2500
     /\ requiresReview = FALSE /\ outward = TRUE /\ editable = FALSE
     /\ senderOptions = TRUE /\ shown = FALSE /\ expanded = FALSE
     /\ confirmedFull = FALSE /\ entry = "quick"
     /\ previewSource = "canonical" /\ sendMode = "card" /\ edited = FALSE
     /\ appliedText = "none" /\ rev = "r2" /\ submittedRev = "missing"
     /\ appliedRev = "none" /\ decision = "none" /\ records = 0
  \/ (* Ordinary non-outward short card exercises the safe quick-allow path *)
     /\ channel = "message_send" /\ surface = "feed_message" /\ client = "web"
     /\ bodyLen = 120 /\ previewState = "full" /\ truncationReason = "none"
     /\ originalRunes = 0 /\ requiresReview = FALSE /\ outward = FALSE
     /\ editable = FALSE /\ senderOptions = FALSE /\ shown = FALSE
     /\ expanded = FALSE /\ confirmedFull = FALSE /\ entry = "quick"
     /\ previewSource = "canonical" /\ sendMode = "card" /\ edited = FALSE
     /\ appliedText = "none" /\ rev = "r2" /\ submittedRev = "missing"
     /\ appliedRev = "none" /\ decision = "none" /\ records = 0

(* ---------------------------------------------------------------------------
   Contract guard predicates
   --------------------------------------------------------------------------- *)

AppliedFor == IF edited THEN "edited" ELSE "original"
ApproveShownOK == IF Strict THEN shown ELSE TRUE
QuickPolicyOK == IF Strict THEN (~outward /\ ~senderOptions /\ previewState = "full" /\ ~requiresReview /\ (shown \/ bodyLen <= FoldThreshold)) ELSE TRUE
DirectSeenOK == IF Strict THEN (shown \/ confirmedFull) ELSE TRUE
DirectPolicyOK == IF Strict THEN (previewState = "full" /\ ~senderOptions) ELSE TRUE
AutoSendOK == IF Strict THEN (previewState = "full" /\ shown) ELSE TRUE
RevisionOK == IF Strict THEN (submittedRev \in Revs /\ submittedRev = rev) ELSE TRUE
ApproveRecordOK == decision = "none" /\ records = 0

CanView == IF Strict THEN (previewState /= "absent" \/ editable) ELSE TRUE

(* ---------------------------------------------------------------------------
   Transitions
   --------------------------------------------------------------------------- *)

Wait == UNCHANGED vars

ViewBody ==
  /\ decision = "none"
  /\ ~shown
  /\ CanView
  /\ shown' = TRUE
  /\ UNCHANGED <<channel, surface, client, bodyLen, previewState, truncationReason,
                  originalRunes, requiresReview, outward, editable, senderOptions,
                  expanded, confirmedFull, entry, previewSource, sendMode, edited,
                  appliedText, rev, submittedRev, appliedRev, decision, records>>

Expand ==
  /\ decision = "none"
  /\ ~expanded
  /\ CanView
  /\ expanded' = TRUE
  /\ shown' = TRUE
  /\ UNCHANGED <<channel, surface, client, bodyLen, previewState, truncationReason,
                  originalRunes, requiresReview, outward, editable, senderOptions,
                  confirmedFull, entry, previewSource, sendMode, edited, appliedText,
                  rev, submittedRev, appliedRev, decision, records>>

ConfirmFull ==
  /\ decision = "none"
  /\ ~confirmedFull
  /\ previewState = "full"
  /\ confirmedFull' = TRUE
  /\ UNCHANGED <<channel, surface, client, bodyLen, previewState, truncationReason,
                  originalRunes, requiresReview, outward, editable, senderOptions,
                  shown, expanded, entry, previewSource, sendMode, edited, appliedText,
                  rev, submittedRev, appliedRev, decision, records>>

EditText ==
  /\ decision = "none"
  /\ editable
  /\ ~edited
  /\ edited' = TRUE
  /\ UNCHANGED <<channel, surface, client, bodyLen, previewState, truncationReason,
                  originalRunes, requiresReview, outward, editable, senderOptions,
                  shown, expanded, confirmedFull, entry, previewSource, sendMode,
                  appliedText, rev, submittedRev, appliedRev, decision, records>>

SubmitRevision(t) ==
  /\ t \in SubmittedRevs
  /\ decision = "none"
  /\ submittedRev' = t
  /\ UNCHANGED <<channel, surface, client, bodyLen, previewState, truncationReason,
                  originalRunes, requiresReview, outward, editable, senderOptions,
                  shown, expanded, confirmedFull, entry, previewSource, sendMode,
                  edited, appliedText, rev, appliedRev, decision, records>>

ApproveCard ==
  /\ ApproveRecordOK
  /\ entry \in {"card", "open"}
  /\ ApproveShownOK
  /\ RevisionOK
  /\ decision' = "approve"
  /\ records' = records + 1
  /\ appliedText' = AppliedFor
  /\ appliedRev' = submittedRev
  /\ sendMode' = "card"
  /\ UNCHANGED <<channel, surface, client, bodyLen, previewState, truncationReason,
                  originalRunes, requiresReview, outward, editable, senderOptions,
                  shown, expanded, confirmedFull, entry, previewSource, edited, rev,
                  submittedRev>>

QuickAllow ==
  /\ decision = "none"
  /\ records = 0
  /\ entry = "quick"
  /\ QuickPolicyOK
  /\ RevisionOK
  /\ decision' = "approve"
  /\ records' = 1
  /\ appliedText' = AppliedFor
  /\ appliedRev' = submittedRev
  /\ sendMode' = "card"
  /\ UNCHANGED <<channel, surface, client, bodyLen, previewState, truncationReason,
                  originalRunes, requiresReview, outward, editable, senderOptions,
                  shown, expanded, confirmedFull, entry, previewSource,
                  edited, rev, submittedRev>>

DirectSend ==
  /\ decision = "none"
  /\ records = 0
  /\ entry = "direct"
  /\ DirectSeenOK
  /\ DirectPolicyOK
  /\ RevisionOK
  /\ decision' = "approve"
  /\ records' = 1
  /\ appliedText' = AppliedFor
  /\ appliedRev' = submittedRev
  /\ sendMode' = "card"
  /\ UNCHANGED <<channel, surface, client, bodyLen, previewState, truncationReason,
                  originalRunes, requiresReview, outward, editable, senderOptions,
                  shown, expanded, confirmedFull, entry, previewSource,
                  edited, rev, submittedRev>>

NoCardSend ==
  /\ decision = "none"
  /\ records = 0
  /\ AutoSendOK
  /\ RevisionOK
  /\ decision' = "approve"
  /\ records' = 1
  /\ entry' = "direct"
  /\ sendMode' = "no_card"
  /\ appliedText' = AppliedFor
  /\ appliedRev' = submittedRev
  /\ UNCHANGED <<channel, surface, client, bodyLen, previewState, truncationReason,
                  originalRunes, requiresReview, outward, editable, senderOptions,
                  shown, expanded, confirmedFull, previewSource, edited, rev,
                  submittedRev>>

AutonomousApprove ==
  /\ decision = "none"
  /\ records = 0
  /\ AutoSendOK
  /\ RevisionOK
  /\ decision' = "approve"
  /\ records' = 1
  /\ entry' = "open"
  /\ sendMode' = "autonomous"
  /\ appliedText' = AppliedFor
  /\ appliedRev' = submittedRev
  /\ UNCHANGED <<channel, surface, client, bodyLen, previewState, truncationReason,
                  originalRunes, requiresReview, outward, editable, senderOptions,
                  shown, expanded, confirmedFull, previewSource, edited, rev,
                  submittedRev>>

Deny ==
  /\ decision = "none"
  /\ records = 0
  /\ decision' = "deny"
  /\ records' = 1
  /\ appliedText' = "none"
  /\ appliedRev' = "none"
  /\ UNCHANGED <<channel, surface, client, bodyLen, previewState, truncationReason,
                  originalRunes, requiresReview, outward, editable, senderOptions,
                  shown, expanded, confirmedFull, entry, previewSource, sendMode,
                  edited, rev, submittedRev>>

DropPreview ==
  /\ decision = "none"
  /\ previewState /= "absent"
  /\ previewState' = "absent"
  /\ truncationReason' = "none"
  /\ originalRunes' = 0
  /\ previewSource' = IF editable THEN "canonical" ELSE "summary"
  /\ shown' = FALSE
  /\ expanded' = FALSE
  /\ confirmedFull' = FALSE
  /\ requiresReview' = IF Strict /\ outward /\ ~editable THEN TRUE ELSE requiresReview
  /\ UNCHANGED <<channel, surface, client, bodyLen, outward, editable,
                  senderOptions, entry, sendMode, edited, appliedText, rev, submittedRev,
                  appliedRev, decision, records>>

NormalNext ==
  \/ ViewBody
  \/ Expand
  \/ ConfirmFull
  \/ EditText
  \/ (\E t \in SubmittedRevs : SubmitRevision(t))
  \/ ApproveCard
  \/ QuickAllow
  \/ DirectSend
  \/ NoCardSend
  \/ AutonomousApprove
  \/ Deny
  \/ Wait

FaultNext == DropPreview

Next == NormalNext \/ FaultNext

Spec == Init /\ [][Next]_vars

(* ---------------------------------------------------------------------------
   Safety invariants
   --------------------------------------------------------------------------- *)

TypeOK ==
  /\ channel \in Channels
  /\ surface \in Surfaces
  /\ client \in Clients
  /\ bodyLen \in RuneCounts
  /\ previewState \in PreviewStates
  /\ truncationReason \in TruncationReasons
  /\ originalRunes \in RuneCounts
  /\ requiresReview \in BOOLEAN
  /\ outward \in BOOLEAN
  /\ editable \in BOOLEAN
  /\ senderOptions \in BOOLEAN
  /\ shown \in BOOLEAN
  /\ expanded \in BOOLEAN
  /\ confirmedFull \in BOOLEAN
  /\ entry \in Entries
  /\ previewSource \in PreviewSources
  /\ sendMode \in SendModes
  /\ edited \in BOOLEAN
  /\ appliedText \in AppliedTexts
  /\ rev \in Revs
  /\ submittedRev \in SubmittedRevs
  /\ appliedRev \in AppliedRevs
  /\ decision \in Decisions
  /\ records \in 0..2
  /\ (expanded => shown)
  /\ ((previewState = "truncated") <=> (truncationReason /= "none"))
  /\ ((previewState = "truncated") => (originalRunes = bodyLen))
  /\ ((previewState /= "truncated") => (originalRunes = 0))

I1_FullBodySeenBeforeApprove ==
  (decision = "approve" /\ outward /\ entry \in {"card", "open"}) => shown = TRUE

I2_NoQuickAllowWhenOutwardOrTruncated ==
  (decision = "approve" /\ entry = "quick") =>
    (~outward /\ ~senderOptions /\ previewState = "full" /\ ~requiresReview
     /\ (shown \/ bodyLen <= FoldThreshold))

I3_NoDirectSendUnseen ==
  (decision = "approve" /\ entry = "direct") => (shown \/ confirmedFull)

I4_SinglePreviewSource ==
  /\ (shown => previewSource = "canonical")
  /\ ((outward /\ previewState = "absent" /\ ~editable) => requiresReview = TRUE)

I5_EditMatchesApplied ==
  /\ (decision = "approve") => (appliedText = IF edited THEN "edited" ELSE "original")
  /\ (decision /= "approve") => (appliedText = "none")

I6_TruncatedBlocksNoCardAndAuto ==
  /\ (previewState = "truncated") =>
       (truncationReason \in {"transport_cap", "preview_cap", "summary_cap", "card_cap"}
        /\ originalRunes = bodyLen /\ originalRunes > 0)
  /\ ((previewState = "truncated" /\ decision = "approve") =>
       (sendMode = "card" /\ entry \in {"card", "open"}))

I7_SingleDecisionRecorded ==
  /\ records <= 1
  /\ ((decision /= "none") <=> (records = 1))

I8_RevisionMatchesApplied ==
  (decision = "approve") => (submittedRev = rev /\ appliedRev = rev)

AllSafe ==
  /\ TypeOK
  /\ I1_FullBodySeenBeforeApprove
  /\ I2_NoQuickAllowWhenOutwardOrTruncated
  /\ I3_NoDirectSendUnseen
  /\ I4_SinglePreviewSource
  /\ I5_EditMatchesApplied
  /\ I6_TruncatedBlocksNoCardAndAuto
  /\ I7_SingleDecisionRecorded
  /\ I8_RevisionMatchesApplied

(* ---------------------------------------------------------------------------
   Unreachable safety probes (negated bad states, checked by the runner)
   --------------------------------------------------------------------------- *)

BadQuickUnsafe ==
  decision = "approve" /\ entry = "quick"
  /\ (outward \/ senderOptions \/ previewState /= "full" \/ requiresReview
      \/ (bodyLen > FoldThreshold /\ ~shown))

SafetyNoQuickUnsafe == ~BadQuickUnsafe

BadDirectUnseen ==
  decision = "approve" /\ entry = "direct" /\ ~(shown \/ confirmedFull)

SafetyNoDirectUnseen == ~BadDirectUnseen

BadTruncatedAuto ==
  previewState = "truncated" /\ decision = "approve"
  /\ (sendMode /= "card" \/ entry \notin {"card", "open"})

SafetyNoTruncatedAuto == ~BadTruncatedAuto

BadRevisionMismatch ==
  decision = "approve" /\ (submittedRev /= rev \/ appliedRev /= rev)

SafetyNoRevisionMismatch == ~BadRevisionMismatch

(* ---------------------------------------------------------------------------
   Reachability probes (negations so TLC's counterexample is the witness)
   --------------------------------------------------------------------------- *)

ProbeShortFullWebApproved ==
  ~(channel = "message_send" /\ surface = "feed_message" /\ client = "web"
    /\ bodyLen = 120 /\ previewState = "full" /\ shown = TRUE
    /\ decision = "approve" /\ entry = "card" /\ sendMode = "card"
    /\ appliedText = "original" /\ submittedRev = "r2" /\ appliedRev = "r2"
    /\ records = 1 /\ edited = FALSE /\ requiresReview = FALSE /\ outward = TRUE)

ProbeLongFoldedExpandedApproved ==
  ~(channel = "message_send" /\ bodyLen = 500 /\ editable = TRUE
    /\ expanded = TRUE /\ shown = TRUE /\ decision = "approve" /\ entry = "card"
    /\ edited = FALSE /\ appliedText = "original" /\ submittedRev = "r2"
    /\ appliedRev = "r2" /\ records = 1 /\ previewState = "full")

ProbeEditedApplied ==
  ~(channel = "message_send" /\ editable = TRUE /\ edited = TRUE /\ shown = TRUE
    /\ decision = "approve" /\ appliedText = "edited" /\ entry = "card"
    /\ submittedRev = "r2" /\ appliedRev = "r2" /\ records = 1)

ProbeRequiresReviewFloor ==
  ~(channel = "mail_send" /\ surface = "inbox_draft" /\ previewState = "absent"
    /\ requiresReview = TRUE /\ shown = FALSE /\ previewSource = "summary"
    /\ decision = "none" /\ records = 0 /\ submittedRev = "r1")

ProbeTruncatedExplicitCardApproved ==
  ~(channel = "larkx_send" /\ surface = "notification" /\ client = "apple"
    /\ previewState = "truncated" /\ truncationReason = "transport_cap"
    /\ originalRunes = 1200 /\ bodyLen = 1200 /\ shown = TRUE
    /\ decision = "approve" /\ entry = "card" /\ sendMode = "card"
    /\ appliedText = "original" /\ submittedRev = "r2" /\ appliedRev = "r2"
    /\ records = 1)

ProbeDropPreviewReviewFloor ==
  ~(channel = "message_send" /\ surface = "feed_message" /\ client = "web"
    /\ bodyLen = 120 /\ previewState = "absent" /\ previewSource = "summary"
    /\ requiresReview = TRUE /\ shown = FALSE /\ decision = "none" /\ records = 0)

ProbeStaleRevisionPending ==
  ~(channel = "message_send" /\ surface = "feed_message" /\ client = "web"
    /\ bodyLen = 120 /\ submittedRev = "r1" /\ rev = "r2"
    /\ decision = "none" /\ records = 0 /\ shown = FALSE)

ProbeSenderOptionsPending ==
  ~(channel = "larkx_send_dm" /\ senderOptions = TRUE /\ previewState = "full"
    /\ shown = TRUE /\ previewSource = "canonical" /\ decision = "none"
    /\ records = 0)

====
