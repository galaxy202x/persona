package hub

import (
	"context"
	"errors"
	"github.com/nwverse/persona/server/internal/hub/federation"
	"testing"
	"time"
)

type historySnapshotStore struct {
	*meshStore
	writes int
	fail   bool
}

func (s *historySnapshotStore) UpdatePeerSeen(ctx context.Context, id, name string, eps []string) error {
	s.writes++
	return s.meshStore.UpdatePeerSeen(ctx, id, name, eps)
}
func (s *historySnapshotStore) PutSetting(ctx context.Context, key string, value any) error {
	if key == "mesh.records" && s.fail {
		return errors.New("busy")
	}
	return s.meshStore.PutSetting(ctx, key, value)
}

func TestMeshSeenAndSnapshotRetention(t *testing.T) {
	s := &historySnapshotStore{meshStore: newMeshStore()}
	h := historyHub("self", s)
	p, _ := h.peerComponent().PairedWith("other")
	meshNoError(t, s.SavePeer(t.Context(), p))
	for i := range 64 {
		r := &federation.Record{HubID: "other", Name: "office", Rev: int64(i), Neighbors: []federation.Neighbor{{HubID: "self", RTTMS: 1 + i%3}}, Endpoints: []string{"https://office.example.test"}}
		h.peerComponent().MeshRecord(nil, r)
		h.peerComponent().FlushPeerSeen(t.Context())
	}
	meshEqual(t, "peer metadata writes", s.writes, 1)
	// R17: a removal survives a failed save and an idle retry. Pairing persists independently.
	expired := time.Now().Add(-federation.MeshRecordKeep - time.Second)
	h.peerComponent().SetRecord("old", &federation.Record{HubID: "old"}, expired)
	h.peerComponent().SetSeenAt("orphan", expired)
	s.fail = true
	h.peerComponent().MeshPersist(false)
	if !h.peerComponent().Dirty() {
		t.Fatal("failed write cleared pending snapshot")
	}
	s.fail = false
	h.peerComponent().MeshPersist(false)
	var kept map[string]federation.KeptRecord
	ok, err := s.Setting(t.Context(), "mesh.records", &kept)
	if err != nil || !ok || kept["other"].Record == nil || h.peerComponent().RecordOf("old") != nil || kept["old"].Record != nil || !h.peerComponent().SeenAt("old").IsZero() || !h.peerComponent().SeenAt("orphan").IsZero() {
		t.Fatalf("retention after retry: %+v, err %v", kept, err)
	}
	if _, ok := h.peerComponent().PairedWith("other"); !ok {
		t.Fatal("pruning removed pairing")
	}
}
