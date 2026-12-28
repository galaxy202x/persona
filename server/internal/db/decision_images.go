package db

import (
	"context"
	"errors"
	"fmt"
	"strconv"

	"github.com/jackc/pgx/v5"
)

// DecisionImage is one private screenshot byte blob belonging to a task. EvidenceID identifies
// an imported pending row; AskKey/Position identify a committed decision slot ("" for pending).
type DecisionImage struct {
	TodoID     string
	EvidenceID string
	AskKey     string
	Position   int
	Mime       string
	Name       string
	Data       []byte
}

// DecisionImageInput is one validated screenshot to commit with a supervision review. EvidenceID
// names a pending task import when Data is empty; otherwise Data contains preflight-validated bytes.
type DecisionImageInput struct {
	EvidenceID string
	Position   int
	Mime       string
	Name       string
	Data       []byte
}

// PutPendingDecisionImage stores an imported image before a review references it. The caller
// has already authorized the task and validated/contained the bytes.
func (d *DB) PutPendingDecisionImage(ctx context.Context, im DecisionImage) error {
	// Pending imports are a short staging area: expired rows are swept on import and each task
	// keeps its 20 newest. Committed rows stay with the task and are removed by the todo FK.
	if _, err := d.pool.Exec(ctx, `DELETE FROM decision_images WHERE ask_key='' AND created_at < now() - interval '7 days'`); err != nil {
		return err
	}
	if _, err := d.pool.Exec(ctx, `DELETE FROM decision_images old USING (
		SELECT todo_id, evidence_id, row_number() OVER (PARTITION BY todo_id ORDER BY created_at DESC) AS rn
		FROM decision_images WHERE todo_id=$1 AND ask_key=''
	) newer WHERE old.todo_id=$1 AND old.evidence_id=newer.evidence_id AND newer.rn > 20`, im.TodoID); err != nil {
		return err
	}
	_, err := d.pool.Exec(ctx, `INSERT INTO decision_images (todo_id, evidence_id, ask_key, position, mime, name, data)
		VALUES ($1,$2,'',0,$3,$4,$5)
		ON CONFLICT (todo_id, evidence_id) DO UPDATE SET mime=EXCLUDED.mime, name=EXCLUDED.name, data=EXCLUDED.data`,
		im.TodoID, im.EvidenceID, im.Mime, im.Name, im.Data)
	return err
}

// PendingDecisionImageContent reads one uncommitted import owned by this task.
func (d *DB) PendingDecisionImageContent(ctx context.Context, todoID, evidenceID string) (DecisionImage, error) {
	var im DecisionImage
	err := d.pool.QueryRow(ctx, `SELECT todo_id, evidence_id, ask_key, position, mime, name, data
		FROM decision_images WHERE todo_id=$1 AND evidence_id=$2 AND ask_key=''`, todoID, evidenceID).
		Scan(&im.TodoID, &im.EvidenceID, &im.AskKey, &im.Position, &im.Mime, &im.Name, &im.Data)
	if errors.Is(err, pgx.ErrNoRows) {
		return DecisionImage{}, ErrTodoImageNotFound
	}
	return im, err
}

// DecisionImageContent reads one committed decision slot. It never falls back to a pending row.
func (d *DB) DecisionImageContent(ctx context.Context, todoID, askKey string, position int) (DecisionImage, error) {
	var im DecisionImage
	err := d.pool.QueryRow(ctx, `SELECT todo_id, evidence_id, ask_key, position, mime, name, data
		FROM decision_images WHERE todo_id=$1 AND ask_key=$2 AND position=$3`, todoID, askKey, position).
		Scan(&im.TodoID, &im.EvidenceID, &im.AskKey, &im.Position, &im.Mime, &im.Name, &im.Data)
	if errors.Is(err, pgx.ErrNoRows) {
		return DecisionImage{}, ErrTodoImageNotFound
	}
	return im, err
}

type replyImagesCommitKey struct{}

type replyImagesCommit struct {
	askKey string
	images []DecisionImageInput
}

// WithDecisionReplyImagesCommit binds validated reply images to ctx so CommitTodoDecisionAnswer and CommitTodoAnswer
// write them in the same database transaction as the decision row and settings update.
func WithDecisionReplyImagesCommit(ctx context.Context, askKey string, images []DecisionImageInput) context.Context {
	if askKey == "" || len(images) == 0 {
		return ctx
	}
	return context.WithValue(ctx, replyImagesCommitKey{}, replyImagesCommit{askKey: askKey, images: images})
}

func decisionReplyImagesCommit(ctx context.Context) (string, []DecisionImageInput, bool) {
	c, ok := ctx.Value(replyImagesCommitKey{}).(replyImagesCommit)
	return c.askKey, c.images, ok && c.askKey != "" && len(c.images) > 0
}

func replaceDecisionImagesTx(ctx context.Context, q execer, todoID, askKey string, images []DecisionImageInput) error {
	if askKey == "" {
		return errors.New("decision image commit requires an ask key")
	}
	if _, err := q.Exec(ctx, `DELETE FROM decision_images WHERE todo_id=$1 AND ask_key=$2`, todoID, askKey); err != nil {
		return err
	}
	return putDecisionImagesTx(ctx, q, todoID, askKey, images)
}

// DecisionReplyImagesAtomicCommit advertises that CommitTodoDecisionAnswer and CommitTodoAnswer write ctx-bound reply
// images inside the same Postgres transaction. Embedded *db.DB wrappers (such as repositorystore.Store and test
// overrides) inherit this method automatically, whereas in-memory test stores do not.
func (*DB) DecisionReplyImagesAtomicCommit() bool { return true }

// PutDecisionImages durably replaces all committed decision images for (todoID, askKey) inside a single transaction.
// Reply images use an isolated askKey namespace ("reply:<asked_at>") so they never collide with visual_evidence slots
// or pending imports (ask_key = ”).
func (d *DB) PutDecisionImages(ctx context.Context, todoID, askKey string, images []DecisionImageInput) error {
	if askKey == "" {
		return errors.New("decision image commit requires an ask key")
	}
	tx, err := d.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := replaceDecisionImagesTx(ctx, tx, todoID, askKey, images); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// DecisionImagesByAskKey reads all committed decision images for (todoID, askKey) ordered by position.
func (d *DB) DecisionImagesByAskKey(ctx context.Context, todoID, askKey string) ([]DecisionImage, error) {
	if askKey == "" {
		return nil, nil
	}
	rows, err := d.pool.Query(ctx, `SELECT todo_id, evidence_id, ask_key, position, mime, name, data
		FROM decision_images WHERE todo_id=$1 AND ask_key=$2 ORDER BY position ASC`, todoID, askKey)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []DecisionImage
	for rows.Next() {
		var im DecisionImage
		if err := rows.Scan(&im.TodoID, &im.EvidenceID, &im.AskKey, &im.Position, &im.Mime, &im.Name, &im.Data); err != nil {
			return nil, err
		}
		out = append(out, im)
	}
	return out, rows.Err()
}

// putDecisionImagesTx copies imported pending bytes or inserts preflight bytes in the same
// transaction as the ledger. Committed evidence ids are derived from the exact ask time and
// position, so a retry is idempotent and a pending import remains reusable by later decisions.
func putDecisionImagesTx(ctx context.Context, q execer, todoID, askKey string, images []DecisionImageInput) error {
	if askKey == "" {
		return errors.New("decision image commit requires an ask key")
	}
	for _, im := range images {
		if im.Position < 0 {
			continue
		}
		committedID := askKey + ":" + strconv.Itoa(im.Position)
		if len(im.Data) == 0 {
			return fmt.Errorf("decision image %s has no validated bytes", im.EvidenceID)
		}
		if _, err := q.Exec(ctx, `INSERT INTO decision_images (todo_id, evidence_id, ask_key, position, mime, name, data)
			VALUES ($1,$2,$3,$4,$5,$6,$7)
			ON CONFLICT (todo_id, evidence_id) DO UPDATE SET ask_key=EXCLUDED.ask_key, position=EXCLUDED.position,
				mime=EXCLUDED.mime, name=EXCLUDED.name, data=EXCLUDED.data`,
			todoID, committedID, askKey, im.Position, im.Mime, im.Name, im.Data); err != nil {
			return err
		}
	}
	return nil
}
