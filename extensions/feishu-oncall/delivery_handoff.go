package main

import (
	"context"
	"log"
	"strings"
	"time"
)

// Reserve a single red-dot notification only after the card receipt commits.
// An interrupted or ambiguous POST stays uncertain, even across restarts.
func (s *oncallStore) reserveHandoff(d *cardDelivery, id string, allowed bool) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return false
	}
	tx, err := s.db.Begin()
	if err != nil {
		return false
	}
	defer tx.Rollback()
	var eligible bool
	err = tx.QueryRow(`SELECT ? AND d.chat_id=c.chat_id AND c.chat_id=? AND (d.thread_id='' OR d.thread_id=c.thread_id)
 AND r.status='completed' AND r.id=(SELECT id FROM oncall_runs WHERE case_id=c.id ORDER BY rowid DESC LIMIT 1)
 FROM oncall_deliveries d JOIN oncall_cases c ON c.id=d.case_id JOIN oncall_runs r ON r.id=d.run_id AND r.case_id=c.id
 WHERE d.run_id=? AND d.case_id=? AND d.status='sent' AND d.message_id=? AND d.handoff_status='pending'`,
		allowed, d.Card.ChatID, d.runID, d.Card.ID, id).Scan(&eligible)
	if err != nil {
		return false
	}
	now := time.Now().UnixMilli()
	state := "skipped"
	if eligible {
		res, err := tx.Exec("INSERT OR IGNORE INTO processed_events(event_key,created_at) VALUES(?,?)", "handoff_mention:"+d.runID, now)
		if err != nil {
			return false
		}
		if n, _ := res.RowsAffected(); n == 1 {
			state = "uncertain"
		}
	}
	_, err = tx.Exec("UPDATE oncall_deliveries SET handoff_status=?,updated_at=? WHERE run_id=?", state, now, d.runID)
	return err == nil && tx.Commit() == nil && state == "uncertain"
}

func (b *feishuBot) deliverHandoff(ctx context.Context, d *cardDelivery, id string, matched []chatMember) {
	if ctx.Err() != nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	if matched == nil && b.isAllowedChat(d.Card.ChatID) {
		matched = b.resolveHandoffForCase(ctx, d.Card.Seq, d.runID, d.Card.ChatID, d.TriggerSenderID, *d.Handoff).Matched
	}
	if b.verifyDestination(ctx, d.Card.ChatID, d.Card.ThreadID, d.Card.RootMessageID, d.ReplyTo, id) != nil {
		return
	}
	text := buildHandoffMentionText(matched, *d.Handoff)
	if ctx.Err() != nil || !b.store.reserveHandoff(d, id, text != "" && b.isAllowedChat(d.Card.ChatID)) {
		return
	}
	replyTo := nonEmpty(d.Card.RootMessageID, nonEmpty(d.ReplyTo, id))
	mid, err := b.replyText(ctx, d.Card.ChatID, replyTo, d.Card.ThreadID != "", text)
	mid = strings.TrimSpace(mid)
	if err != nil || mid == "" {
		if err == nil && ctx.Err() != nil {
			err = ctx.Err()
		}
		reason := classifyHandoffError(err)
		if err == nil {
			reason = "missing_ack"
		}
		log.Printf("[feishu-oncall] handoff failed case=#%d run=%s stage=reply_text reason=%s", d.Card.Seq, d.runID, reason)
		return
	}
	var names []string
	for _, m := range matched {
		names = append(names, nonEmpty(m.Name, m.OpenID))
	}
	b.store.RecordBotMessage(mid, d.Card.ID, d.Card.ChatID, d.Card.ThreadID)
	s := b.store
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db != nil {
		_, _ = s.db.Exec(`UPDATE oncall_deliveries SET handoff_status='sent',mentioned=?,updated_at=?
  WHERE run_id=? AND handoff_status='uncertain'`, marshalStringSlice(names), time.Now().UnixMilli(), d.runID)
	}
}
