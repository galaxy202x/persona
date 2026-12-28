package db

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"pgregory.net/rapid"
)

func TestProbationOverlayRejectsHealthProtectedKeys(t *testing.T) {
	d := &DB{sets: ManagerSet}
	d.EnableProbationOverlay(
		"health.items",
		"health.intake.water_reminder",
		"health.workout.receipt.r-123",
		"stagea.allowed",
	)

	for _, key := range []string{"health.items", "health.intake.water_reminder", "health.workout.receipt.r-123"} {
		if d.probationOverlay.isWritable(key) {
			t.Fatalf("health-protected key %q must not be writable in probation overlay", key)
		}
		if d.probationOverlay.tryPut(key, []byte(`"buffered"`)) {
			t.Fatalf("tryPut must not buffer health-protected key %q", key)
		}
		if d.probationOverlay.tryDelete(key) {
			t.Fatalf("tryDelete must not buffer deletion of health-protected key %q", key)
		}
		if d.probationOverlay.tryPutMany([]string{"stagea.allowed", key}, [][]byte{[]byte(`"ok"`), []byte(`"bad"`)}) {
			t.Fatalf("tryPutMany must reject batch containing health-protected key %q", key)
		}
	}

	if !d.probationOverlay.isWritable("stagea.allowed") {
		t.Fatal("non-protected whitelisted key stagea.allowed should be writable")
	}
	if !d.probationOverlay.tryPut("stagea.allowed", []byte(`"ok"`)) {
		t.Fatal("tryPut should buffer non-protected whitelisted key")
	}

	// Defense in depth: even if a health-protected key were somehow present in
	// overlay state, overlayTakeSetting must refuse to handle it, leave out
	// untouched, and never leave a delete tombstone in the overlay.
	d.probationOverlay.mu.Lock()
	d.probationOverlay.allowed["health.items"] = struct{}{}
	d.probationOverlay.entries["health.items"] = settingsOverlayEntry{
		raw:    []byte(`"protected-value"`),
		rev:    3,
		writes: 1,
	}
	d.probationOverlay.mu.Unlock()

	var out string
	found, handled, err := d.overlayTakeSetting(context.Background(), "health.items", &out)
	if handled || found || err != nil {
		t.Fatalf("overlayTakeSetting on health-protected key = (found=%v, handled=%v, err=%v), want (false, false, nil)", found, handled, err)
	}
	if out != "" {
		t.Fatalf("overlayTakeSetting mutated out = %q for health-protected key", out)
	}
	for _, op := range d.SnapshotProbationOverlay() {
		if op.Key == "health.items" && op.Delete {
			t.Fatalf("overlayTakeSetting left delete tombstone for health-protected key: %+v", op)
		}
	}
}

func TestRapidProbationOverlayHealthKeyFence(t *testing.T) {
	healthKeys := []string{
		"health.items",
		"health.intake.water_reminder",
		"health.intake.water_import",
		"health.archive",
		"health.offline_cache",
		"health.training_chat",
		"health.main_chat",
		"health.workout.receipt.abc",
		"health.workout.receipt.xyz",
	}
	otherForbidden := []string{
		"",
		ManagerWriterLeaseKey,
		TodoStagesKey,
		"hub.push_sent",
	}
	normalKeys := []string{
		"stagea.k1",
		"stagea.k2",
		"stagea.k3",
	}
	allKeys := append(append(append([]string{}, healthKeys...), otherForbidden...), normalKeys...)

	rapid.Check(t, func(rt *rapid.T) {
		allow := rapid.SliceOfN(rapid.SampledFrom(allKeys), 1, len(allKeys)).Draw(rt, "allow")
		d := &DB{sets: ManagerSet}
		d.EnableProbationOverlay(allow...)

		allowedSet := make(map[string]bool, len(allow))
		for _, k := range allow {
			allowedSet[k] = true
		}

		steps := rapid.IntRange(1, 20).Draw(rt, "steps")
		for range steps {
			key := rapid.SampledFrom(allKeys).Draw(rt, "key")
			op := rapid.IntRange(0, 3).Draw(rt, "op")
			forbidden := key == "" || key == ManagerWriterLeaseKey || key == TodoStagesKey || isHubKey(key) || HealthSettingProtected(key)
			wantWritable := allowedSet[key] && !forbidden

			if got := d.probationOverlay.isWritable(key); got != wantWritable {
				rt.Fatalf("isWritable(%q) = %v, want %v", key, got, wantWritable)
			}
			switch op {
			case 0:
				if got := d.probationOverlay.tryPut(key, []byte(`"v"`)); got != wantWritable {
					rt.Fatalf("tryPut(%q) = %v, want %v", key, got, wantWritable)
				}
			case 1:
				if got := d.probationOverlay.tryDelete(key); got != wantWritable {
					rt.Fatalf("tryDelete(%q) = %v, want %v", key, got, wantWritable)
				}
			case 2:
				other := rapid.SampledFrom(allKeys).Draw(rt, "other")
				otherForbidden := other == "" || other == ManagerWriterLeaseKey || other == TodoStagesKey || isHubKey(other) || HealthSettingProtected(other)
				wantMany := wantWritable && allowedSet[other] && !otherForbidden
				if got := d.probationOverlay.tryPutMany([]string{key, other}, [][]byte{[]byte(`"a"`), []byte(`"b"`)}); got != wantMany {
					rt.Fatalf("tryPutMany(%q, %q) = %v, want %v", key, other, got, wantMany)
				}
			case 3:
				if forbidden {
					var out any
					found, handled, err := d.overlayTakeSetting(context.Background(), key, &out)
					if handled || found || err != nil {
						rt.Fatalf("overlayTakeSetting(%q) = (%v, %v, %v), want (false, false, nil)", key, found, handled, err)
					}
				}
			}
		}

		for _, op := range d.SnapshotProbationOverlay() {
			if HealthSettingProtected(op.Key) {
				rt.Fatalf("health-protected key %q leaked into probation overlay ops: %+v", op.Key, op)
			}
		}
	})
}

func TestTakeSettingHealthProtectedBypassesOverlayPostgres(t *testing.T) {
	p1 := open(t)
	p2 := connectTestDB(t)
	ctx := t.Context()

	l1, err := p1.AcquireManagerWriterLease(ctx, "mgr-health-1", 10*time.Second)
	if err != nil || l1 == nil {
		t.Fatalf("acquire: lease=%+v err=%v", l1, err)
	}
	p1.SetWriterLease(l1)
	if err := p1.PutSetting(ctx, "health.items", map[string]string{"status": "keep"}); err != nil {
		t.Fatalf("seed health.items: %v", err)
	}
	if err := p1.HandoverManagerWriterLease(ctx, l1, "succ-health-1", "tb-health-1", 30*time.Second); err != nil {
		t.Fatalf("handover: %v", err)
	}
	l2, err := p2.AdoptManagerWriterLease(ctx, "mgr-health-2", "succ-health-1", 10*time.Second)
	if err != nil || l2 == nil {
		t.Fatalf("adopt: lease=%+v err=%v", l2, err)
	}
	p2.SetWriterLease(l2)
	p2.EnableProbationOverlay("health.items", "stagea.normal")

	var out map[string]string
	found, err := p2.TakeSetting(ctx, "health.items", &out)
	if !errors.Is(err, ErrWriterLeaseProbation) || found {
		t.Fatalf("TakeSetting(health.items) during probation = (found=%v, err=%v), want (false, ErrWriterLeaseProbation)", found, err)
	}
	if out != nil {
		t.Fatalf("TakeSetting(health.items) mutated out = %+v on probation rejection", out)
	}
	for _, op := range p2.SnapshotProbationOverlay() {
		if op.Key == "health.items" {
			t.Fatalf("TakeSetting(health.items) buffered overlay op %+v for health-protected key", op)
		}
	}

	if err := p2.ConfirmManagerWriterLease(ctx, l2, nil); err != nil {
		t.Fatalf("ConfirmManagerWriterLease: %v", err)
	}
	var persisted json.RawMessage
	ok, err := p2.Setting(ctx, "health.items", &persisted)
	if err != nil || !ok {
		t.Fatalf("health.items after confirm = (ok=%v, err=%v, raw=%s), want preserved", ok, err, string(persisted))
	}
}
