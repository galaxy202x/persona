package main

import (
	"errors"
	"fmt"
	"testing"
	"time"
)

// TestMCPSearchSourceChangeFenceProperty drives the MCP search state machine across deterministic seeds: half of
// the searches change the configured sources while the vector stage is in flight and must be fenced without a
// recorded run, while the rest commit normally against the unchanged sources.
func TestMCPSearchSourceChangeFenceProperty(t *testing.T) {
	const seeds = 16
	queries := []string{"fence alpha", "alpha beta", "fence"}
	var fenced, committed, hookCalls, hookMutations int

	for seed := 0; seed < seeds; seed++ {
		rng := storePropRNG(uint64(seed+1)*0x9e3779b97f4a7c15 | 1)
		dirA, dirB := t.TempDir(), t.TempDir()
		idA := fmt.Sprintf("sess-a-%02d", seed)
		idB := fmt.Sprintf("sess-b-%02d", seed)
		writeSession(t, dirA, idA, "/w/a", "fence alpha beta", "reply alpha", t0)
		writeSession(t, dirB, idB, "/w/b", "fence alpha beta", "reply beta", t0)
		data := t.TempDir()
		s := newStore(data)
		if err := s.update(func(st *State, _ time.Time) error {
			st.SessionDirs = []string{dirA}
			st.Semantic = semanticHash
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		m := &mcpServer{store: s, vec: newVecService()}
		m.vec.configure(data, semanticHash, "", "")
		change := rng.intn(2) == 0
		m.vec.afterCommit = func() {
			hookCalls++
			if !change {
				return
			}
			if err := s.update(func(st *State, _ time.Time) error {
				st.SessionDirs = []string{dirB}
				return nil
			}); err != nil {
				t.Errorf("seed %d: change sources: %v", seed, err)
				return
			}
			hookMutations++
		}

		out, err := m.call("sac_session_search", map[string]any{"query": queries[seed%len(queries)], "scope": "conversation"})
		if change {
			if !errors.Is(err, errSearchSourcesChanged) {
				t.Fatalf("seed %d: source change err = %v, want errSearchSourcesChanged", seed, err)
			}
			if out != nil {
				t.Fatalf("seed %d: fenced search returned a result: %+v", seed, out)
			}
			_ = s.read(func(st *State) {
				if st.LastRun != nil || len(st.History) != 0 {
					t.Errorf("seed %d: fenced search recorded a run: last=%v history=%d", seed, st.LastRun != nil, len(st.History))
				}
				if len(st.SessionDirs) != 1 || st.SessionDirs[0] != dirB {
					t.Errorf("seed %d: sources = %v, want dirB", seed, st.SessionDirs)
				}
			})
			fenced++
			continue
		}
		if err != nil {
			t.Fatalf("seed %d: unchanged search err = %v", seed, err)
		}
		res, ok := out.(*ExecutionResult)
		if !ok || res == nil || res.TotalMatches == 0 || len(res.Hits) == 0 || res.ScannedSessions != 1 {
			t.Fatalf("seed %d: result = %+v", seed, out)
		}
		if res.Hits[0].SessionID != idA {
			t.Fatalf("seed %d: hit session = %q, want %q", seed, res.Hits[0].SessionID, idA)
		}
		committed++
		_ = s.read(func(st *State) {
			if st.LastRun == nil || len(st.History) != 1 {
				t.Errorf("seed %d: committed search not recorded: last=%v history=%d", seed, st.LastRun != nil, len(st.History))
			}
			if st.LastRun != nil && (len(st.LastRun.Hits) == 0 || st.LastRun.Hits[0].SessionID != idA) {
				t.Errorf("seed %d: last run hits = %+v", seed, st.LastRun.Hits)
			}
		})
	}

	if fenced == 0 || committed == 0 || fenced+committed != seeds {
		t.Fatalf("anti-vacuity: fenced=%d committed=%d seeds=%d", fenced, committed, seeds)
	}
	if hookCalls < seeds {
		t.Fatalf("anti-vacuity: vector refresh hook called %d times, want at least %d", hookCalls, seeds)
	}
	if hookMutations == 0 || hookMutations >= seeds {
		t.Fatalf("anti-vacuity: hook mutated sources %d times across %d seeds, want both branches", hookMutations, seeds)
	}
	if fenced != hookMutations {
		t.Fatalf("anti-vacuity: fenced=%d but hook mutated sources %d times", fenced, hookMutations)
	}
}
