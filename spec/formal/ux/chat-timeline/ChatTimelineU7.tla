---- MODULE ChatTimelineU7 ----
(* Bounded L1 TLA+ model of the U7 chat timeline causal ordering contract
   (docs/review/ux-invariants.md, docs/operations/dual-track-verification.md).

   The model covers the bounded interaction of the two chat streams that a
   client merges into one inline timeline:

   * the hub feed stream: HubEmitsFeed with an optional causal anchor
     (after_item_id / causal_seq) or no causal anchor (legacy / unanchored),
     out-of-order WebSocket delivery (DeliverWsFeed), non-resume catch-up
     (CatchUpFeed) and older feed pages (PrependFeedPage);
   * the node transcript stream: NodeEmitsUserItem, NodeEmitsAssistantItem,
     out-of-order WebSocket delivery (DeliverWsItem), non-resume catch-up
     (CatchUpItems) and older transcript pages (PrependTranscriptPage);
   * bidirectional clock skew skew in {-1, 0, +1}: node timestamps are the
     hub base timestamp plus skew, so either clock can be ahead;
   * the optimistic send lifecycle: DeliverOptimisticBubble, UserSendAccepted
     and EchoUserItem (authoritative echo reconciles 1:1 and removes the
     optimistic bubble);
   * placement: ResolveAnchor (explicit after_item_id resolves only when the
     anchor item is visible), SettleFallback (deterministic fallback so a hold
     can never deadlock, after all known user items), ClearFloor (drops older
     entries), BranchRewind (atomic authoritative tail replacement, the only
     rewrite that clears the monotonic placement epoch), EnterBeforeClear,
     PrependOlderHistoryPage and ReconcileScope (unknown-anchor defer/promote
     and scope/before-clear reconciliation against the loaded snapshot),
     OverflowRetraction (bounded-retraction evidence truncation with a stale
     unproven-card replay that must fail closed rather than default to keep)
     and RenderTimeline (materializes the single ordering key: causal_seq,
     then ns, then ms fallback, then id; invalid time is Unknown and never
     Epoch/0).

   Branch rewind compares transcript-space effective causal sequences only:
   a card's independent Hub feed causal_seq (FeedCausalSeq) is never compared
   with transcript RewindToTurn. The older-history card f1 stays in received
   state (deferred while its anchor u1 is outside the loaded window), and
   PromoteRewind resolves it once u1 is loaded by PrependOlderHistoryPage and
   the scope is not paused; ReconcileScope applies the same reconciliation when
   leaving before-clear or switching/remounting a scope. Retracted tail card f2
   never resurrects after BranchRewind.

   CausalAware = TRUE models the U7 causal-aware client: anchored cards wait
   for their anchor, unanchored cards are held until the deterministic settled
   fallback, and the rendered order uses the causal key. CausalAware = FALSE
   is the deliberately buggy wall-clock-only ablation mode (not the safe
   legacy-hub fallback): cards are placed immediately by timestamp and
   unresolved cards flash inline, so TLC must violate AllSafe and
   NoUnanchoredCardFlash (see cfg/ablate.cfg, cfg/ablate_causal.cfg and
   cfg/ablate_unanchored.cfg). The safe legacy-hub fallback
   (hub.causal_fields = false) is verified by the shared contract fixtures in
   spec/fixtures/chat-timeline/.

   Bounds: two feed cards (f1 anchored to turn 1, f2 unanchored), two user
   items (u1 turn 1, u2 turn 2), one assistant item (a1 turn 1), one
   optimistic bubble (opt) and three clock skew values. Every set, sequence
   and counter ranges over a finite domain. *)

EXTENDS Integers, Sequences, TLC

CONSTANT CausalAware

Skews == {-1, 0, 1}
Users == {"u1", "u2"}
Assistants == {"a1"}
Items == Users \cup Assistants
Cards == {"f1", "f2"}
EntryIds == Items \cup Cards \cup {"opt"}
OlderTranscript == {"u1", "a1"}
NodeUserItems == {"u1"}
Origins == {"fresh", "offline", "reconnected", "caught_up_feed", "caught_up_items"}

TimeUnknown == -1
Master == <<"u1", "a1", "u2", "opt", "f1", "f2">>

VARIABLES
  skew, connected, origin,
  inboxFeed, missedFeed, receivedFeed,
  inboxItems, missedItems, visibleItems,
  resolved, settled,
  floor, optimistic, accepted, rewritten,
  scopePaused, retractionTruncated, rendered,
  chainedRewind, survivingProof, turnCardVerdict

vars == <<skew, connected, origin, inboxFeed, missedFeed, receivedFeed,
          inboxItems, missedItems, visibleItems,
          resolved, settled, floor, optimistic, accepted,
          rewritten, scopePaused, retractionTruncated, rendered,
          chainedRewind, survivingProof, turnCardVerdict>>

UnchangedProof == UNCHANGED <<chainedRewind, survivingProof, turnCardVerdict>>

(* ---------------------------------------------------------------------------
   Static maps and bounded ordering key
   --------------------------------------------------------------------------- *)

NsPerMs == 1000000

NodeBaseMs(e) ==
  IF e = "u1" THEN 2
  ELSE IF e = "a1" THEN 3
  ELSE 4

NodeBaseNs(e) == NodeBaseMs(e) * NsPerMs

(* Hub card f1 carries a 2 ms timestamp expressed in nanoseconds
   (2_000_000 ns); the unanchored legacy card f2 has no nanosecond timestamp
   and falls back to its 3 ms timestamp (3_000_000 ns). Node items carry
   (NodeBaseMs(e) + skew) * NsPerMs nanoseconds for skew in {-1, 0, +1}, so
   the maximum timestamp is 5_000_000 ns. No entry ever has time 0 (Epoch). *)
AtNs(e) ==
  IF e = "f1" THEN 2 * NsPerMs
  ELSE IF e = "f2" THEN TimeUnknown
  ELSE NodeBaseNs(e) + skew * NsPerMs

AtMs(e) ==
  IF e = "f1" THEN 2
  ELSE IF e = "f2" THEN 3
  ELSE NodeBaseMs(e) + skew

ItemTurn(i) == IF i = "u1" \/ i = "a1" THEN 1 ELSE 2

AnchorTurn(c) == IF c = "f1" THEN 1 ELSE 0

AnchorItem(c) == IF c = "f1" THEN "u1" ELSE "none"

(* Independent coordinate spaces: Hub feed causal_seq is not transcript space. *)
FeedCausalSeq(c) == IF c = "f1" THEN 50 ELSE 1
RewindToTurn == 1
PromoteRewind(res, recv, set, vis, blocked) == IF "f1" \in recv /\ ~("f1" \in res) /\ ~("f1" \in set) /\ "u1" \in vis /\ ~blocked THEN res \cup {"f1"} ELSE res

MaxUserTurn(vis) ==
  IF "u2" \in vis THEN 2
  ELSE IF "u1" \in vis THEN 1
  ELSE 0

(* Card turn used by ClearFloor and the clear-floor invariant. Resolved cards
   use their anchor turn, settled cards use the highest visible user turn, and
   unsettled cards use AnchorTurn(c); ClearFloor therefore drops an unsettled
   card when anchor_turn < floor, consistent with the fixture reference
   engine (spec/fixtures/chat-timeline). *)
CardTurnV(c, vis, res, set) ==
  IF c \in res THEN (AnchorTurn(c))
  ELSE IF c \in set THEN (MaxUserTurn(vis))
  ELSE AnchorTurn(c)

CardTurn(c, vis) == CardTurnV(c, vis, resolved, settled)

EffectiveTurn(e) ==
  IF e \in Cards THEN CardTurn(e, visibleItems)
  ELSE IF e = "opt" THEN 2
  ELSE ItemTurn(e)

RoleRank(e) ==
  IF e = "u1" \/ e = "u2" \/ e = "opt" THEN 0
  ELSE IF e = "a1" THEN 1
  ELSE 2

IdRank(e) ==
  IF e = "u1" THEN 1
  ELSE IF e = "u2" THEN 2
  ELSE IF e = "a1" THEN 3
  ELSE IF e = "f1" THEN 4
  ELSE IF e = "f2" THEN 5
  ELSE 6

(* Causal sequence of a rendered entry. Cards use their anchor turn when
   resolved and the highest known user turn when settled by the deterministic
   fallback (0 when no user item is visible, so a fallback never sorts before
   a known user item). Items use their turn and the optimistic bubble uses
   turn 2. *)
CardCausalSeqV(c, vis, res, set) ==
  IF c \in res THEN AnchorTurn(c)
  ELSE IF c \in set THEN MaxUserTurn(vis)
  ELSE 0

CausalSeqV(e, vis, res, set) ==
  IF e = "u1" \/ e = "a1" THEN 1
  ELSE IF e = "u2" \/ e = "opt" THEN 2
  ELSE IF e \in Cards THEN CardCausalSeqV(e, vis, res, set)
  ELSE 0

(* Unified time key: bucket 0 when a positive ns or ms timestamp exists, else
   bucket 1 (Unknown: missing, null, <= 0 or invalid, never Epoch/0). The
   value is nanoseconds when at_ns > 0, else at_ms * NsPerMs when at_ms > 0,
   else 0 (with bucket 1 it sorts after every known time). Both units use the
   same nanosecond scale: nanosecond entries are never banded ahead of
   millisecond-only entries. *)
TimeBucket(e) ==
  IF AtNs(e) > 0 \/ AtMs(e) > 0 THEN 0 ELSE 1

TimeValueNs(e) ==
  IF AtNs(e) > 0 THEN AtNs(e)
  ELSE IF AtMs(e) > 0 THEN AtMs(e) * NsPerMs
  ELSE 0

(* Lexicographic comparison over tuples; no packed integer arithmetic that
   could overflow or bucket raw ns ahead of raw ms. In causal mode every
   rendered entry has a causal sequence (items by turn, cards by anchor or
   fallback turn), so the causal tuple is
   (causal_seq, role_rank, time_bucket, time_value_ns, id_rank). Legacy hubs
   and the wall-clock ablation use the fallback tuple
   (time_bucket, time_value_ns, id_rank) only. *)
CausalLessV(a, b, vis, res, set) ==
  IF CausalSeqV(a, vis, res, set) /= CausalSeqV(b, vis, res, set)
  THEN CausalSeqV(a, vis, res, set) < CausalSeqV(b, vis, res, set)
  ELSE IF RoleRank(a) /= RoleRank(b) THEN RoleRank(a) < RoleRank(b)
  ELSE IF TimeBucket(a) /= TimeBucket(b) THEN TimeBucket(a) < TimeBucket(b)
  ELSE IF TimeValueNs(a) /= TimeValueNs(b) THEN TimeValueNs(a) < TimeValueNs(b)
  ELSE IdRank(a) < IdRank(b)

FallbackLessV(a, b) ==
  IF TimeBucket(a) /= TimeBucket(b) THEN TimeBucket(a) < TimeBucket(b)
  ELSE IF TimeValueNs(a) /= TimeValueNs(b) THEN TimeValueNs(a) < TimeValueNs(b)
  ELSE IdRank(a) < IdRank(b)

KeyLessV(a, b, vis, res, set) ==
  IF CausalAware THEN CausalLessV(a, b, vis, res, set) ELSE FallbackLessV(a, b)

(* ---------------------------------------------------------------------------
   Rendering: candidates and the single ordering key
   --------------------------------------------------------------------------- *)

CardRendered(c, recv, res, set) ==
  IF CausalAware
  THEN (c \in res \/ c \in set)
  ELSE c \in recv

Candidate(e, vis, recv, res, set, opt, floorV) ==
  IF e \in Cards
  THEN CardRendered(e, recv, res, set)
       /\ CardTurnV(e, vis, res, set) >= floorV
  ELSE IF e = "opt"
  THEN opt
  ELSE e \in vis /\ ItemTurn(e) >= floorV

DisplayV(vis, recv, res, set, opt, floorV) ==
  LET seq == SelectSeq(Master, LAMBDA e : Candidate(e, vis, recv, res, set, opt, floorV))
  IN SortSeq(seq, LAMBDA a, b : KeyLessV(a, b, vis, res, set))

RenderedNow == DisplayV(visibleItems, receivedFeed, resolved, settled, optimistic, floor)

EntrySet(seq) == {seq[i] : i \in 1..Len(seq)}

PosOf(e, seq) ==
  IF e \in EntrySet(seq) THEN CHOOSE i \in 1..Len(seq) : seq[i] = e ELSE 0

(* ---------------------------------------------------------------------------
   Initial state
   --------------------------------------------------------------------------- *)

Init ==
  /\ skew \in Skews
  /\ connected = TRUE
  /\ origin = "fresh"
  /\ inboxFeed = {}
  /\ missedFeed = {}
  /\ receivedFeed = {}
  /\ inboxItems = {}
  /\ missedItems = {}
  /\ visibleItems = {}
  /\ resolved = {}
  /\ settled = {}
  /\ floor = 0
  /\ optimistic = FALSE
  /\ accepted = FALSE
  /\ rewritten = FALSE
  /\ scopePaused = FALSE
  /\ retractionTruncated = FALSE
  /\ chainedRewind = FALSE
  /\ survivingProof = FALSE
  /\ turnCardVerdict = "none"
  /\ rendered = <<>>

(* ---------------------------------------------------------------------------
   Connection, emission and out-of-order delivery
   --------------------------------------------------------------------------- *)

Disconnect ==
  /\ connected
  /\ inboxFeed = {}
  /\ inboxItems = {}
  /\ connected' = FALSE
  /\ origin' = "offline"
  /\ rendered' = <<>>
  /\ UnchangedProof
  /\ UNCHANGED <<retractionTruncated, scopePaused, skew, inboxFeed, missedFeed, receivedFeed,
                 inboxItems, missedItems, visibleItems,
                 resolved, settled, floor, optimistic, accepted,
                 rewritten>>

Reconnect ==
  /\ ~connected
  /\ connected' = TRUE
  /\ origin' = "reconnected"
  /\ rendered' = <<>>
  /\ UnchangedProof
  /\ UNCHANGED <<retractionTruncated, scopePaused, skew, inboxFeed, missedFeed, receivedFeed,
                 inboxItems, missedItems, visibleItems,
                 resolved, settled, floor, optimistic, accepted,
                 rewritten>>

HubEmitsFeed(c) ==
  /\ c \in Cards
  /\ c \notin inboxFeed
  /\ c \notin missedFeed
  /\ c \notin receivedFeed
  /\ CardTurnV(c, visibleItems, resolved, settled) >= floor
  /\ ~(rewritten /\ (c = "f1" \/ c = "f2"))
  /\ inboxFeed' = IF connected THEN inboxFeed \cup {c} ELSE inboxFeed
  /\ missedFeed' = IF connected THEN missedFeed ELSE missedFeed \cup {c}
  /\ rendered' = <<>>
  /\ UnchangedProof
  /\ UNCHANGED <<retractionTruncated, scopePaused, skew, connected, origin, receivedFeed, inboxItems, missedItems,
                 visibleItems, resolved, settled, floor,
                 optimistic, accepted, rewritten>>

DeliverWsFeed(c) ==
  /\ connected
  /\ c \in inboxFeed
  /\ inboxFeed' = inboxFeed \ {c}
  /\ receivedFeed' =
       IF CardTurnV(c, visibleItems, resolved, settled) < floor
       THEN receivedFeed
       ELSE receivedFeed \cup {c}
  /\ rendered' = <<>>
  /\ UnchangedProof
  /\ UNCHANGED <<retractionTruncated, scopePaused, skew, connected, origin, missedFeed, inboxItems, missedItems,
                 visibleItems, resolved, settled, floor,
                 optimistic, accepted, rewritten>>

NodeEmitsUserItem(u) ==
  /\ u \in NodeUserItems
  /\ u \notin inboxItems
  /\ u \notin missedItems
  /\ u \notin visibleItems
  /\ ItemTurn(u) >= floor
  /\ inboxItems' = IF connected THEN inboxItems \cup {u} ELSE inboxItems
  /\ missedItems' = IF connected THEN missedItems ELSE missedItems \cup {u}
  /\ rendered' = <<>>
  /\ UnchangedProof
  /\ UNCHANGED <<retractionTruncated, scopePaused, skew, connected, origin, inboxFeed, missedFeed, receivedFeed,
                 visibleItems, resolved, settled, floor,
                 optimistic, accepted, rewritten>>

NodeEmitsAssistantItem(a) ==
  /\ connected
  /\ a \in Assistants
  /\ a \notin inboxItems
  /\ a \notin missedItems
  /\ a \notin visibleItems
  /\ ItemTurn(a) >= floor
  /\ inboxItems' = IF connected THEN inboxItems \cup {a} ELSE inboxItems
  /\ missedItems' = IF connected THEN missedItems ELSE missedItems \cup {a}
  /\ rendered' = <<>>
  /\ UnchangedProof
  /\ UNCHANGED <<retractionTruncated, scopePaused, skew, connected, origin, inboxFeed, missedFeed, receivedFeed,
                 visibleItems, resolved, settled, floor,
                 optimistic, accepted, rewritten>>

DeliverWsItem(i) ==
  /\ connected
  /\ i \in inboxItems
  /\ inboxItems' = inboxItems \ {i}
  /\ visibleItems' =
       IF ItemTurn(i) < floor THEN visibleItems ELSE visibleItems \cup {i}
  /\ resolved' = IF ~rewritten \/ ItemTurn(i) < floor
       THEN resolved
       ELSE PromoteRewind(resolved, receivedFeed, settled, visibleItems \cup {i}, scopePaused)
  /\ rendered' = <<>>
  /\ UnchangedProof
  /\ UNCHANGED <<retractionTruncated, scopePaused, skew, connected, origin, inboxFeed, missedFeed, receivedFeed,
                 missedItems, settled, floor,
                 optimistic, accepted, rewritten>>

(* ---------------------------------------------------------------------------
   History pagination, non-resume catch-up and optimistic send
   --------------------------------------------------------------------------- *)

PrependTranscriptPage ==
  /\ connected
  /\ ~rewritten
  /\ "u2" \in visibleItems
  /\ \E i \in OlderTranscript :
       i \notin visibleItems /\ i \notin inboxItems /\ i \notin missedItems
       /\ ItemTurn(i) >= floor
  /\ visibleItems' = visibleItems \cup {i \in OlderTranscript : ItemTurn(i) >= floor}
  /\ rendered' = <<>>
  /\ UnchangedProof
  /\ UNCHANGED <<retractionTruncated, scopePaused, skew, connected, origin, inboxFeed, missedFeed, receivedFeed,
                 inboxItems, missedItems, resolved, settled,
                 floor, optimistic, accepted, rewritten>>

PrependFeedPage ==
  /\ connected
  /\ ~rewritten
  /\ visibleItems /= {}
  /\ "f1" \notin receivedFeed
  /\ "f1" \notin inboxFeed
  /\ "f1" \notin missedFeed
  /\ CardTurnV("f1", visibleItems, resolved, settled) >= floor
  /\ receivedFeed' = receivedFeed \cup {"f1"}
  /\ rendered' = <<>>
  /\ UnchangedProof
  /\ UNCHANGED <<retractionTruncated, scopePaused, skew, connected, origin, inboxFeed, missedFeed, inboxItems,
                 missedItems, visibleItems, resolved, settled,
                 floor, optimistic, accepted, rewritten>>

CatchUpFeed ==
  /\ connected
  /\ (origin = "reconnected" \/ origin = "caught_up_items")
  /\ missedFeed /= {}
  /\ origin' = "caught_up_feed"
  /\ inboxFeed' = inboxFeed \cup missedFeed
  /\ missedFeed' = {}
  /\ rendered' = <<>>
  /\ UnchangedProof
  /\ UNCHANGED <<retractionTruncated, scopePaused, skew, connected, receivedFeed, inboxItems, missedItems,
                 visibleItems, resolved, settled, floor,
                 optimistic, accepted, rewritten>>

CatchUpItems ==
  /\ connected
  /\ (origin = "reconnected" \/ origin = "caught_up_feed")
  /\ missedItems /= {}
  /\ origin' = "caught_up_items"
  /\ inboxItems' = inboxItems \cup missedItems
  /\ missedItems' = {}
  /\ rendered' = <<>>
  /\ UnchangedProof
  /\ UNCHANGED <<retractionTruncated, scopePaused, skew, connected, inboxFeed, missedFeed, receivedFeed,
                 visibleItems, resolved, settled, floor,
                 optimistic, accepted, rewritten>>

DeliverOptimisticBubble ==
  /\ ~optimistic
  /\ ~accepted
  /\ "u2" \notin visibleItems
  /\ optimistic' = TRUE
  /\ rendered' = <<>>
  /\ UnchangedProof
  /\ UNCHANGED <<retractionTruncated, scopePaused, skew, connected, origin, inboxFeed, missedFeed, receivedFeed,
                 inboxItems, missedItems, visibleItems, resolved, settled,
                 floor, accepted, rewritten>>

UserSendAccepted ==
  /\ connected
  /\ optimistic
  /\ ~accepted
  /\ accepted' = TRUE
  /\ rendered' = <<>>
  /\ UnchangedProof
  /\ UNCHANGED <<retractionTruncated, scopePaused, skew, connected, origin, inboxFeed, missedFeed, receivedFeed,
                 inboxItems, missedItems, visibleItems, resolved, settled,
                 floor, optimistic, rewritten>>

EchoUserItem ==
  /\ connected
  /\ optimistic
  /\ accepted
  /\ visibleItems' = visibleItems \cup {"u2"}
  /\ optimistic' = FALSE /\ accepted' = FALSE
  /\ rendered' = <<>>
  /\ UnchangedProof
  /\ UNCHANGED <<retractionTruncated, scopePaused, skew, connected, origin, inboxFeed, missedFeed, receivedFeed,
                 inboxItems, missedItems, resolved, settled,
                 floor, rewritten>>

(* ---------------------------------------------------------------------------
   Anchor resolution, deterministic settled fallback, clear floor and rewind
   --------------------------------------------------------------------------- *)

ResolveAnchor(c) ==
  /\ c \in Cards
  /\ c \in receivedFeed
  /\ c \notin resolved
  /\ c \notin settled
  /\ AnchorTurn(c) > 0
  /\ AnchorItem(c) \in visibleItems
  /\ resolved' = resolved \cup {c}
  /\ rendered' = <<>>
  /\ UnchangedProof
  /\ UNCHANGED <<retractionTruncated, scopePaused, skew, connected, origin, inboxFeed, missedFeed, receivedFeed,
                 inboxItems, missedItems, visibleItems, settled,
                 floor, optimistic, accepted, rewritten>>

SettleFallback(c) ==
  /\ c \in Cards
  /\ c \in receivedFeed
  /\ c \notin resolved
  /\ c \notin settled
  /\ settled' = settled \cup {c}
  /\ rendered' = <<>>
  /\ UnchangedProof
  /\ UNCHANGED <<retractionTruncated, scopePaused, skew, connected, origin, inboxFeed, missedFeed, receivedFeed,
                 inboxItems, missedItems, visibleItems, resolved,
                 floor, optimistic, accepted, rewritten>>

ClearFloor ==
  LET nv == {i \in visibleItems : ItemTurn(i) >= 2}
      nr == {c \in receivedFeed : CardTurnV(c, visibleItems, resolved, settled) >= 2}
      nres == {c \in resolved : CardTurnV(c, visibleItems, resolved, settled) >= 2}
      nset == {c \in settled : CardTurnV(c, visibleItems, resolved, settled) >= 2}
  IN /\ floor < 2
     /\ floor' = 2
     /\ visibleItems' = nv
     /\ receivedFeed' = nr
     /\ resolved' = nres
     /\ settled' = nset
     /\ rendered' = <<>>
     /\ UnchangedProof
     /\ UNCHANGED <<retractionTruncated, scopePaused, skew, connected, origin, inboxFeed, missedFeed, inboxItems,
                    missedItems, optimistic, accepted, rewritten>>

BranchRewind ==
  LET rv == visibleItems \ {"u2"}
      rr0 == receivedFeed \ {"f2"}
      rres0 == resolved \ {"f2"}
      rset0 == settled \ {"f2"}
      rr == {c \in rr0 : CardTurnV(c, rv, rres0, rset0) >= floor}
      rres == {c \in rres0 : CardTurnV(c, rv, rres0, rset0) >= floor}
      rset == {c \in rset0 : CardTurnV(c, rv, rres0, rset0) >= floor}
      rinbox == inboxFeed \ {"f2"}
      rmissed == missedFeed \ {"f2"}
      rinboxItems == inboxItems \ {"u2"}
      rmissedItems == missedItems \ {"u2"}
  IN /\ ~rewritten
     /\ "f1" \in receivedFeed
     /\ ("u2" \in visibleItems \/ optimistic \/ "f2" \in receivedFeed \/ "f2" \in settled)
     /\ visibleItems' = rv
     /\ receivedFeed' = rr
     /\ inboxFeed' = rinbox
     /\ missedFeed' = rmissed
     /\ inboxItems' = rinboxItems
     /\ missedItems' = rmissedItems
     /\ resolved' = PromoteRewind(rres, rr, rset, rv, scopePaused)
     /\ settled' = rset
     /\ optimistic' = FALSE
     /\ accepted' = FALSE
     /\ rewritten' = TRUE
     /\ scopePaused' = FALSE
     /\ rendered' = <<>>
     /\ survivingProof' = TRUE
     /\ UNCHANGED <<chainedRewind, turnCardVerdict, retractionTruncated, skew, connected, origin, floor>>

(* Chained rewrite proof invalidation: rewrite 1 leaves a turn surviving
   (survivingProof = TRUE). A chained rewrite retracts that previously proven
   turn, so the surviving proof is rebuilt fresh (FALSE) and the delayed
   pre-rewrite turn-only card is classified from the new proof only: deferred
   when the stale proof was invalidated, kept only if a buggy implementation
   carried the previous proof forward. *)
ChainedBranchRewind ==
  /\ rewritten
  /\ ~chainedRewind
  /\ survivingProof
  /\ floor = 0
  /\ ~scopePaused
  /\ ~retractionTruncated
  /\ turnCardVerdict = "none"
  /\ chainedRewind' = TRUE
  /\ survivingProof' = FALSE
  /\ turnCardVerdict' = IF survivingProof' THEN "kept" ELSE "deferred"
  /\ rendered' = <<>>
  /\ UNCHANGED <<skew, connected, origin, inboxFeed, missedFeed, receivedFeed,
                 inboxItems, missedItems, visibleItems,
                 resolved, settled, floor, optimistic, accepted,
                 rewritten, scopePaused, retractionTruncated>>

(* Bounded retraction truncation: once the removed turn/item and retired-card
   sets overflow their bound, incoming retraction evidence is incomplete. A
   stale replay of an unproven turn-only card must fail closed to retire or
   defer, never default to keep: ReplayFallback drops the replay when evidence
   is truncated and only keeps it in the untruncated counterfactual. *)
ReplayFallback(recv, truncated) ==
  IF truncated THEN recv ELSE recv \cup {"f2"}

OverflowRetraction ==
  /\ rewritten
  /\ ~retractionTruncated
  /\ floor = 0
  /\ retractionTruncated' = TRUE
  /\ receivedFeed' = ReplayFallback(receivedFeed, TRUE)
  /\ rendered' = <<>>
  /\ UnchangedProof
  /\ UNCHANGED <<scopePaused, skew, connected, origin, inboxFeed, missedFeed,
                 inboxItems, missedItems, visibleItems, resolved, settled,
                 floor, optimistic, accepted, rewritten>>

EnterBeforeClear ==
  /\ rewritten
  /\ ~scopePaused
  /\ scopePaused' = TRUE
  /\ rendered' = <<>>
  /\ UnchangedProof
  /\ UNCHANGED <<retractionTruncated, skew, connected, origin, inboxFeed, missedFeed, receivedFeed,
                 inboxItems, missedItems, visibleItems,
                 resolved, settled, floor, optimistic, accepted,
                 rewritten>>

ReconcileScope ==
  /\ rewritten
  /\ scopePaused
  /\ scopePaused' = FALSE
  /\ resolved' = PromoteRewind(resolved, receivedFeed, settled, visibleItems, FALSE)
  /\ rendered' = <<>>
  /\ UnchangedProof
  /\ UNCHANGED <<retractionTruncated, skew, connected, origin, inboxFeed, missedFeed, receivedFeed,
                 inboxItems, missedItems, visibleItems,
                 settled, floor, optimistic, accepted,
                 rewritten>>

PrependOlderHistoryPage ==
  /\ rewritten
  /\ floor = 0
  /\ "u1" \notin visibleItems
  /\ "u1" \notin inboxItems
  /\ "u1" \notin missedItems
  /\ visibleItems' = visibleItems \cup {"u1"}
  /\ resolved' = PromoteRewind(resolved, receivedFeed, settled, visibleItems \cup {"u1"}, scopePaused)
  /\ rendered' = <<>>
  /\ UnchangedProof
  /\ UNCHANGED <<retractionTruncated, skew, connected, origin, inboxFeed, missedFeed, receivedFeed,
                 inboxItems, missedItems,
                 settled, floor, optimistic, accepted, rewritten, scopePaused>>

RenderTimeline ==
  LET nr == RenderedNow
  IN /\ rendered' = nr
     /\ UnchangedProof
     /\ UNCHANGED <<retractionTruncated, scopePaused, skew, connected, origin, inboxFeed, missedFeed, receivedFeed,
                    inboxItems, missedItems, visibleItems, resolved, settled,
                    floor, optimistic, accepted, rewritten>>

NormalNext ==
  \/ Reconnect
  \/ (\E c \in Cards : HubEmitsFeed(c))
  \/ (\E c \in Cards : DeliverWsFeed(c))
  \/ (\E u \in NodeUserItems : NodeEmitsUserItem(u))
  \/ (\E a \in Assistants : NodeEmitsAssistantItem(a))
  \/ (\E i \in Items : DeliverWsItem(i))
  \/ PrependTranscriptPage
  \/ PrependFeedPage
  \/ CatchUpFeed
  \/ CatchUpItems
  \/ DeliverOptimisticBubble
  \/ UserSendAccepted
  \/ EchoUserItem
  \/ (\E c \in Cards : ResolveAnchor(c))
  \/ (\E c \in Cards : SettleFallback(c))
  \/ ClearFloor
  \/ BranchRewind
  \/ ChainedBranchRewind
  \/ OverflowRetraction
  \/ EnterBeforeClear
  \/ ReconcileScope
  \/ PrependOlderHistoryPage
  \/ RenderTimeline

FaultNext ==
  \/ Disconnect

Next == NormalNext \/ FaultNext

Spec == Init /\ [][Next]_vars

(* ---------------------------------------------------------------------------
   U7 safety invariants
   --------------------------------------------------------------------------- *)

TypeOK ==
  /\ skew \in Skews
  /\ connected \in BOOLEAN
  /\ origin \in Origins
  /\ (connected = FALSE => origin = "offline")
  /\ inboxFeed \subseteq Cards
  /\ missedFeed \subseteq Cards
  /\ receivedFeed \subseteq Cards
  /\ inboxItems \subseteq Items
  /\ missedItems \subseteq Items
  /\ visibleItems \subseteq Items
  /\ resolved \subseteq Cards
  /\ settled \subseteq Cards
  /\ floor \in 0..2
  /\ optimistic \in BOOLEAN
  /\ accepted \in BOOLEAN
  /\ rewritten \in BOOLEAN
  /\ scopePaused \in BOOLEAN
  /\ retractionTruncated \in BOOLEAN
  /\ chainedRewind \in BOOLEAN
  /\ survivingProof \in BOOLEAN
  /\ turnCardVerdict \in {"none", "kept", "deferred"}
  /\ Len(rendered) <= 6
  /\ \A i \in 1..Len(rendered) : rendered[i] \in EntryIds
  /\ (rendered = <<>> \/ rendered = RenderedNow)
  /\ \A e \in EntryIds : AtNs(e) /= 0 /\ AtMs(e) /= 0
  /\ \A e \in EntryIds : TimeBucket(e) \in 0..1
  /\ \A e \in EntryIds : TimeValueNs(e) <= 5 * NsPerMs
  /\ resolved \cap settled = {}

(* A causally anchored card (placed by anchor resolution) is rendered after
   its anchor user item and before the next user item whenever that turn
   exists in the visible transcript. A settled fallback is constrained by
   MonotonicPlacement instead, so it never sorts before a known user item. *)
NoCardBeforeCausalTurn ==
  \A c \in Cards :
    LET t == AnchorTurn(c)
        uT == AnchorItem(c)
    IN IF t > 0 /\ c \in resolved
          /\ c \in EntrySet(RenderedNow) /\ uT \in EntrySet(RenderedNow)
       THEN PosOf(uT, RenderedNow) < PosOf(c, RenderedNow)
            /\ (IF t = 1 /\ "u2" \in EntrySet(RenderedNow)
                THEN PosOf(c, RenderedNow) < PosOf("u2", RenderedNow)
                ELSE TRUE)
       ELSE TRUE

(* An unresolved card (neither anchor-resolved nor settled fallback) is never
   rendered inline: it is held until its anchor resolves or the deterministic
   fallback settles it. *)
NoUnanchoredCardFlash ==
  \A c \in Cards : c \in EntrySet(RenderedNow) => (c \in resolved \/ c \in settled)

(* State-level monotonic stability for settled fallback cards. CardCausalSeqV
   dynamically uses MaxUserTurn(vis), so a settled card follows every newly
   visible user item and never jumps forward before a known user item (a new
   user item moves the fallback later, never earlier). Resolved anchored cards
   are covered by NoCardBeforeCausalTurn; an authoritative BranchRewind
   replaces the tail atomically instead of moving a placed card behind a
   known user item. *)
MonotonicPlacement ==
  /\ \A c \in settled :
       IF c \in EntrySet(RenderedNow)
       THEN \A u \in Users :
              IF u \in visibleItems /\ u \in EntrySet(RenderedNow)
              THEN PosOf(u, RenderedNow) < PosOf(c, RenderedNow)
              ELSE TRUE
       ELSE TRUE

(* Every inline ID occupies at most one position and the optimistic bubble is
   never shown alongside its authoritative echo. *)
UniqueInlineIds ==
  /\ \A i, j \in 1..Len(RenderedNow) : (i < j) => RenderedNow[i] /= RenderedNow[j]
  /\ ~("opt" \in EntrySet(RenderedNow) /\ "u2" \in EntrySet(RenderedNow))

(* The clear floor is honored by rendered entries, visible items and received
   cards. *)
ClearFloorHonored ==
  /\ \A i \in 1..Len(RenderedNow) : EffectiveTurn(RenderedNow[i]) >= floor
  /\ \A u \in visibleItems : ItemTurn(u) >= floor
  /\ \A c \in receivedFeed : CardTurn(c, visibleItems) >= floor

(* A retracted tail card never returns to received, resolved, settled or the rendered timeline after the
   authoritative branch rewrite, including a stale unproven-card replay after bounded-retraction evidence
   truncation. *)
NoRetractedResurrection ==
  rewritten =>
    /\ ~("f2" \in receivedFeed)
    /\ ~("f2" \in resolved)
    /\ ~("f2" \in settled)
    /\ ~("f2" \in inboxFeed)
    /\ ~("f2" \in missedFeed)
    /\ ~("f2" \in EntrySet(RenderedNow))

(* Unknown-anchor deferred cards converge once their transcript anchor is loaded and reconciliation is not paused. *)
RewindDeferredConverges ==
  (rewritten /\ ~scopePaused /\ "u1" \in visibleItems)
  => (~("f1" \in receivedFeed) \/ ("f1" \in resolved) \/ ("f1" \in settled))

(* Older-history cards survive a branch rewind based on transcript coordinates, never by comparing their
   independent Hub feed causal_seq with transcript to_turn. *)
IndependentRewriteCoordinates ==
  (rewritten /\ floor = 0) => "f1" \in receivedFeed

(* A chained rewrite retracts a previously proven surviving turn and rebuilds
   the surviving-turn proof fresh, so the stale proof is invalidated and a
   delayed pre-rewrite turn-only card for that turn is never kept. *)
NoChainedStaleProofResurrection ==
  chainedRewind =>
    /\ ~survivingProof
    /\ turnCardVerdict /= "kept"

AllSafe ==
  /\ TypeOK
  /\ NoCardBeforeCausalTurn
  /\ NoUnanchoredCardFlash
  /\ MonotonicPlacement
  /\ UniqueInlineIds
  /\ ClearFloorHonored
  /\ NoRetractedResurrection
  /\ RewindDeferredConverges
  /\ IndependentRewriteCoordinates
  /\ NoChainedStaleProofResurrection

(* ---------------------------------------------------------------------------
   Reachability probes (negations so TLC's counterexample is the witness)
   --------------------------------------------------------------------------- *)

ProbeFeedHeld ==
  ~(receivedFeed = {"f1"} /\ resolved = {} /\ settled = {}
    /\ visibleItems = {} /\ rendered = <<>>)

ProbeUnanchoredHeld ==
  ~(receivedFeed = {"f2"} /\ resolved = {} /\ settled = {}
    /\ visibleItems = {} /\ rendered = <<>>)

ProbeAnchorResolved ==
  ~(visibleItems = {"u1"} /\ resolved = {"f1"} /\ settled = {}
    /\ rendered = <<"u1", "f1">>)

ProbeAssistantDelivered ==
  ~(visibleItems = {"a1"} /\ resolved = {} /\ settled = {}
    /\ rendered = <<"a1">>)

ProbeSettledFallback ==
  ~(visibleItems = {"u1"} /\ resolved = {} /\ settled = {"f2"}
    /\ rendered = <<"u1", "f2">>)

ProbeHistoryPrepended ==
  ~(visibleItems = {"u1", "a1", "u2"} /\ resolved = {"f1"}
    /\ rendered = <<"u1", "a1", "f1", "u2">>)

ProbePrependFeedPageReached ==
  ~(visibleItems = {"u1"} /\ receivedFeed = {"f1"}
    /\ inboxFeed = {} /\ missedFeed = {})

ProbeOptimisticShown ==
  ~(optimistic /\ ~accepted /\ visibleItems = {} /\ rendered = <<"opt">>)

ProbeSendAccepted ==
  ~(optimistic /\ accepted /\ rendered = <<"opt">>)

ProbeEchoReconciled ==
  ~(~optimistic /\ ~accepted /\ visibleItems = {"u2"} /\ rendered = <<"u2">>)

ProbeOutOfOrderConverged ==
  ~(visibleItems = {"u1", "a1"} /\ resolved = {}
    /\ rendered = <<"u1", "a1">>)

ProbeCatchUpFeedReached ==
  ~(connected /\ origin = "caught_up_feed"
    /\ missedFeed = {} /\ inboxFeed = {"f1"} /\ receivedFeed = {})

ProbeCatchUpItemsReached ==
  ~(connected /\ origin = "caught_up_items"
    /\ missedItems = {} /\ inboxItems = {"u1"} /\ visibleItems = {})

ProbeClearFloorDropsOlder ==
  ~(floor = 2 /\ visibleItems = {"u2"} /\ resolved = {} /\ settled = {}
    /\ receivedFeed = {} /\ rendered = <<"u2">>)

ProbeBranchRewindReached ==
  ~(rewritten /\ visibleItems = {} /\ rendered = <<>>)

ProbeBranchRewindAtomic ==
  ~(rewritten /\ visibleItems = {"u1"} /\ resolved = {"f1"}
    /\ rendered = <<"u1", "f1">>)

ProbeDeferredOlderPromoted ==
  ~(rewritten /\ ~scopePaused /\ visibleItems = {"u1"}
    /\ receivedFeed = {"f1"} /\ resolved = {"f1"} /\ settled = {}
    /\ rendered = <<>>)

ProbeRewindScopePaused ==
  ~(rewritten /\ scopePaused /\ visibleItems = {"u1"}
    /\ receivedFeed = {"f1"} /\ resolved = {} /\ settled = {}
    /\ rendered = <<>>)

ProbeTruncatedRetractionFailsClosed ==
  ~(rewritten /\ retractionTruncated /\ floor = 0
    /\ receivedFeed = {"f1"} /\ resolved = {} /\ settled = {}
    /\ visibleItems = {} /\ rendered = <<>>)

ProbeChainedRewriteProofInvalidated ==
  ~(rewritten /\ chainedRewind /\ ~survivingProof /\ turnCardVerdict = "deferred")

====
