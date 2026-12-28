package kernel

import (
	"bytes"
	"slices"
	"strings"
	"testing"
	"time"
)

// TestRefusedMutationsLeaveStateUnchanged checks that every refused edit is all-or-nothing: the whole base and the
// id counter stay byte-for-byte as they were.
func TestRefusedMutationsLeaveStateUnchanged(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(t *testing.T, b *Base) error
	}{
		{"space create without name", func(t *testing.T, b *Base) error {
			_, err := b.PutSpace(SpaceInput{ID: "new"})
			return err
		}},
		{"space create with bad id", func(t *testing.T, b *Base) error {
			_, err := b.PutSpace(SpaceInput{ID: "Bad Id", Name: strp("x")})
			return err
		}},
		{"space change to empty name", func(t *testing.T, b *Base) error {
			_, err := b.PutSpace(SpaceInput{ID: "main", Name: strp("")})
			return err
		}},
		{"space change to long about", func(t *testing.T, b *Base) error {
			_, err := b.PutSpace(SpaceInput{ID: "main", About: strp(strings.Repeat("字", MaxAbout+1))})
			return err
		}},
		{"type add with bad key", func(t *testing.T, b *Base) error {
			return b.Spaces[0].PutType(Type{Key: "Bad", Name: "类"}, editNow)
		}},
		{"type add with unknown kind", func(t *testing.T, b *Base) error {
			return b.Spaces[0].PutType(Type{Key: "newt", Name: "类",
				Props: []Prop{{Key: "x", Name: "x", Kind: "bogus"}}}, editNow)
		}},
		{"type replace with bad card lead", func(t *testing.T, b *Base) error {
			s := b.Spaces[0]
			c := typeCopy(t, s, "note")
			c.Card.Lead = "nope"
			return s.PutType(c, editNow)
		}},
		{"type replace with bad view condition", func(t *testing.T, b *Base) error {
			s := b.Spaces[0]
			c := typeCopy(t, s, "task")
			c.Views = []View{{Name: "错", Kind: "list", Lens: Lens{
				Where: []Cond{{Field: "status", Op: "eq", Value: "不存在"}}}}}
			return s.PutType(c, editNow)
		}},
		{"type replace whose migration fails", func(t *testing.T, b *Base) error {
			s := b.Spaces[0]
			c := typeCopy(t, s, "task")
			c.Flow = []Stage{{Name: "待办", Phase: Todo}, {Name: "完成", Phase: Done}, {Name: "取消", Phase: Dropped}}
			return s.PutType(c, editNow)
		}},
		{"drop referenced type", func(t *testing.T, b *Base) error {
			return b.Spaces[0].DropType("task")
		}},
		{"entity create with blank title", func(t *testing.T, b *Base) error {
			_, err := b.Spaces[0].PutEntity(b, EntityInput{Type: "task", Title: strp("  ")}, editNow)
			return err
		}},
		{"entity create with unknown status", func(t *testing.T, b *Base) error {
			_, err := b.Spaces[0].PutEntity(b, EntityInput{Type: "task", Title: strp("x"), Status: strp("乱")}, editNow)
			return err
		}},
		{"entity create with unknown value key", func(t *testing.T, b *Base) error {
			_, err := b.Spaces[0].PutEntity(b, EntityInput{Type: "task", Title: strp("x"),
				Values: map[string]any{"nope": 1}}, editNow)
			return err
		}},
		{"entity create with relation of the wrong type", func(t *testing.T, b *Base) error {
			_, err := b.Spaces[0].PutEntity(b, EntityInput{Type: "task", Title: strp("x"),
				Values: map[string]any{"goal": "n1"}}, editNow)
			return err
		}},
		{"entity create storing a rollup", func(t *testing.T, b *Base) error {
			_, err := b.Spaces[0].PutEntity(b, EntityInput{Type: "goal", Title: strp("x"),
				Values: map[string]any{"tasks": 3.0}}, editNow)
			return err
		}},
		{"entity create over the relation limit", func(t *testing.T, b *Base) error {
			_, err := b.Spaces[0].PutEntity(b, EntityInput{Type: "task", Title: strp("x"),
				Values: map[string]any{"blocked_by": manyIDsX(MaxTargets + 1)}}, editNow)
			return err
		}},
		{"entity change of an unknown id", func(t *testing.T, b *Base) error {
			_, err := b.Spaces[0].PutEntity(b, EntityInput{ID: "zz", Title: strp("x")}, editNow)
			return err
		}},
		{"entity change of the type", func(t *testing.T, b *Base) error {
			_, err := b.Spaces[0].PutEntity(b, EntityInput{ID: "t1", Type: "goal"}, editNow)
			return err
		}},
		{"entity change with an illegal move", func(t *testing.T, b *Base) error {
			_, err := b.Spaces[0].PutEntity(b, EntityInput{ID: "t5", Status: strp("完成")}, editNow)
			return err
		}},
		{"entity change with a malformed value", func(t *testing.T, b *Base) error {
			_, err := b.Spaces[0].PutEntity(b, EntityInput{ID: "t2",
				Values: map[string]any{"effort": "很多"}}, editNow)
			return err
		}},
		{"entity change to a blank title", func(t *testing.T, b *Base) error {
			_, err := b.Spaces[0].PutEntity(b, EntityInput{ID: "t4", Title: strp(" ")}, editNow)
			return err
		}},
		{"derive from an unknown source", func(t *testing.T, b *Base) error {
			_, err := b.Spaces[0].Derive(b, "zz", "task", "", editNow)
			return err
		}},
		{"derive into an unknown type", func(t *testing.T, b *Base) error {
			_, err := b.Spaces[0].Derive(b, "t1", "nope", "", editNow)
			return err
		}},
		{"drop an unknown entity", func(t *testing.T, b *Base) error {
			_, err := b.Spaces[0].Drop("zz")
			return err
		}},
		{"drop an unknown space", func(t *testing.T, b *Base) error {
			return b.DropSpace("nope")
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			b := sampleBase(t)
			before := propJSON(t, b)
			seq := b.Seq
			if err := tc.mutate(t, b); err == nil {
				t.Fatalf("mutation was accepted")
			}
			if got := propJSON(t, b); !bytes.Equal(before, got) {
				t.Fatalf("refused mutation changed the base")
			}
			if b.Seq != seq {
				t.Fatalf("refused mutation advanced seq from %d to %d", seq, b.Seq)
			}
		})
	}
}

// TestTypeMigrationFailureLeavesEarlierEntitiesUntouched builds a migration where the first entity converts and the
// second fails: the whole replacement must fail without touching the first entity or its timestamp.
func TestTypeMigrationFailureLeavesEarlierEntitiesUntouched(t *testing.T) {
	created := time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC)
	b := &Base{Format: 1, Seq: 2, Spaces: []*Space{{
		ID: "main", Name: "空间",
		Types: []*Type{{Key: "item", Name: "条目",
			Props: []Prop{{Key: "code", Name: "代号", Kind: KindText}}}},
		Entities: []*Entity{
			{ID: "e1", Type: "item", Title: "一", Values: map[string]any{"code": "12"}, Created: created, Updated: created},
			{ID: "e2", Type: "item", Title: "二", Values: map[string]any{"code": "abc"}, Created: created, Updated: created},
		},
	}}}
	if err := b.Check(); err != nil {
		t.Fatalf("fixture invalid: %v", err)
	}
	before := propJSON(t, b)
	s := b.Spaces[0]
	nt := *s.Types[0]
	nt.Props = slices.Clone(nt.Props)
	nt.Props[0].Kind = KindNumber
	err := s.PutType(nt, editNow)
	if err == nil || !strings.Contains(err.Error(), "二") {
		t.Fatalf("migration failure = %v, want a refusal naming 二", err)
	}
	if got := propJSON(t, b); !bytes.Equal(before, got) {
		t.Fatal("failed migration changed the base")
	}
	e1 := s.entity("e1")
	if got, ok := e1.Values["code"].(string); !ok || got != "12" {
		t.Fatalf("first entity was partially migrated: %#v", e1.Values["code"])
	}
	if !e1.Updated.Equal(created) {
		t.Fatalf("first entity timestamp changed to %v", e1.Updated)
	}
	if s.Types[0].Props[0].Kind != KindText {
		t.Fatalf("type was partially replaced: %q", s.Types[0].Props[0].Kind)
	}

	// With the failing entity removed, the same migration succeeds and only the changed entity is touched.
	if _, err := s.Drop("e2"); err != nil {
		t.Fatal(err)
	}
	if err := s.PutType(nt, editNow); err != nil {
		t.Fatalf("migration without the failing entity: %v", err)
	}
	if got := s.entity("e1").Values["code"]; got != 12.0 {
		t.Fatalf("migrated value = %#v, want 12", got)
	}
	if !s.entity("e1").Updated.Equal(editNow) {
		t.Fatalf("migrated entity timestamp = %v, want %v", s.entity("e1").Updated, editNow)
	}
}
