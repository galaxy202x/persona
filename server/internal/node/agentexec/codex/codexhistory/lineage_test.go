package codexhistory_test

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhistory"
	"pgregory.net/rapid"
)

func writeSegmentRollout(t testing.TB, path, baseThread string, baseEnd int64) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	var line string
	if baseThread == "" {
		line = `{"type":"session_meta","payload":{"id":"root"}}` + "\n"
	} else {
		line = fmt.Sprintf(`{"type":"session_meta","payload":{"history_base":{"thread_id":%q,"end_ordinal_exclusive":%d}}}`+"\n", baseThread, baseEnd)
	}
	if err := os.WriteFile(path, []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestSegmentsRejectsCycleWhenBaseRolloutMissing(t *testing.T) {
	t.Parallel()

	home := t.TempDir()
	const idA = "019a0000-0000-7000-8000-0000000000a1"
	const idB = "019a0000-0000-7000-8000-0000000000b2"
	dayDir := filepath.Join(home, "sessions", "2026", "12", "27")

	// Self-cycle whose own rollout is not under sessions/archived_sessions (glob finds nothing).
	selfPath := filepath.Join(t.TempDir(), "rollout-2026-12-27T10-00-00-"+idA+".jsonl")
	writeSegmentRollout(t, selfPath, idA, 3)
	if segs, err := codexhistory.Segments(home, codexhistory.Thread{
		ID: idA, Paginated: true, RolloutPath: selfPath,
	}, plainRolloutOpener); err == nil {
		t.Fatalf("self-cycle with missing glob target succeeded: %+v", segs)
	}

	// 2-hop cycle: tip B (outside home glob) -> base A (in home) -> B (not found by glob).
	pathA := filepath.Join(dayDir, "rollout-2026-12-27T10-00-00-"+idA+".jsonl")
	writeSegmentRollout(t, pathA, idB, 2)
	tipB := filepath.Join(t.TempDir(), "rollout-2026-12-27T10-01-00-"+idA+"_"+idB+".jsonl")
	writeSegmentRollout(t, tipB, idA, 5)
	if segs, err := codexhistory.Segments(home, codexhistory.Thread{
		ID: idB, Paginated: true, RolloutPath: tipB,
	}, plainRolloutOpener); err == nil {
		t.Fatalf("2-hop cycle with missing glob target succeeded: %+v", segs)
	}
}

func TestSegmentsEscapesGlobMetaAndHandlesMultiSegmentContinuation(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	home := filepath.Join(root, "home[1]", ".codex")
	dayDir := filepath.Join(home, "sessions", "2026", "12", "27")
	const idA = "019a0000-0000-7000-8000-000000000101"
	const idB = "019a0000-0000-7000-8000-000000000102"
	const idC = "019a0000-0000-7000-8000-000000000103"

	pathA := filepath.Join(dayDir, "rollout-2026-12-27T10-00-00-"+idA+".jsonl")
	pathB := filepath.Join(dayDir, "rollout-2026-12-27T10-05-00-"+idA+"_"+idB+".jsonl")
	pathC := filepath.Join(dayDir, "rollout-2026-12-27T10-10-00-"+idA+"_"+idB+"_"+idC+".jsonl")

	writeSegmentRollout(t, pathA, "", 0)
	writeSegmentRollout(t, pathB, idA, 4)
	writeSegmentRollout(t, pathC, idB, 7)

	segs, err := codexhistory.Segments(home, codexhistory.Thread{
		ID: idC, Paginated: true, RolloutPath: pathC,
	}, plainRolloutOpener)
	if err != nil {
		t.Fatalf("Segments in glob-meta home failed: %v", err)
	}
	if len(segs) != 3 || segs[0].ID != idA || segs[1].ID != idB || segs[2].ID != idC {
		t.Fatalf("Segments = %+v, want [%s, %s, %s]", segs, idA, idB, idC)
	}
	if segs[0].End == nil || *segs[0].End != 4 || segs[1].End == nil || *segs[1].End != 7 || segs[2].End != nil {
		t.Fatalf("unexpected segment end ordinals: %+v", segs)
	}
}

func TestSegmentsNilOpenerDefaultsToPlain(t *testing.T) {
	t.Parallel()

	home := t.TempDir()
	dayDir := filepath.Join(home, "sessions", "2026", "12", "27")
	const idA = "019a0000-0000-7000-8000-000000000111"
	const idB = "019a0000-0000-7000-8000-000000000112"

	pathA := filepath.Join(dayDir, "rollout-2026-12-27T10-00-00-"+idA+".jsonl")
	pathB := filepath.Join(dayDir, "rollout-2026-12-27T10-05-00-"+idA+"_"+idB+".jsonl")
	writeSegmentRollout(t, pathA, "", 0)
	writeSegmentRollout(t, pathB, idA, 6)

	segs, err := codexhistory.Segments(home, codexhistory.Thread{
		ID: idB, Paginated: true, RolloutPath: pathB,
	}, nil)
	if err != nil {
		t.Fatalf("Segments with nil opener failed: %v", err)
	}
	if len(segs) != 2 || segs[0].ID != idA || segs[1].ID != idB {
		t.Fatalf("Segments = %+v, want [%s, %s]", segs, idA, idB)
	}
}

func TestSegmentsIgnoresDecoyFilenameContainingBaseID(t *testing.T) {
	t.Parallel()

	home := t.TempDir()
	dayDir := filepath.Join(home, "sessions", "2026", "12", "27")
	const idBase = "019a0000-0000-7000-8000-000000000201"
	const idTip = "019a0000-0000-7000-8000-000000000202"
	const idOther = "019a0000-0000-7000-8000-000000000203"

	// Decoy matches rollout-*<idBase>.jsonl* and has valid RolloutID (<idOther>), but its segment ID is idOther.
	decoy := filepath.Join(dayDir, "rollout-2026-12-27T10-00-00-"+idBase+".jsonl-"+idOther+".jsonl")
	writeSegmentRollout(t, decoy, "", 0)

	tip := filepath.Join(dayDir, "rollout-2026-12-27T10-05-00-"+idBase+"_"+idTip+".jsonl")
	writeSegmentRollout(t, tip, idBase, 3)

	segs, err := codexhistory.Segments(home, codexhistory.Thread{
		ID: idTip, Paginated: true, RolloutPath: tip,
	}, plainRolloutOpener)
	if err != nil {
		t.Fatalf("Segments failed: %v", err)
	}
	// Because the real base file is absent and the decoy must be ignored, Segments must fall back to the removed-base prefix (idBase), never idOther.
	if len(segs) != 2 || segs[0].ID != idBase || segs[1].ID != idTip {
		t.Fatalf("Segments = %+v, want [%s, %s]", segs, idBase, idTip)
	}
	if segs[0].End == nil || *segs[0].End != 3 {
		t.Fatalf("base end = %v, want 3", segs[0].End)
	}
}

func TestRapidSegmentsLineageInvariants(t *testing.T) {
	t.Parallel()

	rapid.Check(t, func(rt *rapid.T) {
		n := rapid.IntRange(1, 5).Draw(rt, "segments")
		metaHome := rapid.Bool().Draw(rt, "metaHome")
		missingRoot := n > 1 && rapid.Bool().Draw(rt, "missingRoot")
		injectCycle := rapid.Bool().Draw(rt, "injectCycle")

		root := t.TempDir()
		home := filepath.Join(root, ".codex")
		if metaHome {
			home = filepath.Join(root, "ws[0]", ".codex")
		}
		dayDir := filepath.Join(home, "sessions", "2026", "12", "27")

		ids := make([]string, n)
		ends := make([]int64, n)
		for i := 0; i < n; i++ {
			ids[i] = fmt.Sprintf("019a0000-0000-7000-8000-%012x", i+1)
			ends[i] = int64(rapid.IntRange(0, 50).Draw(rt, fmt.Sprintf("end_%d", i)))
		}
		var tipPath string
		chainPrefix := ""
		for i := 0; i < n; i++ {
			if i == 0 {
				chainPrefix = ids[0]
			} else {
				chainPrefix += "_" + ids[i]
			}
			if i == 0 && missingRoot {
				continue
			}
			p := filepath.Join(dayDir, fmt.Sprintf("rollout-2026-12-27T10-%02d-00-%s.jsonl", i, chainPrefix))
			if i == 0 {
				if injectCycle {
					target := ids[rapid.IntRange(0, n-1).Draw(rt, "cycleTarget")]
					writeSegmentRollout(t, p, target, ends[0])
				} else {
					writeSegmentRollout(t, p, "", 0)
				}
			} else {
				if injectCycle && missingRoot && i == 1 {
					target := ids[rapid.IntRange(1, n-1).Draw(rt, "cycleTargetMissingRoot")]
					writeSegmentRollout(t, p, target, ends[i-1])
				} else {
					writeSegmentRollout(t, p, ids[i-1], ends[i-1])
				}
			}
			if i == n-1 {
				tipPath = p
			}
		}

		segs, err := codexhistory.Segments(home, codexhistory.Thread{
			ID: ids[n-1], Paginated: true, RolloutPath: tipPath,
		}, nil)
		if injectCycle {
			if err == nil {
				rt.Fatalf("expected cycle error, got %+v", segs)
			}
			return
		}
		if err != nil {
			rt.Fatalf("unexpected error: %v", err)
		}
		if len(segs) != n {
			rt.Fatalf("len(segs) = %d, want %d", len(segs), n)
		}
		for i := 0; i < n; i++ {
			if segs[i].ID != ids[i] {
				rt.Fatalf("segs[%d].ID = %s, want %s", i, segs[i].ID, ids[i])
			}
			if i < n-1 {
				if segs[i].End == nil || *segs[i].End != ends[i] {
					rt.Fatalf("segs[%d].End = %v, want %d", i, segs[i].End, ends[i])
				}
			} else if segs[i].End != nil {
				rt.Fatalf("tip segs[%d].End = %v, want nil", i, segs[i].End)
			}
		}
	})
}
