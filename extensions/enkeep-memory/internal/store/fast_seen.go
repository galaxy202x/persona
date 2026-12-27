package store

import (
	"bufio"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
)

// FastSeenFile is the lightweight atomic cursor & cue-stat sidecar beside state.json.
// Pure cursor updates from RunFast (0 LiveDeltaFastObserve entries) persist here (~a few KB) instead of
// rewriting the full 70+ MB state.json, invalidating memory caches, or triggering Publish/Reclaim.
// On restart Store.Open takes the union (max) of fast-seen.json and state.json cursors so no cursor is lost;
// the next substantive Store.Save() syncs everything cleanly back into state.json.
const FastSeenFile = "fast-seen.json"

// FastCueDelta is one RunFast increment of daily cue telemetry for lightweight sidecar persistence
// when a cue matched without producing any substantive LiveDeltaFastObserve entry.
type FastCueDelta struct {
	Day             string
	CueHits         int
	ObsKept         int
	ExpandedCueHits int
	ExpandedObsKept int
}

type fastSeenDisk struct {
	Day        string                      `json:"day,omitempty"`
	Seen       map[string]int              `json:"seen,omitempty"`
	Reset      []string                    `json:"reset,omitempty"`
	PendingCue map[string]*FastCueDayStats `json:"pending_cue,omitempty"`
}

// fastSeenStore maintains RunFast cursor progress independently of Store.mu.
// Lock order invariant: fastSeenStore.mu is strictly a leaf lock (never acquires Store.mu).
type fastSeenStore struct {
	mu           sync.Mutex
	path         string
	day          string
	gen          uint64                      // monotonic mutation generation
	seen         map[string]int
	reset        map[string]uint64           // key -> fs.gen of downward reset not yet synced into Store.S
	syncedResets map[string]uint64           // key -> Store.saveSeq at which a reset synced into Store.S
	unflushedCue map[string]*FastCueDayStats // persisted in fast-seen.json until next state.json Save
	unappliedCue map[string]*FastCueDayStats // not yet merged into Store.S.FastCueTelemetry
	dirtyPrimary bool                        // true when updates exist that are not yet synced into Store.S
}

func (s *Store) getFastSeenStore() *fastSeenStore {
	if s == nil {
		return nil
	}
	s.fastSeenInitMu.Lock()
	fs := s.fastSeen
	s.fastSeenInitMu.Unlock()
	return fs
}

func (s *Store) ensureFastSeenStore() *fastSeenStore {
	if s == nil {
		return nil
	}
	s.fastSeenInitMu.Lock()
	defer s.fastSeenInitMu.Unlock()
	if s.fastSeen == nil {
		p := ""
		if s.Dir != "" {
			p = filepath.Join(s.Dir, FastSeenFile)
		}
		s.fastSeen = &fastSeenStore{path: p}
	}
	return s.fastSeen
}

// loadFastSeenOnOpen loads fast-seen.json (if present) and unions its cursors into s.S.FastSeen
// (and any pending cue deltas into s.S.FastCueTelemetry) during Store.Open.
func (s *Store) loadFastSeenOnOpen() {
	if s == nil || s.S == nil {
		return
	}
	fs := s.ensureFastSeenStore()
	fs.mu.Lock()
	defer fs.mu.Unlock()

	if len(s.S.FastSeen) > 0 {
		fs.seen = maps.Clone(s.S.FastSeen)
	}
	if fs.path == "" {
		return
	}
	raw, err := os.ReadFile(fs.path)
	if err != nil || len(raw) == 0 {
		return
	}
	var disk fastSeenDisk
	if err := json.Unmarshal(raw, &disk); err != nil {
		return
	}
	if disk.Day != "" {
		fs.day = disk.Day
	}
	if len(disk.Seen) > 0 {
		if s.S.FastSeen == nil {
			s.S.FastSeen = map[string]int{}
		}
		if fs.seen == nil {
			fs.seen = map[string]int{}
		}
		var resetSet map[string]bool
		if len(disk.Reset) > 0 {
			resetSet = make(map[string]bool, len(disk.Reset))
			for _, k := range disk.Reset {
				resetSet[k] = true
			}
			if fs.reset == nil {
				fs.reset = make(map[string]uint64, len(disk.Reset))
			}
		}
		restoredReset := false
		for k, v := range disk.Seen {
			if resetSet[k] {
				if !restoredReset {
					fs.gen++
					restoredReset = true
				}
				s.S.FastSeen[k] = v
				fs.seen[k] = v
				fs.reset[k] = fs.gen
				continue
			}
			if v > s.S.FastSeen[k] {
				s.S.FastSeen[k] = v
			}
			if v > fs.seen[k] {
				fs.seen[k] = v
			}
		}
		if restoredReset {
			fs.dirtyPrimary = true
		}
	}
	if len(disk.PendingCue) > 0 {
		for day, st := range disk.PendingCue {
			if st == nil {
				continue
			}
			s.S.FastCueTelemetry = RecordFastCueDayStats(
				s.S.FastCueTelemetry, day,
				st.CueHits, st.ObsKept, st.ExpandedCueHits, st.ExpandedObsKept,
			)
		}
		// Keep unflushedCue so subsequent RecordFastSeen writes preserve pending cue stats until
		// the next state.json Save, while leaving unappliedCue nil because s.S already includes them.
		fs.unflushedCue = cloneFastCueTelemetry(disk.PendingCue)
		fs.unappliedCue = nil
	}
}

// RecordFastSeen atomically persists RunFast cursor updates (and optional non-observe cue telemetry)
// to fast-seen.json without acquiring Store.mu, rewriting state.json, or invalidating memory caches.
func (s *Store) RecordFastSeen(day string, updates map[string]int, cue *FastCueDelta) error {
	return s.RecordFastSeenWithReset(day, nil, updates, cue)
}

// RecordFastSeenWithReset persists RunFast cursor updates like RecordFastSeen, allowing keys named in
// reset to move downward (for example when a session transcript was rewritten shorter).
func (s *Store) RecordFastSeenWithReset(day string, reset []string, updates map[string]int, cue *FastCueDelta) error {
	if s == nil {
		return nil
	}
	fs := s.ensureFastSeenStore()
	fs.mu.Lock()
	defer fs.mu.Unlock()

	changed := false
	if day != "" && len(fs.seen) > 0 {
		for k := range fs.seen {
			if !strings.HasSuffix(k, "@"+day) && strings.Contains(k, "@") {
				delete(fs.seen, k)
				changed = true
			}
		}
	}
	if day != "" && len(fs.reset) > 0 {
		for k := range fs.reset {
			if !strings.HasSuffix(k, "@"+day) && strings.Contains(k, "@") {
				delete(fs.reset, k)
				changed = true
			}
		}
	}
	if day != "" && len(fs.syncedResets) > 0 {
		for k := range fs.syncedResets {
			if !strings.HasSuffix(k, "@"+day) && strings.Contains(k, "@") {
				delete(fs.syncedResets, k)
			}
		}
	}
	nextGen := fs.gen + 1
	var resetSet map[string]bool
	if len(reset) > 0 {
		resetSet = make(map[string]bool, len(reset))
		if fs.seen == nil {
			fs.seen = make(map[string]int, len(reset)+len(updates))
		}
		if fs.reset == nil {
			fs.reset = make(map[string]uint64, len(reset))
		}
		for _, k := range reset {
			resetSet[k] = true
			fs.reset[k] = nextGen
			fs.seen[k] = updates[k]
			changed = true
		}
	}
	if len(updates) > 0 {
		if fs.seen == nil {
			fs.seen = make(map[string]int, len(updates))
		}
		for k, v := range updates {
			if resetSet[k] {
				continue
			}
			if v > fs.seen[k] {
				fs.seen[k] = v
				changed = true
			}
		}
	}
	if cue != nil && cue.Day != "" && (cue.CueHits != 0 || cue.ObsKept != 0 || cue.ExpandedCueHits != 0 || cue.ExpandedObsKept != 0) {
		fs.unflushedCue = RecordFastCueDayStats(fs.unflushedCue, cue.Day, cue.CueHits, cue.ObsKept, cue.ExpandedCueHits, cue.ExpandedObsKept)
		PruneFastCueTelemetry(fs.unflushedCue, cue.Day)
		fs.unappliedCue = RecordFastCueDayStats(fs.unappliedCue, cue.Day, cue.CueHits, cue.ObsKept, cue.ExpandedCueHits, cue.ExpandedObsKept)
		PruneFastCueTelemetry(fs.unappliedCue, cue.Day)
		changed = true
	}
	if !changed {
		return nil
	}
	fs.gen = nextGen
	if day != "" {
		fs.day = day
	}
	fs.dirtyPrimary = true
	if fs.path == "" {
		return nil
	}
	return writeFastSeenAtomic(fs.path, fastSeenDisk{
		Day:        fs.day,
		Seen:       fs.seen,
		Reset:      sortedResetKeys(fs.reset),
		PendingCue: fs.unflushedCue,
	})
}

func sortedResetKeys(m map[string]uint64) []string {
	if len(m) == 0 {
		return nil
	}
	out := make([]string, 0, len(m))
	for k, g := range m {
		if g > 0 {
			out = append(out, k)
		}
	}
	if len(out) == 0 {
		return nil
	}
	sort.Strings(out)
	return out
}

// FastSeenOverlay returns a snapshot copy of the latest fast-seen cursors and unapplied cue telemetry
// without acquiring Store.mu.
func (s *Store) FastSeenOverlay() (seen map[string]int, unappliedCue map[string]*FastCueDayStats) {
	if s == nil {
		return nil, nil
	}
	fs := s.ensureFastSeenStore()
	fs.mu.Lock()
	defer fs.mu.Unlock()
	if len(fs.seen) > 0 {
		seen = maps.Clone(fs.seen)
	}
	if len(fs.unappliedCue) > 0 {
		unappliedCue = cloneFastCueTelemetry(fs.unappliedCue)
	}
	return seen, unappliedCue
}

// FastSeenSnapshot atomically returns a consistent snapshot of fast-seen cursors, active downward resets
// applicable to a base state snapshotted at baseSaveSeq, and unapplied cue telemetry under a single
// fastSeenStore.mu acquisition (without acquiring Store.mu).
// A key is marked reset if either it has an unsynced downward reset (fs.reset[k] > 0) or its reset synced
// into Store.S at a saveSeq > baseSaveSeq (so a pre-Publish Live.Snapshot still holding the old high cursor
// sees the downward override without a Save-before-Publish gap).
func (s *Store) FastSeenSnapshot(baseSaveSeq uint64) (seen map[string]int, resets map[string]bool, unappliedCue map[string]*FastCueDayStats) {
	if s == nil {
		return nil, nil, nil
	}
	fs := s.ensureFastSeenStore()
	fs.mu.Lock()
	defer fs.mu.Unlock()
	if len(fs.seen) > 0 {
		seen = maps.Clone(fs.seen)
	}
	if len(fs.reset) > 0 || len(fs.syncedResets) > 0 {
		for k, g := range fs.reset {
			if g > 0 {
				if resets == nil {
					resets = make(map[string]bool, len(fs.reset)+len(fs.syncedResets))
				}
				resets[k] = true
			}
		}
		for k, syncedSeq := range fs.syncedResets {
			if syncedSeq > 0 && baseSaveSeq < syncedSeq {
				if resets == nil {
					resets = make(map[string]bool, len(fs.syncedResets))
				}
				resets[k] = true
			}
		}
	}
	if len(fs.unappliedCue) > 0 {
		unappliedCue = cloneFastCueTelemetry(fs.unappliedCue)
	}
	return seen, resets, unappliedCue
}

// FastSeenResets returns a snapshot copy of keys whose fast-seen cursor was reset downward since the last save.
func (s *Store) FastSeenResets() map[string]bool {
	if s == nil {
		return nil
	}
	fs := s.ensureFastSeenStore()
	fs.mu.Lock()
	defer fs.mu.Unlock()
	if len(fs.reset) == 0 {
		return nil
	}
	out := make(map[string]bool, len(fs.reset))
	for k, g := range fs.reset {
		if g > 0 {
			out[k] = true
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// syncFastSeenBeforeSaveLocked merges any pending fast-seen.json cursors and cue telemetry into s.S
// right before state.json is written, returning the fastSeenStore generation captured into s.S.
// Caller MUST hold s.mu. Zero-op when no sidecar updates occurred.
func (s *Store) syncFastSeenBeforeSaveLocked() uint64 {
	if s == nil || s.S == nil {
		return 0
	}
	fs := s.getFastSeenStore()
	if fs == nil {
		return 0
	}
	fs.mu.Lock()
	defer fs.mu.Unlock()
	if !fs.dirtyPrimary && len(fs.reset) == 0 && len(fs.unappliedCue) == 0 {
		return fs.gen
	}
	if fs.day != "" && len(s.S.FastSeen) > 0 {
		for k := range s.S.FastSeen {
			if !strings.HasSuffix(k, "@"+fs.day) && strings.Contains(k, "@") {
				delete(s.S.FastSeen, k)
			}
		}
	}
	if len(fs.seen) > 0 {
		if s.S.FastSeen == nil {
			s.S.FastSeen = make(map[string]int, len(fs.seen))
		}
		for k, v := range fs.seen {
			if v > s.S.FastSeen[k] || fs.reset[k] > 0 {
				s.S.FastSeen[k] = v
			}
		}
	}
	if len(fs.unappliedCue) > 0 {
		latestDay := fs.day
		for day, st := range fs.unappliedCue {
			if st == nil {
				continue
			}
			s.S.FastCueTelemetry = RecordFastCueDayStats(
				s.S.FastCueTelemetry, day,
				st.CueHits, st.ObsKept, st.ExpandedCueHits, st.ExpandedObsKept,
			)
			if day > latestDay {
				latestDay = day
			}
		}
		if latestDay != "" {
			PruneFastCueTelemetry(s.S.FastCueTelemetry, latestDay)
		}
		fs.unappliedCue = nil
	}
	return fs.gen
}

// markFastSeenSyncedAfterSaveLocked clears pending cue deltas and downward resets covered by syncedGen
// strictly after state.json has been durably renamed, and keeps in-memory seen synced with s.S.FastSeen
// without clobbering any concurrent downward reset recorded after syncedGen. Caller MUST hold s.mu.
func (s *Store) markFastSeenSyncedAfterSaveLocked(syncedGen, saveSeq uint64) {
	if s == nil || s.S == nil {
		return
	}
	fs := s.getFastSeenStore()
	if fs == nil {
		return
	}
	fs.mu.Lock()
	defer fs.mu.Unlock()

	hadUnflushedCue := len(fs.unflushedCue) > 0
	clearedReset := false
	for k, rgen := range fs.reset {
		if rgen <= syncedGen {
			delete(fs.reset, k)
			clearedReset = true
			if saveSeq > 0 {
				if fs.syncedResets == nil {
					fs.syncedResets = make(map[string]uint64)
				}
				if saveSeq > fs.syncedResets[k] {
					fs.syncedResets[k] = saveSeq
				}
			}
		}
	}
	if len(fs.reset) == 0 {
		fs.reset = nil
	}
	if len(s.S.FastSeen) > 0 {
		if fs.seen == nil {
			fs.seen = make(map[string]int, len(s.S.FastSeen))
		}
		for k, v := range s.S.FastSeen {
			if fs.reset[k] > syncedGen {
				continue
			}
			if v > fs.seen[k] {
				fs.seen[k] = v
			}
		}
	}
	if len(fs.unappliedCue) > 0 {
		fs.unflushedCue = cloneFastCueTelemetry(fs.unappliedCue)
	} else {
		fs.unflushedCue = nil
	}
	if fs.gen == syncedGen && len(fs.reset) == 0 && len(fs.unappliedCue) == 0 {
		fs.dirtyPrimary = false
	} else {
		fs.dirtyPrimary = true
	}
	if (hadUnflushedCue || clearedReset) && fs.path != "" {
		if len(fs.seen) == 0 && len(fs.reset) == 0 && len(fs.unflushedCue) == 0 {
			if err := os.Remove(fs.path); err != nil && !errors.Is(err, os.ErrNotExist) {
				return
			}
		} else {
			_ = writeFastSeenAtomic(fs.path, fastSeenDisk{
				Day:        fs.day,
				Seen:       fs.seen,
				Reset:      sortedResetKeys(fs.reset),
				PendingCue: fs.unflushedCue,
			})
		}
	}
}

func writeFastSeenAtomic(path string, v fastSeenDisk) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	b = append(b, '\n')
	tmp, err := os.CreateTemp(dir, ".fast-seen-tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	bw := bufio.NewWriterSize(tmp, 16*1024)
	if _, err := bw.Write(b); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := bw.Flush(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	_ = SyncDir(dir)
	return nil
}
