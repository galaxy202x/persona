package settings

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant/platform"
)

type batchRevisionStore interface {
	SettingsWithRevisions(context.Context, map[string]any) (map[string]int64, error)
	CompareSettingsRevisions(context.Context, map[string]int64, map[string]any) (map[string]int64, bool, error)
}

// BatchRows holds one dry run's private snapshot and replacements. Only rows
// read before validation can be written by the final compare-and-set.
type BatchRows struct {
	store        batchRevisionStore
	rows, values map[string]any
	expected     map[string]int64
	after        []func(context.Context)
	layoutNotify func(context.Context)
	err          error
}

func (b *BatchRows) Writing(key string) bool {
	_, ok := b.values[key]
	return ok
}

func (b *BatchRows) Snapshot(key string) any { return b.rows[key] }

// Initial returns the pre-batch raw JSON snapshot captured for key by BeginBatch.
func (b *BatchRows) Initial(key string) json.RawMessage {
	if ptr, ok := b.rows[key].(*json.RawMessage); ok && ptr != nil {
		return *ptr
	}
	return nil
}

// Current returns the staged replacement for key when an earlier item in this batch already
// updated it, or otherwise the pre-batch snapshot captured by BeginBatch.
func (b *BatchRows) Current(key string) json.RawMessage {
	if v, ok := b.values[key]; ok {
		if raw, ok := v.(json.RawMessage); ok {
			return raw
		}
	}
	return b.Initial(key)
}

// SetLayoutNotify records the post-commit invalidation callback for the layout row, replacing
// any earlier layout callback in the same batch so one commit emits one invalidation event.
func (b *BatchRows) SetLayoutNotify(notify func(context.Context)) {
	b.layoutNotify = notify
}

func (b *BatchRows) Put(key string, value any) {
	if _, guarded := b.expected[key]; !guarded {
		b.err = approval.ErrStale
		return
	}
	b.values[key] = value
}

// Replace binds a layout replacement to the row revision captured before validation.
func (b *BatchRows) Replace(key string, _ json.RawMessage, next json.RawMessage) error {
	b.Put(key, next)
	return b.err
}

func (b *BatchRows) AfterCommit(notify func(context.Context)) {
	if notify != nil {
		b.after = append(b.after, notify)
	}
}

// BatchWrites combines typed profile assignments with the independent rows.
// P is the editable profile and S its storage representation with unknown fields.
type BatchWrites[P, S any] struct {
	batch         BatchRows
	receipts      map[string]string
	profile       []func(*P) error
	profileEdits  []func(context.Context, *P, ProfileEdit) (func(context.Context), error)
	notifyProfile bool
	fold          bool
	stagedFold    *bool
	layoutScopes  []string
	guard         func(map[string]any, func() error) error
}

type batchWritesKey struct{}

func BeginBatch[P, S any](ctx context.Context, req BatchRequest, st platform.Store, rows map[string]any, layoutKey func(context.Context) string, directions any, guard func(map[string]any, func() error) error) (context.Context, error) {
	if len(req.changes) == 1 && req.changes[0].key != UIPlacementsKey && req.changes[0].key != "assistant.main_background_folded" {
		return ctx, nil
	}
	for _, change := range req.changes {
		switch key := change.key; key {
		case trustSettingKey, "web.fonts.sans", "web.fonts.mono":
			rows[key] = new(json.RawMessage)
		case UIPlacementsKey, "assistant.main_background_folded":
			if layoutKey != nil {
				if lk := layoutKey(ctx); lk != "" {
					rows[lk] = new(json.RawMessage)
				}
			}
			rows[ProfileKey] = new(json.RawMessage)
		default:
			if strings.HasPrefix(key, "direction.") {
				rows[DirectionsKey] = directions
			}
			rows[ProfileKey] = new(json.RawMessage)
		}
	}
	b := &BatchWrites[P, S]{receipts: map[string]string{}, guard: guard}
	b.batch.rows, b.batch.values = rows, map[string]any{}
	if store, ok := st.(batchRevisionStore); ok {
		b.batch.store = store
		expected, err := store.SettingsWithRevisions(ctx, rows)
		if err != nil {
			return nil, err
		}
		b.batch.expected = expected
	}
	return context.WithValue(ctx, batchWritesKey{}, b), nil
}

func BatchFrom[P, S any](ctx context.Context) *BatchWrites[P, S] {
	b, _ := ctx.Value(batchWritesKey{}).(*BatchWrites[P, S])
	return b
}

func (b *BatchWrites[P, S]) Snapshot(key string) any {
	if b == nil {
		return nil
	}
	return b.batch.Snapshot(key)
}

func (b *BatchWrites[P, S]) InitialRaw(key string) json.RawMessage {
	if b == nil {
		return nil
	}
	return b.batch.Initial(key)
}

func (b *BatchWrites[P, S]) CurrentRaw(key string) json.RawMessage {
	if b == nil {
		return nil
	}
	return b.batch.Current(key)
}

func (b *BatchWrites[P, S]) HasFold() bool {
	return b != nil && b.fold
}

func (b *BatchWrites[P, S]) StagedFold() *bool {
	if b == nil {
		return nil
	}
	return b.stagedFold
}

func (b *BatchWrites[P, S]) SetStagedFold(folded bool) {
	if b == nil {
		return
	}
	v := folded
	b.stagedFold = &v
}

func (b *BatchWrites[P, S]) LayoutScopes() []string {
	if b == nil {
		return nil
	}
	return b.layoutScopes
}

func (b *BatchWrites[P, S]) RecordLayoutScopes(scopes []string) {
	if b == nil {
		return
	}
	for _, scope := range scopes {
		if scope != "" && !slices.Contains(b.layoutScopes, scope) {
			b.layoutScopes = append(b.layoutScopes, scope)
		}
	}
}

// StageLayout records a layout edit's notification, scopes, optional fold link, and row replacement on rows.
func (b *BatchWrites[P, S]) StageLayout(rows *BatchRows, notify func(context.Context), scopes []string, foldSync bool, foldAssign func(*P) error, stage func(func(string, json.RawMessage, json.RawMessage) error) error) error {
	rows.SetLayoutNotify(notify)
	b.RecordLayoutScopes(scopes)
	if foldSync {
		b.Fold(foldAssign)
	}
	return stage(rows.Replace)
}

// Stage defers unsupported-combination errors until the effective item count
// is known. A single effective edit can still use its original writer.
func (b *BatchWrites[P, S]) Stage(key string, stage func(*BatchRows) error, assign func(*P) error, applied string, after func(context.Context), menu bool) {
	if b == nil || b.batch.err != nil || b.batch.store == nil {
		return
	}
	if applied == "" {
		applied = "Saved " + key + "."
	}
	b.receipts[key] = applied
	switch {
	case stage != nil:
		if key == "assistant.main_background_folded" && b.fold {
			b.batch.err = errors.New("conflicting background visibility changes")
			return
		}
		if err := stage(&b.batch); err != nil {
			b.batch.err = err
			return
		}
		if assign != nil {
			b.profile = append(b.profile, assign)
			b.notifyProfile = b.notifyProfile || !menu
			b.batch.AfterCommit(after)
		}
	case assign != nil:
		if key == "assistant.main_background_folded" && b.fold {
			b.batch.err = errors.New("conflicting background visibility changes")
			return
		}
		b.profile = append(b.profile, assign)
		b.notifyProfile = b.notifyProfile || !menu
		b.batch.AfterCommit(after)
	default:
		b.batch.err = fmt.Errorf("%s requires a separate settings call", key)
	}
}

func (b *BatchWrites[P, S]) StageProfileEdit(key, applied string, edit func(context.Context, *P, ProfileEdit) (func(context.Context), error)) {
	if b == nil || b.batch.err != nil || b.batch.store == nil {
		return
	}
	if applied == "" {
		applied = "Saved " + key + "."
	}
	if key == "assistant.main_background_folded" && b.fold {
		b.batch.err = errors.New("conflicting background visibility changes")
		return
	}
	b.receipts[key] = applied
	b.profileEdits = append(b.profileEdits, edit)
	b.notifyProfile = true
}

func (b *BatchWrites[P, S]) Fold(assign func(*P) error) {
	if _, ok := b.receipts["assistant.main_background_folded"]; ok {
		b.batch.err = errors.New("conflicting background visibility changes")
		return
	}
	b.profile = append(b.profile, assign)
	b.notifyProfile, b.fold = true, true
}

func (b *BatchWrites[P, S]) Assign(p *P) error {
	for _, edit := range b.profile {
		if err := edit(p); err != nil {
			return err
		}
	}
	return nil
}

func (b *BatchWrites[P, S]) AssignWithEdit(ctx context.Context, p *P, w ProfileEdit) error {
	if err := b.Assign(p); err != nil {
		return err
	}
	for _, edit := range b.profileEdits {
		after, err := edit(ctx, p, w)
		if err != nil {
			return err
		}
		b.batch.AfterCommit(after)
	}
	return nil
}

// Save participates in the normal profile writer, including its migration guards.
func (b *BatchWrites[P, S]) Save(ctx context.Context, w ProfileEdit, profile S) error {
	b.batch.Put(ProfileKey, profile)
	if err := w.MergeStaged(b.batch.Writing, b.batch.Put); err != nil {
		return err
	}
	if b.batch.err != nil {
		return b.batch.err
	}
	if !Conditional(w.Store()) {
		return b.commit(ctx)
	}
	if w.Revision() != b.batch.expected[ProfileKey] {
		return approval.ErrStale
	}
	for k, rev := range b.batch.expected {
		if err := w.ExpectRevision(k, rev); err != nil {
			return err
		}
	}
	return b.guard(b.batch.values, func() error { return w.Put(ctx, b.batch.values) })
}

func (b *BatchWrites[P, S]) commit(ctx context.Context) error {
	return b.guard(b.batch.values, func() error {
		_, saved, err := b.batch.store.CompareSettingsRevisions(ctx, b.batch.expected, b.batch.values)
		if err == nil && !saved {
			return approval.ErrStale
		}
		return err
	})
}

func (b *BatchWrites[P, S]) Prepare(trust map[string]bool, saveProfile func(context.Context) error, changed func(context.Context)) (BatchCommit, error) {
	if b == nil || b.batch.store == nil {
		return nil, errors.New("batch changes require atomic settings storage")
	}
	if trust != nil {
		keys := slices.AppendSeq(make([]string, 0, len(trust)), maps.Keys(trust))
		slices.Sort(keys)
		b.batch.Put(trustSettingKey, keys)
	}
	if b.batch.err != nil {
		return nil, b.batch.err
	}
	// The approval only needs the guarded revisions and staged replacements.
	b.batch.rows = nil
	write := b.commit
	if len(b.profile) > 0 || len(b.profileEdits) > 0 {
		write = saveProfile
	}
	return func(ctx context.Context) (map[string]string, error) {
		err := write(ctx)
		if errors.Is(err, ErrProfileConflict) {
			return nil, approval.ErrStale
		}
		if err != nil {
			return nil, err
		}
		for _, notify := range b.batch.after {
			notify(ctx)
		}
		if b.batch.layoutNotify != nil {
			b.batch.layoutNotify(ctx)
		}
		if b.notifyProfile {
			changed(ctx)
		}
		return b.receipts, nil
	}, nil
}
