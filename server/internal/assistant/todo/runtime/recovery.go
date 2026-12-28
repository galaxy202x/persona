package runtime

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	recoveryAttemptLimit  = 2
	recoveryCooldown      = time.Hour
	todoRecoveryLeaseName = "persona.todo_recovery"
	todoRecoveryLeaseTTL  = 2 * time.Minute
)

type RecoveryPolicy struct{ resume bool }

func AutoResume() RecoveryPolicy         { return RecoveryPolicy{resume: true} }
func ReportToSupervisor() RecoveryPolicy { return RecoveryPolicy{} }

type RecoveryStore interface {
	AcquireManagerBackgroundLease(ctx context.Context, name, holder string, ttl time.Duration) (*db.ManagerBackgroundLease, error)
	CheckManagerBackgroundLease(ctx context.Context, lease *db.ManagerBackgroundLease, ttl time.Duration) error
	ReleaseManagerBackgroundLease(ctx context.Context, lease *db.ManagerBackgroundLease) error
	ListTodoRecoveryStates(context.Context) ([]db.TodoRecoveryState, error)
	UpdateTodoRecoveryState(context.Context, db.TodoRecoveryState, db.TodoRecoveryState) (bool, error)
}

// RecoveryDelivery reads live manager facts and delivers to the recorded session or its supervisor.
type RecoveryDelivery interface {
	// RecoveryTarget returns an empty session for a checkpoint missing from a reachable computer's list.
	// The boolean says whether the task and its recorded Agent are eligible for recovery.
	RecoveryTarget(context.Context, db.TodoRecoveryState) (proto.Session, bool, error)
	RecoveryReceipt(context.Context, db.TodoRecoveryState) (bool, error)
	// ResumeRecovery reports whether the node took or may have taken the instruction.
	ResumeRecovery(context.Context, db.TodoRecoveryState, proto.Session, int, int) (bool, error)
	ReportRecovery(context.Context, db.TodoRecoveryState) error
}

func recoveryLeaseHolder(boot string) string {
	var raw [8]byte
	_, _ = rand.Read(raw[:])
	if boot == "" {
		boot = "todo-recovery"
	}
	return boot + ":" + hex.EncodeToString(raw[:])
}

// SweepRecovery handles manager and node interruptions through the same checkpoint ledger. An intent
// survives a manager crash without spending an attempt. Delivery and settlement both use that intent.
// Serialization uses a short-TTL durable manager_background_leases row renewed between checkpoints
// instead of holding a transaction across pool queries and node RPCs (#18578).
func SweepRecovery(ctx context.Context, store RecoveryStore, delivery RecoveryDelivery, policy RecoveryPolicy, boot string, now time.Time) error {
	lease, err := store.AcquireManagerBackgroundLease(ctx, todoRecoveryLeaseName, recoveryLeaseHolder(boot), todoRecoveryLeaseTTL)
	if err != nil || lease == nil {
		return err
	}
	defer func() {
		relCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_ = store.ReleaseManagerBackgroundLease(relCtx, lease)
	}()

	checkpoints, err := store.ListTodoRecoveryStates(ctx)
	if err != nil {
		return err
	}
	var failed error
	for i, rec := range checkpoints {
		if i > 0 {
			if err := store.CheckManagerBackgroundLease(ctx, lease, todoRecoveryLeaseTTL); err != nil {
				if errors.Is(err, db.ErrConversationLeaseLost) {
					return failed
				}
				return errors.Join(failed, err)
			}
		}
		if err := recoverCheckpoint(ctx, store, delivery, policy, rec, boot, now); err != nil {
			failed = errors.Join(failed, fmt.Errorf("to-do %s session %s/%s: %w", rec.TodoID, rec.MachineID, rec.SessionID, err))
		}
	}
	return failed
}

func recoverCheckpoint(ctx context.Context, store RecoveryStore, delivery RecoveryDelivery, policy RecoveryPolicy, rec db.TodoRecoveryState, boot string, now time.Time) error {
	session, eligible, err := delivery.RecoveryTarget(ctx, rec)
	if err != nil || !eligible {
		return err
	}
	epoch, report := recoveryInterruption(rec, session, boot)
	if rec.OperationID != "" {
		// A previous sweep left delivery unresolved. Look for the exact receipt before using the
		// current inventory to decide whether the instruction can still be sent.
		if rec.ReportReason == "" && session.SessionID != "" {
			landed, err := delivery.RecoveryReceipt(ctx, rec)
			if err != nil {
				return err
			}
			if landed {
				return settleRecovery(ctx, store, rec, now, true)
			}
		}
		if epoch != rec.InterruptEpoch {
			return settleRecovery(ctx, store, rec, now, false)
		}
	} else if epoch == "" || epoch == rec.InterruptEpoch {
		return nil
	}

	switch {
	case rec.ReportReason != "":
		report = rec.ReportReason
	case report != "":
	case !policy.resume:
		report = "A restart interrupted this supervised task. Supervisor review is required."
	case rec.RecoveryAttempts >= recoveryAttemptLimit:
		report = fmt.Sprintf("Automatic restart recovery reached the %d-attempt limit. Supervisor review is required.", recoveryAttemptLimit)
	case rec.LastRecoveredAt != nil && now.Sub(*rec.LastRecoveredAt) < recoveryCooldown:
		return nil
	}

	if rec.OperationID == "" || report != rec.ReportReason {
		intent := rec
		intent.InterruptEpoch = epoch
		intent.OperationID = recoveryOperationID(rec, epoch)
		intent.ReportReason = report
		won, err := store.UpdateTodoRecoveryState(ctx, rec, intent)
		if err != nil || !won {
			return err
		}
		rec = intent
	}
	if rec.ReportReason != "" {
		if err := delivery.ReportRecovery(ctx, rec); err != nil {
			return err
		}
		return settleRecovery(ctx, store, rec, now, false)
	}
	taken, err := delivery.ResumeRecovery(ctx, rec, session, rec.RecoveryAttempts+1, recoveryAttemptLimit)
	if taken {
		// Even an unanswered write keeps this attempt. The same interruption can be replayed
		// only if the process went away without settling it.
		return errors.Join(err, settleRecovery(ctx, store, rec, now, true))
	}
	return err // a definite refusal leaves the original intent and the attempt budget intact
}

func settleRecovery(ctx context.Context, store RecoveryStore, rec db.TodoRecoveryState, now time.Time, resumed bool) error {
	next := rec
	next.OperationID, next.ReportReason = "", ""
	next.UpdatedAt = now
	if resumed {
		next.RecoveryAttempts++
		next.LastRecoveredAt = &now
	}
	write, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	_, err := store.UpdateTodoRecoveryState(write, rec, next)
	return err
}

func recoveryInterruption(rec db.TodoRecoveryState, c proto.Session, boot string) (epoch, report string) {
	managerRestart := rec.LastActiveBootEpoch != boot
	if c.SessionID == "" {
		if managerRestart {
			return "manager:" + rec.LastActiveBootEpoch, "The pre-restart session is missing from its computer. Supervisor review is required."
		}
		return "", ""
	}
	if c.State == proto.StateWorking || c.State == proto.StateNeedsYou || c.PendingInteractions > 0 {
		return "", ""
	}
	cause := proto.StopUnknown
	if c.Capabilities != nil {
		cause = c.Capabilities.StopCause
	}
	if cause.UserStopped() || cause == proto.StopExit {
		return "", ""
	}
	switch {
	case c.Status == proto.StatusInterrupted ||
		(c.Status == proto.StatusIdle || c.Status == proto.StatusDone) && cause == proto.StopRestart:
		if rec.LastRecoveredAt != nil && !c.UpdatedAt.After(*rec.LastRecoveredAt) {
			return "", ""
		}
		if c.UpdatedAt.IsZero() {
			return "node:" + rec.LastActiveBootEpoch, ""
		}
		return "node:" + c.UpdatedAt.UTC().Format(time.RFC3339Nano), ""
	case managerRestart && (c.Status == proto.StatusIdle || c.Status == proto.StatusDone):
		return "manager:" + rec.LastActiveBootEpoch, "The session went idle after a manager restart. Supervisor review is required."
	default:
		return "", ""
	}
}

func recoveryOperationID(rec db.TodoRecoveryState, epoch string) string {
	fields, _ := json.Marshal([4]string{rec.TodoID, rec.MachineID, rec.SessionID, epoch})
	return fmt.Sprintf("restart-recovery:%x", sha256.Sum256(fields))
}
