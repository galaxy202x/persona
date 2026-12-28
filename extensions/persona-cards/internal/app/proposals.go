package app

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/persona-cards/internal/cards"
	"github.com/nwverse/persona-extensions/extensions/persona-cards/internal/clean"
	"github.com/nwverse/persona-extensions/extensions/persona-cards/internal/i18n"
	"github.com/nwverse/persona-extensions/extensions/persona-cards/internal/store"
	"github.com/nwverse/persona-extensions/extensions/persona-cards/internal/weigh"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// minNewLines is how many new lines "my voice" needs before the weekly pass asks the model about them.
const minNewLines = 30

// weekly is the schedule job: read what is new since the watermarks and turn it into proposals. It never changes a
// card: proposals wait for the owner in personacards_proposals and on the page.
func (p *Plugin) weekly(ctx context.Context, _ *ext.Hub, params wire.ScheduleRunParams) (wire.ScheduleRunResult, error) {
	s, err := p.state()
	if err != nil {
		return wire.ScheduleRunResult{}, err
	}
	p.mu.Lock()
	if jobRunning(p.job) || jobRunning(p.refresh) {
		p.mu.Unlock()
		p.logf("weekly: skipped while another scan or refresh is running")
		return wire.ScheduleRunResult{}, nil
	}
	job := &scanJob{done: make(chan struct{})}
	p.refresh = job
	p.mu.Unlock()
	defer close(job.done)
	n, err := p.findProposals(ctx, s)
	job.mu.Lock()
	job.added = n
	job.err = err
	job.mu.Unlock()
	if err != nil {
		p.logf("weekly: %v", err)
		return wire.ScheduleRunResult{}, err
	}
	p.logf("weekly: %d new proposals", n)
	return wire.ScheduleRunResult{}, nil
}

// baseline says whether the owner ever started: a scan ran or a draft exists. Without one the weekly pass reads
// nothing (installing the extension changes nothing for someone who never uses it).
func baseline(st *store.Store) bool {
	if loadWatermarks(st).FirstScan.IsZero() {
		for _, k := range cards.Keys {
			if d, _ := loadDraft(st, k); d != nil {
				return true
			}
		}
		return false
	}
	return true
}

// currentRules are the lines of a card as it stands: the saved card's rules when it was saved, else the draft's,
// along with the saved hub card id when one exists.
func currentRules(ctx context.Context, s state, key string) ([]string, *cards.Draft, string) {
	d, _ := loadDraft(s.st, key)
	text, sid := "", ""
	if d != nil {
		text = d.Text()
		if s.styleOK && s.granted["style.read"] {
			if set, err := styleCurrent(ctx, s.hub, 0); err == nil {
				if id := savedID(set, d); id != "" {
					sid = id
					for _, c := range set.Cards {
						if string(c.ID) == id {
							text = c.Rules
						}
					}
				}
			}
		}
	}
	var out []string
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "- "))
		if line != "" {
			out = append(out, line)
		}
	}
	return out, d, sid
}

// findProposals is one incremental pass over new history (at most a third of the first scan's batches).
// Proposals and watermarks are merged atomically into the latest on-disk state after each completed source so
// concurrent decline/accept/applied transitions are never clobbered and partial failures never duplicate evidence.
func (p *Plugin) findProposals(ctx context.Context, s state) (int, error) {
	if !baseline(s.st) || !s.granted["models"] {
		return 0, nil
	}
	now := p.now()
	wm := loadWatermarks(s.st)
	rep := &scanReport{}
	scrub := scrubberFor(ctx, s)
	added := 0
	if s.granted["assistant.read"] {
		assistantSince := wm.assistantSince(now)
		assistantWM := watermarks{Assistant: make(map[string]time.Time, len(wm.Assistant))}
		for id, at := range wm.Assistant {
			assistantWM.Assistant[id] = at
		}
		msgs, err := collectToOwner(ctx, s, assistantSince, &assistantWM, true, rep)
		if err != nil {
			return 0, err
		}
		budget := max(1, s.cfg.MaxBatches/3)
		items, _, err := classify(ctx, s, scrub, msgs, budget, rep)
		if err != nil {
			return 0, err
		}
		var ev toOwnerEvidence
		_ = s.st.Load(store.Evidence(cards.ToOwner), &ev)
		for i := range items {
			items[i].New = true
		}
		var old []weigh.Item
		for _, it := range ev.Items {
			it.New = false
			if t, err := time.Parse(time.DateOnly, it.Date); err == nil && now.Sub(t) < 180*24*time.Hour {
				old = append(old, it)
			}
		}
		var incoming []proposal
		if hasStyle(items) {
			existing, _, _ := currentRules(ctx, s, cards.ToOwner)
			groups, _, _, err := group(ctx, s, scrub, append(old, items...), existing, "")
			if err != nil {
				return 0, err
			}
			out := weigh.Decide(groups, weigh.DefaultPolicy(now.In(s.tz)))
			for _, r := range out.Rules {
				if !hasNew(r.Items) {
					continue
				}
				pr := proposal{Card: cards.ToOwner, Kind: "add", Rule: ruleOf(r), Created: now, Status: "pending", LongTerm: newLongTerm(r.Items)}
				switch {
				case r.Existing >= 0:
					continue // the card already says it
				case r.Against >= 0 && r.Against < len(existing):
					pr.Kind, pr.Replaces = "change", existing[r.Against]
				}
				incoming = append(incoming, pr)
			}
		}
		ev.Items = trimItems(append(items, old...))
		if err := s.st.Save(store.Evidence(cards.ToOwner), ev); err != nil {
			return added, err
		}
		n, err := p.mergeProposals(s.st, incoming, now)
		added += n
		if err != nil {
			return added, err
		}
		if err := p.mergeWatermarks(s.st, func(cur *watermarks) {
			for id, at := range assistantWM.Assistant {
				if at.After(cur.Assistant[id]) {
					cur.Assistant[id] = at
				}
			}
		}); err != nil {
			return added, err
		}
	}
	draftedSettings := make(map[string]bool, len(cards.Outward))
	for _, key := range cards.Outward {
		if d, _ := loadDraft(s.st, key); d != nil {
			draftedSettings[cards.TierOf(key)] = true
		}
	}
	if len(draftedSettings) > 0 && s.cfg.readChats() && s.granted["kb.read"] && s.granted["sent.read"] {
		chatSince := wm.chatsSince(now)
		chatWM := watermarks{Chats: make(map[string]string, len(wm.Chats))}
		for id, day := range wm.Chats {
			chatWM.Chats[id] = day
		}
		lines, err := collectAsOwner(ctx, s, chatSince, &chatWM, true, rep)
		if err != nil {
			return added, err
		}
		bySetting, _ := sampleLines(scrub, lines)
		var incoming []proposal
		type outwardEv struct {
			key string
			ev  asOwnerEvidence
		}
		var evUpdates []outwardEv
		processedSettings := make(map[string]bool, len(cards.Outward))
		for _, key := range cards.Outward {
			tier := cards.TierOf(key)
			if !draftedSettings[tier] {
				continue // this setting's card was never drafted
			}
			sample := bySetting[tier]
			if len(sample) < minNewLines {
				continue // leave this setting's chats uncommitted so the lines accumulate for the next pass
			}
			existing, d, _ := currentRules(ctx, s, key)
			if d == nil {
				continue // this setting's card was never drafted
			}
			out, _, err := describeVoice(ctx, s, scrub, tier, stratified(sample), profilesOf(sample), existing)
			if err != nil {
				return added, err
			}
			processedSettings[tier] = true
			rules, _ := verifyTraits(scrub, out, sample, tier)
			for _, r := range rules {
				if r.Days < 2 || saysAlready(existing, r.Text) {
					continue // a new trait needs quotes from two different days
				}
				incoming = append(incoming, proposal{Card: key, Kind: "add", Rule: r, Created: now, Status: "pending"})
			}
			var ev asOwnerEvidence
			_ = s.st.Load(store.Evidence(key), &ev)
			ev.Lines = append(sample, ev.Lines...)
			if len(ev.Lines) > maxSampleLines {
				ev.Lines = ev.Lines[:maxSampleLines]
			}
			ev.Profiles = profilesOf(ev.Lines)
			evUpdates = append(evUpdates, outwardEv{key: key, ev: ev})
		}
		for _, u := range evUpdates {
			if err := s.st.Save(store.Evidence(u.key), u.ev); err != nil {
				return added, err
			}
		}
		n, err := p.mergeProposals(s.st, incoming, now)
		added += n
		if err != nil {
			return added, err
		}
		committedChats := chatsForSettings(lines, chatWM.Chats, processedSettings)
		withLines := make(map[string]bool, len(lines))
		for _, l := range lines {
			withLines[l.Chat] = true
		}
		for id, day := range chatWM.Chats {
			// A chat with no owner lines has nothing to propose: advance it so silent chats are not re-read weekly.
			if !withLines[id] && day > committedChats[id] {
				committedChats[id] = day
			}
		}
		if err := p.mergeWatermarks(s.st, func(cur *watermarks) {
			for id, day := range committedChats {
				if day > cur.Chats[id] {
					cur.Chats[id] = day
				}
			}
		}); err != nil {
			return added, err
		}
	}
	if err := p.mergeWatermarks(s.st, func(cur *watermarks) {
		if now.After(cur.LastWeekly) {
			cur.LastWeekly = now
		}
	}); err != nil {
		return added, err
	}
	return added, nil
}

// mergeProposals appends incoming proposals into the latest proposals.json under propMu without clobbering
// concurrent user decisions (decline/accept/applied).
func (p *Plugin) mergeProposals(st *store.Store, incoming []proposal, now time.Time) (int, error) {
	if len(incoming) == 0 {
		return 0, nil
	}
	p.propMu.Lock()
	defer p.propMu.Unlock()
	all := loadProposals(st)
	added := 0
	for _, pr := range incoming {
		if addProposal(&all, pr, now) {
			added++
		}
	}
	if added == 0 {
		return 0, nil
	}
	return added, st.Save(store.Proposals, all)
}

func hasStyle(items []weigh.Item) bool {
	return slices.ContainsFunc(items, func(it weigh.Item) bool { return it.Label != weigh.None && it.Label != weigh.ContentComplaint })
}

func hasNew(items []weigh.Item) bool {
	return slices.ContainsFunc(items, func(it weigh.Item) bool { return it.New })
}

func newLongTerm(items []weigh.Item) bool {
	return slices.ContainsFunc(items, func(it weigh.Item) bool { return it.New && it.LongTerm() })
}

// saysAlready says whether an existing rule line already contains the rule's text.
func saysAlready(existing []string, rule string) bool {
	n := clean.Normalize(rule)
	return slices.ContainsFunc(existing, func(e string) bool { return strings.Contains(clean.Normalize(e), n) })
}

// proposalKey identifies a proposal across weeks: the card and the rule's normalized text and scope.
func proposalKey(pr proposal) string {
	return pr.Card + "|" + ruleID(pr.Rule.Text, pr.Rule.Surface, pr.Rule.Language, pr.Rule.Setting)
}

// addProposal adds pr unless the same rule is already pending or accepted, or was declined in the last 30 days
// (a new explicit long-term instruction brings it back).
func addProposal(all *proposals, pr proposal, now time.Time) bool {
	pr.Key = proposalKey(pr)
	for _, old := range all.Items {
		if old.Key != pr.Key {
			continue
		}
		switch old.Status {
		case "pending", "accepted":
			return false
		case "declined":
			if now.Sub(old.Decided) < declineQuiet && !pr.LongTerm {
				return false
			}
		}
	}
	pr.ID = "p" + shortHash(pr.Key + now.Format(time.RFC3339Nano))[:8]
	for seq := 1; slices.ContainsFunc(all.Items, func(x proposal) bool { return x.ID == pr.ID }); seq++ {
		pr.ID = "p" + shortHash(fmt.Sprintf("%s|%s|%d", pr.Key, now.Format(time.RFC3339Nano), seq))[:8]
	}
	all.Items = append(all.Items, pr)
	if len(all.Items) > 200 {
		all.Items = all.Items[len(all.Items)-200:]
	}
	return true
}

func pendingProposals(all proposals) []proposal {
	var out []proposal
	for _, pr := range all.Items {
		if pr.Status == "pending" {
			out = append(out, pr)
		}
	}
	return out
}

// reopenProposals puts the proposals of a save the owner did not allow back to pending.
func (p *Plugin) reopenProposals(st *store.Store, ids []string) {
	if len(ids) == 0 {
		return
	}
	p.propMu.Lock()
	defer p.propMu.Unlock()
	all := loadProposals(st)
	changed := false
	for i := range all.Items {
		if slices.Contains(ids, all.Items[i].ID) && all.Items[i].Status == "accepted" {
			all.Items[i].Status, all.Items[i].ApprovalID = "pending", ""
			changed = true
		}
	}
	if changed {
		_ = st.Save(store.Proposals, all)
	}
}

type proposalsArgs struct {
	Action string   `json:"action"`
	IDs    []string `json:"ids"`
	Scope  string   `json:"scope"`
}

// toolProposals is personacards_proposals.
func (p *Plugin) toolProposals(ctx context.Context, s state, raw json.RawMessage, _ string) (string, error) {
	var a proposalsArgs
	if err := decodeArgs(raw, &a); err != nil {
		return "", err
	}
	p.refreshPending(ctx, s)
	switch strings.TrimSpace(a.Action) {
	case "", "list":
		return listProposals(s), nil
	case "refresh":
		n, err := p.refreshNow(ctx, s)
		if err != nil {
			return "", err
		}
		return s.t("proposals_refreshed", i18n.Args{"n": fmt.Sprint(n)}) + "\n\n" + listProposals(s), nil
	case "decline":
		return declineProposals(p, s, a.IDs)
	case "accept":
		return p.acceptProposals(ctx, s, a.IDs, a.Scope)
	}
	return "", coded("invalid_params", "action is list, accept, decline or refresh")
}

// refreshNow runs the weekly pass now, bounded by the tool call: a long pass keeps running and its proposals
// appear in the next list.
func (p *Plugin) refreshNow(ctx context.Context, s state) (int, error) {
	p.mu.Lock()
	if jobRunning(p.refresh) {
		p.mu.Unlock()
		return 0, coded("busy", s.t("refresh_running"))
	}
	if jobRunning(p.job) {
		rep, _, _ := p.job.snapshot()
		p.mu.Unlock()
		return 0, coded("busy", s.t("scan_running", i18n.Args{"phase": word(s.lang, "phase_", rep.Phase)}))
	}
	job := &scanJob{done: make(chan struct{})}
	p.refresh = job
	p.mu.Unlock()
	go func() {
		defer close(job.done)
		n, err := p.findProposals(s.ctx, s)
		job.mu.Lock()
		job.added = n
		job.err = err
		job.mu.Unlock()
	}()
	timer := time.NewTimer(scanWait)
	defer timer.Stop()
	select {
	case <-job.done:
		job.mu.Lock()
		n, err := job.added, job.err
		job.mu.Unlock()
		return n, err
	case <-timer.C:
		return 0, nil
	case <-ctx.Done():
		return 0, ctx.Err()
	}
}

func listProposals(s state) string {
	pending := pendingProposals(loadProposals(s.st))
	if len(pending) == 0 {
		return s.t("proposals_none")
	}
	var b strings.Builder
	b.WriteString(s.t("proposals_head", i18n.Args{"n": fmt.Sprint(len(pending))}) + "\n")
	for _, pr := range pending {
		name := cards.NameOf(pr.Card, s.lang)
		line := s.t("proposal_add", i18n.Args{"card": name, "rule": cards.Line(pr.Rule, s.lang)})
		if pr.Kind == "change" {
			line = s.t("proposal_change", i18n.Args{"card": name, "rule": cards.Line(pr.Rule, s.lang), "old": pr.Replaces})
		}
		b.WriteString("- [" + pr.ID + "] " + line + "\n")
		for _, q := range pr.Rule.Quotes {
			b.WriteString("  " + quoteLine(s.lang, q) + "\n")
		}
	}
	b.WriteString("\n" + s.t("proposals_next"))
	return b.String()
}

func declineProposals(p *Plugin, s state, ids []string) (string, error) {
	if len(ids) == 0 {
		return "", coded("invalid_params", "ids are required")
	}
	p.pendingMu.Lock()
	defer p.pendingMu.Unlock()
	p.propMu.Lock()
	defer p.propMu.Unlock()
	all := loadProposals(s.st)
	n := 0
	for i := range all.Items {
		if slices.Contains(ids, all.Items[i].ID) && all.Items[i].Status == "pending" {
			all.Items[i].Status, all.Items[i].Decided = "declined", p.now()
			n++
		}
	}
	if err := s.st.Save(store.Proposals, all); err != nil {
		return "", err
	}
	return s.t("proposals_declined", i18n.Args{"n": fmt.Sprint(n)}), nil
}

// acceptProposals writes the accepted rules into each card's text (a new line, or the line it replaces) and asks the
// owner to allow the new versions with one style.propose. Holding pendingMu across picking, style.propose and marking
// proposals accepted prevents duplicate confirmation cards and races with refreshPending reopening declined saves.
func (p *Plugin) acceptProposals(ctx context.Context, s state, ids []string, scope string) (string, error) {
	if len(ids) == 0 {
		return "", coded("invalid_params", "ids are required")
	}
	if !s.styleOK || !s.granted["style.read"] || !s.granted["style.write"] {
		return "", coded("unsupported", s.t("no_style"))
	}
	p.pendingMu.Lock()
	defer p.pendingMu.Unlock()
	callCtx, cancel := context.WithTimeout(ctx, saveTimeout)
	defer cancel()
	p.refreshPendingLocked(callCtx, s)
	if n := len(waiting(loadPending(s.st))); n >= maxWaiting {
		return "", coded("tone_busy", s.t("save_busy"))
	}
	p.propMu.Lock()
	all := loadProposals(s.st)
	p.propMu.Unlock()
	var picked []proposal
	for _, pr := range all.Items {
		if slices.Contains(ids, pr.ID) && pr.Status == "pending" {
			picked = append(picked, pr)
		}
	}
	if len(picked) == 0 {
		return "", coded("not_found", s.t("proposals_unknown"))
	}
	scope = cards.VisibleLine(scope)
	var edits []cardEdit
	var summary []string
	var acceptedIDs []string
	acceptedRules := map[string]string{}
	for _, key := range cards.Keys {
		lines, d, sid := currentRules(callCtx, s, key)
		if d == nil {
			continue
		}
		touched := false
		for _, pr := range picked {
			if pr.Card != key {
				continue
			}
			line := cards.Line(pr.Rule, s.lang)
			if scope != "" {
				line += s.t("scope_only", i18n.Args{"scope": scope})
			}
			lines = placeRule(s.lang, lines, line, pr.Replaces)
			summary = append(summary, clean.Clip(pr.Rule.Text, 60))
			acceptedIDs = append(acceptedIDs, pr.ID)
			touched = true
		}
		if !touched {
			continue
		}
		text := "- " + strings.Join(lines, "\n- ")
		if cards.IsOutward(key) {
			title := cards.BaselineTitle(key, s.lang)
			text = strings.ReplaceAll(text, "- "+title, title)
		}
		if len([]rune(text)) > cards.MaxRulesRunes {
			return "", coded("too_long", s.t("rules_too_long"))
		}
		targetID := key
		if sid != "" {
			targetID = sid
		}
		edits = append(edits, cardEdit{ID: targetID, Rules: text})
		acceptedRules[key] = text
	}
	if len(edits) == 0 {
		return "", coded("not_found", s.t("proposals_no_card"))
	}
	reason := s.t("proposal_reason", i18n.Args{"rules": strings.Join(summary, s.t("list_sep"))})
	text, _, err := p.proposeSaveLocked(callCtx, s, saveArgs{Cards: edits, Reason: clean.Clip(reason, 500)}, acceptedIDs, func(approvalID string) {
		for key, rules := range acceptedRules {
			if d, _ := loadDraft(s.st, key); d != nil {
				if trimmed := strings.TrimSpace(rules); d.RulesText != trimmed {
					d.RulesText = trimmed
					_ = s.st.Save(store.Card(key), d)
				}
			}
		}
		p.propMu.Lock()
		latest := loadProposals(s.st)
		for i := range latest.Items {
			if slices.Contains(acceptedIDs, latest.Items[i].ID) && latest.Items[i].Status == "pending" {
				latest.Items[i].Status, latest.Items[i].ApprovalID, latest.Items[i].Decided = "accepted", approvalID, p.now()
			}
		}
		_ = s.st.Save(store.Proposals, latest)
		p.propMu.Unlock()
	})
	if err != nil {
		return "", err
	}
	return text, nil
}

// placeRule puts a rule line into a card's lines: in place of the line it replaces, else before the outward
// baseline, else at the end.
func placeRule(l i18n.Lang, lines []string, line, replaces string) []string {
	if replaces != "" {
		for i, old := range lines {
			if strings.Contains(clean.Normalize(old), clean.Normalize(replaces)) {
				lines[i] = line
				return lines
			}
		}
	}
	for _, key := range cards.Outward {
		if i := slices.Index(lines, cards.BaselineTitle(key, l)); i >= 0 {
			return slices.Insert(lines, i, line)
		}
	}
	return append(lines, line)
}
