package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"
)

// Only updates of a known card can be replayed after an ambiguous transport
// failure. The lease outlives the request deadline. The attempt number fences
// a late acknowledgement from a previous worker.
var deliveryBackoff = [...]time.Duration{15 * time.Second, time.Minute, 5 * time.Minute}

// A successful CLI exit is insufficient if the API envelope rejects the
// operation. A successful PATCH may legitimately return an empty data object.
func checkLarkAck(out map[string]any) error {
	if out == nil {
		return errors.New("lark-cli api missing acknowledgement")
	}
	if code, exists := out["code"]; exists && fmt.Sprint(code) != "0" {
		return errLarkRejected
	}
	if ok, exists := out["ok"]; exists && ok != true {
		return errLarkRejected
	}
	return nil
}

type cardDelivery struct {
	deliveryPayload
	runID, method, target, body string
	attempts                    int
	latest, valid               bool
}

func (s *oncallStore) claimDelivery(caseID, runID string, now int64) (*cardDelivery, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil, errors.New("store closed")
	}
	d := &cardDelivery{runID: runID}
	var raw string
	err := s.db.QueryRow(`UPDATE oncall_deliveries SET status='sending',attempts=attempts+1,
 next_attempt_at=?,updated_at=?
 WHERE run_id=? AND case_id=? AND next_attempt_at<=? AND
 (status='pending' OR (status='sending' AND method='PATCH' AND attempts<=?))
 RETURNING method,target_id,body,payload,attempts`, now+int64(2*time.Minute/time.Millisecond), now, runID, caseID, now, len(deliveryBackoff)).
		Scan(&d.method, &d.target, &d.body, &raw, &d.attempts)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if json.Unmarshal([]byte(raw), &d.deliveryPayload) != nil || d.Card.ID != caseID {
		return d, nil
	}
	// Recheck the run, job and destination against the immutable scope. Empty
	// threads can be promoted to a topic; two nonempty topics can never match.
	err = s.db.QueryRow(`SELECT r.id=(SELECT id FROM oncall_runs WHERE case_id=c.id ORDER BY rowid DESC LIMIT 1),
 c.chat_id=d.chat_id AND c.chat_id=? AND (d.thread_id='' OR c.thread_id=d.thread_id) AND d.thread_id=?
 AND r.status IN ('completed','failed')
 AND NOT EXISTS (SELECT 1 FROM persona_jobs j WHERE j.run_id=r.id AND
 (j.chat_id<>c.chat_id OR j.case_id<>c.id OR (j.thread_id<>'' AND j.thread_id<>c.thread_id)
 OR (j.progress_message_id<>'' AND j.progress_message_id<>d.target_id)))
 AND NOT EXISTS (SELECT 1 FROM bot_messages m WHERE m.message_id=d.target_id AND
 (m.case_id<>c.id OR m.chat_id<>c.chat_id OR (m.thread_id<>'' AND m.thread_id<>c.thread_id)))
 AND NOT EXISTS (SELECT 1 FROM oncall_runs n JOIN persona_jobs j ON j.run_id=n.id WHERE
 n.case_id=c.id AND n.rowid>r.rowid AND j.progress_message_id=d.target_id AND d.target_id<>'')
 FROM oncall_deliveries d JOIN oncall_cases c ON c.id=d.case_id
 JOIN oncall_runs r ON r.id=d.run_id AND r.case_id=c.id WHERE d.run_id=?`, d.Card.ChatID, d.Card.ThreadID, runID).Scan(&d.latest, &d.valid)
	return d, err
}

func (s *oncallStore) finishDelivery(d *cardDelivery, status, reason, messageID, handoff string, suggested []string, now int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return errors.New("store closed")
	}
	next := int64(0)
	if status == "pending" {
		if d.attempts > len(deliveryBackoff) {
			status = "failed"
		} else {
			next = now + deliveryBackoff[d.attempts-1].Milliseconds()
		}
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	err = tx.QueryRow(`UPDATE oncall_deliveries SET status=?1,last_error=?2,message_id=?3,
 body=CASE WHEN ?1='sent' THEN ?4 ELSE body END,handoff_status=?5,suggested=?6,
 next_attempt_at=?7,updated_at=?8,sent_at=CASE WHEN ?1='sent' THEN ?8 ELSE 0 END
 WHERE run_id=?9 AND status='sending' AND attempts=?10 RETURNING status`, status, reason, messageID, d.body, handoff, marshalStringSlice(suggested), next, now, d.runID, d.attempts).Scan(&status)
	if err != nil {
		return err
	}
	if status == "sent" {
		if err = recordRunMessage(tx, d.Card.ID, d.runID, d.Card.ChatID, messageID, false, now); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (b *feishuBot) deliverRun(ctx context.Context, caseID, runID string) {
	// Keep the handle visible until the initial POST and every accepted heartbeat
	// have drained. Recovery can race this goroutine but must use the same barrier.
	if h := b.getProgressCard(caseID, runID); h != nil {
		h.stopAndResolveMsgID()
		if h = b.takeProgressCard(caseID, runID); h != nil {
			defer b.releaseLane(h)
		}
	}
	if ctx.Err() != nil {
		return
	}
	d, err := b.store.claimDelivery(caseID, runID, b.now().UnixMilli())
	if err != nil {
		log.Printf("[feishu-oncall] delivery claim failed")
		return
	}
	if d == nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	var h handoffMentionResult
	finish := func(status, reason, id, handoff string) bool {
		err := b.store.finishDelivery(d, status, reason, id, handoff, h.SuggestedNames, b.now().UnixMilli())
		if err != nil {
			log.Printf("[feishu-oncall] delivery receipt write failed case=#%d", d.Card.Seq)
		}
		return err == nil
	}
	if !d.valid || !b.isAllowedChat(d.Card.ChatID) || (d.method == "POST" && !d.latest) ||
		(d.method != "POST" && d.method != "PATCH" && d.method != "DELETE") {
		finish("failed", "destination_unavailable", "", "")
		return
	}
	if d.method != "POST" && d.target == "" {
		finish("uncertain", "missing_progress_message", "", "")
		return
	}
	if err := b.verifyDestination(ctx, d.Card.ChatID, d.Card.ThreadID, d.target, d.ReplyTo, d.Card.RootMessageID); err != nil {
		var transient *transientDestinationError
		if errors.As(err, &transient) {
			finish("pending", classifyHandoffError(transient.cause), "", "")
			return
		}
		finish("failed", "destination_unavailable", "", "")
		return
	}
	if d.method == "DELETE" {
		_, err = b.larkAPI(ctx, "DELETE", "/open-apis/im/v1/messages/"+d.target, nil, nil)
		if err != nil {
			finish("uncertain", classifyHandoffError(err), "", "")
		} else {
			finish("skipped", "", "", "")
		}
		return
	}
	var card map[string]any
	if d.Error != "" {
		card = buildLiveInvestigationCard(liveInvestigationCardInput{
			CaseSeq: d.Card.Seq, CaseTitle: d.Card.Title, Severity: d.Card.Severity, State: "failed",
			ElapsedSec: float64(d.DurationMs) / 1000, CurrentAction: "排查中断", ErrorReason: truncRunesRaw(d.Error, 180),
		})
	} else {
		if d.latest && d.Handoff != nil {
			h = b.resolveHandoffForCase(ctx, d.Card.Seq, d.runID, d.Card.ChatID, d.TriggerSenderID, *d.Handoff)
			if h.Active && len(h.Matched) == 0 && len(h.SuggestedNames) > 0 {
				d.body += buildHandoffSuggestionNote(h.TargetLabel, h.SuggestedNames)
			}
		}
		card = buildDiagnosisCard(d.Card, d.body, d.DurationMs, d.runID)
	}
	id := d.target
	if d.method == "PATCH" {
		raw, _ := json.Marshal(card)
		_, err = b.larkAPI(ctx, "PATCH", "/open-apis/im/v1/messages/"+id, nil, map[string]any{"content": string(raw)})
	} else {
		id, err = b.replyCard(ctx, d.Card.ChatID, d.ReplyTo, d.Card.ThreadID != "", card)
		id = strings.TrimSpace(id)
	}
	if err != nil || id == "" {
		if err == nil && ctx.Err() != nil {
			err = ctx.Err()
		}
		reason := classifyHandoffError(err)
		if err == nil {
			reason = "missing_message_id"
		}
		if d.method == "PATCH" {
			finish("pending", reason, "", "")
		} else {
			finish("uncertain", reason, "", "")
		}
		return
	}
	handoff := ""
	if len(h.Matched) > 0 {
		handoff = "pending"
	}
	if finish("sent", "", id, handoff) && handoff != "" && ctx.Err() == nil {
		b.deliverHandoff(ctx, d, id, h.Matched)
	}
}

func (b *feishuBot) retryPendingDeliveries(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}
	s := b.store
	now := b.now().UnixMilli()
	s.mu.Lock()
	if s.db == nil {
		s.mu.Unlock()
		return
	}
	// A crashed POST may already have been accepted by Feishu. Never repeat it.
	_, err := s.db.Exec(`UPDATE oncall_deliveries SET status='uncertain',last_error='missing_ack',updated_at=?
 WHERE status='sending' AND next_attempt_at<=? AND (method<>'PATCH' OR attempts>?)`, now, now, len(deliveryBackoff))
	type pending struct{ caseID, runID, id, payload string }
	var list []pending
	if err == nil {
		var rows *sql.Rows
		rows, err = s.db.Query(`SELECT case_id,run_id,message_id,CASE WHEN handoff_status='pending' THEN payload ELSE '' END
 FROM oncall_deliveries WHERE (status IN ('pending','sending') AND next_attempt_at<=?)
 OR (status='sent' AND handoff_status='pending') ORDER BY updated_at LIMIT 16`, now)
		if err == nil {
			for rows.Next() {
				var r pending
				if err = rows.Scan(&r.caseID, &r.runID, &r.id, &r.payload); err != nil {
					break
				}
				list = append(list, r)
			}
			if err == nil {
				err = rows.Err()
			}
			rows.Close()
		}
	}
	s.mu.Unlock()
	if err != nil {
		log.Printf("[feishu-oncall] delivery recovery scan failed")
		return
	}
	for _, r := range list {
		if ctx.Err() != nil {
			return
		}
		if r.payload == "" {
			b.deliverRun(ctx, r.caseID, r.runID)
		} else {
			d := &cardDelivery{runID: r.runID}
			if json.Unmarshal([]byte(r.payload), &d.deliveryPayload) == nil && d.Card.ID == r.caseID && d.Handoff != nil {
				b.deliverHandoff(ctx, d, r.id, nil)
			}
		}
	}
}
