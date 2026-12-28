package memsrc

import (
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func mkS1DirectCorrectionEntry(id, ref, day string, sc entry.SessionClass, auth entry.SpeakerAuthority, role string) *entry.Entry {
	return &entry.Entry{
		ID:     id,
		Status: "active",
		Evidence: []entry.Evidence{{
			Source:       entry.SrcAssistant,
			Ref:          ref,
			Day:          day,
			Who:          entry.WhoSelf,
			Role:         role,
			Authority:    auth,
			SessionClass: sc,
		}},
	}
}

// Required negative/boundary tests #1, #2, #4, #5 for hasVerifiedDirectOwnerEvidenceDays.
func TestHasVerifiedDirectOwnerEvidenceDaysBoundariesAndProvenance(t *testing.T) {
	const userUUID = "22222222-3333-4444-5555-666666666666"

	st := &store.State{
		Entries: map[string]*entry.Entry{
			// #1: Day-count lower bound
			"e-d1a": mkS1DirectCorrectionEntry("e-d1a", "chats/persona-ok1", "2026-12-12", entry.SessionDirectHuman, entry.AuthDirectSelfCorrection, "user"),
			"e-d1b": mkS1DirectCorrectionEntry("e-d1b", "chats/persona-ok2", "2026-12-12", entry.SessionDirectHuman, entry.AuthDirectSelfCorrection, "user"),
			"e-d2":  mkS1DirectCorrectionEntry("e-d2", "chats/persona-ok1", "2026-12-13", entry.SessionDirectHuman, entry.AuthDirectSelfCorrection, "user"),

			// #2: anomalous source refs (agents/*, empty ref, non-S1/S2/S11 S3)
			"e-agent-ref": {
				ID:     "e-agent-ref",
				Status: "active",
				Evidence: []entry.Evidence{{
					Source: entry.SrcAssistant, Ref: "agents/host-a/abc", Day: "2026-12-14",
					Who: entry.WhoSelf, Role: "user", Authority: entry.AuthDirectSelfCorrection, SessionClass: entry.SessionDirectHuman,
				}},
			},
			"e-s3": {
				ID:     "e-s3",
				Status: "active",
				Evidence: []entry.Evidence{{
					Source: entry.SrcAgent, Ref: "chats/persona-s3", Day: "2026-12-15",
					Who: entry.WhoSelf, Role: "user", Authority: entry.AuthDirectSelfCorrection, SessionClass: entry.SessionDirectHuman,
				}},
			},

			// #4: user-origin session where a single row is marked non-owner
			"e-user-nonowner-sc":   mkS1DirectCorrectionEntry("e-user-nonowner-sc", "chats/persona-"+userUUID, "2026-12-17", entry.SessionDispatchedTask, entry.AuthDirectSelfCorrection, "user"),
			"e-user-nonowner-auth": mkS1DirectCorrectionEntry("e-user-nonowner-auth", "chats/persona-"+userUUID, "2026-12-18", entry.SessionDirectHuman, entry.AuthAutomatedDispatch, "user"),
			"e-user-nonowner-role": mkS1DirectCorrectionEntry("e-user-nonowner-role", "chats/persona-"+userUUID, "2026-12-19", entry.SessionDirectHuman, entry.AuthDirectSelfCorrection, "other"),

			// #5: unresolved S1 evidence has no positive owner authority.
			"e-empty-sc": mkS1DirectCorrectionEntry("e-empty-sc", "chats/persona-empty-origin", "2026-12-20", "", "", ""),

			// S2 (SrcAsk) without SessionClass must remain eligible as before.
			"e-s2": {
				ID:     "e-s2",
				Status: "active",
				Evidence: []entry.Evidence{{
					Source: entry.SrcAsk, Ref: "asks/2026-12-22", Day: "2026-12-22",
					Who: entry.WhoSelf, Role: "user", Authority: entry.AuthDirectSelfCorrection,
				}},
			},
		},
	}

	// #1 Day-count lower bound
	if hasVerifiedDirectOwnerEvidenceDays(st, []string{"e-d1a"}, nil, 2) {
		t.Fatal("1 day must fail >=2 day bound")
	}
	if hasVerifiedDirectOwnerEvidenceDays(st, []string{"e-d1a", "e-d1b"}, nil, 2) {
		t.Fatal("2 entries on the same day must fail >=2 distinct days bound")
	}
	if !hasVerifiedDirectOwnerEvidenceDays(st, []string{"e-d1a", "e-d2"}, nil, 2) {
		t.Fatal("2 distinct days of verified direct_human S1 must pass")
	}

	// #2 Anomalous source refs must not count as day 2
	for _, bad := range []string{"e-agent-ref", "e-s3"} {
		if hasVerifiedDirectOwnerEvidenceDays(st, []string{"e-d1a", bad}, nil, 2) {
			t.Fatalf("anomalous evidence %s must NOT count toward 2 days", bad)
		}
	}

	// #4 user-origin session with single row marked non-owner must NOT count
	for _, bad := range []string{"e-user-nonowner-sc", "e-user-nonowner-auth", "e-user-nonowner-role"} {
		if hasVerifiedDirectOwnerEvidenceDays(st, []string{"e-d1a", bad}, nil, 2) {
			t.Fatalf("single non-owner row %s in user-origin session must NOT count toward 2 days", bad)
		}
	}

	// #5 empty SessionClass without positive owner authority must NOT count
	for _, bad := range []string{"e-empty-sc"} {
		if hasVerifiedDirectOwnerEvidenceDays(st, []string{"e-d1a", bad}, nil, 2) {
			t.Fatalf("unresolved S1 evidence %s must NOT count toward 2 days", bad)
		}
	}

	// S2 (SrcAsk) with empty SessionClass still counts alongside 1 verified S1 day
	if !hasVerifiedDirectOwnerEvidenceDays(st, []string{"e-d1a", "e-s2"}, nil, 2) {
		t.Fatal("verified S1 + S2 on 2 distinct days must pass")
	}
}

// Required negative/boundary test #3: truncated compact_text ending in ellipsis falls back to full text.
func TestNucleus4KStandingLedgerBodyTruncatedCompactFallback(t *testing.T) {
	longFull := strings.Repeat("先查证原始记录再给出明确结论与依据，不凭记忆作答。", 6) // >260 bytes
	if len(longFull) <= 260 {
		t.Fatalf("test fixture must exceed 260 bytes, got %d", len(longFull))
	}
	for _, tc := range []struct {
		name    string
		compact string
		want    string
	}{
		{"unicode ellipsis falls back to full text", "先查证原始记录再给结论…", longFull},
		{"ascii triple-dot falls back to full text", "先查证原始记录再给结论...", longFull},
		{"clean untruncated compact_text preserved", "先查证原始记录再给结论，不凭记忆作答。", "先查证原始记录再给结论，不凭记忆作答。"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := nucleus4KStandingLedgerBody(entry.ResidentLedgerItem{
				Text:        longFull,
				CompactText: tc.compact,
			})
			if got != tc.want {
				t.Fatalf("nucleus4KStandingLedgerBody = %q, want %q", got, tc.want)
			}
		})
	}
}
