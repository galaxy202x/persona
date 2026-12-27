package closeout

// Property tests for closeout parsing, projections and pending-approval detection.
//
// The generators build a reply and the expected closeout side by side from the
// documented bounds and ordering rules (three did lines, five artifacts,
// clipped values, last non-empty field wins, next only on a done closeout with
// nothing missing or waiting). Oracles for the marker detector and path
// filters restate the documented structured-position and path rules; they do
// not call the implementation's matching helpers.
//
// Pure and deterministic: no clock, network or goroutines.

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

type rapidCloseoutTB interface {
	Helper()
	Fatalf(string, ...any)
	Fatal(...any)
}

func rapidClip(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n-1]) + "…"
}

func rapidNothing(v string) bool {
	switch strings.ToLower(strings.Trim(strings.TrimSpace(v), " .-")) {
	case "", "none", "nothing", "n/a", "no":
		return true
	}
	return false
}

func rapidYesNo(v string) string {
	switch v {
	case "yes", "true":
		return proto.CloseoutYes
	case "no", "false":
		return proto.CloseoutNo
	}
	return ""
}

func rapidCountStrings(list []string, target string) int {
	n := 0
	for _, s := range list {
		if s == target {
			n++
		}
	}
	return n
}

func rapidLong(runes int, word string) string {
	var b strings.Builder
	for b.Len() < runes {
		b.WriteString(word)
	}
	return b.String()
}

type rapidCloseoutModel struct {
	reply        string
	recognized   bool
	closeout     proto.Closeout
	waitCloseout proto.Closeout
	artifacts    []proto.WorkArtifact
	missing      []string
	waiting      []string
	strip        string
}

// rapidCloseoutNext computes the documented Next projection from the generated body lines: at most one
// next line, valid (non-empty, not "nothing", <=180 runes, no control or line-separator runes, not starting
// with "<"), not followed by a non-key or unknown-key line, and only on a done closeout with no missing/waiting.
func rapidCloseoutNext(lines []string, status proto.CloseoutStatus, missing, waiting string) string {
	known := map[string]bool{"did": true, "artifact": true, "delivery": true, "unblock": true,
		"verified": true, "missing": true, "waiting": true, "next": true}
	seenNext, afterNext := false, false
	next := ""
	for _, line := range lines {
		if strings.TrimSpace(line) == "" {
			continue
		}
		trimmed := strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(line), "-*"))
		key, val, found := "", "", false
		if i := strings.IndexByte(trimmed, ':'); i > 0 {
			key, val, found = strings.ToLower(strings.TrimSpace(trimmed[:i])), strings.TrimSpace(trimmed[i+1:]), true
		}
		if afterNext && (!found || !known[key]) {
			next = ""
		}
		afterNext = found && key == "next"
		if afterNext {
			bad := seenNext || rapidNothing(val) || utf8.RuneCountInString(val) > nextMaxRunes ||
				strings.IndexFunc(val, func(r rune) bool {
					return r < 0x20 || r == 0x7f || r == '\u2028' || r == '\u2029'
				}) >= 0 || strings.HasPrefix(val, "<")
			if bad {
				next = ""
			} else {
				next = val
			}
			seenNext = true
		}
	}
	if status != proto.CloseoutDone || missing != "" || waiting != "" {
		return ""
	}
	return next
}

func rapidBuildCloseout(t *rapid.T) rapidCloseoutModel {
	t.Helper()
	statusRaw := rapid.SampledFrom([]string{"done", "not_done", "blocked", "not-done", "DONE", "almost", ""}).Draw(t, "status")
	mergedRaw := rapid.SampledFrom([]string{"yes", "no", "n/a", "true", "false", "maybe"}).Draw(t, "merged")
	deployedRaw := rapid.SampledFrom([]string{"yes", "no", "n/a", "true", "false", "maybe"}).Draw(t, "deployed")
	proseBefore := rapid.SampledFrom([]string{"", "Fixed the retry.\n\n", "Summary line.\n"}).Draw(t, "prose_before")
	proseAfter := rapid.SampledFrom([]string{"", "\n\nThanks.", "\n"}).Draw(t, "prose_after")

	var validStatus proto.CloseoutStatus
	switch strings.ToLower(statusRaw) {
	case "done", "not_done", "blocked":
		validStatus = proto.CloseoutStatus(strings.ToLower(statusRaw))
	case "not-done":
		validStatus = proto.CloseoutNotDone
	default:
		validStatus = ""
	}
	expected := proto.Closeout{
		Status:   validStatus,
		Merged:   rapidYesNo(mergedRaw),
		Deployed: rapidYesNo(deployedRaw),
	}
	var lines []string
	var did []string
	didCount := rapid.IntRange(0, 5).Draw(t, "did_count")
	for i := 0; i < didCount; i++ {
		value := fmt.Sprintf("changed item %d in the retry loop", i)
		if rapid.Bool().Draw(t, fmt.Sprintf("did_long_%d", i)) {
			value = rapidLong(240, fmt.Sprintf("word%d ", i))
		}
		lines = append(lines, "did: "+value)
		if len(did) < 3 {
			did = append(did, rapidClip(value, 200))
		}
	}
	expected.Did = did

	var artifacts []proto.WorkArtifact
	artifactCount := rapid.IntRange(1, 7).Draw(t, "artifact_count")
	for i := 0; i < artifactCount; i++ {
		kind := rapid.SampledFrom([]string{"pr", "commit", "branch", "doc", "build", "url", "file", "tweet", "PR"}).Draw(t, fmt.Sprintf("artifact_kind_%d", i))
		ref := fmt.Sprintf("https://example.com/acme/app/pull/%d", i+1)
		switch rapid.IntRange(0, 5).Draw(t, fmt.Sprintf("artifact_ref_%d", i)) {
		case 0:
			ref = ""
		case 1:
			ref = rapidLong(340, "r")
		}
		lines = append(lines, fmt.Sprintf("artifact: %s %s", kind, ref))
		normalizedKind := strings.ToLower(strings.TrimSuffix(kind, ":"))
		if len(artifacts) < 5 && ref != "" && isKind(normalizedKind) {
			artifacts = append(artifacts, proto.WorkArtifact{Kind: proto.WorkArtifactKind(normalizedKind), Ref: rapidClip(ref, 300)})
		}
	}
	expectedArtifacts := artifacts

	deliveryCount := rapid.IntRange(1, 2).Draw(t, "delivery_count")
	for i := 0; i < deliveryCount; i++ {
		value := rapid.SampledFrom([]string{"live", "pr", "merged", "off", "none", "bogus", "LIVE"}).Draw(t, fmt.Sprintf("delivery_%d", i))
		lines = append(lines, "delivery: "+value)
		switch strings.ToLower(value) {
		case "live", "pr", "merged", "off", "none":
			expected.Delivery = strings.ToLower(value)
		}
	}
	unblockCount := rapid.IntRange(1, 2).Draw(t, "unblock_count")
	for i := 0; i < unblockCount; i++ {
		value := rapid.SampledFrom([]string{"user", "agent", "other", "bogus", "USER"}).Draw(t, fmt.Sprintf("unblock_%d", i))
		lines = append(lines, "unblock: "+value)
		switch strings.ToLower(value) {
		case "user", "agent", "other":
			expected.Unblock = strings.ToLower(value)
		}
	}
	verifiedCount := rapid.IntRange(0, 2).Draw(t, "verified_count")
	for i := 0; i < verifiedCount; i++ {
		value := fmt.Sprintf("go test ./retry, %d passed", i+1)
		if rapid.Bool().Draw(t, fmt.Sprintf("verified_long_%d", i)) {
			value = rapidLong(360, "v")
		}
		if rapid.Bool().Draw(t, fmt.Sprintf("verified_empty_%d", i)) {
			value = ""
		}
		lines = append(lines, "verified: "+value)
		if strings.TrimSpace(value) != "" {
			expected.Verified = rapidClip(value, 300)
		}
	}
	// Bias some done cases toward clean missing/waiting fields and one next line so random exploration
	// also exercises a surviving Next projection; deterministic witnesses cover the branch explicitly.
	cleanNext := validStatus == proto.CloseoutDone && rapid.Bool().Draw(t, "clean_next")
	var missingLines, waitingLines []string
	missingOptions := []string{"", "none", "n/a", "no", "none.", "need review", "approval to merge", rapidLong(340, "m")}
	waitingOptions := []string{"", "none", "no", "owner review", "release window", rapidLong(300, "w"), rapidLong(700, "w")}
	if cleanNext {
		missingOptions = []string{"", "none", "n/a", "no", "none."}
		waitingOptions = []string{"", "none", "no"}
	}
	missingCount := rapid.IntRange(1, 3).Draw(t, "missing_count")
	for i := 0; i < missingCount; i++ {
		value := rapid.SampledFrom(missingOptions).Draw(t, fmt.Sprintf("missing_%d", i))
		lines = append(lines, "missing: "+value)
		if strings.TrimSpace(value) != "" && !rapidNothing(value) {
			expected.Missing = rapidClip(value, 300)
			missingLines = append(missingLines, strings.TrimSpace(value))
		}
	}
	waitingCount := rapid.IntRange(1, 3).Draw(t, "waiting_count")
	for i := 0; i < waitingCount; i++ {
		value := rapid.SampledFrom(waitingOptions).Draw(t, fmt.Sprintf("waiting_%d", i))
		lines = append(lines, "waiting: "+value)
		if strings.TrimSpace(value) != "" && !rapidNothing(value) {
			waitingLines = append(waitingLines, strings.TrimSpace(value))
		}
	}
	// Last non-nothing waiting line determines both Parse (120) and ParseForWait (600).
	expected.Waiting = ""
	if len(waitingLines) > 0 {
		expected.Waiting = rapidClip(waitingLines[len(waitingLines)-1], 120)
	}
	waitExpected := expected
	if len(waitingLines) > 0 {
		waitExpected.Waiting = rapidClip(waitingLines[len(waitingLines)-1], 600)
	}

	// Next lines: none, one valid line, or two lines (duplicate); sometimes followed by a continuation.
	nextCount := rapid.IntRange(0, 2).Draw(t, "next_count")
	if cleanNext {
		nextCount = 1
	}
	for i := 0; i < nextCount; i++ {
		value := rapid.SampledFrom([]string{"ship it", "follow up tomorrow", "ok"}).Draw(t, fmt.Sprintf("next_%d", i))
		lines = append(lines, "next: "+value)
	}
	if !cleanNext && rapid.Bool().Draw(t, "continuation") {
		lines = append(lines, "  free text continuation")
	}
	noiseMax := len(lines)
	if cleanNext {
		noiseMax = len(lines) - 1 // keep noise before the single next line
	}
	noiseAt := rapid.IntRange(0, noiseMax).Draw(t, "noise_at")
	lines = slices.Insert(lines, noiseAt, rapid.SampledFrom([]string{"note: nothing to see", "just a sentence", "- bullet without key"}).Draw(t, "noise"))

	next := rapidCloseoutNext(lines, expected.Status, expected.Missing, expected.Waiting)
	expected.Next = next
	waitExpected.Next = rapidCloseoutNext(lines, waitExpected.Status, waitExpected.Missing, waitExpected.Waiting)

	block := fmt.Sprintf("<closeout status=%q merged=%q deployed=%q>\n%s\n</closeout>",
		statusRaw, mergedRaw, deployedRaw, strings.Join(lines, "\n"))
	reply := proseBefore + block + proseAfter
	model := rapidCloseoutModel{
		reply:        reply,
		recognized:   validStatus != "",
		closeout:     expected,
		waitCloseout: waitExpected,
		artifacts:    expectedArtifacts,
		missing:      missingLines,
		waiting:      waitingLines,
		strip:        strings.TrimSpace(proseBefore + proseAfter),
	}
	if !model.recognized {
		model.closeout = proto.Closeout{}
		model.waitCloseout = proto.Closeout{}
		model.artifacts = nil
		model.missing, model.waiting = nil, nil
		model.strip = strings.TrimSpace(reply)
	}
	if expected.Status != proto.CloseoutDone || expected.Missing != "" || expected.Waiting != "" {
		model.closeout.Next = ""
		model.waitCloseout.Next = ""
	}
	return model
}

func rapidCheckCloseoutModel(tb rapidCloseoutTB, model rapidCloseoutModel) {
	tb.Helper()
	got, arts, ok := Parse(model.reply)
	if ok != model.recognized {
		tb.Fatalf("Parse ok = %t, want %t for %q", ok, model.recognized, model.reply)
	}
	if !reflect.DeepEqual(got, model.closeout) {
		tb.Fatalf("Parse closeout = %+v, want %+v for %q", got, model.closeout, model.reply)
	}
	if !reflect.DeepEqual(arts, model.artifacts) {
		tb.Fatalf("Parse artifacts = %+v, want %+v for %q", arts, model.artifacts, model.reply)
	}
	if len(got.Did) > 3 || len(arts) > 5 {
		tb.Fatalf("bounds violated: %d did, %d artifacts", len(got.Did), len(arts))
	}
	for _, d := range got.Did {
		if utf8.RuneCountInString(d) > 200 {
			tb.Fatalf("did line over 200 runes: %d", utf8.RuneCountInString(d))
		}
	}
	for _, a := range arts {
		if utf8.RuneCountInString(a.Ref) > 300 || strings.TrimSpace(a.Ref) == "" {
			tb.Fatalf("artifact ref out of bounds: %+v", a)
		}
	}
	if utf8.RuneCountInString(got.Verified) > 300 || utf8.RuneCountInString(got.Missing) > 300 ||
		utf8.RuneCountInString(got.Waiting) > 120 {
		tb.Fatalf("clipped field over its bound: %+v", got)
	}

	waitGot, waitArts, waitOK := ParseForWait(model.reply)
	if waitOK != model.recognized || !reflect.DeepEqual(waitGot, model.waitCloseout) ||
		!reflect.DeepEqual(waitArts, model.artifacts) {
		tb.Fatalf("ParseForWait = %+v %+v ok=%t, want %+v ok=%t for %q",
			waitGot, waitArts, waitOK, model.waitCloseout, model.recognized, model.reply)
	}
	if utf8.RuneCountInString(waitGot.Waiting) > 600 {
		tb.Fatalf("ParseForWait waiting over 600 runes: %d", utf8.RuneCountInString(waitGot.Waiting))
	}

	missing, waiting, gapsOK := Gaps(model.reply)
	if gapsOK != model.recognized {
		tb.Fatalf("Gaps ok = %t, want %t", gapsOK, model.recognized)
	}
	if !slices.Equal(missing, model.missing) || !slices.Equal(waiting, model.waiting) {
		tb.Fatalf("Gaps = %v %v, want %v %v for %q", missing, waiting, model.missing, model.waiting, model.reply)
	}

	if Has(model.reply) != model.recognized {
		tb.Fatalf("Has = %t, want %t", !model.recognized, model.recognized)
	}
	wantNobody := model.recognized && model.closeout.Status == proto.CloseoutDone &&
		model.closeout.Missing == "" && model.closeout.Waiting == ""
	if WaitsOnNobody(model.reply) != wantNobody {
		tb.Fatalf("WaitsOnNobody = %t, want %t for %q", !wantNobody, wantNobody, model.reply)
	}
	if got := Strip(model.reply); got != model.strip {
		tb.Fatalf("Strip = %q, want %q for %q", got, model.strip, model.reply)
	}
	if again := Strip(Strip(model.reply)); again != Strip(model.reply) {
		tb.Fatalf("Strip is not idempotent: %q vs %q", again, Strip(model.reply))
	}
}

func rapidCloseoutParseWitnesses(t *testing.T, hits map[string]int) {
	t.Helper()
	longDid := rapidLong(240, "word ")
	longRef := rapidLong(340, "r")
	longVerified := rapidLong(360, "v")
	longWait300 := rapidLong(300, "w")
	longWait700 := rapidLong(700, "w")

	w1 := "Done.\n\n<closeout status=\"done\" merged=\"yes\" deployed=\"no\">\n" +
		"did: " + longDid + "\n- did: second\ndid: third\ndid: fourth\n" +
		"artifact: tweet ignored\n" +
		"artifact: pr \n" +
		"artifact: commit " + longRef + "\n" +
		"artifact: doc doc-ref\n" +
		"artifact: url https://example.com/x\n" +
		"artifact: file /tmp/x.md\n" +
		"artifact: build build-1\n" +
		"delivery: bogus\ndelivery: LIVE\n" +
		"unblock: bogus\nunblock: USER\n" +
		"verified: " + longVerified + "\n" +
		"missing: none\n" +
		"waiting: " + longWait300 + "\n" +
		"next: ship it\n" +
		"</closeout>\nThanks."
	c1, arts1, ok1 := Parse(w1)
	if !ok1 || c1.Status != proto.CloseoutDone || c1.Merged != proto.CloseoutYes || c1.Deployed != proto.CloseoutNo {
		t.Fatalf("witness 1 header = %+v ok=%t", c1, ok1)
	}
	if len(c1.Did) != 3 || utf8.RuneCountInString(c1.Did[0]) != 200 || c1.Did[1] != "second" || c1.Did[2] != "third" {
		t.Fatalf("witness 1 did = %+v", c1.Did)
	}
	if len(arts1) != 5 || arts1[0].Kind != "commit" || utf8.RuneCountInString(arts1[0].Ref) != 300 {
		t.Fatalf("witness 1 artifacts = %+v", arts1)
	}
	if c1.Delivery != "live" || c1.Unblock != "user" || utf8.RuneCountInString(c1.Verified) != 300 {
		t.Fatalf("witness 1 fields = %+v", c1)
	}
	if c1.Missing != "" || utf8.RuneCountInString(c1.Waiting) != 120 || c1.Next != "" {
		t.Fatalf("witness 1 waiting/next = %+v", c1)
	}
	wait1, _, waitOK1 := ParseForWait(w1)
	if !waitOK1 || wait1.Waiting != rapidClip(longWait300, 600) || wait1.Waiting == c1.Waiting {
		t.Fatalf("witness 1 ParseForWait = %+v ok=%t", wait1, waitOK1)
	}
	hits["status_done"]++
	hits["claim_yes"]++
	hits["did_capped"]++
	hits["artifacts_capped"]++
	hits["artifact_invalid_kind"]++
	hits["delivery_filtered"]++
	hits["unblock_filtered"]++
	hits["nothing_ignored"]++
	hits["waiting_clipped_120"]++
	hits["waiting_limits_differ"]++
	hits["next_cleared"]++

	w2 := "<closeout status=\"blocked\">\nwaiting: " + longWait700 + "\n</closeout>"
	c2, _, ok2 := Parse(w2)
	if !ok2 || c2.Status != proto.CloseoutBlocked || utf8.RuneCountInString(c2.Waiting) != 120 {
		t.Fatalf("witness 2 = %+v ok=%t", c2, ok2)
	}
	wait2, _, waitOK2 := ParseForWait(w2)
	if !waitOK2 || utf8.RuneCountInString(wait2.Waiting) != 600 || wait2.Waiting == c2.Waiting {
		t.Fatalf("witness 2 ParseForWait = %+v ok=%t", wait2, waitOK2)
	}
	hits["status_blocked"]++
	hits["waiting_clipped_120"]++
	hits["waiting_clipped_600"]++
	hits["waiting_limits_differ"]++

	w3 := "<closeout status=\"not_done\">\ndid: x\nmissing: need review\nnext: ship it\n</closeout>"
	c3, _, ok3 := Parse(w3)
	if !ok3 || c3.Status != proto.CloseoutNotDone || c3.Missing != "need review" || c3.Next != "" {
		t.Fatalf("witness 3 = %+v ok=%t", c3, ok3)
	}
	if missing, _, gapsOK := Gaps(w3); !gapsOK || !slices.Equal(missing, []string{"need review"}) {
		t.Fatalf("witness 3 Gaps missing = %v ok=%t", missing, gapsOK)
	}
	hits["status_not_done"]++
	hits["next_cleared"]++

	w4 := "<closeout status=\"done\" merged=\"n/a\" deployed=\"n/a\">\ndid: ok\nmissing: none\nwaiting: no\nnext: ship it\n</closeout>"
	c4, _, ok4 := Parse(w4)
	if !ok4 || c4.Status != proto.CloseoutDone || c4.Missing != "" || c4.Waiting != "" || c4.Next != "ship it" {
		t.Fatalf("witness 4 = %+v ok=%t", c4, ok4)
	}
	hits["status_done"]++
	hits["next_valid"]++
	hits["nothing_ignored"]++

	w5 := "<closeout status=\"almost\">\ndid: x\n</closeout>"
	if _, _, ok5 := Parse(w5); ok5 || Has(w5) {
		t.Fatalf("witness 5 accepted invalid status: %q", w5)
	}
	if got := Strip(w5); got != strings.TrimSpace(w5) {
		t.Fatalf("witness 5 Strip = %q, want unchanged", got)
	}
	hits["status_invalid"]++
}

func TestRapidCloseoutParseFieldsAndBounds(t *testing.T) {
	hits := map[string]int{}
	rapidCloseoutParseWitnesses(t, hits)
	rapid.Check(t, func(t *rapid.T) {
		rapidCheckCloseoutModel(t, rapidBuildCloseout(t))
	})
	for _, key := range []string{"status_done", "status_not_done", "status_blocked", "status_invalid", "claim_yes",
		"next_valid", "did_capped", "artifacts_capped", "artifact_invalid_kind", "delivery_filtered",
		"unblock_filtered", "nothing_ignored", "waiting_clipped_120", "waiting_clipped_600",
		"waiting_limits_differ", "next_cleared"} {
		if hits[key] == 0 {
			t.Fatalf("branch %q was never exercised by the deterministic witnesses", key)
		}
	}
}

type rapidNextLineCase struct {
	name string
	body string
	next string
	done bool
}

func rapidCheckNextLineCase(tb rapidCloseoutTB, tc rapidNextLineCase) {
	tb.Helper()
	status := "done"
	if !tc.done {
		status = "not_done"
	}
	reply := fmt.Sprintf("<closeout status=%q>\n%s\n</closeout>", status, tc.body)
	got, _, ok := Parse(reply)
	if !ok {
		tb.Fatalf("%s: Parse rejected %q", tc.name, reply)
	}
	if got.Next != tc.next {
		tb.Fatalf("%s: Next = %q, want %q for %q", tc.name, got.Next, tc.next, reply)
	}
}

func TestRapidCloseoutNextLineEdgeCases(t *testing.T) {
	cases := []rapidNextLineCase{
		{"single_valid", "did: x\nnext: ship it", "ship it", true},
		{"empty_value", "did: x\nnext:", "", true},
		{"nothing", "did: x\nnext: none", "", true},
		{"too_long", "did: x\nnext: " + rapidLong(181, "n"), "", true},
		{"control", "did: x\nnext: a\tb", "", true},
		{"line_separator", "did: x\nnext: a\u2028b", "", true},
		{"prefix_angle", "did: x\nnext: <tag>", "", true},
		{"duplicate", "did: x\nnext: first\nnext: second", "", true},
		{"continuation_after", "did: x\nnext: ship it\n  more words", "", true},
		{"blank_then_continuation", "did: x\nnext: ship it\n\n  more words", "", true},
		{"known_key_after", "did: x\nnext: ship it\nverified: yes", "ship it", true},
		{"unknown_key_after", "did: x\nnext: ship it\nnote: free text", "", true},
		{"waiting_clears", "waiting: owner review\nnext: ship it", "", true},
		{"not_done_clears", "did: x\nnext: ship it", "", false},
	}
	for _, tc := range cases {
		rapidCheckNextLineCase(t, tc)
	}
	rapid.Check(t, func(t *rapid.T) {
		rapidCheckNextLineCase(t, cases[rapid.IntRange(0, len(cases)-1).Draw(t, "case")])
	})
}

func rapidCheckCodeCase(tb rapidCloseoutTB, caseIdx int, fence string) {
	tb.Helper()
	validBlock := "<closeout status=\"done\" merged=\"no\" deployed=\"n/a\">\ndid: real change\n</closeout>"
	decoyBlock := "<closeout status=\"blocked\">\nwaiting: decoy\n</closeout>"
	switch caseIdx {
	case 0: // fenced only: ignored
		reply := "Done.\n" + fence + "xml\n" + validBlock + "\n" + fence + "\n"
		if Has(reply) {
			tb.Fatalf("fenced closeout parsed: %q", reply)
		}
		if got := Strip(reply); got != strings.TrimSpace(reply) {
			tb.Fatalf("Strip changed a fenced-only reply: %q", got)
		}
	case 1: // inline code only: ignored
		inline := "`" + strings.ReplaceAll(validBlock, "\n", " ") + "`"
		reply := "Done. " + inline + " trailing\n"
		if Has(reply) {
			tb.Fatalf("inline-code closeout parsed: %q", reply)
		}
	case 2: // unmatched fence swallows the block
		reply := "```\n" + validBlock + "\n"
		if Has(reply) {
			tb.Fatalf("closeout inside an unmatched fence parsed: %q", reply)
		}
	case 3: // last outside-code block wins
		reply := "First.\n" + decoyBlock + "\nSecond.\n" + validBlock + "\nEnd.\n"
		got, _, ok := Parse(reply)
		if !ok || got.Status != proto.CloseoutDone || !slices.Equal(got.Did, []string{"real change"}) {
			tb.Fatalf("last-block parse = %+v ok=%t for %q", got, ok, reply)
		}
		if strip := Strip(reply); strip != "First.\n\nSecond.\n\nEnd." {
			tb.Fatalf("Strip = %q, want both blocks removed", strip)
		}
	case 4: // fenced decoy after the real block is ignored
		reply := validBlock + "\n```\n" + decoyBlock + "\n```\n"
		got, _, ok := Parse(reply)
		if !ok || got.Status != proto.CloseoutDone {
			tb.Fatalf("fenced decoy won: %+v ok=%t", got, ok)
		}
	case 5: // inline-code decoy before the real block is ignored
		reply := "`" + strings.ReplaceAll(decoyBlock, "\n", " ") + "`\n" + validBlock
		got, _, ok := Parse(reply)
		if !ok || got.Status != proto.CloseoutDone {
			tb.Fatalf("inline decoy won: %+v ok=%t", got, ok)
		}
	default: // blockquoted fence is ignored too
		quoted := "> ```\n> " + strings.ReplaceAll(validBlock, "\n", "\n> ") + "\n> ```\n"
		if Has(quoted) {
			tb.Fatalf("blockquoted fenced closeout parsed: %q", quoted)
		}
	}
}

func TestRapidCloseoutCodeAndLastBlock(t *testing.T) {
	for caseIdx := 0; caseIdx <= 6; caseIdx++ {
		rapidCheckCodeCase(t, caseIdx, "```")
	}
	rapid.Check(t, func(t *rapid.T) {
		fence := rapid.SampledFrom([]string{"```", "~~~", "````"}).Draw(t, "fence")
		rapidCheckCodeCase(t, rapid.IntRange(0, 6).Draw(t, "case"), fence)
	})
}

func rapidCheckMarkerLine(tb rapidCloseoutTB, content string, want bool) (string, string) {
	tb.Helper()
	marker, matched, ok := DetectPendingApprovalMarker(content)
	if ok != want {
		tb.Fatalf("DetectPendingApprovalMarker(%q) ok=%t, want %t (marker %q line %q)", content, ok, want, marker, matched)
	}
	if ok && (marker == "" || matched == "" || utf8.RuneCountInString(matched) > 160) {
		tb.Fatalf("DetectPendingApprovalMarker(%q) = %q / %q, want non-empty bounded result", content, marker, matched)
	}
	return marker, matched
}

func TestRapidCloseoutPendingApprovalDetection(t *testing.T) {
	statusLines := []string{
		"status: awaiting approval",
		"Status: pending_approval",
		"state: needs user decision",
		"**status:** pending approval",
		`status: "awaiting approval"`,
		"state: not_executed",
		"status: awaiting-owner-decision",
	}
	approvalLines := []string{
		"approval: pending",
		"approval_status: required",
		"decision_status: awaiting",
		"approval: needed (owner)",
	}
	positionLines := []string{
		"# Release pending approval",
		"- [ ] Awaiting approval from owner",
		"* [ ] needs approval",
		"| task | pending approval |",
		"**Pending approval**",
		"[awaiting user decision]",
		"(needs approval)",
		"**Awaiting approval**",
	}
	resolvedOrProse := []string{
		"Status: awaiting approval (already approved)",
		"# pending approval - stale marker",
		"approval: pending (approved)",
		"we are awaiting approval from the owner",
		"status: pending",
		"- [x] pending approval",
		"state: approved",
	}
	hits := map[string]int{}
	for _, line := range statusLines {
		rapidCheckMarkerLine(t, "Intro.\n"+line+"\nEnd.\n", true)
		hits["status_positive"]++
	}
	for _, line := range approvalLines {
		rapidCheckMarkerLine(t, "Intro.\n"+line+"\n", true)
		hits["approval_positive"]++
	}
	for _, line := range positionLines {
		rapidCheckMarkerLine(t, "Intro.\n"+line+"\n", true)
		hits["position_positive"]++
	}
	for _, line := range resolvedOrProse {
		rapidCheckMarkerLine(t, "Intro.\n"+line+"\n", false)
		hits["resolved_or_prose_negative"]++
	}
	allLines := append(append([]string{}, statusLines...), positionLines...)
	for _, line := range allLines {
		for _, fence := range []string{"```", "~~~"} {
			rapidCheckMarkerLine(t, "Intro.\n"+fence+"md\n"+line+"\n"+fence+"\n", false)
		}
		rapidCheckMarkerLine(t, "Run `"+line+"` now\n", false)
		rapidCheckMarkerLine(t, "```\nstatus: awaiting approval\n```\n"+line+"\n", true)
	}
	hits["fenced_negative"] += len(allLines) * 2
	hits["inline_negative"] += len(allLines)
	hits["mixed_positive"] += len(allLines)
	if marker, matched, ok := DetectPendingApprovalMarker("   \n\t\n"); ok || marker != "" || matched != "" {
		t.Fatalf("blank content detected as %q %q", marker, matched)
	}

	rapid.Check(t, func(t *rapid.T) {
		line := rapid.SampledFrom(allLines).Draw(t, "line")
		switch rapid.IntRange(0, 6).Draw(t, "case") {
		case 0:
			rapidCheckMarkerLine(t, "Intro.\n"+line+"\nEnd.\n", true)
		case 1:
			rapidCheckMarkerLine(t, "Intro.\n"+rapid.SampledFrom(approvalLines).Draw(t, "line")+"\n", true)
		case 2:
			rapidCheckMarkerLine(t, "Intro.\n"+line+"\n", true)
		case 3:
			rapidCheckMarkerLine(t, "Intro.\n"+rapid.SampledFrom(resolvedOrProse).Draw(t, "line")+"\n", false)
		case 4:
			fence := rapid.SampledFrom([]string{"```", "~~~"}).Draw(t, "fence")
			rapidCheckMarkerLine(t, "Intro.\n"+fence+"md\n"+line+"\n"+fence+"\n", false)
		case 5:
			rapidCheckMarkerLine(t, "Run `"+line+"` now\n", false)
		default:
			rapidCheckMarkerLine(t, "```\nstatus: awaiting approval\n```\n"+line+"\n", true)
		}
	})
	for _, key := range []string{"status_positive", "approval_positive", "position_positive",
		"resolved_or_prose_negative", "fenced_negative", "inline_negative", "mixed_positive"} {
		if hits[key] == 0 {
			t.Fatalf("branch %q was never exercised by the deterministic witnesses", key)
		}
	}
}

func rapidCheckCoverageCase(tb rapidCloseoutTB, paths []string, caseIdx int, hits map[string]int) {
	tb.Helper()
	n := len(paths)
	if CoversPendingFileApprovals("no closeout", nil) != true {
		tb.Fatal("no pending paths must be covered")
	}
	if CoversPendingFileApprovals("no closeout", paths) {
		tb.Fatal("a reply without a closeout cannot cover pending paths")
	}
	artifactLines := ""
	for _, p := range paths {
		artifactLines += "artifact: file " + p + "\n"
	}
	joined := strings.Join(paths, ", ")
	baseNames := make([]string, len(paths))
	for i, p := range paths {
		baseNames[i] = filepath.Base(p)
	}
	baseJoined := strings.Join(baseNames, ", ")
	longWait := rapidLong(140, "wait ") + joined

	var reply, key string
	want := false
	switch caseIdx {
	case 0:
		reply = "<closeout status=\"blocked\">\nunblock: user\nwaiting: " + joined + "\n</closeout>"
		want, key = true, "paths_in_waiting"
	case 1:
		reply = "<closeout status=\"blocked\">\nunblock: user\nmissing: " + baseJoined + "\n</closeout>"
		want, key = true, "basenames_in_missing"
	case 2:
		reply = "<closeout status=\"blocked\">\nunblock: user\n" + artifactLines + "waiting: approval for attached files\n</closeout>"
		want, key = true, "artifact_file_lines"
	case 3:
		reply = "<closeout status=\"blocked\">\nunblock: user\nwaiting: " + strings.Join(paths[:n-1], ", ") + "\n</closeout>"
		want, key = false, "one_path_omitted"
	case 4:
		reply = "<closeout status=\"blocked\">\nunblock: agent\nwaiting: " + joined + "\n</closeout>"
		want, key = false, "unblock_not_user"
	case 5:
		reply = "<closeout status=\"blocked\">\nunblock: user\nverified: yes\n</closeout>"
		want, key = false, "no_waiting_or_missing"
	default:
		reply = "<closeout status=\"blocked\">\nunblock: user\nwaiting: " + longWait + "\n</closeout>"
		want, key = true, "long_waiting_uses_parse_for_wait"
	}
	if got := CoversPendingFileApprovals(reply, paths); got != want {
		tb.Fatalf("CoversPendingFileApprovals = %t, want %t for %q (paths %v)", got, want, reply, paths)
	}
	if want && len(reply) > 0 {
		parsed, _, ok := Parse(reply)
		waitParsed, _, waitOK := ParseForWait(reply)
		if !ok || !waitOK {
			tb.Fatalf("generated reply did not parse: %q", reply)
		}
		if parsed.Unblock != "user" || waitParsed.Unblock != "user" {
			tb.Fatalf("unblock lost: %q", reply)
		}
		if strings.Contains(reply, "wait wait") {
			if strings.Contains(parsed.Waiting, paths[0]) || !strings.Contains(waitParsed.Waiting, paths[0]) {
				tb.Fatalf("120/600 waiting limits did not separate: parse %q wait %q", parsed.Waiting, waitParsed.Waiting)
			}
		}
	}
	if hits != nil {
		hits[key]++
	}
}

func TestRapidCloseoutPendingApprovalCoverage(t *testing.T) {
	hits := map[string]int{}
	for n := 1; n <= 3; n++ {
		paths := make([]string, n)
		for i := range paths {
			paths[i] = fmt.Sprintf("/tmp/ws-%d/plan-%d.md", i%4, i)
		}
		for caseIdx := 0; caseIdx <= 6; caseIdx++ {
			rapidCheckCoverageCase(t, paths, caseIdx, hits)
		}
	}
	rapid.Check(t, func(t *rapid.T) {
		n := rapid.IntRange(1, 3).Draw(t, "path_count")
		paths := make([]string, n)
		for i := range paths {
			paths[i] = fmt.Sprintf("/tmp/ws-%d/plan-%d.md", rapid.IntRange(0, 3).Draw(t, fmt.Sprintf("dir_%d", i)), i)
		}
		rapidCheckCoverageCase(t, paths, rapid.IntRange(0, 6).Draw(t, "case"), nil)
	})
	for _, key := range []string{"paths_in_waiting", "basenames_in_missing", "artifact_file_lines",
		"one_path_omitted", "unblock_not_user", "no_waiting_or_missing", "long_waiting_uses_parse_for_wait"} {
		if hits[key] == 0 {
			t.Fatalf("branch %q was never exercised by the deterministic witnesses", key)
		}
	}
}

func rapidCheckProjectionCase(tb rapidCloseoutTB, c proto.Closeout, artifacts []proto.WorkArtifact, hits map[string]int) {
	tb.Helper()
	wantAsks := c.Status == proto.CloseoutDone && c.Unblock == "user" && (c.Waiting != "" || c.Missing != "") &&
		(c.Delivery == "" || c.Delivery == "none")
	if AsksOwner(c) != wantAsks {
		tb.Fatalf("AsksOwner = %t, want %t for %+v", !wantAsks, wantAsks, c)
	}
	wantWaits := false
	switch c.Unblock {
	case "user":
		wantWaits = c.Status != proto.CloseoutDone || wantAsks
	case "other":
		wantWaits = c.Status == proto.CloseoutBlocked || c.Status == proto.CloseoutNotDone
	}
	if WaitsOnPerson(c) != wantWaits {
		tb.Fatalf("WaitsOnPerson = %t, want %t for %+v", !wantWaits, wantWaits, c)
	}
	wantDisproved := c.Checked != nil &&
		(c.Merged == proto.CloseoutYes && c.Checked.Merged == proto.CloseoutNo ||
			c.Deployed == proto.CloseoutYes && c.Checked.Deployed == proto.CloseoutNo)
	if Disproved(c) != wantDisproved {
		tb.Fatalf("Disproved = %t, want %t for %+v checked %+v", !wantDisproved, wantDisproved, c, c.Checked)
	}
	var wantArtifacts []proto.WorkArtifact
	for _, a := range artifacts {
		if strings.TrimSpace(a.Ref) != "" {
			wantArtifacts = append(wantArtifacts, a)
		}
	}
	if got := WorkArtifacts(artifacts); !reflect.DeepEqual(got, wantArtifacts) {
		tb.Fatalf("WorkArtifacts = %+v, want %+v", got, wantArtifacts)
	}
	if hits != nil {
		if wantAsks {
			hits["asks_owner"]++
		}
		if wantWaits {
			hits["waits_on_person"]++
		}
		if wantDisproved {
			hits["disproved"]++
		} else {
			hits["not_disproved"]++
		}
		if len(wantArtifacts) < len(artifacts) {
			hits["artifact_dropped"]++
		}
	}
}

func TestRapidCloseoutProjections(t *testing.T) {
	hits := map[string]int{}
	for _, witness := range []struct {
		name      string
		c         proto.Closeout
		artifacts []proto.WorkArtifact
	}{
		{"asks_owner_waiting", proto.Closeout{Status: proto.CloseoutDone, Unblock: "user", Waiting: "review"}, nil},
		{"asks_owner_missing_none_delivery", proto.Closeout{Status: proto.CloseoutDone, Unblock: "user", Missing: "approval", Delivery: "none"}, nil},
		{"done_user_not_asking_delivery_live", proto.Closeout{Status: proto.CloseoutDone, Unblock: "user", Waiting: "review", Delivery: "live"}, nil},
		{"blocked_user_waits", proto.Closeout{Status: proto.CloseoutBlocked, Unblock: "user", Waiting: "review"}, nil},
		{"other_blocked_waits", proto.Closeout{Status: proto.CloseoutBlocked, Unblock: "other"}, nil},
		{"other_not_done_waits", proto.Closeout{Status: proto.CloseoutNotDone, Unblock: "other"}, nil},
		{"other_done_no_wait", proto.Closeout{Status: proto.CloseoutDone, Unblock: "other"}, nil},
		{"agent_no_wait", proto.Closeout{Status: proto.CloseoutBlocked, Unblock: "agent"}, nil},
		{"disproved_merged", proto.Closeout{Status: proto.CloseoutDone, Merged: "yes", Checked: &proto.CloseoutChecked{Merged: "no"}}, nil},
		{"disproved_deployed", proto.Closeout{Status: proto.CloseoutDone, Deployed: "yes", Checked: &proto.CloseoutChecked{Deployed: "no"}}, nil},
		{"not_disproved_checked_yes", proto.Closeout{Status: proto.CloseoutDone, Merged: "yes", Checked: &proto.CloseoutChecked{Merged: "yes"}}, nil},
		{"not_disproved_no_checked", proto.Closeout{Status: proto.CloseoutDone, Merged: "yes"}, nil},
		{"artifacts_dropped", proto.Closeout{Status: proto.CloseoutDone}, []proto.WorkArtifact{
			{Kind: "file", Ref: "a"}, {Kind: "file", Ref: ""}, {Kind: "file", Ref: "   "},
		}},
	} {
		rapidCheckProjectionCase(t, witness.c, witness.artifacts, hits)
	}
	rapid.Check(t, func(t *rapid.T) {
		c := proto.Closeout{
			Status:   proto.CloseoutStatus(rapid.SampledFrom([]string{"done", "not_done", "blocked", ""}).Draw(t, "status")),
			Unblock:  rapid.SampledFrom([]string{"", "user", "other", "agent"}).Draw(t, "unblock"),
			Delivery: rapid.SampledFrom([]string{"", "live", "pr", "merged", "off", "none"}).Draw(t, "delivery"),
			Waiting:  rapid.SampledFrom([]string{"", "review", "owner"}).Draw(t, "waiting"),
			Missing:  rapid.SampledFrom([]string{"", "approval", "info"}).Draw(t, "missing"),
			Merged:   rapid.SampledFrom([]string{"", "yes", "no"}).Draw(t, "merged"),
			Deployed: rapid.SampledFrom([]string{"", "yes", "no"}).Draw(t, "deployed"),
		}
		if rapid.Bool().Draw(t, "checked") {
			c.Checked = &proto.CloseoutChecked{
				Merged:   rapid.SampledFrom([]string{"", "yes", "no"}).Draw(t, "checked_merged"),
				Deployed: rapid.SampledFrom([]string{"", "yes", "no"}).Draw(t, "checked_deployed"),
			}
		}
		artifacts := make([]proto.WorkArtifact, rapid.IntRange(0, 4).Draw(t, "artifact_count"))
		for i := range artifacts {
			ref := rapid.SampledFrom([]string{"", "   ", "ref-" + fmt.Sprint(i)}).Draw(t, fmt.Sprintf("ref_%d", i))
			artifacts[i] = proto.WorkArtifact{Kind: "file", Ref: ref}
		}
		rapidCheckProjectionCase(t, c, artifacts, nil)
	})
	for _, key := range []string{"asks_owner", "waits_on_person", "disproved", "not_disproved", "artifact_dropped"} {
		if hits[key] == 0 {
			t.Fatalf("branch %q was never exercised by the deterministic witnesses", key)
		}
	}
}

func TestRapidCloseoutPendingApprovalPathsAndScan(t *testing.T) {
	// Path policy: a table of generated paths and the documented allow/block decision.
	allowed := map[string]bool{
		"/tmp/ws/plan.md": true, "/tmp/ws/notes.txt": true, "/tmp/ws/STATE": true, "/tmp/ws/RFC": true,
		"/tmp/ws/config.yaml": true, "/tmp/ws/PLAN": true, "/tmp/ws/spec.rst": true,
	}
	blocked := map[string]bool{
		"/tmp/ws/plan.json": false, "/tmp/ws/state": false, "/tmp/ws/.git/plan.md": false,
		"/tmp/ws/.ssh/config.txt": false, "/tmp/ws/.env": false, "/tmp/ws/.env.local": false,
		"/tmp/ws/my-secret-plan.md": false, "/tmp/ws/credentials.yaml": false, "/tmp/ws/token.txt": false,
		"/tmp/ws/keychain.md": false, "/tmp/ws/hub.json": false, "/tmp/ws/operator.json": false,
		"relative/plan.md": false,
	}
	all := make([]string, 0, len(allowed)+len(blocked))
	for p := range allowed {
		all = append(all, p)
	}
	for p := range blocked {
		all = append(all, p)
	}
	slices.Sort(all)
	hits := map[string]int{}
	for _, p := range all {
		want, known := allowed[p]
		if !known {
			want = blocked[p]
		}
		if got := isAllowedPendingApprovalPath(p); got != want {
			t.Fatalf("isAllowedPendingApprovalPath(%q) = %t, want %t", p, got, want)
		}
		if want {
			hits["allowed"]++
		} else {
			hits["blocked"]++
		}
	}
	rapid.Check(t, func(t *rapid.T) {
		p := all[rapid.IntRange(0, len(all)-1).Draw(t, "path")]
		want, known := allowed[p]
		if !known {
			want = blocked[p]
		}
		if got := isAllowedPendingApprovalPath(p); got != want {
			t.Fatalf("isAllowedPendingApprovalPath(%q) = %t, want %t", p, got, want)
		}
	})

	dir := t.TempDir()
	write := func(name, content string) string {
		t.Helper()
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	markerDoc := write("marker.md", "# Plan\nstatus: awaiting approval\n")
	plainDoc := write("plain.md", "# Plan\nstatus: done\n")
	binaryDoc := write("binary.md", "status: awaiting approval\x00tail")
	envDoc := write(".env", "status: awaiting approval\n")
	largeDoc := write("large.md", strings.Repeat("a", maxPendingApprovalFileBytes+1)+"\nstatus: awaiting approval\n")
	emptyDoc := write("empty.md", "")
	stateDoc := write("STATE", "approval: pending\n")

	// Deterministic scan witnesses, including a duplicate marker path and a reversed order.
	for _, order := range [][]string{
		{markerDoc, plainDoc, binaryDoc, envDoc, largeDoc, emptyDoc, stateDoc, markerDoc, ""},
		{stateDoc, plainDoc, markerDoc, markerDoc},
	} {
		got := ScanPendingApprovalFiles(order)
		var want []string
		seen := map[string]bool{}
		for _, p := range order {
			if (p == markerDoc || p == stateDoc) && !seen[p] {
				seen[p] = true
				want = append(want, p)
			}
		}
		if !slices.Equal(got, want) {
			t.Fatalf("ScanPendingApprovalFiles = %v, want %v", got, want)
		}
		if rapidCountStrings(order, markerDoc) == 2 && rapidCountStrings(got, markerDoc) != 1 {
			t.Fatalf("duplicate marker path not deduplicated: %v", got)
		}
	}
	rapid.Check(t, func(t *rapid.T) {
		order := rapid.Permutation([]string{markerDoc, plainDoc, binaryDoc, envDoc, largeDoc, emptyDoc, stateDoc, ""}).Draw(t, "order")
		duplicated := rapid.Bool().Draw(t, "duplicate")
		if duplicated {
			at := rapid.IntRange(0, len(order)).Draw(t, "duplicate_at")
			order = slices.Insert(order, at, markerDoc)
		}
		got := ScanPendingApprovalFiles(order)
		var want []string
		seen := map[string]bool{}
		for _, p := range order {
			if (p == markerDoc || p == stateDoc) && !seen[p] {
				seen[p] = true
				want = append(want, p)
			}
		}
		if !slices.Equal(got, want) {
			t.Fatalf("ScanPendingApprovalFiles = %v, want %v", got, want)
		}
		if duplicated && (rapidCountStrings(order, markerDoc) != 2 || rapidCountStrings(got, markerDoc) != 1) {
			t.Fatalf("duplicate dedup mismatch: order has %d marker paths, got %v", rapidCountStrings(order, markerDoc), got)
		}
	})
	if hits["allowed"] == 0 || hits["blocked"] == 0 {
		t.Fatalf("path policy branches not exercised: %v", hits)
	}
}

func rapidCheckPendingApprovalPathCase(tb rapidCloseoutTB, base, pending, plain string, caseIndex int, hits map[string]int) {
	tb.Helper()
	dir, err := os.MkdirTemp(base, "turn")
	if err != nil {
		tb.Fatalf("temp dir: %v", err)
	}
	transcript := filepath.Join(dir, "turn.jsonl")
	toolName, filePath := "Edit", pending
	reply := ""
	validCloseout := true
	var key string
	switch caseIndex {
	case 0:
		reply, key = "<closeout status=\"done\">\ndid: edited the plan\n</closeout>", "uncovered_pending"
	case 1:
		reply, key = "<closeout status=\"blocked\">\nunblock: user\nwaiting: approve "+pending+"\n</closeout>", "covered_waiting"
	case 2:
		reply, key = "<closeout status=\"blocked\">\nunblock: user\nartifact: file "+pending+"\nwaiting: approval for attached\n</closeout>", "covered_artifact"
	case 3:
		reply, validCloseout, key = "Finished editing without a closeout.", false, "no_closeout"
	case 4:
		toolName, reply, key = "Read", "<closeout status=\"done\">\ndid: read the plan\n</closeout>", "no_work_tool"
	case 5:
		filePath, reply, key = plain, "<closeout status=\"done\">\ndid: edited plain\n</closeout>", "no_marker"
	default:
		transcript, reply, key = filepath.Join(dir, "missing.jsonl"), "<closeout status=\"done\">\ndid: nothing\n</closeout>", "missing_transcript"
	}
	if hits != nil {
		hits[key]++
	}
	if caseIndex != 6 {
		userLine, _ := json.Marshal(map[string]any{"type": "user", "message": map[string]any{"content": "edit the plan"}})
		toolLine, _ := json.Marshal(map[string]any{"type": "assistant", "message": map[string]any{
			"content": []any{map[string]any{"type": "tool_use", "name": toolName, "input": map[string]any{"file_path": filePath}}},
		}})
		resultLine, _ := json.Marshal(map[string]any{"type": "user", "message": map[string]any{
			"content": []any{map[string]any{"type": "tool_result", "tool_use_id": "t1", "content": "ok"}},
		}})
		var data []byte
		data = append(append(append(append(data, userLine...), '\n'), toolLine...), '\n')
		data = append(append(data, resultLine...), '\n')
		if err := os.WriteFile(transcript, data, 0o600); err != nil {
			tb.Fatalf("write transcript: %v", err)
		}
	}
	worked, hasCloseout, missing := PendingApprovalPaths(reply, transcript, base)
	wantWorked := caseIndex != 4 && caseIndex != 6
	if worked != wantWorked || hasCloseout != validCloseout {
		tb.Fatalf("PendingApprovalPaths worked=%t hasCloseout=%t, want %t/%t (case %d)",
			worked, hasCloseout, wantWorked, validCloseout, caseIndex)
	}
	var wantMissing []string
	if caseIndex == 0 {
		wantMissing = []string{pending}
	}
	if !slices.Equal(missing, wantMissing) {
		tb.Fatalf("missingPaths = %v, want %v (case %d)", missing, wantMissing, caseIndex)
	}
}

func TestRapidCloseoutPendingApprovalPaths(t *testing.T) {
	base := t.TempDir()
	pending := filepath.Join(base, "plan.md")
	plain := filepath.Join(base, "plain.md")
	if err := os.WriteFile(pending, []byte("# Plan\nstatus: awaiting approval\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(plain, []byte("# Plan\nstatus: done\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	hits := map[string]int{}
	for caseIndex := 0; caseIndex <= 6; caseIndex++ {
		rapidCheckPendingApprovalPathCase(t, base, pending, plain, caseIndex, hits)
	}
	rapid.Check(t, func(t *rapid.T) {
		rapidCheckPendingApprovalPathCase(t, base, pending, plain, rapid.IntRange(0, 6).Draw(t, "case"), nil)
	})
	for _, key := range []string{"uncovered_pending", "covered_waiting", "covered_artifact", "no_closeout",
		"no_work_tool", "no_marker", "missing_transcript"} {
		if hits[key] == 0 {
			t.Fatalf("PendingApprovalPaths branch %q was never exercised by the deterministic witnesses", key)
		}
	}
}

func rapidCheckReplyFilePathCase(tb rapidCloseoutTB, base, rel string, caseIdx int, hits map[string]int) {
	tb.Helper()
	abs := filepath.Join(base, rel)
	var reply, key string
	var want []string
	switch caseIdx {
	case 0:
		reply, want, key = "<closeout status=\"done\">\nartifact: file "+abs+"\n</closeout>", []string{abs}, "artifact_file"
	case 1:
		reply, want, key = "Notes.\nfile: "+abs+"\n", []string{abs}, "standalone_file"
	case 2:
		reply, key = "```\nfile: "+abs+"\n```\n", "fenced_ignored"
	case 3:
		reply, want, key = "file: "+rel+"\n", []string{abs}, "relative_cwd"
	default:
		reply, want, key = "artifact: file "+abs+"\nfile: "+abs+"\n", []string{abs}, "dedup"
	}
	if hits != nil {
		hits[key]++
	}
	if got := ReplyFilePaths(reply, base); !slices.Equal(got, want) {
		tb.Fatalf("ReplyFilePaths = %v, want %v for %q", got, want, reply)
	}
}

func TestRapidCloseoutReplyFilePaths(t *testing.T) {
	base := t.TempDir()
	hits := map[string]int{}
	for n := 0; n <= 9; n++ {
		rel := fmt.Sprintf("docs/plan-%d.md", n)
		for caseIdx := 0; caseIdx <= 4; caseIdx++ {
			rapidCheckReplyFilePathCase(t, base, rel, caseIdx, hits)
		}
	}
	rapid.Check(t, func(t *rapid.T) {
		rel := fmt.Sprintf("docs/plan-%d.md", rapid.IntRange(0, 9).Draw(t, "n"))
		rapidCheckReplyFilePathCase(t, base, rel, rapid.IntRange(0, 4).Draw(t, "case"), nil)
	})
	for _, key := range []string{"artifact_file", "standalone_file", "fenced_ignored", "relative_cwd", "dedup"} {
		if hits[key] == 0 {
			t.Fatalf("ReplyFilePaths branch %q was never exercised by the deterministic witnesses", key)
		}
	}
}

func TestRapidDeliveryBlockFencesAndExplicitlyNA(t *testing.T) {
	const realBlock = "<closeout status=\"done\" merged=\"yes\" deployed=\"yes\">\ndid: applied fix\n</closeout>"
	rapid.Check(t, func(t *rapid.T) {
		ch := rapid.SampledFrom([]string{"`", "~"}).Draw(t, "fence_char")
		n := rapid.IntRange(3, 5).Draw(t, "fence_len")
		fence := strings.Repeat(ch, n)
		indent := strings.Repeat(" ", rapid.IntRange(0, 3).Draw(t, "open_indent"))
		eol := rapid.SampledFrom([]string{"\n", "\r\n"}).Draw(t, "eol")

		switch rapid.IntRange(0, 3).Draw(t, "scenario") {
		case 0:
			// Inline multi-backtick code span or indented code fence before a real closeout must never hide it.
			prefix := rapid.SampledFrom([]string{
				"```go test``` passed.",
				"    ```xml\n    <tag/>",
				"\t~~~txt\n\tline",
			}).Draw(t, "prefix")
			text := strings.ReplaceAll(prefix+"\n\n"+realBlock, "\n", eol)
			if got := DeliveryBlock(text); got != realBlock {
				t.Fatalf("DeliveryBlock lost real closeout after %q: got %q", prefix, got)
			}
		case 1:
			// An indented closing fence inside an open fence must never leak a fenced closeout example.
			badClose := rapid.SampledFrom([]string{"    " + fence, "\t" + fence}).Draw(t, "bad_close")
			text := strings.ReplaceAll(indent+fence+"md\n"+badClose+"\n"+realBlock+"\n"+fence, "\n", eol)
			if got := DeliveryBlock(text); got != "" {
				t.Fatalf("DeliveryBlock leaked fenced closeout: got %q", got)
			}
		case 2:
			// Stray prose closeout line or standalone indented (4-column tab-stop) example must never leak.
			ind := rapid.SampledFrom([]string{"    ", "\t", " \t", "  \t", "   \t"}).Draw(t, "example_indent")
			fenced := rapid.Bool().Draw(t, "example_fenced")
			stray := rapid.SampledFrom([]string{
				"",
				`<closeout bad="1"> prose`,
				`<closeout status="done"> prose`,
			}).Draw(t, "stray")
			indentedExample := ind + strings.ReplaceAll(realBlock, "\n", "\n"+ind)
			if fenced {
				indentedExample = ind + fence + "xml\n" + indentedExample + "\n" + ind + fence
			}
			body := indentedExample
			if stray != "" {
				body = stray + "\n\n" + indentedExample
			}
			text := strings.ReplaceAll(body, "\n", eol)
			if got := DeliveryBlock(text); got != "" {
				t.Fatalf("DeliveryBlock leaked indented example (ind=%q fenced=%v stray=%q): got %q", ind, fenced, stray, got)
			}
		case 3:
			// ExplicitlyNA must accept trimmed n/a pairs and reject missing, duplicate, non-n/a, or invalid attrs.
			merged := rapid.SampledFrom([]string{"n/a", " N/A ", "yes", "no", ""}).Draw(t, "merged")
			deployed := rapid.SampledFrom([]string{"n/a", " n/a ", "yes", "no", ""}).Draw(t, "deployed")
			dup := rapid.Bool().Draw(t, "dup")
			var b strings.Builder
			b.WriteString(`<closeout status="done"`)
			if merged != "" {
				b.WriteString(` merged="` + merged + `"`)
			}
			if deployed != "" {
				b.WriteString(` deployed="` + deployed + `"`)
			}
			if dup && merged != "" {
				b.WriteString(` merged="n/a"`)
			}
			b.WriteString(">\ndid: x\n</closeout>")
			want := !(dup && merged != "") && strings.EqualFold(strings.TrimSpace(merged), "n/a") && strings.EqualFold(strings.TrimSpace(deployed), "n/a")
			if got := ExplicitlyNA(b.String()); got != want {
				t.Fatalf("ExplicitlyNA(%q) = %v, want %v", b.String(), got, want)
			}
		}
	})
}
