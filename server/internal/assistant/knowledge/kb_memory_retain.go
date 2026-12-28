package knowledge

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	memorypurge "github.com/nwverse/persona/server/internal/assistant/memorycontrols/purge"
	"github.com/nwverse/persona/server/internal/assistant/outboundtext"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/kbwire"
)

// MemoryRetainer is the extension manager's private, owner-granted writer
// port. Discovery does not start an extension or send any source material.
type MemoryRetainer interface {
	MemoryRetainConfigured() bool
	MemoryRetainConsumer() kbwire.EventConsumer
	MemoryRetainAllowed(context.Context, kbwire.EventConsumer, []string) (bool, error)
	RetainMemorySource(context.Context, kbwire.EventConsumer, kbwire.DurableEvent, kbwire.RetainMaterial, func() (func(), error)) error
}

// BindExtensions attaches the optional history, workspace and memory providers before the component's background loops start.
func (c *Component) BindExtensions(host any) {
	history, _ := host.(HistoryProvider)
	c.bindImporter(history)
	c.memoryRetainer, _ = host.(MemoryRetainer)
	c.workspaces, _ = host.(WorkspaceProvider)
}

// MemoryRetainConfigured reports whether the owner enabled the authorized primary writer. Prompt and node policy use
// the same grant as the retain lane, so merely installing a memory source does not disable local memory.
func (c *Component) MemoryRetainConfigured() bool {
	return c != nil && c.memoryRetainer != nil && c.memoryRetainer.MemoryRetainConfigured()
}

type retainCheckpointStore interface {
	KBRetainCheckpoint(context.Context, kbwire.EventStreamID, kbwire.EventConsumer) (kbwire.RetainCheckpoint, error)
	SaveKBRetainProgress(context.Context, kbwire.EventStreamID, kbwire.EventConsumer, kbwire.RetainCheckpoint, kbwire.RetainProgress) error
}

const (
	memoryRetainBatch        = 8
	memoryRetainRoundTimeout = 30 * time.Second
)

var (
	errRetainBackoff = errors.New("memory retain retry is not due")
	errRetainChanged = errors.New("pending memory retain source changed")
)

func (c *Component) memoryRetainLane() *Lane {
	var due time.Time
	return &Lane{name: "memory-retain", run: func(ctx context.Context, e *kb.Engine) {
		if e.Store.ReadOnly() || time.Now().Before(due) {
			return
		}
		consumer := c.memoryRetainer.MemoryRetainConsumer()
		if consumer == "" {
			return
		}
		store, ok := c.host.Store().(retainCheckpointStore)
		if !ok {
			return
		}
		round, cancel := context.WithTimeout(ctx, memoryRetainRoundTimeout)
		defer cancel()
		round, err := memorypurge.CaptureWork(round, c.host.Store())
		var n int
		if err == nil {
			n, err = c.consumeSourceEvents(round, e, consumer, memoryRetainBatch, func(ctx context.Context, event kbwire.DurableEvent) error {
				return c.settleMemoryRetainEvent(ctx, e, store, consumer, event, time.Now)
			})
		}
		if err != nil || n < memoryRetainBatch {
			due = time.Now().Add(time.Minute)
		}
		if err != nil && !errors.Is(err, errRetainBackoff) && ctx.Err() == nil {
			// Provider errors may quote the private input. Keep diagnostics free of source text.
			c.host.Logf("kb: memory retain checkpoint is pending; will retry")
		}
	}}
}

func (c *Component) settleMemoryRetainEvent(ctx context.Context, e *kb.Engine, store retainCheckpointStore, consumer kbwire.EventConsumer, event kbwire.DurableEvent, now func() time.Time) error {
	state, err := store.KBRetainCheckpoint(ctx, event.StreamID, consumer)
	if err != nil {
		return err
	}
	if state.Position >= event.Position {
		return nil
	}
	if state.Position+1 != event.Position {
		return kbwire.ErrSourceEventGap
	}
	progress := kbwire.RetainProgress{EventID: event.EventID}
	if state.Progress != nil {
		progress = *state.Progress
	}
	if progress.EventID != event.EventID || progress.NextRef < 0 || progress.NextRef > len(event.SourceRefs) ||
		(progress.Pending != nil && progress.NextRef == len(event.SourceRefs)) {
		return kbwire.ErrSourceEventGap
	}
	if now().Before(progress.RetryAt) {
		return errRetainBackoff
	}
	save := func() error {
		if err := memorypurge.CommitWork(ctx, func() error {
			return store.SaveKBRetainProgress(ctx, event.StreamID, consumer, state, progress)
		}); err != nil {
			return err
		}
		state.Version++
		return nil
	}
	for progress.NextRef < len(event.SourceRefs) {
		if err := memorypurge.CheckWork(ctx); err != nil {
			return err
		}
		ref := event.SourceRefs[progress.NextRef]
		material, err := c.retainMaterial(ctx, e, consumer, ref, progress.Pending, event.Position)
		if err != nil {
			return err
		}
		if material != nil {
			if progress.Pending == nil {
				progress.Pending = pendingRetainMaterial(*material)
			}
			progress.Attempts = min(progress.Attempts+1, 8)
			progress.RetryAt = now().Add(retainRetryDelay(progress.Attempts))
			// Persist before dispatch, including when the process fails after accepting a write.
			if err := save(); err != nil {
				return err
			}
			err := c.memoryRetainer.RetainMemorySource(ctx, consumer, event, *material, func() (func(), error) {
				return e.Store.ReserveRetainDispatch(*material)
			})
			var submitted *kbwire.RetainSubmitted
			switch {
			case errors.As(err, &submitted):
				if err := c.trackSubmission(ctx, consumer, event, progress.NextRef, material.Context, *submitted); err != nil {
					return err
				}
				c.retainStatus(event.Position, "submitted")
			case errors.Is(err, kbwire.ErrRetainClassificationChanged):
				c.host.Logf("kb: skipped memory retain at position %d because the source classification or identity changed", event.Position)
			case errors.Is(err, kbwire.ErrRetainRememberConflict):
				c.host.Logf("kb: skipped memory retain at position %d because the engine rejected the revised remembered document identity", event.Position)
			case errors.Is(err, kbwire.ErrRetainClassifiedConflict):
				c.host.Logf("kb: skipped memory retain at position %d because the engine rejected the classified source identity", event.Position)
			case err != nil:
				c.retainStatus(event.Position, "dispatch_failed")
				return err
			case ref.Kind == kbwire.SourceSummary:
				c.retainStatus(event.Position, "complete")
			}
		}
		progress.NextRef++
		progress.Pending, progress.Attempts, progress.RetryAt = nil, 0, time.Time{}
		if err := save(); err != nil {
			return err
		}
	}
	return nil
}

func retainRetryDelay(attempt int) time.Duration {
	return min(time.Minute*time.Duration(1<<min(max(attempt-1, 0), 6)), time.Hour)
}

func (c *Component) retainMaterial(ctx context.Context, e *kb.Engine, consumer kbwire.EventConsumer, ref kbwire.DurableSourceRef, pending *kbwire.RetainPending, position kbwire.EventPosition) (*kbwire.RetainMaterial, error) {
	switch ref.Kind {
	case kbwire.SourceRemember:
		return c.retainRememberMaterial(ctx, e, consumer, ref, pending)
	case kbwire.SourceSummary:
		return c.retainSummaryMaterial(ctx, e, consumer, ref, pending, position)
	}
	chat, raw, status, err := e.Store.ReadSourceRef(ref)
	if err != nil {
		return nil, err
	}
	switch status {
	case kbwire.SourceUnavailable:
		return nil, nil // The source/day was removed or the source epoch retired.
	case kbwire.SourceSuperseded:
		if pending == nil {
			return nil, nil // A newer retained revision supplies the current material.
		}
	case kbwire.SourceAvailable:
	default:
		return nil, kbwire.ErrSourceEventGap
	}
	if kb.AutomatedFeed(chat) || ref.Day != "" && len(raw) <= kbwire.RetainContentMost && kb.AutomatedDay(chat, string(raw)) {
		return nil, nil // Notices stay in the archive. Summaries and remembered items have their own sources.
	}
	cats, valid := retainCategories(chat.SensitiveCategories)
	if !valid {
		return nil, nil
	}
	allowed, err := c.memoryRetainer.MemoryRetainAllowed(ctx, consumer, cats)
	if err != nil || !allowed {
		return nil, err
	}
	if pending != nil {
		if !pending.Ref.Equal(ref) || pending.ArchiveSource != chat.Source {
			return nil, errRetainChanged
		}
		// An older chat gains its connector on a later read. Ownership is no part of the staged request.
		pending.Connector = chat.Connector
		if !slices.Equal(pending.Categories, cats) {
			return nil, nil // The old request no longer carries the current classification.
		}
		content, ok, err := recoverRetainContent(pending, raw)
		if err != nil {
			return nil, err
		}
		if !ok || pending.Ref.Day != "" && kb.AutomatedDay(chat, content) {
			return nil, nil // Removed material is no longer eligible for replay.
		}
		if strings.ContainsRune(content, 0) {
			c.host.Logf("kb: skipped memory retain chat segment at position %d containing a NUL character", position)
			return nil, nil
		}
		material := pending.RetainMaterial
		material.Content = content
		return &material, nil
	}
	if len(raw) > kbwire.RetainContentMost {
		c.host.Logf("kb: skipped memory retain chat segment at position %d exceeding the 1 MiB content limit", position)
		return nil, nil
	}
	if !utf8.Valid(raw) || bytes.IndexByte(raw, 0) >= 0 {
		c.host.Logf("kb: skipped memory retain chat segment at position %d with invalid UTF-8 or a NUL character", position)
		return nil, nil
	}
	if strings.TrimSpace(string(raw)) == "" {
		return nil, nil
	}
	return &kbwire.RetainMaterial{Ref: ref, Context: kbwire.RetainContext("Conversation", chat.Name), ArchiveSource: chat.Source, Connector: chat.Connector, Categories: cats, Content: string(raw)}, nil
}

func (c *Component) retainRememberMaterial(ctx context.Context, e *kb.Engine, consumer kbwire.EventConsumer, ref kbwire.DurableSourceRef, pending *kbwire.RetainPending) (*kbwire.RetainMaterial, error) {
	item, raw, status, err := e.Store.ReadRememberRef(ref)
	if err != nil {
		return nil, err
	}
	switch status {
	case kbwire.SourceUnavailable:
		return nil, nil // Deleted, reowned or superseded by a newer document revision.
	case kbwire.SourceSuperseded:
		if pending == nil {
			return nil, nil
		}
	case kbwire.SourceAvailable:
	default:
		return nil, kbwire.ErrSourceEventGap
	}
	var stored []string
	var project string
	if item != nil {
		if len(item.Projects) == 1 {
			project = item.Projects[0]
		}
		if kb.SharedRemember(item) && len(item.Projects) > 0 {
			if project == "" {
				return nil, nil
			}
			p, found, err := e.Store.ProjectStrict(project)
			if err != nil || !found || p.Slug != project || !p.Live() || p.Status == "ignored" || len(p.SensitiveCategories) > 0 {
				return nil, err
			}
		}
		stored = item.SensitiveCategories
	}
	cats, valid := retainCategories(stored)
	if !valid {
		return nil, nil
	}
	allowed, err := c.memoryRetainer.MemoryRetainAllowed(ctx, consumer, cats)
	if err != nil || !allowed {
		return nil, err
	}
	if pending != nil {
		if pending.Project != project || pending.SharedWithWorkers != kb.SharedRemember(item) {
			return nil, nil
		}
		if !pending.Ref.Equal(ref) || pending.ArchiveSource != kbwire.SourceRemember {
			return nil, errRetainChanged
		}
		if !slices.Equal(pending.Categories, cats) {
			return nil, nil
		}
		content, ok, err := recoverRetainContent(pending, raw)
		if err != nil {
			return nil, err
		}
		if !ok || strings.ContainsRune(content, 0) {
			return nil, nil
		}
		material := pending.RetainMaterial
		material.Content = content
		return &material, nil
	}
	if len(raw) > kbwire.RetainContentMost || !utf8.Valid(raw) || bytes.IndexByte(raw, 0) >= 0 || strings.TrimSpace(string(raw)) == "" {
		return nil, nil
	}
	title := ""
	if item != nil && !kb.SharedRemember(item) {
		title = item.Title
	}
	return &kbwire.RetainMaterial{Ref: ref, Context: kbwire.RetainContext("Document", title), Project: project, SharedWithWorkers: kb.SharedRemember(item), ArchiveSource: kbwire.SourceRemember, Categories: cats, Content: string(raw)}, nil
}

// Only opaque journal positions and fixed outcomes may enter diagnostics.
func (c *Component) retainStatus(position kbwire.EventPosition, status string) {
	c.host.Logf("kb: retain position=%d status=%s", position, status)
}

func (c *Component) retainSummaryMaterial(ctx context.Context, e *kb.Engine, consumer kbwire.EventConsumer, ref kbwire.DurableSourceRef, pending *kbwire.RetainPending, position kbwire.EventPosition) (*kbwire.RetainMaterial, error) {
	material, status, err := e.Store.ReadSummaryRef(ref)
	if err != nil {
		return nil, err
	}
	switch status {
	case kbwire.SourceUnavailable:
		c.retainStatus(position, "unavailable")
		return nil, nil
	case kbwire.SourceSuperseded:
		c.retainStatus(position, "superseded")
		return nil, nil
	case kbwire.SourceAvailable:
	default:
		return nil, kbwire.ErrSourceEventGap
	}
	if strings.ContainsRune(material.Content, 0) {
		c.retainStatus(position, "invalid_content")
		return nil, nil
	}
	cats, valid := retainCategories(material.Categories)
	if !valid {
		c.retainStatus(position, "invalid_classification")
		return nil, nil
	}
	allowed, err := c.memoryRetainer.MemoryRetainAllowed(ctx, consumer, cats)
	// Entity summary delivery is limited to non-sensitive material.
	if err != nil {
		return nil, err
	}
	if len(cats) != 0 {
		c.retainStatus(position, "sensitive")
		return nil, nil
	}
	if !allowed {
		c.retainStatus(position, "denied")
		return nil, nil
	}
	if pending != nil && (!pending.Ref.Equal(ref) || pending.Bytes != len(material.Content) ||
		pending.ArchiveSource != material.ArchiveSource || !slices.Equal(pending.Categories, cats)) {
		return nil, errRetainChanged
	}
	if pending != nil {
		pending.Connector = material.Connector
		material.Context = pending.Context
	}
	if kind, slug, ok := kb.SummarySourceEntity(string(ref.SourceID)); ok && kind == kb.KindProject {
		if kb.PrivateProfileLine(material.Content) || outboundtext.PrivacySignal(material.Content) {
			c.retainStatus(position, "sensitive")
			return nil, nil
		}
		material.Project = slug
		grant, ok := c.memoryRetainer.(interface{ WorkerMemoryWritable() bool })
		material.SharedWithWorkers = ok && grant.WorkerMemoryWritable() && (pending == nil || pending.SharedWithWorkers)
		if pending != nil && pending.SharedWithWorkers != material.SharedWithWorkers {
			c.retainStatus(position, "grant_changed")
			return nil, nil
		}
	}
	material.Categories = cats
	return &material, nil
}

func retainCategories(stored []string) ([]string, bool) {
	cats := make([]string, 0, len(stored))
	for _, category := range stored {
		category = strings.ToLower(strings.TrimSpace(category))
		if !kbwire.IsSensitiveCategory(category) {
			return nil, false
		}
		cats = append(cats, category)
	}
	slices.Sort(cats)
	return slices.Compact(cats), true
}

func pendingRetainMaterial(material kbwire.RetainMaterial) *kbwire.RetainPending {
	content := material.Content
	material.Content = ""
	pending := &kbwire.RetainPending{RetainMaterial: material, Bytes: len(content)}
	if material.Ref.Kind == kbwire.SourceSummary {
		return pending // The exact summary can be read again while its revision is still current.
	}
	if material.Ref.Day == "" {
		pending.Metadata = content
		return pending
	}
	// Archive lines carry their timestamps and speaker. Preserve their order
	// and multiplicity without keeping the text a second time.
	for line := range strings.Lines(content) {
		digest := sha256.Sum256([]byte(line))
		if len(pending.LineDigests)+len(digest) > kbwire.RetainLineDigestMost {
			pending.LineDigests = nil
			break
		}
		pending.LineDigests = append(pending.LineDigests, digest[:]...)
	}
	return pending
}

func recoverRetainContent(pending *kbwire.RetainPending, current []byte) (string, bool, error) {
	if pending.Bytes <= 0 || pending.Bytes > kbwire.RetainContentMost {
		return "", false, errRetainChanged
	}
	matches := func(raw []byte) bool {
		return len(raw) == pending.Bytes && utf8.Valid(raw) && fmt.Sprintf("%x", sha256.Sum256(raw)) == pending.Ref.Digest
	}
	if len(current) >= pending.Bytes && matches(current[:pending.Bytes]) {
		return string(current[:pending.Bytes]), true, nil
	}
	if pending.Ref.Day == "" {
		if matches([]byte(pending.Metadata)) {
			return pending.Metadata, true, nil
		}
		return "", false, errRetainChanged
	}
	// A late arrival can split the original lines. Reconstruct the exact
	// previous order only using lines that still exist, including duplicates.
	if len(pending.LineDigests) == 0 || len(pending.LineDigests)%sha256.Size != 0 {
		return "", false, errRetainChanged
	}
	lines := make(map[[sha256.Size]byte][]string)
	for line := range strings.Lines(string(current)) {
		digest := sha256.Sum256([]byte(line))
		lines[digest] = append(lines[digest], line)
	}
	var restored bytes.Buffer
	restored.Grow(pending.Bytes)
	for offset := 0; offset < len(pending.LineDigests); offset += sha256.Size {
		digest := [sha256.Size]byte(pending.LineDigests[offset : offset+sha256.Size])
		parts := lines[digest]
		if len(parts) == 0 {
			return "", false, nil
		}
		if restored.Len()+len(parts[0]) > pending.Bytes {
			return "", false, errRetainChanged
		}
		restored.WriteString(parts[0])
		lines[digest] = parts[1:]
	}
	if !matches(restored.Bytes()) {
		return "", false, errRetainChanged
	}
	return restored.String(), true, nil
}
