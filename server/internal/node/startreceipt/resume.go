package startreceipt

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"time"

	"github.com/nwverse/persona/server/internal/link"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

const (
	resumePrepared     = "prepared"
	resumeDispatching  = "dispatching"
	resumeDispatchLock = ".resume-dispatch.lock"
)

// Two overlapping node processes can both find a prepared resume. Recheck
// and consume that proof under a short disk lock, releasing it before the
// dispatcher runs. A crash after this point leaves the outcome unknown.
func (r *reservation) submitResume(ctx context.Context, key proto.StartIdempotencyKey) error {
	unlock, err := link.LockFile(filepath.Join(filepath.Dir(r.path), resumeDispatchLock), true)
	if err != nil {
		return err
	}
	defer unlock()
	stored, err := readStartReceipt(r.path)
	if err != nil || stored.ResumePhase != resumePrepared || stored.ResumeTarget != r.target {
		return UnknownOutcome()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if issued, err := key.IssuedAt(); err != nil || time.Since(issued) >= proto.StartIdempotencyKeep {
		return expiredStartKey()
	}
	stored.ResumePhase = resumeDispatching
	return writeReceipt(r.path, *stored, os.Rename)
}

// Resume reserves a receipt for the existing session before running the
// ordinary resume dispatcher. The key cannot start a new session or inject
// input. Only a prepared receipt proves that dispatch has not begun.
func (s *Store) Resume(ctx context.Context, dir string, raw json.RawMessage,
	launch func(json.RawMessage) (any, error),
) (out any, err error) {
	if s == nil {
		return nil, errors.New("start receipt store unavailable")
	}
	if launch == nil {
		return nil, errors.New("resume launcher unavailable")
	}
	var p struct {
		Key          proto.ResumeIdempotencyKey `json:"resume_key"`
		Session      string                     `json:"resume_session_id"`
		Automatic    bool                       `json:"resume_automatic"`
		SessionID    string                     `json:"session_id"`
		NewSession   string                     `json:"new_session_id"`
		InPane       string                     `json:"in_pane"`
		StartKey     string                     `json:"idempotency_key"`
		OpID         string                     `json:"op_id"`
		Prompt       string                     `json:"prompt"`
		Text         string                     `json:"text"`
		Goal         string                     `json:"goal"`
		Instructions string                     `json:"task_instructions"`
		Attachments  string                     `json:"task_attachments"`
		ClientMsgID  string                     `json:"client_msg_id"`
		Images       []json.RawMessage          `json:"images"`
		Keys         []string                   `json:"keys"`
		PreKeys      []string                   `json:"pre_keys"`
	}
	if json.Unmarshal(raw, &p) != nil || p.Session == "" || !p.Automatic || p.SessionID != "" || p.NewSession != "" ||
		p.InPane != "" || p.StartKey != "" || p.OpID != "" ||
		p.Prompt != "" || p.Text != "" || p.Goal != "" || p.Instructions != "" || p.Attachments != "" ||
		p.ClientMsgID != "" || len(p.Images)+len(p.Keys)+len(p.PreKeys) != 0 {
		return nil, &rpc.Error{Code: "invalid_params", Message: "A keyed resume requires an existing session without input."}
	}
	key := proto.StartIdempotencyKey(p.Key)
	r, reserved, err := s.beginFor(ctx, dir, key, p.Session)
	if err != nil {
		return nil, err
	}
	if r != nil {
		if r.Error != nil {
			return nil, r.Error
		}
		return r.Result, nil
	}
	if err := reserved.submitResume(ctx, key); err != nil {
		reserved.release()
		return nil, err
	}
	defer func() {
		if reserved.finish(out, &err) != nil {
			out, err = nil, UnknownOutcome()
		}
	}()
	return launch(raw)
}

// Finish reports an unknown outcome when the node cannot persist its reply.
func Finish(finish func(any, *error) error, out *any, err *error, logf func(string, ...any)) {
	if finish == nil || out == nil || err == nil {
		return
	}
	if saveErr := finish(*out, err); saveErr != nil {
		if logf != nil {
			logf("could not finalize Agent start receipt: %v", saveErr)
		}
		*out, *err = nil, UnknownOutcome()
	}
}
