package devices

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

type switchStore struct {
	*memStore
	writes   int
	writeErr error
}

func (s *switchStore) PutSetting(ctx context.Context, key string, value any) error {
	s.writes++
	if s.writeErr != nil {
		return s.writeErr
	}
	return s.memStore.PutSetting(ctx, key, value)
}

func TestMachineSwitchUpdates(t *testing.T) {
	ctx := t.Context()
	for _, tt := range []struct {
		key string
		get func(*Devices, string) bool
		set func(*Devices, context.Context, string, bool) error
	}{
		{clipboardKey, (*Devices).clipboardOn, (*Devices).setClipboardOn},
		{orcaChatStartsKey, (*Devices).orcaChatStartsOn, (*Devices).setOrcaChatStarts},
		{fileTransferKey, (*Devices).fileTransferOn, (*Devices).setFileTransferOn},
	} {
		t.Run(tt.key, func(t *testing.T) {
			d := New(Options{})
			if tt.get(d, "a") || tt.set(d, ctx, "a", true) == nil {
				t.Fatal("missing store must keep the switch off and reject updates")
			}
			store := &switchStore{memStore: newMemStore()}
			d = New(Options{Store: store})
			if tt.get(d, "a") {
				t.Fatal("empty settings enabled the switch")
			}
			for _, on := range []bool{true, true, false, false} {
				if err := tt.set(d, ctx, "a", on); err != nil || tt.get(d, "a") != on {
					t.Fatalf("set %v: %v", on, err)
				}
			}
			if store.writes != 4 {
				t.Fatalf("writes = %d", store.writes)
			}
			store.fail = errors.New("read failed")
			if err := tt.set(d, ctx, "a", true); !errors.Is(err, store.fail) || store.writes != 4 {
				t.Fatalf("failed reload: %v, writes = %d", err, store.writes)
			}
			store.fail = nil
			if err := store.memStore.PutSetting(ctx, tt.key, map[string]bool{"b": true}); err != nil {
				t.Fatal(err)
			}
			store.writeErr = errors.New("write failed")
			if err := tt.set(d, ctx, "a", true); !errors.Is(err, store.writeErr) || tt.get(d, "a") || !tt.get(d, "b") {
				t.Fatalf("lost the reloaded snapshot after write failure: %v", err)
			}
		})
	}
}

func TestMachineSwitchRefreshRetry(t *testing.T) {
	store := newMemStore()
	d := New(Options{Store: store})
	if err := d.setClipboardOn(t.Context(), "a", true); err != nil {
		t.Fatal(err)
	}
	d.clipboard.loadedAt = time.Time{}
	store.fail = errors.New("read failed")
	if d.clipboardOn("a") {
		t.Fatal("failed refresh kept a stale grant")
	}
	store.fail = nil
	if d.clipboardOn("a") {
		t.Fatal("retried during backoff")
	}
	d.clipboard.failedAt = time.Now().Add(-engineRetry)
	if !d.clipboardOn("a") {
		t.Fatal("did not reload after backoff")
	}
}

func TestMachineSwitchConcurrentUpdates(t *testing.T) {
	store := newMemStore()
	d := New(Options{Store: store})
	var wg sync.WaitGroup
	for _, id := range []string{"a", "b", "c"} {
		wg.Go(func() {
			if err := d.setFileTransferOn(t.Context(), id, true); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	fresh := New(Options{Store: store})
	for _, id := range []string{"a", "b", "c"} {
		if !d.fileTransferOn(id) || !fresh.fileTransferOn(id) || d.clipboardOn(id) || d.orcaChatStartsOn(id) {
			t.Fatalf("lost or leaked transfer switch for %s", id)
		}
	}
}
