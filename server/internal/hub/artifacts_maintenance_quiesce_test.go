package hub

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

type recordingArtifactMaintenanceStore struct {
	Store
	batches   [][]db.ArtifactViewDelta
	sweeps    int
	deleteSHA []string
}

func (s *recordingArtifactMaintenanceStore) FlushArtifactViewCounts(_ context.Context, batch []db.ArtifactViewDelta) error {
	cp := append([]db.ArtifactViewDelta(nil), batch...)
	s.batches = append(s.batches, cp)
	return nil
}

func (s *recordingArtifactMaintenanceStore) SweepArtifactGarbage(_ context.Context, _, _ time.Time) ([]string, error) {
	s.sweeps++
	return append([]string(nil), s.deleteSHA...), nil
}

func TestFlushArtifactViewsRespectsDRQuarantineAndQuiesce(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

	t.Run("skips during DR quarantine without dropping buffered views", func(t *testing.T) {
		store := &recordingArtifactMaintenanceStore{}
		h := &Hub{store: store}
		h.admin.dr.EnterSelfFence(t.Context(), nil, 1, 2, "hub-peer", "observed_higher_term", nil)
		h.artifacts.views.Record("art-dr", now)

		h.flushArtifactViews(t.Context())

		if len(store.batches) != 0 {
			t.Fatalf("FlushArtifactViewCounts called %d times during DR quarantine, want 0", len(store.batches))
		}
		rec := &recordingArtifactMaintenanceStore{}
		h.artifacts.views.Flush(t.Context(), rec)
		if len(rec.batches) != 1 || len(rec.batches[0]) != 1 || rec.batches[0][0].ArtifactID != "art-dr" {
			t.Fatalf("buffered views after quarantined flush = %+v, want art-dr preserved", rec.batches)
		}
	})

	t.Run("skips during snapshot quiesce and flushes after resume", func(t *testing.T) {
		store := &recordingArtifactMaintenanceStore{}
		h := &Hub{store: store}
		if err := h.quiesce.pause(t.Context()); err != nil {
			t.Fatalf("quiesce.pause: %v", err)
		}
		h.artifacts.views.Record("art-quiesce", now)

		h.flushArtifactViews(t.Context())
		if len(store.batches) != 0 {
			t.Fatalf("FlushArtifactViewCounts called %d times during quiesce, want 0", len(store.batches))
		}

		h.quiesce.resume()
		h.flushArtifactViews(t.Context())
		if len(store.batches) != 1 || len(store.batches[0]) != 1 || store.batches[0][0].ArtifactID != "art-quiesce" {
			t.Fatalf("flushed batches after resume = %+v, want art-quiesce", store.batches)
		}
	})
}

func TestSweepArtifactGarbageRespectsDRQuarantineAndQuiesce(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

	t.Run("skips DB sweep and blob removal during DR quarantine", func(t *testing.T) {
		dir := t.TempDir()
		store := &recordingArtifactMaintenanceStore{}
		h := &Hub{cfg: &Config{dir: dir}, store: store}
		sha, err := h.artifacts.blobs.Put(t.Context(), dir, nil, []byte("payload-dr"), 0, now)
		if err != nil {
			t.Fatalf("blobs.Put: %v", err)
		}
		store.deleteSHA = []string{sha}
		h.admin.dr.EnterSelfFence(t.Context(), nil, 1, 2, "hub-peer", "observed_higher_term", nil)

		h.sweepArtifactGarbage(t.Context(), now)

		if store.sweeps != 0 {
			t.Fatalf("SweepArtifactGarbage called %d times during DR quarantine, want 0", store.sweeps)
		}
		if !h.artifacts.blobs.Exists(dir, sha) {
			t.Fatalf("blob %s was removed during DR quarantine", sha)
		}
	})

	t.Run("skips during snapshot quiesce and sweeps after resume", func(t *testing.T) {
		dir := t.TempDir()
		store := &recordingArtifactMaintenanceStore{}
		h := &Hub{cfg: &Config{dir: dir}, store: store}
		sha, err := h.artifacts.blobs.Put(t.Context(), dir, nil, []byte("payload-quiesce"), 0, now)
		if err != nil {
			t.Fatalf("blobs.Put: %v", err)
		}
		store.deleteSHA = []string{sha}
		if err := h.quiesce.pause(t.Context()); err != nil {
			t.Fatalf("quiesce.pause: %v", err)
		}

		h.sweepArtifactGarbage(t.Context(), now)
		if store.sweeps != 0 {
			t.Fatalf("SweepArtifactGarbage called %d times during quiesce, want 0", store.sweeps)
		}
		if !h.artifacts.blobs.Exists(dir, sha) {
			t.Fatalf("blob %s was removed during quiesce", sha)
		}

		h.quiesce.resume()
		h.sweepArtifactGarbage(t.Context(), now)
		if store.sweeps != 1 {
			t.Fatalf("SweepArtifactGarbage called %d times after resume, want 1", store.sweeps)
		}
		if h.artifacts.blobs.Exists(dir, sha) {
			t.Fatalf("blob %s still exists after resumed garbage sweep", sha)
		}
	})
}
