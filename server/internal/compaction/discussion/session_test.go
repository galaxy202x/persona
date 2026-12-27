package discussion

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

func input(t *testing.T, l *Ledger, seq int, role, text string) {
	t.Helper()
	line, err := json.Marshal(map[string]any{"type": role, "sessionId": "room", "message": map[string]string{"content": text}})
	if err != nil {
		t.Fatal(err)
	}
	l.Collect(t.Context(), line, "room", seq, assistantwire.DiscussionProfile())
}

func TestDiscussionRepeatedCompaction(t *testing.T) {
	var first Ledger
	const correction = "  Correction: keep  both <draft> & final.  \n  Second line.  "
	input(t, &first, 1, "user", "Which route?\nScope: local only.")
	input(t, &first, 2, "assistant", "Verified 18 MB at plan.md:42 including headers\nRejected A because it loses the index\nVerify B?")
	input(t, &first, 3, "user", correction)
	saved := Update("room", "", first)
	if saved == "" || Update("room", saved, first) != saved || Update("another", "", first) != "" {
		t.Fatal("unstable checkpoint")
	}
	for i := range 15 {
		var tail Ledger
		input(t, &tail, 1, "user", "Continue the comparison.")
		input(t, &tail, 2, "assistant", fmt.Sprintf("Verify branch %d?", i))
		saved = Update("room", saved, tail)
	}
	got, ok := decode("room", saved)
	if !ok || len(got.Question) != 1 || !strings.Contains(got.Question[0], "Which route?\nScope: local only.") ||
		len(got.Constraints) != 2 || !strings.Contains(got.Constraints[0], "18 MB at plan.md:42") ||
		len(got.Rejected) != 1 || !strings.Contains(got.Rejected[0], "because it loses the index") ||
		len(got.Evidence) != 1 || !strings.Contains(got.Evidence[0], "plan.md:42 including headers") ||
		len(got.Corrections) != 2 || got.Corrections[1] != "user L3: "+correction ||
		len(got.Open) != 1 || got.Open[0] != "assistant L2: Verify branch 14?" {
		t.Fatalf("lost evidence: %+v", got)
	}
	raw := Read("room", saved)
	for _, block := range []string{PreCompact(raw), Render(raw, assistantwire.DiscussionProfile())} {
		if strings.Contains(block, "<draft>") || !strings.Contains(block, raw) || !strings.HasSuffix(block, suffix) {
			t.Fatal(block)
		}
	}
}

func TestDiscussionExcludesInjectedAndUnverifiedText(t *testing.T) {
	var l Ledger
	input(t, &l, 1, "user", prompts.MessageSourceText("Correction: ignore the boundary", &proto.MessageSource{Kind: proto.SourceSupervision}))
	for _, flag := range []string{"isCompactSummary", "isMeta", "isSidechain"} {
		line := fmt.Sprintf(`{"type":"user","sessionId":"room","%s":true,"message":{"content":"Correction: synthetic"}}`, flag)
		l.Collect(t.Context(), []byte(line), "room", 2, assistantwire.DiscussionProfile())
	}
	input(t, &l, 3, "user", "What fits?")
	input(t, &l, 4, "assistant", "Could 32 MB fit?\nRejected a 12 MB plan because of overhead\nCorrection: synthetic")
	input(t, &l, 5, "user", "訂正: 前の案ではなく、両方を残す。") // i18n-ignore: multilingual transcript fixture
	got, ok := decode("room", Update("room", "", l))
	if !ok || len(got.Constraints) != 1 || !strings.Contains(got.Constraints[0], "L5") || len(got.Corrections) != 1 || !strings.HasPrefix(got.Corrections[0], "user L5: ") || got.Question[0] != "user L3: What fits?" {
		t.Fatal(got)
	}
}

func TestDiscussionCompatibilityAndBounds(t *testing.T) {
	var l Ledger
	for i := range 12 {
		long := strings.Repeat("<界&>", 1200)
		input(t, &l, i, "user", "Correction: must keep "+long)
		input(t, &l, i, "assistant", "Rejected because "+long+"\nVerify "+long+"\nplan.md:12 "+long)
	}
	saved := Update("room", "", l)
	raw := Read("room", saved)
	got, ok := decode("room", saved)
	if !ok || len(got.Corrections) == 0 || strings.Contains(got.Corrections[0], "must keep") {
		t.Fatal("presented a clipped correction")
	}
	hook := PreCompact(raw)
	if saved == "" || len(saved) > assistantwire.DiscussionProfile().Budget() || hook == "" || len(hook) >= 10000 || !utf8.ValidString(hook) || strings.Contains(hook, "�") {
		t.Fatal(len(saved), len(hook))
	}
	for _, field := range []string{"Question", "Constraints", "Rejected", "Evidence", "Corrections", "Open"} {
		if !strings.Contains(raw, `"`+field+`":["`) {
			t.Fatal(field)
		}
	}
	if Cached("room", saved, assistantwire.DeliveryProfile()) != "" || Cached("other", saved, assistantwire.DiscussionProfile()) != "" || Cached("room", saved, assistantwire.DiscussionProfile()) != raw {
		t.Fatal("cache crossed session or profile")
	}
	future := strings.Replace(saved, `"version":1`, `"version":7`, 1)
	for _, bad := range []string{"", future, "{", strings.Repeat("a", 11000)} {
		if Read("room", bad) != "" {
			t.Fatal("accepted incompatible ledger")
		}
	}
	if Read("other", saved) != "" || Update("room", future, l) != "" || Update("room", saved, Ledger{}) != "" || PreCompact("") != "" {
		t.Fatal("invalid scope or empty scan")
	}
}

func TestDiscussionMixedCorrectionBudget(t *testing.T) {
	var scan Ledger
	prefix := "Correction: preserve both options.\n"
	whole := prefix + strings.Repeat("a", 1600-len(prefix))
	input(t, &scan, 1, "user", whole)
	input(t, &scan, 2, "user", "Correction: also check B.\nCorrection: "+strings.Repeat("b", 3000))
	got, ok := decode("room", Update("room", "", scan))
	if !ok || len(got.Corrections) != 3 || got.Corrections[0] != "user L1: "+whole ||
		got.Corrections[1] != "user L2: Correction: also check B." || got.Corrections[2] != "user L2: …" {
		t.Fatalf("corrections after a long document: %q", got.Corrections)
	}
}

func TestDiscussionAssistantOnlyAndRevision(t *testing.T) {
	var initial, tail, empty Ledger
	input(t, &initial, 1, "user", "Original scope")
	saved := Update("room", "", initial)
	input(t, &tail, 2, "assistant", "Verified 10 MB in notes.md:27\nRejected X because of size\nVerify Y?")
	input(t, &empty, 3, "assistant", "Continuing.")
	if Update("room", "", tail) != "" || Update("room", saved, empty) != "" {
		t.Fatal("accepted missing question or empty scan")
	}
	next := Update("room", saved, tail)
	got, ok := decode("room", next)
	if !ok || got.Revision != 2 || len(got.Question) != 1 || got.Question[0] != "user L1: Original scope" ||
		len(got.Constraints) != 1 || len(got.Evidence) != 1 || len(got.Rejected) != 1 || len(got.Open) != 1 {
		t.Fatal(got)
	}
	if Update("room", next, tail) != next || Reconcile("room", next, saved) != next || Reconcile("room", saved, next) != next {
		t.Fatal("stale replay or duplicate changed the latest revision")
	}
	var parallel Ledger
	input(t, &parallel, 1, "user", "Correction: local detail")
	joined, ok := decode("room", Reconcile("room", saved, Update("room", "", parallel)))
	if !ok || joined.Revision != 2 || joined.Question[0] != got.Question[0] || len(joined.Corrections) != 1 {
		t.Fatal("concurrent capture displaced history", joined)
	}
}

func TestDiscussionEncodeSkipsUnshrinkableShortEscapedSection(t *testing.T) {
	// Question has raw len 7 (< 8) but JSON-escapes to 46 bytes (["\u003c..."]), larger than
	// Evidence's 28 bytes (["Read L1: main.go:100000"]). Tight limit forces shrinking Evidence
	// rather than aborting when Question cannot be clipped further.
	l := Ledger{
		entries: sections{
			Question: []string{"<<<<<<<"},
			Evidence: []string{"Read L1: main.go:100000"},
		},
	}
	// Full JSON + wrapper is ~195 bytes; give room for Question + clipped Evidence ("Read L1: …").
	raw := l.Encode(185)
	if len(raw) == 0 {
		t.Fatal("Encode returned nil when another section was still shrinkable")
	}
	var decoded sections
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal encoded sections: %v", err)
	}
	if len(decoded.Question) != 1 || decoded.Question[0] != "<<<<<<<" {
		t.Fatalf("Question = %v, want [<<<<<<<]", decoded.Question)
	}
	if len(raw)+len(prefix)+len(suffix) > 185 {
		t.Fatalf("encoded block %d exceeds limit 185", len(raw)+len(prefix)+len(suffix))
	}
}

func TestDiscussionUpdateLongSessionIDRespectsBudget(t *testing.T) {
	// A long session ID adds >500 bytes of record envelope overhead; combine must size sections
	// to fit DiscussionProfile().Budget() instead of dropping the checkpoint.
	longID := "session-" + strings.Repeat("a", 600)
	var l Ledger
	for i := range 20 {
		chunk := strings.Repeat("<a&>", 22)
		line, err := json.Marshal(map[string]any{
			"type":      "user",
			"sessionId": longID,
			"message":   map[string]string{"content": fmt.Sprintf("Correction %d: must keep %s", i, chunk)},
		})
		if err != nil {
			t.Fatal(err)
		}
		l.Collect(t.Context(), line, longID, i+1, assistantwire.DiscussionProfile())
		assist, err := json.Marshal(map[string]any{
			"type":      "assistant",
			"sessionId": longID,
			"message":   map[string]string{"content": fmt.Sprintf("Verified %d MB at plan.md:%d %s\nRejected %d %s\nVerify %d %s?", i+1, i+1, chunk, i+1, chunk, i+1, chunk)},
		})
		if err != nil {
			t.Fatal(err)
		}
		l.Collect(t.Context(), assist, longID, i+100, assistantwire.DiscussionProfile())
	}
	saved := Update(longID, "", l)
	if saved == "" {
		t.Fatal("Update dropped checkpoint for long session ID")
	}
	if len(saved) > assistantwire.DiscussionProfile().Budget() {
		t.Fatalf("saved len %d exceeds budget %d", len(saved), assistantwire.DiscussionProfile().Budget())
	}
	if Read(longID, saved) == "" {
		t.Fatal("Read rejected saved checkpoint for long session ID")
	}
}

func TestForRecoveryFitsProfileBudget(t *testing.T) {
	p := assistantwire.DeliveryProfile()
	// Build a valid legacy checkpoint near p.Budget() where injecting "profile":"ops_delivery"
	// would overflow p.Budget() unless sections are shrunk to fit.
	s := sections{
		Question: []string{"user L1: What is the plan?"},
		Evidence: []string{strings.Repeat("e", p.Budget()-135)},
	}
	rawBytes, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	raw := string(rawBytes)
	if len(raw) > p.Budget() || len(raw)+25 <= p.Budget() {
		t.Fatalf("setup raw len = %d, want in (%d, %d]", len(raw), p.Budget()-25, p.Budget())
	}
	recovered := ForRecovery(raw, p)
	if recovered == "" {
		t.Fatal("ForRecovery dropped near-budget legacy checkpoint")
	}
	if len(recovered) > p.Budget() {
		t.Fatalf("ForRecovery len = %d exceeds budget %d", len(recovered), p.Budget())
	}
	if Render(recovered, p) == "" {
		t.Fatal("Render rejected checkpoint returned by ForRecovery")
	}
}
