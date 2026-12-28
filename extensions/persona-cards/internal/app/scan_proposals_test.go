package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/persona-cards/internal/cards"
	"github.com/nwverse/persona-extensions/extensions/persona-cards/internal/clean"
	"github.com/nwverse/persona-extensions/extensions/persona-cards/internal/i18n"
	"github.com/nwverse/persona-extensions/extensions/persona-cards/internal/stats"
	"github.com/nwverse/persona-extensions/extensions/persona-cards/internal/store"
	"github.com/nwverse/persona-extensions/extensions/persona-cards/internal/weigh"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

type stubCallerFunc func(ctx context.Context, method string, params, out any) error

func (f stubCallerFunc) Call(ctx context.Context, method string, params, out any) error {
	return f(ctx, method, params, out)
}

func TestBlindEmptyModelResponseDoesNotPanic(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	pl := New(nil)
	pl.now = func() time.Time { return testNow }
	hub := stubCallerFunc(func(_ context.Context, method string, _, out any) error {
		if method != "model.complete" {
			return fmt.Errorf("unexpected method %s", method)
		}
		*out.(*wire.ModelCompleteResult) = wire.ModelCompleteResult{Text: "   "}
		return nil
	})
	s := state{
		ctx:     context.Background(),
		hub:     hub,
		st:      st,
		lang:    i18n.En,
		tz:      time.UTC,
		granted: map[string]bool{"models": true},
	}
	reals := []holdLine{
		{Text: "sounds good", Kind: "dm", Setting: "familiar", Lang: "en", Date: "2026-12-01"},
		{Text: "on it", Kind: "dm", Setting: "familiar", Lang: "en", Date: "2026-12-02"},
	}
	card := tried{name: "My voice", rules: "- Short", outward: true, tier: "familiar"}
	_, err = pl.startBlind(context.Background(), s, card, reals, 2)
	if err == nil {
		t.Fatal("expected error when every blind generation returns empty text")
	}
}

func TestGroupRemapsOpposesAcrossDroppedBlankRules(t *testing.T) {
	scrub := clean.NewScrubber("en", nil, nil, nil)
	hub := stubCallerFunc(func(_ context.Context, method string, _, out any) error {
		if method != "model.complete" {
			return fmt.Errorf("unexpected method %s", method)
		}
		// Index 0 has a blank rule and is dropped; indices 1 and 2 oppose each other.
		raw := `{"groups":[` +
			`{"rule":"   ","dimension":"other","surface":"any","language":"any","evidence":["e0"],"opposes":[],"question":"","existing":-1,"against":-1},` +
			`{"rule":"Keep replies brief","dimension":"length","surface":"any","language":"any","evidence":["e0","e1"],"opposes":[2],"question":"Brief or detailed?","existing":-1,"against":-1},` +
			`{"rule":"Write detailed explanations","dimension":"length","surface":"any","language":"any","evidence":["e2","e3"],"opposes":[1],"question":"Brief or detailed?","existing":-1,"against":-1}` +
			`],"examples":[]}`
		*out.(*wire.ModelCompleteResult) = wire.ModelCompleteResult{Text: raw, JSON: json.RawMessage(raw)}
		return nil
	})
	s := state{hub: hub, lang: i18n.En, tz: time.UTC}
	items := []weigh.Item{
		{ID: "m0", Date: "2026-12-01", Label: weigh.StyleCorrection, Text: "too long", Source: "persona_chat"},
		{ID: "m1", Date: "2026-12-03", Label: weigh.StyleCorrection, Text: "shorter", Source: "persona_chat"},
		{ID: "m2", Date: "2026-12-02", Label: weigh.StyleCorrection, Text: "too brief", Source: "persona_chat"},
		{ID: "m3", Date: "2026-12-04", Label: weigh.StyleCorrection, Text: "more detail", Source: "persona_chat"},
	}
	groups, _, _, err := group(context.Background(), s, scrub, items, nil, "")
	if err != nil {
		t.Fatalf("group: %v", err)
	}
	if len(groups) != 2 {
		t.Fatalf("got %d groups, want 2", len(groups))
	}
	out := weigh.Decide(groups, weigh.DefaultPolicy(testNow))
	if len(out.Conflicts) != 1 || len(out.Rules) != 0 {
		t.Fatalf("opposing groups should form 1 conflict and 0 rules, got conflicts=%d rules=%d groups=%+v", len(out.Conflicts), len(out.Rules), groups)
	}
}

func TestDescribeVoiceScrubsExistingRules(t *testing.T) {
	var sent string
	hub := stubCallerFunc(func(_ context.Context, method string, params, out any) error {
		if method != "model.complete" {
			return fmt.Errorf("unexpected method %s", method)
		}
		p := params.(wire.ModelCompleteParams)
		sent = p.Messages[0].Content
		raw := `{"traits":[],"examples":[],"never":[]}`
		*out.(*wire.ModelCompleteResult) = wire.ModelCompleteResult{Text: raw, JSON: json.RawMessage(raw)}
		return nil
	})
	s := state{hub: hub, lang: i18n.En, tz: time.UTC}
	sample := []stats.Line{{Text: "sounds good", Date: "2026-12-01", Kind: "dm", Setting: "familiar", Lang: "en", Source: "lark"}}
	existing := []string{"Never mention Riley Sample, Bluebird, me@example.com or 13800000000"}
	scrub := clean.NewScrubber("en", []string{"Riley Sample"}, nil, []string{"Bluebird"})
	_, _, err := describeVoice(context.Background(), s, scrub, "familiar", sample, profilesOf(sample), existing)
	if err != nil {
		t.Fatalf("describeVoice: %v", err)
	}
	for _, secret := range []string{"Riley Sample", "Bluebird", "me@example.com", "13800000000"} {
		if strings.Contains(sent, secret) {
			t.Errorf("describeVoice leaked %q in existing_rules: %s", secret, sent)
		}
	}
}

func TestVerifyTraitsFindsSecondQuoteOnDifferentDay(t *testing.T) {
	scrub := clean.NewScrubber("zh-Hans", nil, nil, nil)
	sample := []stats.Line{
		{Text: "好的我看下哈", Date: "2026-12-05", Kind: "dm", Setting: "familiar", Lang: "zh", Source: "lark"},
		{Text: "行吧 我看下哈", Date: "2026-12-03", Kind: "dm", Setting: "familiar", Lang: "zh", Source: "lark"},
	}
	var out voiceOut
	out.Traits = append(out.Traits, struct {
		Rule     string   `json:"rule"`
		Language string   `json:"language"`
		Quotes   []string `json:"quotes"`
	}{
		Rule:     "句尾常带哈",
		Language: "zh",
		Quotes:   []string{"好的我看下哈", "我看下哈"},
	})
	rules, _ := verifyTraits(scrub, out, sample, "familiar")
	if len(rules) != 1 || rules[0].Days != 2 || len(rules[0].Quotes) != 2 {
		t.Fatalf("expected 2 distinct days and 2 quotes, got %+v", rules)
	}
}

func TestReadChatZeroUpdatedUsesNowAnchorForRecentWindow(t *testing.T) {
	days := map[string]wire.KBDayResult{
		"2026-12-10": {Day: "2026-12-10", Prev: "2026-10-05", SentOrigin: "available", Messages: []wire.KBDayMessage{}},
		"2026-10-05": {Day: "2026-10-05", Prev: "2026-10-04", SentOrigin: "available", Messages: []wire.KBDayMessage{{N: 1, Text: "10:00 我: 好的我看下哈"}}},
		"2026-10-04": {Day: "2026-10-04", Prev: "2026-10-03", SentOrigin: "available", Messages: []wire.KBDayMessage{{N: 1, Text: "10:00 我: 行吧 我看看"}}},
		"2026-10-03": {Day: "2026-10-03", Prev: "", SentOrigin: "available", Messages: []wire.KBDayMessage{{N: 1, Text: "10:00 我: 收到 晚点回你"}}},
	}
	hub := stubCallerFunc(func(_ context.Context, method string, params, out any) error {
		if method != "kb.day" {
			return fmt.Errorf("unexpected method %s", method)
		}
		p := params.(wire.KBDayParams)
		*out.(*wire.KBDayResult) = days[p.Day]
		return nil
	})
	s := state{
		hub: hub,
		tz:  time.UTC,
		now: func() time.Time { return testNow },
	}
	entry := wire.KBEntry{Kind: "chats", ID: "chat-stale", Name: "Stale Group", Extra: "group", Source: "lark"}
	rep := &scanReport{}
	lines, _, ownerDays, _ := readChat(context.Background(), s, entry, "group", "2026-09-01", false, rep)
	if len(lines) != 3 {
		t.Fatalf("expected 3 historical lines, got %d", len(lines))
	}
	if ownerDays != 0 {
		t.Fatalf("ownerDays = %d for lines >60 days old when Updated is zero, want 0", ownerDays)
	}
}

func TestClassifyDeduplicatesIDsAndFailsClosedOnBatchErrorOrCancel(t *testing.T) {
	scrub := clean.NewScrubber("en", nil, nil, nil)
	// Build 45 candidates (> 1 batch of 40) so two batches run.
	msgs := make([]ownerMsg, 45)
	for i := range msgs {
		msgs[i] = ownerMsg{
			ID:   fmt.Sprintf("conv#%d", i),
			At:   testNow.Add(-time.Duration(i) * time.Minute),
			Date: "2026-12-05",
			Text: fmt.Sprintf("keep it concise please %d", i),
		}
	}

	t.Run("deduplicates_duplicate_ids_and_is_deterministic", func(t *testing.T) {
		hub := stubCallerFunc(func(_ context.Context, method string, params, out any) error {
			if method != "model.complete" {
				return fmt.Errorf("unexpected method %s", method)
			}
			p := params.(wire.ModelCompleteParams)
			var batch []classifyIn
			if err := json.Unmarshal([]byte(p.Messages[0].Content), &batch); err != nil {
				return err
			}
			type itemOut struct {
				ID          string `json:"id"`
				Label       string `json:"label"`
				Surface     string `json:"surface"`
				Language    string `json:"language"`
				Dimension   string `json:"dimension"`
				Generalizer bool   `json:"generalizer"`
				Emotional   bool   `json:"emotional"`
			}
			var items []itemOut
			for _, b := range batch {
				rec := itemOut{ID: b.ID, Label: "style_correction", Surface: "any", Language: "en", Dimension: "length"}
				// Duplicate the first item in every batch and inject a forged cross-batch ID.
				items = append(items, rec, rec)
			}
			items = append(items, itemOut{ID: "c0", Label: "explicit_style", Surface: "any", Language: "en", Dimension: "length", Generalizer: true})
			raw, _ := json.Marshal(struct {
				Items []itemOut `json:"items"`
			}{Items: items})
			*out.(*wire.ModelCompleteResult) = wire.ModelCompleteResult{Text: string(raw), JSON: raw}
			return nil
		})
		s := state{hub: hub, lang: i18n.En, tz: time.UTC}
		first, _, err := classify(context.Background(), s, scrub, msgs, 10, &scanReport{})
		if err != nil {
			t.Fatalf("classify: %v", err)
		}
		if len(first) != len(msgs) {
			t.Fatalf("got %d items, want %d unique items", len(first), len(msgs))
		}
		for run := 0; run < 5; run++ {
			again, _, err := classify(context.Background(), s, scrub, msgs, 10, &scanReport{})
			if err != nil {
				t.Fatalf("run %d classify: %v", run, err)
			}
			if len(again) != len(first) {
				t.Fatalf("run %d length mismatch", run)
			}
			for i := range first {
				if again[i].ID != first[i].ID {
					t.Fatalf("run %d non-deterministic order at %d: %s vs %s", run, i, again[i].ID, first[i].ID)
				}
			}
		}
	})

	t.Run("partial_batch_error_is_not_swallowed", func(t *testing.T) {
		var mu sync.Mutex
		calls := 0
		hub := stubCallerFunc(func(_ context.Context, method string, params, out any) error {
			if method != "model.complete" {
				return fmt.Errorf("unexpected method %s", method)
			}
			mu.Lock()
			calls++
			n := calls
			mu.Unlock()
			if n == 2 {
				return &ext.Error{Code: "model_unavailable", Message: "rate limited"}
			}
			raw := `{"items":[{"id":"c0","label":"style_correction","surface":"any","language":"en","dimension":"length","generalizer":false,"emotional":false}]}`
			*out.(*wire.ModelCompleteResult) = wire.ModelCompleteResult{Text: raw, JSON: json.RawMessage(raw)}
			return nil
		})
		s := state{hub: hub, lang: i18n.En, tz: time.UTC}
		_, _, err := classify(context.Background(), s, scrub, msgs, 10, &scanReport{})
		if err == nil {
			t.Fatal("expected error when a classification batch fails instead of silently advancing watermarks")
		}
	})

	t.Run("canceled_context_is_not_swallowed", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		var once sync.Once
		hub := stubCallerFunc(func(callCtx context.Context, method string, params, out any) error {
			if method != "model.complete" {
				return fmt.Errorf("unexpected method %s", method)
			}
			firstBatch := false
			once.Do(func() {
				firstBatch = true
				cancel()
			})
			if firstBatch {
				raw := `{"items":[{"id":"c0","label":"none","surface":"any","language":"en","dimension":"other","generalizer":false,"emotional":false}]}`
				*out.(*wire.ModelCompleteResult) = wire.ModelCompleteResult{Text: raw, JSON: json.RawMessage(raw)}
				return nil
			}
			return callCtx.Err()
		})
		s := state{hub: hub, lang: i18n.En, tz: time.UTC}
		_, _, err := classify(ctx, s, scrub, msgs, 10, &scanReport{})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("classify after cancel = %v, want context.Canceled", err)
		}
	})
}

func TestFindProposalsDoesNotClobberConcurrentDecline(t *testing.T) {
	w := newWorld(t)
	s := start(t, w)
	if _, err := s.try(ToolScan, struct {
		Action string `json:"action"`
	}{Action: "start"}); err != nil {
		t.Fatalf("scan: %v", err)
	}
	if _, err := s.try(ToolSave, struct {
		Drafts []string `json:"drafts"`
		Reason string   `json:"reason"`
	}{Drafts: []string{"to_owner", "as_owner"}, Reason: "save"}); err != nil {
		t.Fatalf("save: %v", err)
	}
	w.allow(t, 0)
	if _, err := s.try(ToolGet, struct{}{}); err != nil {
		t.Fatalf("get: %v", err)
	}

	// Seed an existing pending proposal before the slow refresh begins.
	existing := proposal{
		ID:      "pexisting1",
		Card:    cards.ToOwner,
		Kind:    "add",
		Rule:    cards.Rule{Text: "不要使用感叹号"},
		Key:     cards.ToOwner + "|" + ruleID("不要使用感叹号", "", "", ""),
		Created: testNow,
		Status:  "pending",
	}
	if err := s.pl.st.Save(store.Proposals, proposals{Items: []proposal{existing}}); err != nil {
		t.Fatal(err)
	}

	// Add new evidence after the scan so findProposals invokes the model.
	w.mu.Lock()
	for i, day := range []string{"2026-12-11", "2026-12-12"} {
		w.msgs["conv-main"] = append(w.msgs["conv-main"], wire.AssistantMessage{
			Seq: 910 + i, At: at(day, 9), Role: "user", Text: "以后别加表情",
		})
	}
	w.gate = make(chan struct{})
	w.mu.Unlock()
	s.pl.now = func() time.Time { return testNow.AddDate(0, 0, 7) }

	oldWait := scanWait
	scanWait = 20 * time.Millisecond
	t.Cleanup(func() { scanWait = oldWait })

	// Start refresh; it blocks at the model gate and returns early while running in the background.
	if _, err := s.try(ToolProposals, struct {
		Action string `json:"action"`
	}{Action: "refresh"}); err != nil {
		t.Fatalf("refresh: %v", err)
	}

	// While findProposals is blocked in the model call, decline the pre-existing proposal.
	if _, err := s.try(ToolProposals, struct {
		Action string   `json:"action"`
		IDs    []string `json:"ids"`
	}{Action: "decline", IDs: []string{existing.ID}}); err != nil {
		t.Fatalf("decline: %v", err)
	}

	// Release the model gate and wait for background refresh to finish.
	close(w.gate)
	s.pl.mu.Lock()
	job := s.pl.refresh
	s.pl.mu.Unlock()
	if job == nil {
		t.Fatal("expected running refresh job")
	}
	<-job.done

	got := loadProposals(s.pl.st)
	foundExisting, foundNew := false, false
	for _, pr := range got.Items {
		if pr.ID == existing.ID {
			foundExisting = true
			if pr.Status != "declined" {
				t.Fatalf("concurrent decline was clobbered back to %q by findProposals", pr.Status)
			}
		}
		if pr.Rule.Text == "不用表情" && pr.Status == "pending" {
			foundNew = true
		}
	}
	if !foundExisting || !foundNew {
		t.Fatalf("expected both declined existing and new pending proposal, got %+v", got.Items)
	}
}

func TestRefreshPendingNotFoundReopensProposalsAndPreservesApplied(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	pl := New(nil)
	pl.now = func() time.Time { return testNow }

	// Two proposals: p1 attached to a pending save whose approval is gone (not_found),
	// and an older applied save whose revision was evicted from the 50-entry version log.
	if err := st.Save(store.Proposals, proposals{Items: []proposal{
		{ID: "p1", Card: cards.ToOwner, Kind: "add", Rule: cards.Rule{Text: "不用表情"}, Status: "accepted", ApprovalID: "ix_gone"},
	}}); err != nil {
		t.Fatal(err)
	}
	var vs []versionEntry
	for rev := int64(2); rev <= 51; rev++ {
		vs = append(vs, versionEntry{Revision: rev, At: testNow, How: "save"})
	}
	if err := st.Save(store.Versions, vs); err != nil {
		t.Fatal(err)
	}
	if err := st.Save(store.Pending, []pendingSave{
		{ApprovalID: "ix_old_applied", At: testNow, Status: "applied", Revision: 1},
		{ApprovalID: "ix_gone", At: testNow, Status: "pending", Proposals: []string{"p1"}},
	}); err != nil {
		t.Fatal(err)
	}

	var queried []string
	hub := stubCallerFunc(func(_ context.Context, method string, params, _ any) error {
		if method == "style.proposal" {
			q := params.(wire.StyleProposalQuery)
			queried = append(queried, string(q.ApprovalID))
			return &ext.Error{Code: "not_found", Message: "pruned"}
		}
		return fmt.Errorf("unexpected method %s", method)
	})
	s := state{
		ctx:     context.Background(),
		hub:     hub,
		st:      st,
		lang:    i18n.En,
		tz:      time.UTC,
		granted: map[string]bool{"style.read": true, "style.write": true},
		styleOK: true,
	}
	pl.refreshPending(context.Background(), s)

	allProps := loadProposals(st)
	if len(allProps.Items) != 1 || allProps.Items[0].Status != "pending" {
		t.Fatalf("expired (not_found) save must reopen its proposals, got %+v", allProps.Items)
	}
	allPend := loadPending(st)
	if allPend[0].Status != "applied" {
		t.Fatalf("evicted applied save must stay applied (not downgraded to %q)", allPend[0].Status)
	}
	if allPend[1].Status != "expired" {
		t.Fatalf("missing pending save should become expired, got %q", allPend[1].Status)
	}
	for _, id := range queried {
		if id == "ix_old_applied" {
			t.Fatalf("evicted applied revision should not re-query style.proposal: %v", queried)
		}
	}
}

func TestRefusedSaveDoesNotCreateGhostDraft(t *testing.T) {
	w := newWorld(t)
	w.proposeErr = &ext.Error{Code: wire.StyleErrorCodeToneBusy, Message: "busy"}
	s := start(t, w)

	_, err := s.try(ToolSave, struct {
		Cards  []cardEdit `json:"cards"`
		Reason string     `json:"reason"`
	}{
		Cards:  []cardEdit{{ID: "to_owner", Name: "Ghost", Rules: "- Keep it short"}},
		Reason: "refused save",
	})
	if err == nil {
		t.Fatal("expected refusal error")
	}
	if _, statErr := os.Stat(filepath.Join(s.data, "cards", "to_owner.json")); !os.IsNotExist(statErr) {
		t.Fatalf("refused save left ghost draft on disk: %v", statErr)
	}
	if baseline(s.pl.st) {
		t.Fatal("refused save must not activate weekly baseline")
	}
}

func TestAcceptProposalsSkipsUndraftedCardsAndPreventsConcurrentDuplicates(t *testing.T) {
	w := newWorld(t)
	entered := make(chan struct{})
	release := make(chan struct{})
	var enterOnce sync.Once
	w.onPropose = func() {
		enterOnce.Do(func() { close(entered) })
		<-release
	}
	s := start(t, w)

	// Only to_owner has a local draft; as_owner_casual has none.
	if err := s.pl.st.Save(store.Card(cards.ToOwner), &cards.Draft{
		Key: cards.ToOwner, Name: "对我", Lang: "zh-Hans", Source: "hand_written",
		DefaultUse: "owner", RulesText: "- 先说结论", At: testNow,
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.pl.st.Save(store.Proposals, proposals{Items: []proposal{
		{ID: "p_to", Card: cards.ToOwner, Kind: "add", Rule: cards.Rule{Text: "不用表情"}, Key: "k1", Created: testNow, Status: "pending"},
		{ID: "p_missing", Card: cards.AsOwnerCasual, Kind: "add", Rule: cards.Rule{Text: "句尾带哈"}, Key: "k2", Created: testNow, Status: "pending"},
	}}); err != nil {
		t.Fatal(err)
	}

	type result struct{ err error }
	resCh := make(chan result, 2)
	callAccept := func() {
		_, err := s.try(ToolProposals, struct {
			Action string   `json:"action"`
			IDs    []string `json:"ids"`
		}{Action: "accept", IDs: []string{"p_to", "p_missing"}})
		resCh <- result{err: err}
	}

	go callAccept()
	<-entered
	// Launch a second concurrent accept for the exact same proposal while the first is in style.propose.
	go callAccept()
	close(release)

	r1, r2 := <-resCh, <-resCh
	okCount, errCount := 0, 0
	for _, r := range []result{r1, r2} {
		if r.err == nil {
			okCount++
		} else {
			errCount++
		}
	}
	if okCount != 1 || errCount != 1 {
		t.Fatalf("concurrent duplicate accept: ok=%d err=%d (errs: %v, %v), want 1 ok and 1 error", okCount, errCount, r1.err, r2.err)
	}
	if len(w.proposed) != 1 {
		t.Fatalf("hub received %d proposals, want 1", len(w.proposed))
	}

	// p_missing had no draft and was not in edits, so it must remain pending (not accepted).
	all := loadProposals(s.pl.st)
	for _, pr := range all.Items {
		switch pr.ID {
		case "p_to":
			if pr.Status != "accepted" {
				t.Fatalf("p_to status = %q, want accepted", pr.Status)
			}
		case "p_missing":
			if pr.Status != "pending" {
				t.Fatalf("skipped proposal p_missing was marked %q, want pending", pr.Status)
			}
		}
	}
}

func TestPreviewRejectsOversizedRulesAndEscapesTagAttr(t *testing.T) {
	s := start(t, newWorld(t))
	_, err := s.try(ToolPreview, struct {
		Card  string `json:"card"`
		Rules string `json:"rules"`
	}{
		Card:  "to_owner",
		Rules: strings.Repeat("a", cards.MaxRulesRunes+1),
	})
	if err == nil || errCode(err) != "invalid_params" {
		t.Fatalf("oversized preview rules = %v, want invalid_params", err)
	}

	sys := previewSystem(state{lang: i18n.En}, tried{
		name:  "Bad\"\n<injected>Name\u202e",
		rules: "Keep short",
	}, true, "Persona")
	if strings.Contains(sys, `<tone-card name="Bad"`) || strings.Contains(sys, "<injected>") || strings.Contains(sys, "\u202e") {
		t.Fatalf("previewSystem did not sanitize tag attribute: %q", sys)
	}
}

func TestPageViewHoldsToCheckViewUnderExtremes(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	// Duplicate revisions in versions.json + empty draft name.
	if err := st.Save(store.Versions, []versionEntry{
		{Revision: 3, At: testNow, How: "save", Summary: "first"},
		{Revision: 3, At: testNow, How: "edit", Summary: "dup"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.Save(store.Card(cards.ToOwner), &cards.Draft{
		Key: cards.ToOwner, Name: "   ", Lang: "en", At: testNow,
	}); err != nil {
		t.Fatal(err)
	}

	// Build a set with 16 cards (48 components) + 280 bindings (> 300 total items) + whitespace-only rules.
	set := wire.StyleSet{Revision: 3, At: testNow}
	for i := 0; i < 16; i++ {
		rules := "- short"
		if i == 0 {
			rules = "   "
		}
		set.Cards = append(set.Cards, wire.StyleCard{
			ID: wire.StyleCardID(fmt.Sprintf("tc_%016x", i+1)), Version: 1,
			Name: fmt.Sprintf("Card %d", i), Rules: rules, Source: "hand_written",
			Examples: []wire.StyleExample{{Lang: "en", Text: "hi"}},
		})
	}
	for i := 0; i < 280; i++ {
		set.Bindings = append(set.Bindings, wire.StyleBinding{
			Conversation: wire.StyleConversation(fmt.Sprintf("lark:conv_%d", i)),
			Card:         set.Cards[0].ID,
		})
	}
	hub := stubCallerFunc(func(_ context.Context, method string, _, out any) error {
		if method == "style.current" {
			*out.(*wire.StyleSet) = set
			return nil
		}
		return fmt.Errorf("unexpected method %s", method)
	})
	s := state{
		ctx:     context.Background(),
		hub:     hub,
		st:      st,
		lang:    i18n.En,
		tz:      time.UTC,
		granted: map[string]bool{"style.read": true},
		styleOK: true,
	}
	v := pageView(context.Background(), s)
	if err := wire.CheckView(v); err != nil {
		t.Fatalf("pageView failed wire.CheckView under extremes: %v", err)
	}

	// Also verify uninitialized renderPage returns a valid wire.View.
	uninit := New(nil)
	uv, err := uninit.renderPage(context.Background(), &ext.UIRequest{})
	if err != nil {
		t.Fatalf("uninitialized renderPage error: %v", err)
	}
	if err := wire.CheckView(uv); err != nil {
		t.Fatalf("uninitialized renderPage failed wire.CheckView: %v", err)
	}
}

func TestHubPagersStopOnNonAdvancingOffsets(t *testing.T) {
	convCalls, msgCalls, kbCalls := 0, 0, 0
	hub := stubCallerFunc(func(_ context.Context, method string, params, out any) error {
		switch method {
		case "assistant.conversations":
			convCalls++
			stuck := 0
			*out.(*wire.AssistantConversationsResult) = wire.AssistantConversationsResult{
				Items:      []wire.AssistantConversation{{ID: "c1", Origin: "user"}},
				NextOffset: &stuck,
			}
			return nil
		case "assistant.messages":
			msgCalls++
			var next int
			if msgCalls == 1 {
				next = 5
			} else {
				// Backward next_seq must stop pagination.
				next = 3
			}
			*out.(*wire.AssistantMessagesResult) = wire.AssistantMessagesResult{
				Messages: []wire.AssistantMessage{{Seq: 1, At: testNow, Role: "user", Text: "hi"}},
				NextSeq:  &next,
			}
			return nil
		case "kb.list":
			kbCalls++
			stuck := 0
			*out.(*wire.KBListResult) = wire.KBListResult{
				Items:      []wire.KBEntry{{Kind: "people", ID: "p1", Name: "Alex"}},
				NextOffset: &stuck,
			}
			return nil
		default:
			return fmt.Errorf("unexpected method %s", method)
		}
	})
	convs, err := conversations(context.Background(), hub, testNow)
	if err != nil || len(convs) != 1 || convCalls != 1 {
		t.Fatalf("conversations = (%d items, %d calls, %v), want (1, 1, nil)", len(convs), convCalls, err)
	}
	msgs, err := messages(context.Background(), hub, "c1", testNow)
	if err != nil || msgCalls != 2 || len(msgs) != 2 {
		t.Fatalf("messages = (%d items, %d calls, %v), want (2, 2, nil)", len(msgs), msgCalls, err)
	}
	entries, err := kbList(context.Background(), hub, "people", time.Time{}, 100)
	if err != nil || kbCalls != 1 || len(entries) != 1 {
		t.Fatalf("kbList = (%d items, %d calls, %v), want (1, 1, nil)", len(entries), kbCalls, err)
	}
}

func TestFindProposalsPartialOutwardFailurePreservesToOwnerProgress(t *testing.T) {
	w := newWorld(t)
	s := start(t, w)
	if _, err := s.try(ToolScan, struct {
		Action string `json:"action"`
	}{Action: "start"}); err != nil {
		t.Fatalf("scan: %v", err)
	}
	if _, err := s.try(ToolSave, struct {
		Drafts []string `json:"drafts"`
		Reason string   `json:"reason"`
	}{Drafts: []string{"to_owner", "as_owner"}, Reason: "save"}); err != nil {
		t.Fatalf("save: %v", err)
	}
	w.allow(t, 0)
	if _, err := s.try(ToolGet, struct{}{}); err != nil {
		t.Fatalf("get: %v", err)
	}

	// Add new to_owner messages, but make the knowledge base fail during collectAsOwner.
	w.mu.Lock()
	for i, day := range []string{"2026-12-11", "2026-12-12"} {
		w.msgs["conv-main"] = append(w.msgs["conv-main"], wire.AssistantMessage{
			Seq: 920 + i, At: at(day, 9), Role: "user", Text: "以后别加表情",
		})
	}
	w.kbDown = true
	w.mu.Unlock()
	s.pl.now = func() time.Time { return testNow.AddDate(0, 0, 7) }

	st, err := s.pl.state()
	if err != nil {
		t.Fatal(err)
	}
	added, err := s.pl.findProposals(context.Background(), st)
	if err == nil {
		t.Fatal("expected error when knowledge base is unavailable")
	}
	if added != 1 {
		t.Fatalf("added = %d, want 1 persisted to_owner proposal", added)
	}
	all := loadProposals(s.pl.st)
	if len(all.Items) != 1 || all.Items[0].Rule.Text != "不用表情" {
		t.Fatalf("to_owner proposal was lost on outward failure: %+v", all.Items)
	}
	var evBefore toOwnerEvidence
	s.load(t, store.Evidence(cards.ToOwner), &evBefore)

	// Retry after KB recovers: assistant watermark was already saved, so evidence must not duplicate.
	w.mu.Lock()
	w.kbDown = false
	w.mu.Unlock()
	if _, err := s.pl.findProposals(context.Background(), st); err != nil {
		t.Fatalf("retry findProposals: %v", err)
	}
	var evAfter toOwnerEvidence
	s.load(t, store.Evidence(cards.ToOwner), &evAfter)
	if len(evAfter.Items) != len(evBefore.Items) {
		t.Fatalf("retry duplicated evidence items: before=%d after=%d", len(evBefore.Items), len(evAfter.Items))
	}
}

func TestWeeklyAndScanAreMutuallyExclusive(t *testing.T) {
	oldWait := scanWait
	scanWait = 20 * time.Millisecond
	t.Cleanup(func() { scanWait = oldWait })

	w := newWorld(t)
	w.gate = make(chan struct{})
	s := start(t, w)

	// Start a background scan and confirm weekly skips cleanly and refresh reports busy while it runs.
	if _, err := s.try(ToolScan, struct {
		Action string `json:"action"`
	}{Action: "start"}); err != nil {
		t.Fatalf("start scan: %v", err)
	}
	if _, err := s.try(ToolProposals, struct {
		Action string `json:"action"`
	}{Action: "refresh"}); err == nil || errCode(err) != "busy" {
		t.Fatalf("refresh during scan = %v, want busy", err)
	}
	var res wire.ScheduleRunResult
	if err := s.h.Call("schedule.run", wire.ScheduleRunParams{
		Contribution: WeeklyJob, Run: "r-overlap", Due: testNow, Attempt: 1, Language: "zh-Hans", TimeZone: "UTC",
	}, &res); err != nil {
		t.Fatalf("weekly during scan should skip cleanly, got %v", err)
	}

	close(w.gate)
	s.pl.mu.Lock()
	job := s.pl.job
	s.pl.mu.Unlock()
	<-job.done
}

func TestScanStatusAfterFailedPersistedScanOmitsNextStep(t *testing.T) {
	s := start(t, newWorld(t))
	if err := s.pl.st.Save(store.Card(cards.ToOwner), &cards.Draft{
		Key: cards.ToOwner, Name: "对我", Lang: "zh-Hans", At: testNow,
		Rules: []cards.Rule{{Text: "先说结论"}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.pl.st.Save(store.Scan, scanReport{
		Started: testNow,
		Phase:   "failed",
		Error:   "model_unavailable",
		Cards:   []string{cards.ToOwner},
	}); err != nil {
		t.Fatal(err)
	}
	out := s.call(t, ToolScan, struct {
		Action string `json:"action"`
	}{Action: "status"})
	if strings.Contains(out, "personacards_preview") || strings.Contains(out, "先说结论") {
		t.Fatalf("failed persisted scan should not render old drafts or next-step guidance:\n%s", out)
	}
}

// sinceAwareHub enforces Since on assistant.conversations, assistant.messages, and kb.list like a real host,
// and lets tests inject targeted failures into classify batches, group, or per-setting voice calls.
type sinceAwareHub struct {
	mu              sync.Mutex
	convs           []wire.AssistantConversation
	msgs            map[string][]wire.AssistantMessage
	chats           []wire.KBEntry
	days            map[string]map[string]wire.KBDayResult
	failClassifyAt  int
	failClassifyAll bool
	failGroup       bool
	failVoice       map[string]bool
	groupRule       string
	voiceRule       map[string]string
	classifyCalls   int
	convSinces      []time.Time
	kbChatSinces    []time.Time
	kbDayReads      map[string]int
	failKBDay       map[string]bool
	kbDayFails      int
	voiceFails      int
}

func newSinceAwareHub() *sinceAwareHub {
	return &sinceAwareHub{
		msgs:       map[string][]wire.AssistantMessage{},
		days:       map[string]map[string]wire.KBDayResult{},
		failVoice:  map[string]bool{},
		groupRule:  "Lead with the conclusion",
		voiceRule:  map[string]string{"familiar": "Use short casual replies", "formal": "Keep updates concise and direct"},
		kbDayReads: map[string]int{},
		failKBDay:  map[string]bool{},
	}
}

func (h *sinceAwareHub) addChatLines(chatID, day, prev string, count int, prefix string) {
	msgs := make([]wire.KBDayMessage, 0, count)
	for i := 0; i < count; i++ {
		msgs = append(msgs, wire.KBDayMessage{
			N:    i + 1,
			Text: fmt.Sprintf("10:%02d 我: %s update item number %d for today", i%60, prefix, i+1),
		})
	}
	if h.days[chatID] == nil {
		h.days[chatID] = map[string]wire.KBDayResult{}
	}
	h.days[chatID][day] = wire.KBDayResult{Day: day, Prev: prev, SentOrigin: "available", Messages: msgs}
}

func (h *sinceAwareHub) Call(_ context.Context, method string, params, out any) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	switch method {
	case "assistant.conversations":
		p := params.(wire.AssistantConversationsParams)
		since, _ := time.Parse(time.RFC3339, p.Since)
		h.convSinces = append(h.convSinces, since)
		var items []wire.AssistantConversation
		for _, c := range h.convs {
			if since.IsZero() || !c.Updated.Before(since) {
				items = append(items, c)
			}
		}
		*out.(*wire.AssistantConversationsResult) = wire.AssistantConversationsResult{Items: items, Total: len(items)}
		return nil
	case "assistant.messages":
		p := params.(wire.AssistantMessagesParams)
		since, _ := time.Parse(time.RFC3339, p.Since)
		var items []wire.AssistantMessage
		for _, m := range h.msgs[p.ID] {
			if since.IsZero() || !m.At.Before(since) {
				items = append(items, m)
			}
		}
		*out.(*wire.AssistantMessagesResult) = wire.AssistantMessagesResult{Messages: items}
		return nil
	case "assistant.memory":
		*out.(*wire.AssistantMemoryResult) = wire.AssistantMemoryResult{}
		return nil
	case "kb.owner":
		*out.(*wire.KBOwner) = wire.KBOwner{Name: "Alex Example"}
		return nil
	case "kb.list":
		p := params.(wire.KBListParams)
		if p.Kind != "chats" {
			*out.(*wire.KBListResult) = wire.KBListResult{}
			return nil
		}
		since, _ := time.Parse(time.RFC3339, p.Since)
		if p.Since != "" {
			h.kbChatSinces = append(h.kbChatSinces, since)
		}
		var items []wire.KBEntry
		for _, c := range h.chats {
			if since.IsZero() || !c.Updated.Before(since) {
				items = append(items, c)
			}
		}
		*out.(*wire.KBListResult) = wire.KBListResult{Items: items, Total: len(items)}
		return nil
	case "kb.day":
		p := params.(wire.KBDayParams)
		h.kbDayReads[p.ID]++
		if h.failKBDay[p.ID+"|"+p.Day] {
			h.kbDayFails++
			return &ext.Error{Code: "kb_unavailable", Message: "kb.day failed for " + p.ID + " " + p.Day}
		}
		if res, ok := h.days[p.ID][p.Day]; ok {
			*out.(*wire.KBDayResult) = res
			return nil
		}
		*out.(*wire.KBDayResult) = wire.KBDayResult{Day: p.Day, SentOrigin: "available"}
		return nil
	case "kb.get":
		*out.(*wire.KBGetResult) = wire.KBGetResult{}
		return nil
	case "style.resolve":
		p := params.(wire.StylePlace)
		setting := "formal"
		if p.Audience == "contact" && p.Signals != nil && p.Signals.Reach == "internal" {
			setting = "familiar"
		}
		*out.(*wire.StyleResolution) = wire.StyleResolution{Setting: wire.StyleSetting(setting)}
		return nil
	case "style.current":
		*out.(*wire.StyleSet) = wire.StyleSet{Revision: 1, At: testNow}
		return nil
	case "model.complete":
		p := params.(wire.ModelCompleteParams)
		switch p.Label {
		case "persona.classify":
			h.classifyCalls++
			if h.failClassifyAll || (h.failClassifyAt > 0 && h.classifyCalls == h.failClassifyAt) {
				return &ext.Error{Code: "model_unavailable", Message: "classify batch failed"}
			}
			var batch []classifyIn
			if err := json.Unmarshal([]byte(p.Messages[0].Content), &batch); err != nil {
				return err
			}
			type itemOut struct {
				ID          string `json:"id"`
				Label       string `json:"label"`
				Surface     string `json:"surface"`
				Language    string `json:"language"`
				Dimension   string `json:"dimension"`
				Generalizer bool   `json:"generalizer"`
				Emotional   bool   `json:"emotional"`
			}
			items := make([]itemOut, 0, len(batch))
			for _, b := range batch {
				items = append(items, itemOut{
					ID: b.ID, Label: "explicit_style", Surface: "any", Language: "en", Dimension: "length", Generalizer: true,
				})
			}
			raw, _ := json.Marshal(struct {
				Items []itemOut `json:"items"`
			}{Items: items})
			*out.(*wire.ModelCompleteResult) = wire.ModelCompleteResult{Text: string(raw), JSON: raw}
			return nil
		case "persona.group":
			if h.failGroup {
				return &ext.Error{Code: "model_unavailable", Message: "group failed"}
			}
			var in struct {
				Statements []groupIn `json:"statements"`
			}
			if err := json.Unmarshal([]byte(p.Messages[0].Content), &in); err != nil {
				return err
			}
			ev := make([]string, 0, len(in.Statements))
			for _, st := range in.Statements {
				ev = append(ev, st.ID)
			}
			type grp struct {
				Rule      string   `json:"rule"`
				Dimension string   `json:"dimension"`
				Surface   string   `json:"surface"`
				Language  string   `json:"language"`
				Evidence  []string `json:"evidence"`
				Opposes   []int    `json:"opposes"`
				Question  string   `json:"question"`
				Existing  int      `json:"existing"`
				Against   int      `json:"against"`
			}
			raw, _ := json.Marshal(struct {
				Groups   []grp           `json:"groups"`
				Examples []cards.Example `json:"examples"`
			}{
				Groups: []grp{{
					Rule: h.groupRule, Dimension: "length", Surface: "any", Language: "en",
					Evidence: ev, Existing: -1, Against: -1,
				}},
			})
			*out.(*wire.ModelCompleteResult) = wire.ModelCompleteResult{Text: string(raw), JSON: raw}
			return nil
		case "persona.voice":
			var in struct {
				Setting  string     `json:"setting"`
				Messages []sampleIn `json:"messages"`
			}
			if err := json.Unmarshal([]byte(p.Messages[0].Content), &in); err != nil {
				return err
			}
			if h.failVoice[in.Setting] {
				h.voiceFails++
				return &ext.Error{Code: "model_unavailable", Message: "voice failed for " + in.Setting}
			}
			var quotes []string
			if len(in.Messages) > 0 {
				quotes = append(quotes, in.Messages[0].Text)
			}
			if len(in.Messages) > 1 {
				quotes = append(quotes, in.Messages[len(in.Messages)-1].Text)
			}
			type trait struct {
				Rule     string   `json:"rule"`
				Language string   `json:"language"`
				Quotes   []string `json:"quotes"`
			}
			rule := h.voiceRule[in.Setting]
			if rule == "" {
				rule = "Keep tone steady"
			}
			raw, _ := json.Marshal(struct {
				Traits []trait `json:"traits"`
			}{
				Traits: []trait{{Rule: rule, Language: "en", Quotes: quotes}},
			})
			*out.(*wire.ModelCompleteResult) = wire.ModelCompleteResult{Text: string(raw), JSON: raw}
			return nil
		default:
			return fmt.Errorf("unexpected model label %s", p.Label)
		}
	default:
		return fmt.Errorf("unexpected method %s", method)
	}
}

func newTestPluginWithHub(t *testing.T, hub caller, nowFn func() time.Time) (*Plugin, state) {
	t.Helper()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	pl := New(nil)
	pl.now = nowFn
	readChats := true
	pl.mu.Lock()
	pl.ctx = context.Background()
	pl.hub = hub
	pl.st = st
	pl.lang = i18n.En
	pl.tz = time.UTC
	pl.cfg = Config{ReadChats: &readChats, InternalSources: []string{"lark"}, MaxChats: 20, MaxBatches: 10}
	pl.granted = map[string]bool{
		"models": true, "assistant.read": true, "kb.read": true, "sent.read": true, "style.read": true, "style.write": true,
	}
	pl.styleOK = true
	pl.mu.Unlock()
	s, err := pl.state()
	if err != nil {
		t.Fatal(err)
	}
	return pl, s
}

func TestMixedScanFailedSourceDoesNotPoisonWatermarksOrHideWeeklyHistory(t *testing.T) {
	t.Run("to_owner_classify_fail_outward_ok_weekly_recovers", func(t *testing.T) {
		hub := newSinceAwareHub()
		// 45 candidates across two days (> 1 batch of 40) so batch 2 can fail while outward cards succeed.
		hub.convs = []wire.AssistantConversation{{ID: "conv-main", Origin: "user", Updated: at("2026-12-02", 12)}}
		for i := 0; i < 45; i++ {
			day := "2026-12-01"
			if i >= 25 {
				day = "2026-12-02"
			}
			hub.msgs["conv-main"] = append(hub.msgs["conv-main"], wire.AssistantMessage{
				Seq: i + 1, At: at(day, 9).Add(time.Duration(i) * time.Minute), Role: "user",
				Text: fmt.Sprintf("always keep replies concise please %d", i),
			})
		}
		hub.chats = []wire.KBEntry{
			{Kind: "chats", ID: "chat-dm", Name: "Friend", Extra: "dm", Source: "lark", Updated: at("2026-12-02", 12)},
			{Kind: "chats", ID: "chat-group", Name: "Work", Extra: "group", Source: "lark", Updated: at("2026-12-02", 12)},
		}
		hub.addChatLines("chat-dm", "2026-12-02", "2026-12-01", 4, "casual day2")
		hub.addChatLines("chat-dm", "2026-12-01", "", 4, "casual day1")
		hub.addChatLines("chat-group", "2026-12-02", "2026-12-01", 4, "formal day2")
		hub.addChatLines("chat-group", "2026-12-01", "", 4, "formal day1")
		hub.failClassifyAt = 2

		curNow := at("2026-12-03", 12)
		pl, s := newTestPluginWithHub(t, hub, func() time.Time { return curNow })
		job := &scanJob{done: make(chan struct{})}
		if err := pl.runScan(context.Background(), s, job, 3, cards.Keys); err != nil {
			t.Fatalf("mixed scan should succeed via outward cards, got %v", err)
		}

		// Outward drafts and watermarks were saved, while failed to_owner left assistant watermarks and LastScan untouched.
		wm := loadWatermarks(s.st)
		if len(wm.Assistant) != 0 {
			t.Fatalf("failed scanToOwner leaked wm.Assistant = %+v, want empty", wm.Assistant)
		}
		if !wm.LastAssistantScan.IsZero() {
			t.Fatalf("failed scanToOwner advanced LastAssistantScan = %v, want zero", wm.LastAssistantScan)
		}
		if !wm.LastScan.IsZero() {
			t.Fatalf("partial mixed scan advanced shared LastScan = %v, want zero", wm.LastScan)
		}
		if !wm.LastChatsScan.Equal(curNow) || wm.Chats["chat-dm"] != "2026-12-02" || wm.Chats["chat-group"] != "2026-12-02" {
			t.Fatalf("outward watermarks not committed: %+v", wm)
		}
		if _, statErr := os.Stat(filepath.Join(s.st.Dir(), store.Evidence(cards.ToOwner))); !os.IsNotExist(statErr) {
			t.Fatalf("failed scanToOwner should not persist to_owner evidence: %v", statErr)
		}

		// One week later, the transient classify error clears: incremental findProposals must still read the
		// unprocessed pre-scan assistant history and produce a to_owner proposal without re-reading outward chats.
		hub.mu.Lock()
		hub.failClassifyAt = 0
		hub.convSinces = nil
		hub.kbDayReads = map[string]int{}
		hub.mu.Unlock()
		curNow = at("2026-12-10", 12)

		added, err := pl.findProposals(context.Background(), s)
		if err != nil {
			t.Fatalf("weekly findProposals: %v", err)
		}
		if added != 1 {
			t.Fatalf("weekly added = %d, want 1 proposal recovered from unprocessed assistant history", added)
		}
		if len(hub.convSinces) != 1 || !hub.convSinces[0].Before(at("2026-12-03", 12)) {
			t.Fatalf("assistant weekly since = %v, must precede failed scan time", hub.convSinces)
		}
		if hub.kbDayReads["chat-dm"] != 0 || hub.kbDayReads["chat-group"] != 0 {
			t.Fatalf("already-committed outward chats should not be re-read on weekly pass: %+v", hub.kbDayReads)
		}
		wmAfter := loadWatermarks(s.st)
		if wmAfter.Assistant["conv-main"].IsZero() {
			t.Fatal("expected assistant watermark to commit after weekly recovery succeeded")
		}
	})

	t.Run("to_owner_ok_outward_fail_weekly_recovers", func(t *testing.T) {
		hub := newSinceAwareHub()
		hub.convs = []wire.AssistantConversation{{ID: "conv-main", Origin: "user", Updated: at("2026-10-30", 10)}}
		hub.msgs["conv-main"] = []wire.AssistantMessage{
			{Seq: 1, At: at("2026-10-28", 10), Role: "user", Text: "always keep replies concise"},
			{Seq: 2, At: at("2026-10-30", 10), Role: "user", Text: "keep it concise please"},
		}
		hub.chats = []wire.KBEntry{
			{Kind: "chats", ID: "chat-dm", Name: "Friend", Extra: "dm", Source: "lark", Updated: at("2026-10-30", 12)},
			{Kind: "chats", ID: "chat-group", Name: "Work", Extra: "group", Source: "lark", Updated: at("2026-10-30", 12)},
		}
		hub.addChatLines("chat-dm", "2026-10-30", "2026-10-29", 4, "t0 fam2")
		hub.addChatLines("chat-dm", "2026-10-29", "", 4, "t0 fam1")
		hub.addChatLines("chat-group", "2026-10-30", "2026-10-29", 4, "t0 form2")
		hub.addChatLines("chat-group", "2026-10-29", "", 4, "t0 form1")

		// T0: initial full scan succeeds for all cards.
		t0 := at("2026-11-01", 12)
		curNow := t0
		pl, s := newTestPluginWithHub(t, hub, func() time.Time { return curNow })
		if err := pl.runScan(context.Background(), s, &scanJob{done: make(chan struct{})}, 3, cards.Keys); err != nil {
			t.Fatalf("T0 scan: %v", err)
		}

		// Add >30 new formal chat lines between T0 and T1, then fail all voice calls during T1 mixed scan.
		hub.chats[1].Updated = at("2026-11-25", 12)
		hub.addChatLines("chat-group", "2026-11-25", "2026-11-24", 22, "t1 form2")
		hub.addChatLines("chat-group", "2026-11-24", "2026-10-30", 22, "t1 form1")
		hub.failVoice["familiar"] = true
		hub.failVoice["formal"] = true

		t1 := at("2026-12-01", 12)
		curNow = t1
		if err := pl.runScan(context.Background(), s, &scanJob{done: make(chan struct{})}, 3, cards.Keys); err != nil {
			t.Fatalf("T1 mixed scan should succeed via to_owner: %v", err)
		}

		wm := loadWatermarks(s.st)
		if !wm.LastAssistantScan.Equal(t1) {
			t.Fatalf("LastAssistantScan = %v, want %v", wm.LastAssistantScan, t1)
		}
		if !wm.LastChatsScan.Equal(t0) {
			t.Fatalf("failed scanOutward must not advance LastChatsScan: got %v, want %v", wm.LastChatsScan, t0)
		}
		if wm.Chats["chat-group"] != "2026-10-30" {
			t.Fatalf("failed scanOutward leaked chat watermark = %q, want 2026-10-30", wm.Chats["chat-group"])
		}

		// T2: voice recovers; weekly pass must recover the T0..T1 formal chat lines and propose a new trait.
		hub.failVoice["familiar"] = false
		hub.failVoice["formal"] = false
		hub.voiceRule["formal"] = "Avoid filler words in status updates"
		curNow = at("2026-12-08", 12)
		added, err := pl.findProposals(context.Background(), s)
		if err != nil {
			t.Fatalf("T2 findProposals: %v", err)
		}
		if added != 1 {
			t.Fatalf("T2 added = %d, want 1 formal proposal recovered after failed outward scan", added)
		}
		if loadWatermarks(s.st).Chats["chat-group"] != "2026-11-25" {
			t.Fatalf("expected chat-group watermark to advance after weekly recovery, got %+v", loadWatermarks(s.st).Chats)
		}
	})

	t.Run("partial_outward_tier_fail_keeps_failed_tier_chats_uncommitted", func(t *testing.T) {
		hub := newSinceAwareHub()
		hub.chats = []wire.KBEntry{
			{Kind: "chats", ID: "chat-dm", Name: "Friend", Extra: "dm", Source: "lark", Updated: at("2026-10-30", 12)},
			{Kind: "chats", ID: "chat-group", Name: "Work", Extra: "group", Source: "lark", Updated: at("2026-10-30", 12)},
		}
		hub.addChatLines("chat-dm", "2026-10-30", "2026-10-29", 15, "t0 fam2")
		hub.addChatLines("chat-dm", "2026-10-29", "", 15, "t0 fam1")
		hub.addChatLines("chat-group", "2026-10-30", "2026-10-29", 15, "t0 form2")
		hub.addChatLines("chat-group", "2026-10-29", "", 15, "t0 form1")

		t0 := at("2026-11-01", 12)
		curNow := t0
		pl, s := newTestPluginWithHub(t, hub, func() time.Time { return curNow })
		if err := pl.runScan(context.Background(), s, &scanJob{done: make(chan struct{})}, 3, cards.Outward); err != nil {
			t.Fatalf("T0 outward scan: %v", err)
		}
		var holdT0 holdout
		if err := s.st.Load(store.Holdout, &holdT0); err != nil {
			t.Fatal(err)
		}
		formalHoldBefore := 0
		for _, hl := range holdT0.Lines {
			if hl.Setting == "formal" {
				formalHoldBefore++
			}
		}

		// T1: both chats gain new days; casual succeeds while formal fails in describeVoice.
		hub.chats[0].Updated = at("2026-11-25", 12)
		hub.chats[1].Updated = at("2026-11-25", 12)
		hub.addChatLines("chat-dm", "2026-11-25", "2026-11-24", 15, "t1 fam2")
		hub.addChatLines("chat-dm", "2026-11-24", "2026-10-30", 15, "t1 fam1")
		hub.addChatLines("chat-group", "2026-11-25", "2026-11-24", 22, "t1 form2")
		hub.addChatLines("chat-group", "2026-11-24", "2026-10-30", 22, "t1 form1")
		hub.failVoice["formal"] = true

		t1 := at("2026-12-01", 12)
		curNow = t1
		job := &scanJob{done: make(chan struct{})}
		if err := pl.runScan(context.Background(), s, job, 3, cards.Outward); err != nil {
			t.Fatalf("T1 partial outward scan should succeed for casual: %v", err)
		}
		if job.report.Error == "" {
			t.Fatal("expected job.report.Error to record the failed formal outward tier")
		}
		wm := loadWatermarks(s.st)
		if wm.Chats["chat-dm"] != "2026-11-25" {
			t.Fatalf("succeeded familiar chat watermark = %q, want 2026-11-25", wm.Chats["chat-dm"])
		}
		if wm.Chats["chat-group"] != "2026-10-30" {
			t.Fatalf("failed formal chat watermark leaked = %q, want 2026-10-30", wm.Chats["chat-group"])
		}
		if !wm.LastChatsScan.Equal(t0) {
			t.Fatalf("partial outward failure must not advance LastChatsScan: got %v, want %v", wm.LastChatsScan, t0)
		}
		var holdT1 holdout
		if err := s.st.Load(store.Holdout, &holdT1); err != nil {
			t.Fatal(err)
		}
		formalHoldAfter := 0
		for _, hl := range holdT1.Lines {
			if hl.Setting == "formal" {
				formalHoldAfter++
			}
		}
		if formalHoldAfter != formalHoldBefore {
			t.Fatalf("partial outward failure altered formal holdout lines: before=%d after=%d", formalHoldBefore, formalHoldAfter)
		}

		// T2: formal recovers; weekly pass must recover formal lines without re-reading casual chat.
		hub.failVoice["formal"] = false
		hub.voiceRule["formal"] = "State action owners clearly"
		hub.kbDayReads = map[string]int{}
		curNow = at("2026-12-08", 12)
		added, err := pl.findProposals(context.Background(), s)
		if err != nil {
			t.Fatalf("T2 findProposals: %v", err)
		}
		if added != 1 {
			t.Fatalf("T2 added = %d, want 1 formal proposal recovered", added)
		}
		if hub.kbDayReads["chat-dm"] != 0 {
			t.Fatalf("familiar chat already at 2026-11-25 should not be re-read: %d reads", hub.kbDayReads["chat-dm"])
		}
	})

	t.Run("legacy_watermarks_backfill_preserves_unscanned_source", func(t *testing.T) {
		hub := newSinceAwareHub()
		hub.chats = []wire.KBEntry{
			{Kind: "chats", ID: "chat-dm", Name: "Friend", Extra: "dm", Source: "lark", Updated: at("2026-11-20", 12)},
			{Kind: "chats", ID: "chat-group", Name: "Work", Extra: "group", Source: "lark", Updated: at("2026-11-20", 12)},
		}
		hub.addChatLines("chat-dm", "2026-11-20", "", 4, "fam")
		hub.addChatLines("chat-group", "2026-11-20", "", 4, "form")

		t0 := at("2026-11-01", 12)
		t1 := at("2026-12-01", 12)
		curNow := t1
		pl, s := newTestPluginWithHub(t, hub, func() time.Time { return curNow })
		// Pre-seed a legacy watermarks.json containing only shared LastScan (no per-source fields).
		if err := s.st.Save(store.Watermarks, watermarks{
			Assistant: map[string]time.Time{"conv-main": at("2026-10-30", 9)},
			Chats:     map[string]string{"chat-dm": "2026-10-30"},
			FirstScan: t0,
			LastScan:  t0,
		}); err != nil {
			t.Fatal(err)
		}
		if err := pl.runScan(context.Background(), s, &scanJob{done: make(chan struct{})}, 3, cards.Outward); err != nil {
			t.Fatalf("outward scan after legacy file: %v", err)
		}
		wm := loadWatermarks(s.st)
		if !wm.LastAssistantScan.Equal(t0) {
			t.Fatalf("legacy LastAssistantScan backfill = %v, want %v", wm.LastAssistantScan, t0)
		}
		if !wm.LastChatsScan.Equal(t1) {
			t.Fatalf("LastChatsScan = %v, want %v", wm.LastChatsScan, t1)
		}
		if got := wm.assistantSince(at("2026-12-08", 12)); !got.Equal(t0) {
			t.Fatalf("assistantSince = %v, want legacy %v", got, t0)
		}
		if got := wm.chatsSince(at("2026-12-08", 12)); !got.Equal(t1) {
			t.Fatalf("chatsSince = %v, want %v", got, t1)
		}
	})
}

func TestReadChatOwnerDaysCountsLastThirtyDaysFromNow(t *testing.T) {
	readDays := func(anchor string, days []string, now time.Time, tz *time.Location) (int, int) {
		t.Helper()
		m := map[string]wire.KBDayResult{}
		for i, d := range days {
			prev := ""
			if i+1 < len(days) {
				prev = days[i+1]
			}
			m[d] = wire.KBDayResult{Day: d, Prev: prev, SentOrigin: "available",
				Messages: []wire.KBDayMessage{{N: 1, Text: "10:00 我: 好的我看下哈"}}}
		}
		hub := stubCallerFunc(func(_ context.Context, method string, params, out any) error {
			if method != "kb.day" {
				return fmt.Errorf("unexpected method %s", method)
			}
			p := params.(wire.KBDayParams)
			*out.(*wire.KBDayResult) = m[p.Day]
			return nil
		})
		s := state{hub: hub, tz: tz, now: func() time.Time { return now }, styleOK: true, granted: map[string]bool{"style.read": true}}
		entry := wire.KBEntry{Kind: "chats", ID: "chat-1", Name: "Group", Extra: "group", Source: "lark", Updated: at(anchor, 12)}
		lines, _, ownerDays, _ := readChat(context.Background(), s, entry, "group", "2025-09-01", false, &scanReport{})
		return len(lines), ownerDays
	}

	// The chat was last active a month ago: only today-30 (Dec 1) is inside the hub's window.
	if lines, ownerDays := readDays("2026-12-01", []string{"2026-12-01", "2026-11-30", "2026-11-29"}, at("2026-12-31", 12), time.UTC); lines != 3 || ownerDays != 1 {
		t.Fatalf("stale chat: lines=%d ownerDays=%d, want 3 and 1", lines, ownerDays)
	}
	// The hub's window includes today-30 and drops anything older.
	if lines, ownerDays := readDays("2026-12-31", []string{"2026-12-31", "2026-12-02", "2026-12-01", "2026-11-30"}, at("2026-12-31", 12), time.UTC); lines != 4 || ownerDays != 3 {
		t.Fatalf("boundary chat: lines=%d ownerDays=%d, want 4 and 3", lines, ownerDays)
	}
	// AddDate runs in the owner's zone, not the host clock's zone across a DST change.
	ny, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatalf("load owner time zone: %v", err)
	}
	now := time.Date(2026, 4, 1, 4, 15, 0, 0, time.UTC) // Apr 1 00:15 EDT; today-30 is Mar 2 local
	if lines, ownerDays := readDays("2026-03-03", []string{"2026-03-03", "2026-03-02", "2026-03-01"}, now, ny); lines != 3 || ownerDays != 2 {
		t.Fatalf("DST boundary: lines=%d ownerDays=%d, want 3 and 2", lines, ownerDays)
	}
}

func TestReadChatOwnerDaysCapsAtThirtyDays(t *testing.T) {
	days := make([]string, 0, 31)
	m := map[string]wire.KBDayResult{}
	for d := 31; d >= 1; d-- {
		day := fmt.Sprintf("2026-12-%02d", d)
		days = append(days, day)
	}
	for i, d := range days {
		prev := ""
		if i+1 < len(days) {
			prev = days[i+1]
		}
		m[d] = wire.KBDayResult{Day: d, Prev: prev, SentOrigin: "available",
			Messages: []wire.KBDayMessage{{N: 1, Text: "10:00 我: 好的我看下哈"}}}
	}
	hub := stubCallerFunc(func(_ context.Context, method string, params, out any) error {
		if method != "kb.day" {
			return fmt.Errorf("unexpected method %s", method)
		}
		p := params.(wire.KBDayParams)
		*out.(*wire.KBDayResult) = m[p.Day]
		return nil
	})
	now := at("2026-12-31", 12)
	s := state{hub: hub, tz: time.UTC, now: func() time.Time { return now }, styleOK: true, granted: map[string]bool{"style.read": true}}
	entry := wire.KBEntry{Kind: "chats", ID: "chat-1", Name: "Group", Extra: "group", Source: "lark", Updated: at("2026-12-31", 12)}
	lines, _, ownerDays, _ := readChat(context.Background(), s, entry, "group", "2025-09-01", false, &scanReport{})
	if len(lines) != 31 || ownerDays != 30 {
		t.Fatalf("31-day chat: lines=%d ownerDays=%d, want 31 lines and ownerDays capped at 30", len(lines), ownerDays)
	}
}

func TestReadChatOwnerDaysIgnoresFutureBeyondTwoDays(t *testing.T) {
	days := []string{"2027-01-03", "2027-01-02", "2027-01-01", "2026-12-31"}
	m := map[string]wire.KBDayResult{}
	for i, d := range days {
		prev := ""
		if i+1 < len(days) {
			prev = days[i+1]
		}
		m[d] = wire.KBDayResult{Day: d, Prev: prev, SentOrigin: "available",
			Messages: []wire.KBDayMessage{{N: 1, Text: "10:00 我: 好的我看下哈"}}}
	}
	hub := stubCallerFunc(func(_ context.Context, method string, params, out any) error {
		if method != "kb.day" {
			return fmt.Errorf("unexpected method %s", method)
		}
		p := params.(wire.KBDayParams)
		*out.(*wire.KBDayResult) = m[p.Day]
		return nil
	})
	now := at("2026-12-31", 12)
	s := state{hub: hub, tz: time.UTC, now: func() time.Time { return now }, styleOK: true, granted: map[string]bool{"style.read": true}}
	entry := wire.KBEntry{Kind: "chats", ID: "chat-1", Name: "Group", Extra: "group", Source: "lark", Updated: at("2027-01-03", 12)}
	lines, _, ownerDays, _ := readChat(context.Background(), s, entry, "group", "2025-09-01", false, &scanReport{})
	if len(lines) != 4 || ownerDays != 3 {
		t.Fatalf("future-day chat: lines=%d ownerDays=%d, want 4 lines and ownerDays 3 (today+2 is the latest)", len(lines), ownerDays)
	}
}

func TestReadChatIncrementalOwnerDaysCoversLastThirtyDays(t *testing.T) {
	days := []string{"2026-12-05", "2026-12-04", "2026-12-03", "2026-12-02", "2026-12-01"}
	m := map[string]wire.KBDayResult{}
	for i, d := range days {
		prev := ""
		if i+1 < len(days) {
			prev = days[i+1]
		}
		m[d] = wire.KBDayResult{Day: d, Prev: prev, SentOrigin: "available",
			Messages: []wire.KBDayMessage{{N: 1, Text: "10:00 我: 好的我看下哈"}}}
	}
	hub := stubCallerFunc(func(_ context.Context, method string, params, out any) error {
		if method != "kb.day" {
			return fmt.Errorf("unexpected method %s", method)
		}
		p := params.(wire.KBDayParams)
		*out.(*wire.KBDayResult) = m[p.Day]
		return nil
	})
	now := at("2026-12-06", 12)
	s := state{hub: hub, tz: time.UTC, now: func() time.Time { return now }, styleOK: true, granted: map[string]bool{"style.read": true}}
	entry := wire.KBEntry{Kind: "chats", ID: "chat-1", Name: "Group", Extra: "group", Source: "lark", Updated: at("2026-12-05", 12)}
	rep := &scanReport{}
	lines, newest, ownerDays, _ := readChat(context.Background(), s, entry, "group", "2026-12-04", true, rep)
	if len(lines) != 1 || lines[0].Day != "2026-12-05" {
		t.Fatalf("incremental lines = %+v, want only the new day", lines)
	}
	if newest != "2026-12-05" {
		t.Fatalf("newest = %q, want the collected day 2026-12-05", newest)
	}
	if ownerDays != 5 {
		t.Fatalf("incremental ownerDays = %d, want 5 days in the last 30", ownerDays)
	}
	if rep.Counts["days_read"] != 1 || rep.Counts["owner_lines_read"] != 1 {
		t.Fatalf("count-only days changed scan report counts: %v", rep.Counts)
	}
}

func TestDraftToOwnerScoresInOwnerTimeZone(t *testing.T) {
	hub := stubCallerFunc(func(_ context.Context, method string, _ any, out any) error {
		if method != "model.complete" {
			return fmt.Errorf("unexpected method %s", method)
		}
		raw := `{"groups":[{"rule":"Keep replies short","dimension":"length","surface":"any","language":"en","evidence":["e0","e1"],"opposes":[],"question":"","existing":-1,"against":-1}],"examples":[]}`
		*out.(*wire.ModelCompleteResult) = wire.ModelCompleteResult{Text: raw, JSON: json.RawMessage(raw)}
		return nil
	})
	loc := time.FixedZone("UTC+8", 8*60*60)
	now := time.Date(2026, 12, 9, 16, 30, 0, 0, time.UTC) // Dec 10 00:30 in UTC+8
	s := state{hub: hub, lang: i18n.En, tz: loc, granted: map[string]bool{}}
	items := []weigh.Item{
		{ID: "m1", Date: "2026-12-08", Label: weigh.StyleCorrection, Text: "too long", Source: "persona_chat"},
		{ID: "m2", Date: "2026-12-09", Label: weigh.StyleCorrection, Text: "shorter", Source: "persona_chat"},
	}
	d, _, err := draftToOwner(context.Background(), s, clean.NewScrubber("en", nil, nil, nil), items, now)
	if err != nil {
		t.Fatalf("draftToOwner: %v", err)
	}
	if len(d.Rules) != 1 || d.Rules[0].Score != 3.95 {
		t.Fatalf("owner-zone score = %+v, want one rule scored 3.95", d.Rules)
	}
}

func TestFindProposalsScoresInOwnerTimeZone(t *testing.T) {
	hub := newSinceAwareHub()
	loc := time.FixedZone("UTC+8", 8*60*60)
	hub.convs = []wire.AssistantConversation{{ID: "conv-main", Origin: "user", Updated: time.Date(2026, 12, 9, 2, 0, 0, 0, time.UTC)}}
	hub.msgs["conv-main"] = []wire.AssistantMessage{
		{Seq: 1, At: time.Date(2026, 12, 8, 2, 0, 0, 0, time.UTC), Role: "user", Text: "always keep replies concise"},
		{Seq: 2, At: time.Date(2026, 12, 9, 2, 0, 0, 0, time.UTC), Role: "user", Text: "always keep replies concise"},
	}
	t0 := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	curNow := time.Date(2026, 12, 9, 16, 30, 0, 0, time.UTC) // Dec 10 00:30 in UTC+8
	pl, _ := newTestPluginWithHub(t, hub, func() time.Time { return curNow })
	pl.mu.Lock()
	pl.tz = loc
	pl.mu.Unlock()
	s, err := pl.state()
	if err != nil {
		t.Fatal(err)
	}
	if err := s.st.Save(store.Watermarks, watermarks{FirstScan: t0, LastAssistantScan: t0, LastChatsScan: t0, LastScan: t0}); err != nil {
		t.Fatal(err)
	}
	added, err := pl.findProposals(context.Background(), s)
	if err != nil {
		t.Fatalf("findProposals: %v", err)
	}
	all := loadProposals(s.st)
	if added != 1 || len(all.Items) != 1 {
		t.Fatalf("added=%d proposals=%+v, want one", added, all.Items)
	}
	if got := all.Items[0].Rule.Score; got < 5.925 || got > 5.935 {
		t.Fatalf("proposal score = %v, want 5.93 in the owner's calendar days", got)
	}
}

func TestGroupKeepsNewestStatementsWhenOverTheCap(t *testing.T) {
	var sent []groupIn
	hub := stubCallerFunc(func(_ context.Context, method string, params, out any) error {
		if method != "model.complete" {
			return fmt.Errorf("unexpected method %s", method)
		}
		p := params.(wire.ModelCompleteParams)
		var payload struct {
			Statements []groupIn `json:"statements"`
		}
		if err := json.Unmarshal([]byte(p.Messages[0].Content), &payload); err != nil {
			return err
		}
		sent = payload.Statements
		raw := `{"groups":[],"examples":[]}`
		*out.(*wire.ModelCompleteResult) = wire.ModelCompleteResult{Text: raw, JSON: json.RawMessage(raw)}
		return nil
	})
	base := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	items := make([]weigh.Item, 0, maxGroupItems+1)
	for i := 0; i <= maxGroupItems; i++ {
		items = append(items, weigh.Item{ID: fmt.Sprintf("m%d", i), Date: base.AddDate(0, 0, i).Format(time.DateOnly),
			Label: weigh.StyleCorrection, Text: fmt.Sprintf("statement %d", i), Source: "persona_chat"})
	}
	// Newest first, as the persisted evidence list is ordered.
	for i, j := 0, len(items)-1; i < j; i, j = i+1, j-1 {
		items[i], items[j] = items[j], items[i]
	}
	s := state{hub: hub, lang: i18n.En, tz: time.UTC}
	if _, _, _, err := group(context.Background(), s, clean.NewScrubber("en", nil, nil, nil), items, nil, ""); err != nil {
		t.Fatalf("group: %v", err)
	}
	if len(sent) != maxGroupItems {
		t.Fatalf("statements = %d, want %d", len(sent), maxGroupItems)
	}
	hasNewest, hasOldest := false, false
	for _, st := range sent {
		if st.Said == fmt.Sprintf("statement %d", maxGroupItems) {
			hasNewest = true
		}
		if st.Said == "statement 0" {
			hasOldest = true
		}
	}
	if !hasNewest || hasOldest {
		t.Fatalf("newest kept=%v oldest kept=%v; want newest kept and oldest dropped", hasNewest, hasOldest)
	}
}

func TestWeeklyKeepsChatWatermarkBelowMinNewLines(t *testing.T) {
	hub := newSinceAwareHub()
	hub.chats = []wire.KBEntry{
		{Kind: "chats", ID: "chat-group", Name: "Work", Extra: "group", Source: "lark", Updated: at("2026-11-25", 12)},
		{Kind: "chats", ID: "chat-silent", Name: "Quiet", Extra: "group", Source: "lark", Updated: at("2026-11-25", 12)},
	}
	hub.addChatLines("chat-group", "2026-11-25", "", minNewLines-20, "formal day1")
	hub.days["chat-silent"] = map[string]wire.KBDayResult{"2026-11-25": {
		Day: "2026-11-25", Prev: "", SentOrigin: "available",
		Messages: []wire.KBDayMessage{{N: 1, Text: "10:00 Riley Sample: hello there"}},
	}}
	t0 := at("2026-11-02", 12)
	curNow := at("2026-12-01", 12)
	pl, s := newTestPluginWithHub(t, hub, func() time.Time { return curNow })
	for _, key := range cards.Outward {
		d := &cards.Draft{Key: key, Name: cards.NameOf(key, i18n.En), Lang: "en", Source: "from_history",
			DefaultUse: cards.DefaultUseOf(key), Baseline: true, At: t0}
		if err := s.st.Save(store.Card(key), d); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.st.Save(store.Watermarks, watermarks{Chats: map[string]string{"chat-group": "2026-11-01", "chat-silent": "2026-11-01"}, FirstScan: t0, LastChatsScan: t0}); err != nil {
		t.Fatal(err)
	}
	if _, err := pl.findProposals(context.Background(), s); err != nil {
		t.Fatalf("findProposals: %v", err)
	}
	if hub.kbDayReads["chat-group"] == 0 {
		t.Fatal("weekly pass did not read the chat day at all")
	}
	wm := loadWatermarks(s.st)
	if got := wm.Chats["chat-group"]; got != "2026-11-01" {
		t.Fatalf("below-threshold weekly pass advanced chat watermark to %q, losing %d lines", got, minNewLines-20)
	}
	if got := wm.Chats["chat-silent"]; got != "2026-11-25" {
		t.Fatalf("silent chat watermark = %q, want 2026-11-25 so it is not re-read weekly", got)
	}
}

func TestWeeklyIncompleteSilentChatDoesNotAdvanceWatermark(t *testing.T) {
	hub := newSinceAwareHub()
	hub.chats = []wire.KBEntry{{Kind: "chats", ID: "chat-silent", Name: "Quiet", Extra: "group", Source: "lark", Updated: at("2026-11-25", 12)}}
	hub.days["chat-silent"] = map[string]wire.KBDayResult{
		"2026-11-25": {Day: "2026-11-25", Prev: "2026-11-24", SentOrigin: "available",
			Messages: []wire.KBDayMessage{{N: 1, Text: "10:00 Riley Sample: hello there"}}},
		"2026-11-24": {Day: "2026-11-24", Prev: "", SentOrigin: "available",
			Messages: []wire.KBDayMessage{{N: 1, Text: "10:00 Riley Sample: older unread message"}}},
	}
	hub.failKBDay["chat-silent|2026-11-24"] = true
	t0 := at("2026-11-02", 12)
	curNow := at("2026-12-01", 12)
	pl, s := newTestPluginWithHub(t, hub, func() time.Time { return curNow })
	for _, key := range cards.Outward {
		d := &cards.Draft{Key: key, Name: cards.NameOf(key, i18n.En), Lang: "en", Source: "from_history",
			DefaultUse: cards.DefaultUseOf(key), Baseline: true, At: t0}
		if err := s.st.Save(store.Card(key), d); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.st.Save(store.Watermarks, watermarks{Chats: map[string]string{"chat-silent": "2026-11-01"}, FirstScan: t0, LastChatsScan: t0}); err != nil {
		t.Fatal(err)
	}
	if _, err := pl.findProposals(context.Background(), s); err != nil {
		t.Fatalf("findProposals: %v", err)
	}
	if hub.kbDayFails == 0 {
		t.Fatal("test did not hit the injected kb.day failure")
	}
	if got := loadWatermarks(s.st).Chats["chat-silent"]; got != "2026-11-01" {
		t.Fatalf("incomplete silent chat watermark = %q, want 2026-11-01 (failed day 2026-11-24 must stay unprocessed)", got)
	}
}

func TestScanIncompleteSilentChatDoesNotAdvanceWatermark(t *testing.T) {
	hub := newSinceAwareHub()
	hub.chats = []wire.KBEntry{{Kind: "chats", ID: "chat-silent", Name: "Quiet", Extra: "group", Source: "lark", Updated: at("2026-11-25", 12)}}
	hub.days["chat-silent"] = map[string]wire.KBDayResult{
		"2026-11-25": {Day: "2026-11-25", Prev: "2026-11-24", SentOrigin: "available",
			Messages: []wire.KBDayMessage{{N: 1, Text: "10:00 Riley Sample: hello there"}}},
		"2026-11-24": {Day: "2026-11-24", Prev: "", SentOrigin: "available",
			Messages: []wire.KBDayMessage{{N: 1, Text: "10:00 Riley Sample: older unread message"}}},
	}
	hub.failKBDay["chat-silent|2026-11-24"] = true
	t0 := at("2026-11-02", 12)
	curNow := at("2026-12-01", 12)
	pl, s := newTestPluginWithHub(t, hub, func() time.Time { return curNow })
	if err := s.st.Save(store.Watermarks, watermarks{Chats: map[string]string{"chat-silent": "2026-11-01"}, FirstScan: t0}); err != nil {
		t.Fatal(err)
	}
	if err := pl.runScan(context.Background(), s, &scanJob{done: make(chan struct{})}, 3, cards.Keys); err != nil {
		t.Fatalf("runScan: %v", err)
	}
	if hub.kbDayFails == 0 {
		t.Fatal("test did not hit the injected kb.day failure")
	}
	if got := loadWatermarks(s.st).Chats["chat-silent"]; got != "2026-11-01" {
		t.Fatalf("incomplete full-scan silent chat watermark = %q, want 2026-11-01", got)
	}
}

func TestWeeklyCommitsOnlyProcessedSettings(t *testing.T) {
	hub := newSinceAwareHub()
	hub.chats = []wire.KBEntry{
		{Kind: "chats", ID: "chat-casual", Name: "Friend", Extra: "dm", Source: "lark", Updated: at("2026-11-25", 12)},
		{Kind: "chats", ID: "chat-formal", Name: "Work", Extra: "group", Source: "lark", Updated: at("2026-11-25", 12)},
	}
	hub.addChatLines("chat-casual", "2026-11-25", "", minNewLines-20, "casual day1")
	hub.addChatLines("chat-formal", "2026-11-25", "", minNewLines, "formal day1")
	t0 := at("2026-11-02", 12)
	curNow := at("2026-12-01", 12)
	pl, s := newTestPluginWithHub(t, hub, func() time.Time { return curNow })
	for _, key := range cards.Outward {
		d := &cards.Draft{Key: key, Name: cards.NameOf(key, i18n.En), Lang: "en", Source: "from_history",
			DefaultUse: cards.DefaultUseOf(key), Baseline: true, At: t0}
		if err := s.st.Save(store.Card(key), d); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.st.Save(store.Watermarks, watermarks{Chats: map[string]string{"chat-casual": "2026-11-01", "chat-formal": "2026-11-01"}, FirstScan: t0, LastChatsScan: t0}); err != nil {
		t.Fatal(err)
	}
	if _, err := pl.findProposals(context.Background(), s); err != nil {
		t.Fatalf("findProposals: %v", err)
	}
	wm := loadWatermarks(s.st)
	if got := wm.Chats["chat-formal"]; got != "2026-11-25" {
		t.Fatalf("processed formal chat watermark = %q, want 2026-11-25", got)
	}
	if got := wm.Chats["chat-casual"]; got != "2026-11-01" {
		t.Fatalf("below-threshold casual chat watermark = %q, want 2026-11-01", got)
	}
}
