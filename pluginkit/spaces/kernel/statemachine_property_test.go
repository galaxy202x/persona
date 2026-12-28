package kernel

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
)

// smStats counts what the state machine property test actually exercised. The final thresholds make a vacuous pass
// impossible.
type smStats struct {
	ops           int
	createsOK     int
	movesOK       int
	movesRefused  int
	valueChanges  int
	derivesOK     int
	dropsOK       int
	typeAddsOK    int
	typeDropsOK   int
	spacesOK      int
	refusals      int
	checkedStates int
}

// smEntity picks an entity of the space, or nil when the space is empty.
func smEntity(s *Space, r *rand.Rand) *Entity {
	var list []*Entity
	for _, e := range s.Entities {
		if e != nil {
			list = append(list, e)
		}
	}
	if len(list) == 0 {
		return nil
	}
	return list[r.IntN(len(list))]
}

// smValue returns a valid canonical value for a stored property, when one can be built from the current space.
func smValue(s *Space, self *Entity, t *Type, p Prop) (any, bool) {
	switch p.Kind {
	case KindText:
		return "值", true
	case KindNumber:
		return 3.5, true
	case KindBoolean:
		return true, true
	case KindDate:
		return "2026-12-31", true
	case KindEnum:
		if len(p.Options) == 0 {
			return nil, false
		}
		return p.Options[0], true
	case KindURL:
		return "https://example.com/x", true
	case KindRelation:
		for _, x := range s.Entities {
			if x != nil && x.Type == p.Target && (self == nil || x.ID != self.ID) {
				return []any{x.ID}, true
			}
		}
		return nil, false
	}
	return nil, false
}

// smIllegalStage returns a stage of the flow that is neither cur nor reachable from cur, when one exists.
func smIllegalStage(t *Type, cur string) (string, bool) {
	moves := t.Moves(cur)
	for _, st := range t.Flow {
		if st.Name != cur && !slices.Contains(moves, st.Name) {
			return st.Name, true
		}
	}
	return "", false
}

// smCheckState verifies model invariants over the live base: every status belongs to its type's flow, ids are unique,
// and the counter never goes backwards.
func smCheckState(t *testing.T, seed uint64, step int, b *Base, issued map[string]bool, lastSeq uint64) {
	t.Helper()
	if b.Seq < lastSeq {
		t.Fatalf("seed %d step %d: seq went backwards from %d to %d", seed, step, lastSeq, b.Seq)
	}
	seen := map[string]bool{}
	for _, s := range b.Spaces {
		for _, e := range s.Entities {
			if e == nil {
				continue
			}
			if seen[e.ID] {
				t.Fatalf("seed %d step %d: duplicate entity id %q", seed, step, e.ID)
			}
			seen[e.ID] = true
			if !issued[e.ID] {
				t.Fatalf("seed %d step %d: entity id %q was never issued", seed, step, e.ID)
			}
			ty, ok := s.typeByKey(e.Type)
			if !ok {
				t.Fatalf("seed %d step %d: entity %q has unknown type %q", seed, step, e.ID, e.Type)
			}
			if len(ty.Flow) == 0 {
				if e.Status != "" {
					t.Fatalf("seed %d step %d: entity %q of flowless type has status %q", seed, step, e.ID, e.Status)
				}
			} else if _, ok := ty.Stage(e.Status); !ok {
				t.Fatalf("seed %d step %d: entity %q has status %q outside its flow", seed, step, e.ID, e.Status)
			}
		}
	}
}

// smRoundTrip verifies that a checked base encodes and decodes to the same canonical bytes.
func smRoundTrip(t *testing.T, seed uint64, step int, b *Base) {
	t.Helper()
	raw := propJSON(t, b)
	var back Base
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatalf("seed %d step %d: decode: %v", seed, step, err)
	}
	if err := back.Check(); err != nil {
		t.Fatalf("seed %d step %d: decoded base invalid: %v", seed, step, err)
	}
	if got := propJSON(t, &back); !bytes.Equal(raw, got) {
		t.Fatalf("seed %d step %d: JSON round trip is not stable", seed, step)
	}
}

// TestStateMachineReferenceModelProperty drives sixteen seeds of bounded random edits through the public edit API.
// Every successful operation must leave a valid base matching the reference model; every refused operation must leave
// the base byte-for-byte unchanged and must not advance the id counter.
func TestStateMachineReferenceModelProperty(t *testing.T) {
	const seeds = 16
	const opsPerSeed = 80
	var stats smStats
	for seed := uint64(1); seed <= seeds; seed++ {
		r := rand.New(rand.NewPCG(seed, seed*97+11))
		b := &Base{Format: 1, Seq: 10, Spaces: []*Space{sampleSpace()}}
		if err := b.Check(); err != nil {
			t.Fatalf("seed %d: fixture invalid: %v", seed, err)
		}
		issued := map[string]bool{}
		for _, s := range b.Spaces {
			for _, e := range s.Entities {
				if e != nil {
					issued[e.ID] = true
				}
			}
		}
		spaceN, tmpN := 0, 0
		for step := 0; step < opsPerSeed; step++ {
			stats.ops++
			s := b.Spaces[0]
			before := propJSON(t, b)
			prevSeq := b.Seq
			lastSeq := b.Seq
			op := r.IntN(10)
			if op == 8 && len(s.Entities) <= 2 {
				op = 0
			}
			if (op == 3 || op == 4 || op == 5 || op == 8) && smEntity(s, r) == nil {
				op = 0
			}

			var (
				err  error
				desc string
			)
			switch op {
			case 0, 1, 2: // create an entity, sometimes with an invalid title
				ty := s.Types[r.IntN(len(s.Types))]
				title := fmt.Sprintf("记录%d", step)
				switch r.IntN(5) {
				case 0:
					title = "   "
				case 1:
					title = strings.Repeat("字", MaxTitle+1)
				}
				in := EntityInput{Type: ty.Key, Title: strp(title)}
				if r.IntN(4) == 0 {
					in.Values = map[string]any{"nope": 1}
				}
				var e *Entity
				e, err = s.PutEntity(b, in, propNow)
				desc = "create"
				if err == nil {
					if strings.TrimSpace(title) == "" || len([]rune(title)) > MaxTitle || in.Values != nil {
						t.Fatalf("seed %d step %d: invalid create succeeded: %+v", seed, step, in)
					}
					if e.ID != entityID(prevSeq+1) || b.Seq != prevSeq+1 {
						t.Fatalf("seed %d step %d: created %s at seq %d (was %d)", seed, step, e.ID, b.Seq, prevSeq)
					}
					if issued[e.ID] {
						t.Fatalf("seed %d step %d: entity id %q was reused", seed, step, e.ID)
					}
					issued[e.ID] = true
					wantStatus := ""
					if len(ty.Flow) > 0 {
						wantStatus = ty.Flow[0].Name
					}
					if e.Status != wantStatus || e.Title != strings.TrimSpace(title) {
						t.Fatalf("seed %d step %d: created %+v, want status %q title %q", seed, step, e, wantStatus, strings.TrimSpace(title))
					}
					stats.createsOK++
				}
			case 3, 4: // change a status, sometimes deliberately to an illegal stage
				e := smEntity(s, r)
				ty, ok := s.typeByKey(e.Type)
				if !ok || len(ty.Flow) == 0 {
					// Pick an entity of a type with a flow when possible.
					var found *Entity
					for _, x := range s.Entities {
						if x == nil {
							continue
						}
						if tx, ok := s.typeByKey(x.Type); ok && len(tx.Flow) > 0 {
							found = x
							break
						}
					}
					if found == nil {
						op = -1
						break
					}
					e, ty = found, func() *Type { tx, _ := s.typeByKey(found.Type); return tx }()
				}
				cur := e.Status
				to := ty.Flow[r.IntN(len(ty.Flow))].Name
				if r.IntN(5) < 2 {
					if bad, ok := smIllegalStage(ty, cur); ok {
						to = bad
					}
				}
				legal := to == cur || slices.Contains(ty.Moves(cur), to)
				_, err = s.PutEntity(b, EntityInput{ID: e.ID, Status: strp(to)}, propNow)
				desc = "move"
				if err == nil {
					if !legal {
						t.Fatalf("seed %d step %d: illegal move %q->%q succeeded", seed, step, cur, to)
					}
					got := s.entity(e.ID)
					if got == nil || got.Status != to {
						t.Fatalf("seed %d step %d: status after move = %+v, want %q", seed, step, got, to)
					}
					stats.movesOK++
				} else {
					if legal {
						t.Fatalf("seed %d step %d: legal move %q->%q refused: %v", seed, step, cur, to, err)
					}
					if got := s.entity(e.ID); got == nil || got.Status != cur {
						t.Fatalf("seed %d step %d: refused move changed status to %+v", seed, step, got)
					}
					stats.movesRefused++
				}
			case 5: // change a title or a value, valid or invalid
				e := smEntity(s, r)
				ty, ok := s.typeByKey(e.Type)
				if !ok {
					op = -1
					break
				}
				in := EntityInput{ID: e.ID}
				switch r.IntN(4) {
				case 0:
					in.Title = strp("  ")
				case 1:
					in.Values = map[string]any{"nope": 1}
				case 2:
					in.Title = strp("改" + fmt.Sprint(step))
				default:
					var set bool
					for _, p := range ty.Props {
						if v, ok := smValue(s, e, ty, p); ok {
							in.Values = map[string]any{p.Key: v}
							set = true
							break
						}
					}
					if !set {
						in.Title = strp("改" + fmt.Sprint(step))
					}
				}
				_, err = s.PutEntity(b, in, propNow)
				desc = "value"
				if err == nil {
					stats.valueChanges++
				}
			case 6, 7: // derive an entity
				src := smEntity(s, r)
				typ := s.Types[r.IntN(len(s.Types))].Key
				id := src.ID
				if r.IntN(10) == 0 {
					typ = "nope"
				} else if r.IntN(10) == 0 {
					id = "missing"
				}
				var e *Entity
				e, err = s.Derive(b, id, typ, "", propNow)
				desc = "derive"
				if err == nil {
					if e.ID != entityID(prevSeq+1) || b.Seq != prevSeq+1 {
						t.Fatalf("seed %d step %d: derived %s at seq %d (was %d)", seed, step, e.ID, b.Seq, prevSeq)
					}
					if issued[e.ID] {
						t.Fatalf("seed %d step %d: derived id %q was reused", seed, step, e.ID)
					}
					issued[e.ID] = true
					if e.Origin != src.ID {
						t.Fatalf("seed %d step %d: derived origin = %q, want %q", seed, step, e.Origin, src.ID)
					}
					stats.derivesOK++
				}
			case 8: // drop an entity
				e := smEntity(s, r)
				id := e.ID
				if r.IntN(8) == 0 {
					id = "missing"
				}
				_, err = s.Drop(id)
				desc = "drop"
				if err == nil {
					if s.entity(id) != nil {
						t.Fatalf("seed %d step %d: dropped entity %q is still present", seed, step, id)
					}
					stats.dropsOK++
				}
			default: // type lifecycle or space creation
				if r.IntN(2) == 0 {
					tmpN++
					key := fmt.Sprintf("tmp%d", tmpN)
					desc = "type"
					if r.IntN(4) == 0 {
						err = s.PutType(Type{Key: key, Name: ""}, propNow)
					} else {
						err = s.PutType(Type{Key: key, Name: "临时", Flow: genValidFlow(r),
							Props: []Prop{{Key: "note", Name: "备注", Kind: KindText}}}, propNow)
						if err == nil {
							stats.typeAddsOK++
							err = s.DropType(key)
							if err == nil {
								stats.typeDropsOK++
								if _, ok := s.typeByKey(key); ok {
									t.Fatalf("seed %d step %d: dropped type %q is still present", seed, step, key)
								}
							}
						}
					}
				} else {
					spaceN++
					desc = "space"
					name := "空间"
					if r.IntN(4) == 0 {
						name = ""
					}
					_, err = b.PutSpace(SpaceInput{ID: fmt.Sprintf("sp%d", spaceN), Name: strp(name)})
					if err == nil {
						stats.spacesOK++
					}
				}
			}
			if op == -1 {
				continue
			}
			if err != nil {
				stats.refusals++
				if got := propJSON(t, b); !bytes.Equal(before, got) {
					t.Fatalf("seed %d step %d (%s): refused operation changed the base", seed, step, desc)
				}
				if b.Seq != prevSeq {
					t.Fatalf("seed %d step %d (%s): refused operation advanced seq from %d to %d", seed, step, desc, prevSeq, b.Seq)
				}
				continue
			}
			if err := b.Check(); err != nil {
				t.Fatalf("seed %d step %d (%s): successful operation left an invalid base: %v", seed, step, desc, err)
			}
			smCheckState(t, seed, step, b, issued, lastSeq)
			smRoundTrip(t, seed, step, b)
			stats.checkedStates++
		}
	}

	if stats.ops < seeds*opsPerSeed || stats.checkedStates < 400 ||
		stats.createsOK < 100 || stats.movesOK < 100 || stats.movesRefused < 60 ||
		stats.valueChanges < 20 || stats.derivesOK < 60 || stats.dropsOK < 40 ||
		stats.typeAddsOK < 30 || stats.typeDropsOK < 30 || stats.spacesOK < 30 ||
		stats.refusals < 200 {
		t.Fatalf("anti-vacuity gate failed: %+v", stats)
	}
}
