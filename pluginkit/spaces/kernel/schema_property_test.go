package kernel

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"strconv"
	"strings"
	"testing"
	"time"
)

type spStats struct {
	typesChecked    int
	entitiesChecked int
	valuesChecked   int
	flowTypes       int
	flowlessTypes   int
	relationValues  int
	rollupProps     int
	invalidRefused  int
}

// spStoredKinds are the kinds whose values are stored (rollups and relations are added explicitly).
var spStoredKinds = []string{KindText, KindNumber, KindBoolean, KindDate, KindEnum, KindURL}

// spExtraProp builds one valid stored property of the given kind.
func spExtraProp(r *rand.Rand, key, kind string) Prop {
	p := Prop{Key: key, Name: "属性" + key, Kind: kind}
	switch kind {
	case KindNumber:
		if r.IntN(2) == 0 {
			p.Unit = "页"
		}
	case KindEnum:
		all := []string{"甲", "乙", "丙"}
		p.Options = append([]string(nil), all[:1+r.IntN(len(all))]...)
	}
	return p
}

// spValue returns a canonical stored value for a stored property.
func spValue(r *rand.Rand, p Prop) any {
	switch p.Kind {
	case KindText:
		return "内容"
	case KindNumber:
		return float64(r.IntN(11) - 5)
	case KindBoolean:
		return r.IntN(2) == 0
	case KindDate:
		return fmt.Sprintf("2026-12-%02d", 1+r.IntN(28))
	case KindEnum:
		return p.Options[r.IntN(len(p.Options))]
	case KindURL:
		return "https://example.com/p" + strconv.Itoa(r.IntN(100))
	}
	return nil
}

// spClone decodes a fresh copy of a base from its canonical JSON bytes.
func spClone(t *testing.T, raw []byte) *Base {
	t.Helper()
	var b Base
	if err := json.Unmarshal(raw, &b); err != nil {
		t.Fatalf("clone base: %v", err)
	}
	return &b
}

// spTypes builds two linked types with flows, stored properties, relations, rollups, cards and views.
func spTypes(r *rand.Rand, seed uint64) []*Type {
	bFlow := genValidFlow(r)
	b := &Type{Key: "b", Name: "乙", Flow: bFlow}
	b.Props = append(b.Props, Prop{Key: "num0", Name: "数", Kind: KindNumber, Unit: "页"})
	for i := 0; i < 1+r.IntN(2); i++ {
		kind := spStoredKinds[(int(seed)+i)%len(spStoredKinds)]
		b.Props = append(b.Props, spExtraProp(r, "x"+strconv.Itoa(i), kind))
	}

	var aFlow []Stage
	if seed%2 == 1 {
		aFlow = genValidFlow(r)
	}
	a := &Type{Key: "a", Name: "甲", Flow: aFlow, Props: []Prop{
		{Key: "rel_b", Name: "关联乙", Kind: KindRelation, Target: "b", Many: true, Back: "甲"},
		{Key: "cnt", Name: "数量", Kind: KindRollup, Via: "rel_b", Op: "count"},
		{Key: "sum_num0", Name: "合计", Kind: KindRollup, Via: "rel_b", Op: "sum", Of: "num0"},
	}}
	for i := 0; i < 1+r.IntN(2); i++ {
		kind := spStoredKinds[(int(seed)+3+i)%len(spStoredKinds)]
		a.Props = append(a.Props, spExtraProp(r, "y"+strconv.Itoa(i), kind))
	}

	for _, ty := range []*Type{b, a} {
		for i := 0; i < 1+r.IntN(2); i++ {
			v := View{Name: "v" + strconv.Itoa(i), Kind: viewKinds[r.IntN(len(viewKinds))]}
			if len(ty.Flow) > 0 && r.IntN(2) == 0 {
				v.Where = append(v.Where, Cond{Field: "status", Op: "eq", Value: ty.Flow[0].Name})
			}
			if len(ty.Flow) > 0 && r.IntN(3) == 0 {
				v.Group = "status"
			}
			if r.IntN(3) == 0 {
				v.Sort = []Order{{By: "title"}}
			}
			ty.Views = append(ty.Views, v)
		}
		for i := range ty.Props {
			if ty.Props[i].Kind == KindText && ty.Card.Lead == "" {
				ty.Card.Lead = ty.Props[i].Key
			}
		}
		for i := range ty.Props {
			p := ty.Props[i]
			if p.Kind == KindRollup || p.Key == ty.Card.Lead {
				continue
			}
			if len(ty.Card.Pills) < 2 {
				ty.Card.Pills = append(ty.Card.Pills, p.Key)
			}
		}
	}
	return []*Type{a, b}
}

// spSpace builds a checked space over the generated types and entities.
func spSpace(t *testing.T, seed uint64) (*Space, spStats) {
	t.Helper()
	r := rand.New(rand.NewPCG(seed, seed*89+13))
	types := spTypes(r, seed)
	a, b := types[0], types[1]
	var stats spStats
	for _, ty := range types {
		if len(ty.Flow) > 0 {
			stats.flowTypes++
		} else {
			stats.flowlessTypes++
		}
		for _, p := range ty.Props {
			if p.Kind == KindRollup {
				stats.rollupProps++
			}
		}
	}
	created := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)
	s := &Space{ID: "main", Name: "示例", Types: types}

	var bIDs []string
	for i := 0; i < 2+r.IntN(3); i++ {
		id := "b" + strconv.Itoa(i)
		bIDs = append(bIDs, id)
		e := &Entity{ID: id, Type: b.Key, Title: "乙" + strconv.Itoa(i), Created: created, Updated: created}
		if len(b.Flow) > 0 {
			e.Status = b.Flow[0].Name
		}
		vals := map[string]any{}
		for _, p := range b.Props {
			if r.IntN(10) < 8 {
				vals[p.Key] = spValue(r, p)
			}
		}
		if len(vals) > 0 {
			e.Values = vals
		}
		s.Entities = append(s.Entities, e)
	}
	for i := 0; i < 2+r.IntN(3); i++ {
		id := "a" + strconv.Itoa(i)
		e := &Entity{ID: id, Type: a.Key, Title: "甲" + strconv.Itoa(i), Created: created, Updated: created}
		if len(a.Flow) > 0 {
			e.Status = a.Flow[0].Name
		}
		vals := map[string]any{}
		if i == 0 || r.IntN(10) < 7 {
			n := 1 + r.IntN(2)
			if n > len(bIDs) {
				n = len(bIDs)
			}
			picked := map[string]bool{}
			var rel []string
			for len(rel) < n {
				choice := bIDs[r.IntN(len(bIDs))]
				if !picked[choice] {
					picked[choice] = true
					rel = append(rel, choice)
				}
			}
			vals["rel_b"] = rel
		}
		for _, p := range a.Props {
			if p.Kind == KindRollup || p.Kind == KindRelation {
				continue
			}
			if r.IntN(10) < 7 {
				vals[p.Key] = spValue(r, p)
			}
		}
		if len(vals) > 0 {
			e.Values = vals
		}
		if i > 0 && r.IntN(2) == 0 {
			e.Origin = "a" + strconv.Itoa(r.IntN(i))
		}
		s.Entities = append(s.Entities, e)
	}
	base := &Base{Format: 1, Seq: uint64(len(s.Entities)), Spaces: []*Space{s}}
	if err := base.Check(); err != nil {
		t.Fatalf("seed %d: generated schema space is invalid: %v", seed, err)
	}
	return s, stats
}

// TestSchemaRoundTripAndValidationProperty checks sixteen generated schemas: Check, JSON round trip, TypeSchema and
// ValuesSchema agreement, and refusal of every targeted invalid mutation.
func TestSchemaRoundTripAndValidationProperty(t *testing.T) {
	const seeds = 16
	var total spStats
	for seed := uint64(1); seed <= seeds; seed++ {
		s, stats := spSpace(t, seed)
		base := &Base{Format: 1, Seq: uint64(len(s.Entities)), Spaces: []*Space{s}}
		raw := propJSON(t, base)
		back := spClone(t, raw)
		if err := back.Check(); err != nil {
			t.Fatalf("seed %d: decoded base invalid: %v", seed, err)
		}
		if got := propJSON(t, back); !bytes.Equal(raw, got) {
			t.Fatalf("seed %d: JSON round trip changed the base", seed)
		}

		tschema := TypeSchema()
		for _, ty := range s.Types {
			if err := validate(tschema, jsonOf(t, ty), "type"); err != nil {
				t.Fatalf("seed %d type %s: TypeSchema rejected it: %v", seed, ty.Key, err)
			}
			total.typesChecked++
		}
		for _, e := range s.Entities {
			ty, ok := s.typeByKey(e.Type)
			if !ok {
				t.Fatalf("seed %d: entity %s has unknown type %s", seed, e.ID, e.Type)
			}
			vals := e.Values
			if vals == nil {
				vals = map[string]any{}
			}
			if err := validate(ValuesSchema(ty), jsonOf(t, vals), "values"); err != nil {
				t.Fatalf("seed %d entity %s: ValuesSchema rejected it: %v", seed, e.ID, err)
			}
			total.entitiesChecked++
			total.valuesChecked += len(e.Values)
			if ids, ok := e.Values["rel_b"].([]string); ok && len(ids) > 0 {
				total.relationValues++
			}
		}
		total.flowTypes += stats.flowTypes
		total.flowlessTypes += stats.flowlessTypes
		total.rollupProps += stats.rollupProps

		// Each mutation breaks exactly one invariant and must be refused.
		firstA := func(b *Base) *Entity {
			for _, e := range b.Spaces[0].Entities {
				if e != nil && e.Type == "a" {
					return e
				}
			}
			t.Fatalf("seed %d: no entity of type a", seed)
			return nil
		}
		invalid := []struct {
			name    string
			mutate  func(b *Base)
			wantErr string
		}{
			{"empty type name", func(b *Base) { b.Spaces[0].Types[0].Name = "" }, ""},
			{"bad prop key", func(b *Base) { b.Spaces[0].Types[0].Props[0].Key = "Bad" }, ""},
			{"builtin prop key", func(b *Base) { b.Spaces[0].Types[0].Props[0].Key = "title" }, ""},
			{"unknown prop kind", func(b *Base) { b.Spaces[0].Types[0].Props[0].Kind = "bogus" }, ""},
			{"duplicate prop key", func(b *Base) { b.Spaces[0].Types[0].Props[1].Key = b.Spaces[0].Types[0].Props[0].Key }, ""},
			{"unknown stage phase", func(b *Base) { b.Spaces[0].Types[1].Flow[0].Phase = "later" }, ""},
			{"duplicate stage name", func(b *Base) { b.Spaces[0].Types[1].Flow[1].Name = b.Spaces[0].Types[1].Flow[0].Name }, ""},
			{"unknown view kind", func(b *Base) { b.Spaces[0].Types[0].Views[0].Kind = "map" }, ""},
			{"card lead missing", func(b *Base) { b.Spaces[0].Types[0].Card.Lead = "nope" }, ""},
			{"bad entity status", func(b *Base) { b.Spaces[0].Entities[0].Status = "不存在" }, ""},
			{"padded entity title", func(b *Base) { b.Spaces[0].Entities[0].Title = " 甲 " }, ""},
			{"unknown value key", func(b *Base) {
				if b.Spaces[0].Entities[0].Values == nil {
					b.Spaces[0].Entities[0].Values = map[string]any{}
				}
				b.Spaces[0].Entities[0].Values["nope"] = "x"
			}, ""},
			{"stored rollup value", func(b *Base) {
				e := firstA(b)
				if e.Values == nil {
					e.Values = map[string]any{}
				}
				e.Values["cnt"] = 1.0
			}, "汇总「数量」不能存储值"},
			{"dangling relation", func(b *Base) {
				e := firstA(b)
				if e.Values == nil {
					e.Values = map[string]any{}
				}
				e.Values["rel_b"] = []any{"missing"}
			}, "关联的记录不存在或类型不对"},
			{"self typed relation", func(b *Base) {
				e := firstA(b)
				if e.Values == nil {
					e.Values = map[string]any{}
				}
				e.Values["rel_b"] = []any{e.ID}
			}, "不能关联它自己"},
		}
		for _, tc := range invalid {
			c := spClone(t, raw)
			tc.mutate(c)
			err := c.Check()
			if err == nil {
				t.Fatalf("seed %d mutation %s was accepted", seed, tc.name)
			}
			if tc.wantErr != "" {
				if !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("seed %d mutation %s: error = %v, want it to name %q", seed, tc.name, err, tc.wantErr)
				}
				if strings.Contains(err.Error(), "没有属性") {
					t.Fatalf("seed %d mutation %s: error = %v hit the unknown value key branch", seed, tc.name, err)
				}
			}
			total.invalidRefused++
		}
	}

	if total.typesChecked != seeds*2 || total.entitiesChecked < 64 || total.valuesChecked < 100 ||
		total.flowTypes < 8 || total.flowlessTypes < 8 || total.relationValues < 16 ||
		total.rollupProps < 32 || total.invalidRefused < seeds*15 {
		t.Fatalf("anti-vacuity gate failed: %+v", total)
	}
}
