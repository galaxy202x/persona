package kernel

import (
	"fmt"
	"math"
	"strings"
	"testing"
)

// boundsSpace wraps a space in a format-1 base for Check.
func boundsSpace(s *Space) *Base { return &Base{Format: 1, Spaces: []*Space{s}} }

// boundsTextProps returns n distinct valid text properties p0..p{n-1}.
func boundsTextProps(n int) []Prop {
	out := make([]Prop, 0, n)
	for i := 0; i < n; i++ {
		out = append(out, Prop{Key: fmt.Sprintf("p%d", i), Name: "属性", Kind: KindText})
	}
	return out
}

// TestBoundsAcceptExactLimits verifies that every documented limit accepts its exact maximum and refuses one more.
func TestBoundsAcceptExactLimits(t *testing.T) {
	t.Run("space name and about", func(t *testing.T) {
		name := strings.Repeat("名", MaxName)
		s := &Space{ID: "s", Name: name}
		if err := boundsSpace(s).Check(); err != nil {
			t.Fatalf("name at MaxName refused: %v", err)
		}
		s.Name = name + "名"
		if err := boundsSpace(s).Check(); err == nil {
			t.Fatal("name over MaxName accepted")
		}
		s.Name = "空间"
		s.About = strings.Repeat("字", MaxAbout)
		if err := boundsSpace(s).Check(); err != nil {
			t.Fatalf("about at MaxAbout refused: %v", err)
		}
		s.About += "字"
		if err := boundsSpace(s).Check(); err == nil {
			t.Fatal("about over MaxAbout accepted")
		}
	})

	t.Run("type name", func(t *testing.T) {
		name := strings.Repeat("类", MaxName)
		ty := &Type{Key: "t", Name: name}
		if err := boundsSpace(&Space{ID: "s", Name: "空间", Types: []*Type{ty}}).Check(); err != nil {
			t.Fatalf("type name at MaxName refused: %v", err)
		}
		ty.Name = name + "类"
		if err := boundsSpace(&Space{ID: "s", Name: "空间", Types: []*Type{ty}}).Check(); err == nil {
			t.Fatal("type name over MaxName accepted")
		}
	})

	t.Run("props count", func(t *testing.T) {
		ty := &Type{Key: "t", Name: "类", Props: boundsTextProps(MaxProps)}
		if err := boundsSpace(&Space{ID: "s", Name: "空间", Types: []*Type{ty}}).Check(); err != nil {
			t.Fatalf("props at MaxProps refused: %v", err)
		}
		ty.Props = append(ty.Props, Prop{Key: "overflow", Name: "溢出", Kind: KindText})
		if err := boundsSpace(&Space{ID: "s", Name: "空间", Types: []*Type{ty}}).Check(); err == nil {
			t.Fatal("props over MaxProps accepted")
		}
	})

	t.Run("stages count and name length", func(t *testing.T) {
		flow := make([]Stage, 0, MaxStages)
		for i := 0; i < MaxStages; i++ {
			flow = append(flow, Stage{Name: fmt.Sprintf("s%d", i), Phase: Todo})
		}
		ty := &Type{Key: "t", Name: "类", Flow: flow}
		if err := boundsSpace(&Space{ID: "s", Name: "空间", Types: []*Type{ty}}).Check(); err != nil {
			t.Fatalf("flow at MaxStages refused: %v", err)
		}
		ty.Flow = append(ty.Flow, Stage{Name: "s8", Phase: Todo})
		if err := boundsSpace(&Space{ID: "s", Name: "空间", Types: []*Type{ty}}).Check(); err == nil {
			t.Fatal("flow over MaxStages accepted")
		}
		long := Stage{Name: strings.Repeat("阶", MaxShort+1), Phase: Todo}
		ty.Flow = []Stage{{Name: strings.Repeat("阶", MaxShort), Phase: Todo}, {Name: "完", Phase: Done}}
		if err := boundsSpace(&Space{ID: "s", Name: "空间", Types: []*Type{ty}}).Check(); err != nil {
			t.Fatalf("stage name at MaxShort refused: %v", err)
		}
		ty.Flow[0] = long
		if err := boundsSpace(&Space{ID: "s", Name: "空间", Types: []*Type{ty}}).Check(); err == nil {
			t.Fatal("stage name over MaxShort accepted")
		}
	})

	t.Run("enum options count and name length", func(t *testing.T) {
		opts := make([]string, MaxOptions)
		for i := range opts {
			opts[i] = fmt.Sprintf("o%d", i)
		}
		p := Prop{Key: "e", Name: "选", Kind: KindEnum, Options: opts}
		ty := &Type{Key: "t", Name: "类", Props: []Prop{p}}
		if err := boundsSpace(&Space{ID: "s", Name: "空间", Types: []*Type{ty}}).Check(); err != nil {
			t.Fatalf("options at MaxOptions refused: %v", err)
		}
		p.Options = append(opts, "overflow")
		ty.Props = []Prop{p}
		if err := boundsSpace(&Space{ID: "s", Name: "空间", Types: []*Type{ty}}).Check(); err == nil {
			t.Fatal("options over MaxOptions accepted")
		}
		p.Options = []string{strings.Repeat("项", MaxName)}
		ty.Props = []Prop{p}
		if err := boundsSpace(&Space{ID: "s", Name: "空间", Types: []*Type{ty}}).Check(); err != nil {
			t.Fatalf("option name at MaxName refused: %v", err)
		}
		p.Options = []string{strings.Repeat("项", MaxName+1)}
		ty.Props = []Prop{p}
		if err := boundsSpace(&Space{ID: "s", Name: "空间", Types: []*Type{ty}}).Check(); err == nil {
			t.Fatal("option name over MaxName accepted")
		}
	})

	t.Run("unit and back name length", func(t *testing.T) {
		unit := strings.Repeat("单", MaxShort)
		ty := &Type{Key: "t", Name: "类", Props: []Prop{{Key: "n", Name: "数", Kind: KindNumber, Unit: unit}}}
		if err := boundsSpace(&Space{ID: "s", Name: "空间", Types: []*Type{ty}}).Check(); err != nil {
			t.Fatalf("unit at MaxShort refused: %v", err)
		}
		ty.Props[0].Unit = unit + "单"
		if err := boundsSpace(&Space{ID: "s", Name: "空间", Types: []*Type{ty}}).Check(); err == nil {
			t.Fatal("unit over MaxShort accepted")
		}
		back := strings.Repeat("反", MaxShort)
		ty2 := &Type{Key: "t", Name: "类", Props: []Prop{{Key: "r", Name: "关", Kind: KindRelation, Target: "t", Back: back}}}
		if err := boundsSpace(&Space{ID: "s", Name: "空间", Types: []*Type{ty2}}).Check(); err != nil {
			t.Fatalf("back name at MaxShort refused: %v", err)
		}
		ty2.Props[0].Back = back + "反"
		if err := boundsSpace(&Space{ID: "s", Name: "空间", Types: []*Type{ty2}}).Check(); err == nil {
			t.Fatal("back name over MaxShort accepted")
		}
	})

	t.Run("views count and name length", func(t *testing.T) {
		views := make([]View, 0, MaxViews)
		for i := 0; i < MaxViews; i++ {
			views = append(views, View{Name: fmt.Sprintf("v%d", i), Kind: "list"})
		}
		ty := &Type{Key: "t", Name: "类", Views: views}
		if err := boundsSpace(&Space{ID: "s", Name: "空间", Types: []*Type{ty}}).Check(); err != nil {
			t.Fatalf("views at MaxViews refused: %v", err)
		}
		ty.Views = append(ty.Views, View{Name: "v5", Kind: "list"})
		if err := boundsSpace(&Space{ID: "s", Name: "空间", Types: []*Type{ty}}).Check(); err == nil {
			t.Fatal("views over MaxViews accepted")
		}
		ty.Views = []View{{Name: strings.Repeat("视", MaxShort), Kind: "list"}}
		if err := boundsSpace(&Space{ID: "s", Name: "空间", Types: []*Type{ty}}).Check(); err != nil {
			t.Fatalf("view name at MaxShort refused: %v", err)
		}
		ty.Views[0].Name = strings.Repeat("视", MaxShort+1)
		if err := boundsSpace(&Space{ID: "s", Name: "空间", Types: []*Type{ty}}).Check(); err == nil {
			t.Fatal("view name over MaxShort accepted")
		}
	})

	t.Run("card pills and lens counts", func(t *testing.T) {
		ty := &Type{Key: "t", Name: "类", Props: boundsTextProps(5),
			Card: Card{Pills: []string{"p0", "p1", "p2", "p3"}}}
		if err := boundsSpace(&Space{ID: "s", Name: "空间", Types: []*Type{ty}}).Check(); err != nil {
			t.Fatalf("pills at MaxPills refused: %v", err)
		}
		ty.Card.Pills = append(ty.Card.Pills, "p4")
		if err := boundsSpace(&Space{ID: "s", Name: "空间", Types: []*Type{ty}}).Check(); err == nil {
			t.Fatal("pills over MaxPills accepted")
		}
		ty.Card = Card{}
		makeConds := func(n int) []Cond {
			out := make([]Cond, n)
			for i := range out {
				out[i] = Cond{Field: "title", Op: "has", Value: "a"}
			}
			return out
		}
		ty.Views = []View{{Name: "v", Kind: "list", Lens: Lens{Where: makeConds(MaxWhere)}}}
		if err := boundsSpace(&Space{ID: "s", Name: "空间", Types: []*Type{ty}}).Check(); err != nil {
			t.Fatalf("where at MaxWhere refused: %v", err)
		}
		ty.Views[0].Where = makeConds(MaxWhere + 1)
		if err := boundsSpace(&Space{ID: "s", Name: "空间", Types: []*Type{ty}}).Check(); err == nil {
			t.Fatal("where over MaxWhere accepted")
		}
		makeOrders := func(n int) []Order {
			out := make([]Order, n)
			for i := range out {
				out[i] = Order{By: "title"}
			}
			return out
		}
		ty.Views[0] = View{Name: "v", Kind: "list", Lens: Lens{Sort: makeOrders(MaxSort)}}
		if err := boundsSpace(&Space{ID: "s", Name: "空间", Types: []*Type{ty}}).Check(); err != nil {
			t.Fatalf("sort at MaxSort refused: %v", err)
		}
		ty.Views[0].Sort = makeOrders(MaxSort + 1)
		if err := boundsSpace(&Space{ID: "s", Name: "空间", Types: []*Type{ty}}).Check(); err == nil {
			t.Fatal("sort over MaxSort accepted")
		}
		makeAggs := func(n int) []Agg {
			out := make([]Agg, n)
			for i := range out {
				out[i] = Agg{Op: "count"}
			}
			return out
		}
		ty.Views[0] = View{Name: "v", Kind: "list", Lens: Lens{Agg: makeAggs(MaxAgg)}}
		if err := boundsSpace(&Space{ID: "s", Name: "空间", Types: []*Type{ty}}).Check(); err != nil {
			t.Fatalf("agg at MaxAgg refused: %v", err)
		}
		ty.Views[0].Agg = makeAggs(MaxAgg + 1)
		if err := boundsSpace(&Space{ID: "s", Name: "空间", Types: []*Type{ty}}).Check(); err == nil {
			t.Fatal("agg over MaxAgg accepted")
		}
	})

	t.Run("entity title, text value and url length", func(t *testing.T) {
		ty := &Type{Key: "t", Name: "类", Props: []Prop{
			{Key: "txt", Name: "文", Kind: KindText},
			{Key: "url", Name: "链", Kind: KindURL},
		}}
		title := strings.Repeat("题", MaxTitle)
		e := &Entity{ID: "e1", Type: "t", Title: title,
			Values: map[string]any{"txt": strings.Repeat("字", MaxText)}}
		s := &Space{ID: "s", Name: "空间", Types: []*Type{ty}, Entities: []*Entity{e}}
		if err := boundsSpace(s).Check(); err != nil {
			t.Fatalf("title/text at their limits refused: %v", err)
		}
		e.Title = title + "题"
		if err := boundsSpace(s).Check(); err == nil {
			t.Fatal("title over MaxTitle accepted")
		}
		e.Title = title
		e.Values["txt"] = strings.Repeat("字", MaxText+1)
		if err := boundsSpace(s).Check(); err == nil {
			t.Fatal("text over MaxText accepted")
		}
		prefix := "https://example.com/"
		e.Values["txt"] = "ok"
		e.Values["url"] = prefix + strings.Repeat("a", MaxText-len(prefix))
		if err := boundsSpace(s).Check(); err != nil {
			t.Fatalf("url at MaxText refused: %v", err)
		}
		e.Values["url"] = prefix + strings.Repeat("a", MaxText-len(prefix)+1)
		if err := boundsSpace(s).Check(); err == nil {
			t.Fatal("url over MaxText accepted")
		}
	})

	t.Run("entities and spaces count", func(t *testing.T) {
		ty := &Type{Key: "t", Name: "类"}
		entities := make([]*Entity, 0, MaxEntities)
		for i := 0; i < MaxEntities; i++ {
			entities = append(entities, &Entity{ID: fmt.Sprintf("e%d", i), Type: "t", Title: "记"})
		}
		s := &Space{ID: "s", Name: "空间", Types: []*Type{ty}, Entities: entities}
		if err := boundsSpace(s).Check(); err != nil {
			t.Fatalf("entities at MaxEntities refused: %v", err)
		}
		s.Entities = append(s.Entities, &Entity{ID: "overflow", Type: "t", Title: "记"})
		if err := boundsSpace(s).Check(); err == nil {
			t.Fatal("entities over MaxEntities accepted")
		}
		spaces := make([]*Space, 0, MaxSpaces)
		for i := 0; i < MaxSpaces; i++ {
			spaces = append(spaces, &Space{ID: fmt.Sprintf("s%d", i), Name: "空间"})
		}
		if err := (&Base{Format: 1, Spaces: spaces}).Check(); err != nil {
			t.Fatalf("spaces at MaxSpaces refused: %v", err)
		}
		spaces = append(spaces, &Space{ID: "overflow", Name: "空间"})
		if err := (&Base{Format: 1, Spaces: spaces}).Check(); err == nil {
			t.Fatal("spaces over MaxSpaces accepted")
		}
	})

	t.Run("relation targets count", func(t *testing.T) {
		src := &Type{Key: "src", Name: "源", Props: []Prop{
			{Key: "rel", Name: "关", Kind: KindRelation, Target: "tg", Many: true},
		}}
		tg := &Type{Key: "tg", Name: "目"}
		entities := []*Entity{{ID: "src0", Type: "src", Title: "源一"}}
		var ids []any
		for i := 0; i < MaxTargets; i++ {
			id := fmt.Sprintf("x%d", i)
			entities = append(entities, &Entity{ID: id, Type: "tg", Title: "目"})
			ids = append(ids, id)
		}
		entities[0].Values = map[string]any{"rel": ids}
		s := &Space{ID: "s", Name: "空间", Types: []*Type{src, tg}, Entities: entities}
		if err := boundsSpace(s).Check(); err != nil {
			t.Fatalf("relation at MaxTargets refused: %v", err)
		}
		extra := "x-overflow"
		entities = append(entities, &Entity{ID: extra, Type: "tg", Title: "目"})
		entities[0].Values["rel"] = append(ids, extra)
		s.Entities = entities
		if err := boundsSpace(s).Check(); err == nil {
			t.Fatal("relation over MaxTargets accepted")
		}
	})
}

// TestNumberCanonicalizationAndNonFinite checks that stored numbers are canonical and non-finite values fail closed.
func TestNumberCanonicalizationAndNonFinite(t *testing.T) {
	ty := &Type{Key: "t", Name: "类", Props: []Prop{{Key: "n", Name: "数", Kind: KindNumber}}}
	e := &Entity{ID: "e1", Type: "t", Title: "记", Values: map[string]any{"n": math.Copysign(0, -1)}}
	s := &Space{ID: "s", Name: "空间", Types: []*Type{ty}, Entities: []*Entity{e}}
	if err := boundsSpace(s).Check(); err != nil {
		t.Fatalf("negative zero refused: %v", err)
	}
	v, ok := e.Values["n"].(float64)
	if !ok || v != 0 || math.Signbit(v) {
		t.Fatalf("negative zero was not canonicalized: %#v", e.Values["n"])
	}
	for _, bad := range []any{math.NaN(), math.Inf(1), math.Inf(-1), "NaN", "1e400"} {
		e.Values["n"] = bad
		if err := boundsSpace(s).Check(); err == nil {
			t.Errorf("non-finite number %#v was accepted", bad)
		}
	}
}
