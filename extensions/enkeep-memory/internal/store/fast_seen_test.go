package store

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

// A downward FastSeen reset recorded concurrently while Store.Save streams state.json to disk must not be
// clobbered back to the old higher cursor by markFastSeenSyncedAfterSaveLocked, and must remain marked dirty
// and Reset on disk until a subsequent Save persists it.
func TestSaveDoesNotClobberConcurrentFastSeenReset(t *testing.T) {
	dir := t.TempDir()
	st, err := Open(dir)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	const (
		day = "2026-11-09"
		key = "agents/m1/s1@2026-11-09"
	)
	if err := st.RecordFastSeen(day, map[string]int{key: 5}, nil); err != nil {
		t.Fatalf("record initial: %v", err)
	}
	st.Lock()
	if err := st.Save(); err != nil {
		st.Unlock()
		t.Fatalf("initial save: %v", err)
	}
	st.Unlock()

	// Simulate RunFast observing a shortened transcript rewrite while Save() is writing the old state.json (key=5).
	hookRan := false
	var hookErr error
	st.SaveWriteHook = func() {
		if hookRan {
			return
		}
		hookRan = true
		hookErr = st.RecordFastSeenWithReset(day, []string{key}, map[string]int{key: 2}, nil)
	}
	st.Lock()
	err = st.Save()
	st.SaveWriteHook = nil
	detachedSafe := st.detachedSaveSafeLocked()
	stateSeenAfterFirst := st.S.FastSeen[key]
	st.Unlock()
	if err != nil {
		t.Fatalf("first concurrent save: %v", err)
	}
	if !hookRan || hookErr != nil {
		t.Fatalf("SaveWriteHook ran=%v err=%v", hookRan, hookErr)
	}
	if stateSeenAfterFirst != 5 {
		t.Fatalf("state.json fast_seen after first save = %d, want 5 (pre-reset snapshot)", stateSeenAfterFirst)
	}
	if detachedSafe {
		t.Fatalf("detachedSaveSafeLocked() = true after concurrent reset, want false")
	}
	ov, _ := st.FastSeenOverlay()
	resets := st.FastSeenResets()
	if ov[key] != 2 || !resets[key] {
		t.Fatalf("after concurrent save: overlay=%d reset=%v, want 2/true", ov[key], resets[key])
	}

	raw, err := os.ReadFile(filepath.Join(dir, FastSeenFile))
	if err != nil {
		t.Fatalf("read fast-seen.json: %v", err)
	}
	var disk fastSeenDisk
	if err := json.Unmarshal(raw, &disk); err != nil {
		t.Fatalf("unmarshal fast-seen.json: %v", err)
	}
	if disk.Seen[key] != 2 || !slices.Equal(disk.Reset, []string{key}) {
		t.Fatalf("fast-seen.json after concurrent save: seen=%v reset=%v, want 2/[%s]", disk.Seen, disk.Reset, key)
	}

	// The next Save must flush the concurrent downward reset into state.json and clear Reset on disk.
	st.Lock()
	if err := st.Save(); err != nil {
		st.Unlock()
		t.Fatalf("second save: %v", err)
	}
	stateSeenAfterSecond := st.S.FastSeen[key]
	st.Unlock()
	if stateSeenAfterSecond != 2 {
		t.Fatalf("state.json fast_seen after second save = %d, want 2", stateSeenAfterSecond)
	}
	if resets := st.FastSeenResets(); resets[key] {
		t.Fatalf("FastSeenResets after second save = %v, want cleared", resets)
	}
	raw, err = os.ReadFile(filepath.Join(dir, FastSeenFile))
	if err != nil {
		t.Fatalf("read fast-seen.json after second save: %v", err)
	}
	disk = fastSeenDisk{}
	if err := json.Unmarshal(raw, &disk); err != nil {
		t.Fatalf("unmarshal fast-seen.json after second save: %v", err)
	}
	if disk.Seen[key] != 2 || len(disk.Reset) != 0 {
		t.Fatalf("fast-seen.json after second save: seen=%v reset=%v, want 2/empty", disk.Seen, disk.Reset)
	}
}

// Reopening a store with Reset keys in fast-seen.json must mark fastSeenStore dirty for primary sync and
// unsafe for detached saves, so an old un-drained LiveDeltaFastSeen raising s.S.FastSeen back to the old
// higher value is overwritten by the reset on the next Save / PrepareDetachedSave.
func TestOpenWithResetFastSeenMarksDirtyAndSurvivesLiveDeltaReplay(t *testing.T) {
	dir := t.TempDir()
	st, err := Open(dir)
	if err != nil {
		t.Fatalf("open initial: %v", err)
	}
	const (
		day = "2026-11-09"
		key = "agents/m1/s1@2026-11-09"
	)
	if err := st.RecordFastSeen(day, map[string]int{key: 5}, nil); err != nil {
		t.Fatalf("record initial: %v", err)
	}
	st.Lock()
	if err := st.Save(); err != nil {
		st.Unlock()
		t.Fatalf("save initial: %v", err)
	}
	st.Unlock()

	// Persist a downward reset to fast-seen.json without saving state.json, then simulate process restart.
	if err := st.RecordFastSeenWithReset(day, []string{key}, map[string]int{key: 2}, nil); err != nil {
		t.Fatalf("record reset: %v", err)
	}

	reopened, err := Open(dir)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	reopened.Lock()
	if reopened.S.FastSeen[key] != 2 {
		reopened.Unlock()
		t.Fatalf("reopened s.S.FastSeen[%s] = %d, want 2", key, reopened.S.FastSeen[key])
	}
	if reopened.detachedSaveSafeLocked() {
		reopened.Unlock()
		t.Fatalf("detachedSaveSafeLocked() after Open with Reset = true, want false")
	}
	// Simulate DrainLiveDelta replaying an older un-drained LiveDeltaFastSeen that pulls s.S.FastSeen back up.
	reopened.S.FastSeen[key] = 5
	snap, err := reopened.PrepareDetachedSave()
	gotAfterSave := reopened.S.FastSeen[key]
	reopened.Unlock()
	if err != nil {
		t.Fatalf("PrepareDetachedSave: %v", err)
	}
	if snap != nil {
		t.Fatalf("PrepareDetachedSave returned non-nil detached snapshot while reset pending")
	}
	if gotAfterSave != 2 {
		t.Fatalf("s.S.FastSeen[%s] after save = %d, want 2 (reset must beat old LiveDelta)", key, gotAfterSave)
	}

	// Verify state.json on disk persisted 2 and Reset was cleared from fast-seen.json.
	finalSt, err := Open(dir)
	if err != nil {
		t.Fatalf("final reopen: %v", err)
	}
	if finalSt.S.FastSeen[key] != 2 {
		t.Fatalf("final reopened FastSeen[%s] = %d, want 2", key, finalSt.S.FastSeen[key])
	}
	if finalSt.FastSeenResets()[key] {
		t.Fatalf("final reopened FastSeenResets[%s] = true, want false", key)
	}
}

// FastSeenSnapshot atomically returns seen, resets, and unappliedCue, and keeps reporting a synced reset as
// active for any base snapshot taken before the Save that synced it (closing the Save-before-Publish window).
func TestFastSeenSnapshotOverridesPreSaveBaseAfterSave(t *testing.T) {
	dir := t.TempDir()
	st, err := Open(dir)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	const (
		day = "2026-11-09"
		key = "agents/m1/s1@2026-11-09"
	)
	if err := st.RecordFastSeen(day, map[string]int{key: 5}, nil); err != nil {
		t.Fatalf("record initial: %v", err)
	}
	st.Lock()
	if err := st.Save(); err != nil {
		st.Unlock()
		t.Fatalf("initial save: %v", err)
	}
	preSaveProj := st.ReadProjection(time.Now())
	st.Unlock()
	if preSaveProj.FastSeen[key] != 5 {
		t.Fatalf("preSaveProj.FastSeen[%s] = %d, want 5", key, preSaveProj.FastSeen[key])
	}

	if err := st.RecordFastSeenWithReset(day, []string{key}, map[string]int{key: 2}, nil); err != nil {
		t.Fatalf("record reset: %v", err)
	}
	// Save syncs the reset to state.json and clears FastSeenResets, before Publish creates a new projection.
	st.Lock()
	if err := st.Save(); err != nil {
		st.Unlock()
		t.Fatalf("reset save: %v", err)
	}
	st.Unlock()
	if st.FastSeenResets()[key] {
		t.Fatalf("FastSeenResets[%s] after save = true, want false", key)
	}

	seenPre, resetsPre, _ := st.FastSeenSnapshot(preSaveProj.FastSeenSaveSeq())
	if seenPre[key] != 2 || !resetsPre[key] {
		t.Fatalf("FastSeenSnapshot(preSave) = seen:%d reset:%v, want 2/true", seenPre[key], resetsPre[key])
	}

	st.Lock()
	postSaveProj := st.ReadProjection(time.Now())
	st.Unlock()
	seenPost, resetsPost, _ := st.FastSeenSnapshot(postSaveProj.FastSeenSaveSeq())
	if postSaveProj.FastSeen[key] != 2 || seenPost[key] != 2 || resetsPost[key] {
		t.Fatalf("FastSeenSnapshot(postSave) = proj:%d seen:%d reset:%v, want 2/2/false",
			postSaveProj.FastSeen[key], seenPost[key], resetsPost[key])
	}
}
