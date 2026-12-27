package ui

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/persona-extensions/extensions/spaces/internal/templates"
	"github.com/nwverse/persona-extensions/extensions/spaces/internal/travel"
	"github.com/nwverse/persona-extensions/extensions/spaces/internal/travel/settle"
	"github.com/nwverse/persona-extensions/pluginkit/spaces/kernel"
	"github.com/nwverse/persona-extensions/pluginkit/spaces/store"
)

func TestHardeningOversizedStateAndNegativeNPassCheckView(t *testing.T) {
	st := crowded(t, 30, false)
	app := newApp(st)
	hugeQ := strings.Repeat("搜", 3000)
	hugeF := strings.Repeat("f", 20000)

	t.Run("oversized_Q_and_F", func(t *testing.T) {
		v, err := app.Page(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{
			UIVersion: 4,
			State:     ext.EncodeState(state{T: "item", Q: hugeQ, F: hugeF}),
		}})
		if err != nil {
			t.Fatalf("Page: %v", err)
		}
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("Page with oversized Q/F failed wire.CheckView: %v", err)
		}
	})

	t.Run("negative_N", func(t *testing.T) {
		v, err := app.Page(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{
			UIVersion: 4,
			State:     ext.EncodeState(state{T: "item", N: -5}),
		}})
		if err != nil {
			t.Fatalf("Page with negative N failed: %v", err)
		}
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("Page with negative N failed wire.CheckView: %v", err)
		}
		var got state
		if err := (&ext.UIRequest{UIParams: wire.UIParams{State: v.State}}).DecodeState(&got); err != nil {
			t.Fatalf("DecodeState: %v", err)
		}
		if got.N < 0 {
			t.Fatalf("expected negative N to be clamped to >= 0, got %d", got.N)
		}
	})

	t.Run("fold_huge_arg", func(t *testing.T) {
		res, err := app.Act(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{
			UIVersion: 4,
			Action:    "fold:" + hugeF,
		}})
		if err != nil {
			t.Fatalf("Act fold: %v", err)
		}
		if err := wire.CheckView(res.View); err != nil {
			t.Fatalf("Act fold with huge arg failed wire.CheckView: %v", err)
		}
	})
}

func TestHardeningLoweredDenseViewsPassCheckView(t *testing.T) {
	t.Run("entityPage_v1", func(t *testing.T) {
		st := store.Open("")
		var mainID, spID string
		err := st.Update(func(b *kernel.Base, _ time.Time) error {
			sp, err := templates.Apply(b, "blank", "密集空间", false, testNow)
			if err != nil {
				return err
			}
			spID = sp.ID
			props := []kernel.Prop{
				{Key: "links", Name: "关联", Kind: kernel.KindRelation, Target: "node", Many: true, Back: "来源"},
			}
			for i := range 23 {
				props = append(props, kernel.Prop{Key: fmt.Sprintf("u%d", i), Name: fmt.Sprintf("链接%d", i), Kind: kernel.KindURL})
			}
			flow := []kernel.Stage{
				{Name: "阶段1", Phase: kernel.Todo},
				{Name: "阶段2", Phase: kernel.Doing},
				{Name: "阶段3", Phase: kernel.Doing},
				{Name: "阶段4", Phase: kernel.Doing},
				{Name: "阶段5", Phase: kernel.Doing},
				{Name: "阶段6", Phase: kernel.Done},
				{Name: "放弃1", Phase: kernel.Dropped},
				{Name: "放弃2", Phase: kernel.Dropped},
			}
			if err := sp.PutType(kernel.Type{Key: "node", Name: "节点", Flow: flow, Props: props}, testNow); err != nil {
				return err
			}
			// Create 105 target nodes first.
			var ids []string
			for i := range 105 {
				title := fmt.Sprintf("目标 %03d", i)
				e, err := sp.PutEntity(b, kernel.EntityInput{Type: "node", Title: &title}, testNow)
				if err != nil {
					return err
				}
				ids = append(ids, e.ID)
			}
			vals := map[string]any{"links": ids[:100]}
			for i := range 23 {
				// >60 runes https URL produces BOTH a link component AND a body text component in entityHead!
				vals[fmt.Sprintf("u%d", i)] = fmt.Sprintf("https://example.com/very/long/path/segment/%s/%d", strings.Repeat("abcde", 12), i)
			}
			title := "中心节点"
			mainEnt, err := sp.PutEntity(b, kernel.EntityInput{Type: "node", Title: &title, Values: vals}, testNow)
			if err != nil {
				return err
			}
			mainID = mainEnt.ID
			// Add 105 backlinks pointing at mainID.
			for i := range 105 {
				bt := fmt.Sprintf("入边 %03d", i)
				if _, err := sp.PutEntity(b, kernel.EntityInput{
					Type:   "node",
					Title:  &bt,
					Values: map[string]any{"links": []string{mainID}},
				}, testNow); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}

		app := newApp(st)
		for _, ver := range []int{4, 3, 2, 1} {
			v, err := app.Page(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{
				UIVersion: ver,
				State:     ext.EncodeState(state{S: spID, E: mainID, F: "edit"}),
			}})
			if err != nil {
				t.Fatalf("v%d Page: %v", ver, err)
			}
			if err := wire.CheckView(v); err != nil {
				t.Fatalf("entityPage at UI v%d failed wire.CheckView: %v", ver, err)
			}
		}
	})

	t.Run("progress_and_feed_v1", func(t *testing.T) {
		st := store.Open("")
		var spID string
		err := st.Update(func(b *kernel.Base, _ time.Time) error {
			// Create 25 spaces so filterRows expands into 25 items on UI < 3.
			for i := range 25 {
				sp, err := templates.Apply(b, "blank", fmt.Sprintf("空间 %02d", i), false, testNow)
				if err != nil {
					return err
				}
				if i == 0 {
					spID = sp.ID
					// 7 types so tabRows expands into 8 items on UI < 4.
					for k := range 6 {
						if err := sp.PutType(kernel.Type{Key: fmt.Sprintf("t%d", k), Name: fmt.Sprintf("类%d", k)}, testNow); err != nil {
							return err
						}
					}
					ty := kernel.Type{
						Key:  "book",
						Name: "书",
						Flow: []kernel.Stage{{Name: "在读", Phase: kernel.Doing}, {Name: "读完", Phase: kernel.Done}},
						Props: []kernel.Prop{
							{Key: "cur", Name: "已读", Kind: kernel.KindNumber},
							{Key: "tot", Name: "总页", Kind: kernel.KindNumber},
							{Key: "note", Name: "笔记", Kind: kernel.KindText},
						},
						Card: kernel.Card{
							Lead:     "note",
							Progress: &kernel.Ratio{Of: "cur", Over: "tot"},
						},
						Views: []kernel.View{
							{Name: "进度", Kind: "progress"},
							{Name: "动态", Kind: "feed"},
							{Name: "列表", Kind: "list"},
							{Name: "看板", Kind: "board"},
							{Name: "表格", Kind: "table"},
						},
					}
					if err := sp.PutType(ty, testNow); err != nil {
						return err
					}
					longNote := strings.Repeat("摘录内容很长", 20)
					for n := range 150 {
						title := fmt.Sprintf("书籍 %03d", n)
						if _, err := sp.PutEntity(b, kernel.EntityInput{
							Type:  "book",
							Title: &title,
							Values: map[string]any{
								"cur":  float64(50),
								"tot":  float64(100),
								"note": longNote,
							},
						}, testNow); err != nil {
							return err
						}
					}
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		app := newApp(st)
		for _, viewIdx := range []int{0, 1} {
			for _, ver := range []int{4, 3, 2, 1} {
				v, err := app.Page(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{
					UIVersion: ver,
					State:     ext.EncodeState(state{S: spID, T: "book", V: viewIdx, N: 10}),
				}})
				if err != nil {
					t.Fatalf("view %d v%d Page: %v", viewIdx, ver, err)
				}
				if err := wire.CheckView(v); err != nil {
					t.Fatalf("view %d at UI v%d failed wire.CheckView: %v", viewIdx, ver, err)
				}
			}
		}
	})
}

func TestHardeningEntityUppercaseHTTPSLinkPassesCheckView(t *testing.T) {
	st := store.Open("")
	var spID, entID string
	err := st.Update(func(b *kernel.Base, _ time.Time) error {
		sp, err := templates.Apply(b, "blank", "链接空间", false, testNow)
		if err != nil {
			return err
		}
		spID = sp.ID
		if err := sp.PutType(kernel.Type{
			Key:  "bookmark",
			Name: "书签",
			Props: []kernel.Prop{
				{Key: "upper", Name: "大写地址", Kind: kernel.KindURL},
				{Key: "mixed", Name: "混合地址", Kind: kernel.KindURL},
				{Key: "plain", Name: "明文地址", Kind: kernel.KindURL},
				{Key: "creds", Name: "含凭据地址", Kind: kernel.KindURL},
			},
		}, testNow); err != nil {
			return err
		}
		title := "资料"
		e, err := sp.PutEntity(b, kernel.EntityInput{
			Type:  "bookmark",
			Title: &title,
			Values: map[string]any{
				"upper": "HTTPS://Example.COM/Path?a=1#top",
				"mixed": "HtTpS://example.com/guide",
				"plain": "http://example.com/plain",
				"creds": "HTTPS://user@example.com/private",
			},
		}, testNow)
		if err != nil {
			return err
		}
		entID = e.ID
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	app := newApp(st)
	for _, ver := range []int{1, 4, 6, 18} {
		v, err := app.Page(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{
			UIVersion: ver,
			State:     ext.EncodeState(state{S: spID, E: entID}),
		}})
		if err != nil {
			t.Fatalf("v%d Page: %v", ver, err)
		}
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("v%d entityPage failed wire.CheckView: %v", ver, err)
		}
		if ver == 18 {
			var urls []string
			for _, s := range v.Sections {
				for _, it := range s.Items {
					if it.Type == wire.ComponentLink {
						urls = append(urls, it.URL)
					}
				}
			}
			want := []string{"https://Example.COM/Path?a=1#top", "https://example.com/guide"}
			if !slices.Equal(urls, want) {
				t.Fatalf("link URLs = %v, want %v", urls, want)
			}
		}
	}
}

func TestHardeningItineraryLongDestinationPassesCheckView(t *testing.T) {
	a, s := travelStore(t, 0)
	ready := enableTravel(t, a, s)
	longDest := strings.Repeat("山", kernel.MaxText)
	if err := a.st.Update(func(b *kernel.Base, now time.Time) error {
		_, err := b.Spaces[0].PutEntity(b, kernel.EntityInput{
			ID:     ready.E,
			Values: map[string]any{"dest": longDest},
		}, now)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	for _, tab := range tripTabs {
		st := ready
		j := *ready.J
		j.Tab = tab
		st.J = &j
		for _, ver := range []int{1, 4, 6, 18} {
			v := tripView(t, a, st, ver, "en")
			if err := wire.CheckView(v); err != nil {
				t.Fatalf("tab %s v%d failed wire.CheckView: %v", tab, ver, err)
			}
		}
	}
}

func TestHardeningUIHidesInternalTravelFieldsFromSearchTablesCardsAndEditor(t *testing.T) {
	st := store.Open("")
	var spID, tripID, planID string
	err := st.Update(func(b *kernel.Base, now time.Time) error {
		name := "Minimal Travel"
		sp, err := b.PutSpace(kernel.SpaceInput{Name: &name})
		if err != nil {
			return err
		}
		spID = sp.ID
		// Minimal valid travel schema without optional text fields (summary/dest/note)
		// so ledger/calendar fields land within table columns and default card leads.
		if err := sp.PutType(kernel.Type{
			Key:  "trip",
			Name: "Trip",
			Props: []kernel.Prop{
				{Key: "start", Name: "Start", Kind: kernel.KindDate},
				{Key: "end", Name: "End", Kind: kernel.KindDate},
				{Key: "budget", Name: "Budget", Kind: kernel.KindNumber, Unit: "USD"},
			},
			Views: []kernel.View{
				{Name: "Table", Kind: "table"},
				{Name: "List", Kind: "list"},
			},
		}, now); err != nil {
			return err
		}
		if err := sp.PutType(kernel.Type{
			Key:  "plan",
			Name: "Plan",
			Props: []kernel.Prop{
				{Key: "trip", Name: "Trip", Kind: kernel.KindRelation, Target: "trip"},
				{Key: "date", Name: "Date", Kind: kernel.KindDate},
				{Key: "place", Name: "Place", Kind: kernel.KindText},
				{Key: "cost", Name: "Cost", Kind: kernel.KindNumber, Unit: "USD"},
			},
			Views: []kernel.View{
				{Name: "Table", Kind: "table"},
				{Name: "List", Kind: "list"},
			},
		}, now); err != nil {
			return err
		}
		if err := sp.PutType(kernel.Type{
			Key:  "pack",
			Name: "Pack",
			Props: []kernel.Prop{
				{Key: "trip", Name: "Trip", Kind: kernel.KindRelation, Target: "trip"},
				{Key: "packed", Name: "Packed", Kind: kernel.KindBoolean},
			},
		}, now); err != nil {
			return err
		}
		tripTitle := "Kyoto"
		te, err := sp.PutEntity(b, kernel.EntityInput{
			Type:   "trip",
			Title:  &tripTitle,
			Values: map[string]any{"start": "2027-05-08", "end": "2027-05-12"},
		}, now)
		if err != nil {
			return err
		}
		tripID = te.ID
		tr, err := travel.Open(sp, tripID)
		if err != nil {
			return err
		}
		if err := tr.Configure(now, travel.Setup{Enabled: true, Locale: "en"}); err != nil {
			return err
		}
		// Import one calendar booking so booking_link is populated.
		tr, err = travel.Open(sp, tripID)
		if err != nil {
			return err
		}
		in := travel.Import{
			Calendar: "OwnerCal",
			Locale:   "en",
			Data:     "BEGIN:VCALENDAR\nVERSION:2.0\nBEGIN:VEVENT\nUID:u1\nSUMMARY:Hotel\nDTSTART;VALUE=DATE:20270508\nEND:VEVENT\nEND:VCALENDAR\n",
		}
		impPrev, err := tr.PreviewImport(in)
		if err != nil {
			return err
		}
		impRes, err := tr.ApplyImport(b, now, in, impPrev.Token, []travel.Selection{{Row: 1, Decision: travel.Accept}})
		if err != nil {
			return err
		}
		planID = impRes.Changed[0].PlanID
		if _, err := sp.PutEntity(b, kernel.EntityInput{ID: planID, Values: map[string]any{"cost": 120}}, now); err != nil {
			return err
		}
		// Enable private shared costs (visible_in_costs = false), assign plan, record a repayment.
		places := 2
		for _, edit := range []travel.LedgerEdit{
			{Setup: &travel.LedgerSetup{Names: []string{"Secret Alice", "Secret Bob"}, Places: &places, Locale: "en", Visible: false}},
			{Assignments: []travel.ExpenseEdit{{PlanID: planID, Rule: settle.Rule{Method: settle.Equal, Payer: 1}}}},
			{Repayment: &settle.Payment{From: 2, To: 1, Amount: "10.00"}},
		} {
			tr, err = travel.Open(sp, tripID)
			if err != nil {
				return err
			}
			pv, err := tr.PreviewCosts(edit, now)
			if err != nil {
				return err
			}
			if _, err := tr.ApplyCosts(edit, pv.Token, now); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	app := newApp(st)
	secrets := []string{"spaces-cost-v1/", "spaces-booking-v1/", "Secret Alice", "Secret Bob"}
	screens := []struct {
		name string
		st   state
	}{
		{"overview", state{S: spID}},
		{"trip_table", state{S: spID, T: "trip", V: 0}},
		{"trip_list", state{S: spID, T: "trip", V: 1}},
		{"trip_entity", state{S: spID, E: tripID}},
		{"plan_table", state{S: spID, T: "plan", V: 0}},
		{"plan_list", state{S: spID, T: "plan", V: 1}},
		{"plan_entity", state{S: spID, E: planID}},
	}
	for _, sc := range screens {
		for _, ver := range []int{1, 4, 6, 18} {
			v := drawPage(t, app, sc.st, ver)
			raw, err := json.Marshal(v)
			if err != nil {
				t.Fatal(err)
			}
			for _, secret := range secrets {
				if strings.Contains(string(raw), secret) {
					t.Fatalf("%s v%d leaked %q: %s", sc.name, ver, secret, string(raw))
				}
			}
		}
	}

	// Search must never match hidden ledger or calendar payloads.
	for _, typ := range []string{"trip", "plan"} {
		for _, needle := range secrets {
			v := drawPage(t, app, state{S: spID, T: typ, Q: needle}, 18)
			body := viewText(v)
			if !strings.Contains(body, "没有找到「"+needle+"」") {
				t.Fatalf("search %s for %q matched hidden payload: %s", typ, needle, body)
			}
		}
	}

	// Schema editor card/view field pickers must not offer hidden bookkeeping fields.
	for _, tc := range []struct {
		typ    string
		hidden []string
	}{
		{"trip", []string{"trip_split_group", "trip_repayments"}},
		{"plan", []string{"trip_cost_share", "booking_link"}},
	} {
		for _, fold := range []string{"card", "view:" + newSlot} {
			v := drawPage(t, app, state{S: spID, D: tc.typ, F: fold}, 18)
			for _, sec := range v.Sections {
				for _, it := range sec.Items {
					if it.Type != wire.ComponentField {
						continue
					}
					for _, ch := range it.Choices {
						val := strings.TrimPrefix(ch.Value, choicePrefix)
						if slices.Contains(tc.hidden, val) {
							t.Fatalf("editor %s fold %s field %s offered hidden key %q", tc.typ, fold, it.Name, val)
						}
					}
				}
			}
		}
	}

	// Card pill save must reject hidden bookkeeping field names, while owner-visible
	// booking_calendar remains visible on the plan entity page.
	refused := act(t, app, state{S: spID, D: "trip", F: "card"}, "cardsave", map[string]string{
		"c_pills": travel.Label("en", "field.trip_split_group"),
	})
	if refused.Toast == "" || refused.Toast == "已保存" {
		t.Fatalf("expected hidden field in c_pills to be refused, got toast %q", refused.Toast)
	}
	planView := drawPage(t, app, state{S: spID, E: planID}, 18)
	if !strings.Contains(viewText(planView), "OwnerCal") {
		t.Fatalf("expected owner-visible booking_calendar to remain visible on plan entity page")
	}
}

func TestHardeningEditorNewViewDefaultsKindWhenOmitted(t *testing.T) {
	st := storeWith(t, false, "project")
	a := newApp(st)
	sp := firstSpace(t, st)

	// Client omitting the untouched default v_kind dropdown should create a list view.
	res := act(t, a, state{S: sp, D: "idea", F: "view:" + newSlot}, "viewsave:+", map[string]string{
		"v_name": "默认列表",
	})
	if res.Toast != "已保存" {
		t.Fatalf("expected new view save with omitted default kind to succeed, got toast %q", res.Toast)
	}
	views := mustType(t, st, sp, "idea").Views
	if got := views[len(views)-1]; got.Name != "默认列表" || got.Kind != "list" {
		t.Fatalf("created view = %+v, want kind list", got)
	}

	// Explicitly submitting an empty v_kind must still be refused.
	bad := act(t, a, state{S: sp, D: "idea", F: "view:" + newSlot}, "viewsave:+", map[string]string{
		"v_name": "空种类", "v_kind": "",
	})
	if bad.Toast == "" || bad.Toast == "已保存" {
		t.Fatalf("expected explicit empty v_kind to be refused, got toast %q", bad.Toast)
	}
}

func setupMinimalTravelWithSecrets(t *testing.T) (kernel.Storage, string, string, string) {
	t.Helper()
	st := store.Open("")
	var spID, tripID, planID string
	err := st.Update(func(b *kernel.Base, now time.Time) error {
		name := "Minimal Travel"
		sp, err := b.PutSpace(kernel.SpaceInput{Name: &name})
		if err != nil {
			return err
		}
		spID = sp.ID
		if err := sp.PutType(kernel.Type{
			Key:  "trip",
			Name: "Trip",
			Props: []kernel.Prop{
				{Key: "start", Name: "Start", Kind: kernel.KindDate},
				{Key: "end", Name: "End", Kind: kernel.KindDate},
				{Key: "budget", Name: "Budget", Kind: kernel.KindNumber, Unit: "USD"},
			},
			Views: []kernel.View{
				{Name: "Table", Kind: "table"},
				{Name: "List", Kind: "list"},
			},
		}, now); err != nil {
			return err
		}
		if err := sp.PutType(kernel.Type{
			Key:  "plan",
			Name: "Plan",
			Props: []kernel.Prop{
				{Key: "trip", Name: "Trip", Kind: kernel.KindRelation, Target: "trip"},
				{Key: "date", Name: "Date", Kind: kernel.KindDate},
				{Key: "place", Name: "Place", Kind: kernel.KindText},
				{Key: "cost", Name: "Cost", Kind: kernel.KindNumber, Unit: "USD"},
			},
			Views: []kernel.View{
				{Name: "Table", Kind: "table"},
				{Name: "List", Kind: "list"},
			},
		}, now); err != nil {
			return err
		}
		if err := sp.PutType(kernel.Type{
			Key:  "pack",
			Name: "Pack",
			Props: []kernel.Prop{
				{Key: "trip", Name: "Trip", Kind: kernel.KindRelation, Target: "trip"},
				{Key: "packed", Name: "Packed", Kind: kernel.KindBoolean},
			},
		}, now); err != nil {
			return err
		}
		tripTitle := "Kyoto"
		te, err := sp.PutEntity(b, kernel.EntityInput{
			Type:   "trip",
			Title:  &tripTitle,
			Values: map[string]any{"start": "2027-05-08", "end": "2027-05-12", "budget": 500},
		}, now)
		if err != nil {
			return err
		}
		tripID = te.ID
		tr, err := travel.Open(sp, tripID)
		if err != nil {
			return err
		}
		if err := tr.Configure(now, travel.Setup{Enabled: true, Locale: "en"}); err != nil {
			return err
		}
		tr, err = travel.Open(sp, tripID)
		if err != nil {
			return err
		}
		in := travel.Import{
			Calendar: "OwnerCal",
			Locale:   "en",
			Data:     "BEGIN:VCALENDAR\nVERSION:2.0\nBEGIN:VEVENT\nUID:u1\nSUMMARY:Hotel\nDTSTART;VALUE=DATE:20270508\nEND:VEVENT\nEND:VCALENDAR\n",
		}
		impPrev, err := tr.PreviewImport(in)
		if err != nil {
			return err
		}
		impRes, err := tr.ApplyImport(b, now, in, impPrev.Token, []travel.Selection{{Row: 1, Decision: travel.Accept}})
		if err != nil {
			return err
		}
		planID = impRes.Changed[0].PlanID
		if _, err := sp.PutEntity(b, kernel.EntityInput{ID: planID, Values: map[string]any{"cost": 120}}, now); err != nil {
			return err
		}
		places := 2
		for _, edit := range []travel.LedgerEdit{
			{Setup: &travel.LedgerSetup{Names: []string{"Secret Alice", "Secret Bob"}, Places: &places, Locale: "en", Visible: false}},
			{Assignments: []travel.ExpenseEdit{{PlanID: planID, Rule: settle.Rule{Method: settle.Equal, Payer: 1}}}},
			{Repayment: &settle.Payment{From: 2, To: 1, Amount: "10.00"}},
		} {
			tr, err = travel.Open(sp, tripID)
			if err != nil {
				return err
			}
			pv, err := tr.PreviewCosts(edit, now)
			if err != nil {
				return err
			}
			if _, err := tr.ApplyCosts(edit, pv.Token, now); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return st, spID, tripID, planID
}

func TestHardeningUIFailClosedAfterSchemaEdits(t *testing.T) {
	st, spID, tripID, planID := setupMinimalTravelWithSecrets(t)
	app := newApp(st)

	// Delete sibling cost field (trip_repayments), base travel field (budget), and sibling calendar field
	// (booking_calendar) through the schema editor itself.
	for _, drop := range []struct{ typ, key string }{
		{"trip", "trip_repayments"},
		{"trip", "budget"},
		{"plan", "booking_calendar"},
	} {
		res := act(t, app, state{S: spID, D: drop.typ, F: "prop:" + drop.key}, "propdrop:"+drop.key, nil)
		if res.Toast != "已删除填写项" {
			t.Fatalf("propdrop %s.%s toast = %q", drop.typ, drop.key, res.Toast)
		}
	}

	secrets := []string{"spaces-cost-v1/", "spaces-booking-v1/", "Secret Alice", "Secret Bob"}
	screens := []struct {
		name string
		st   state
	}{
		{"overview", state{S: spID}},
		{"trip_table", state{S: spID, T: "trip", V: 0}},
		{"trip_list", state{S: spID, T: "trip", V: 1}},
		{"trip_entity", state{S: spID, E: tripID}},
		{"trip_edit", state{S: spID, E: tripID, F: "edit"}},
		{"plan_table", state{S: spID, T: "plan", V: 0}},
		{"plan_list", state{S: spID, T: "plan", V: 1}},
		{"plan_entity", state{S: spID, E: planID}},
		{"plan_edit", state{S: spID, E: planID, F: "edit"}},
	}
	for _, sc := range screens {
		for _, ver := range []int{1, 4, 6, 18} {
			v := drawPage(t, app, sc.st, ver)
			raw, err := json.Marshal(v)
			if err != nil {
				t.Fatal(err)
			}
			for _, secret := range secrets {
				if strings.Contains(string(raw), secret) {
					t.Fatalf("%s v%d leaked %q after schema edits: %s", sc.name, ver, secret, string(raw))
				}
			}
		}
	}

	// UI full-text search must still never match surviving hidden payloads.
	for _, typ := range []string{"trip", "plan"} {
		for _, needle := range secrets {
			v := drawPage(t, app, state{S: spID, T: typ, Q: needle}, 18)
			body := viewText(v)
			if !strings.Contains(body, "没有找到「"+needle+"」") {
				t.Fatalf("search %s for %q matched hidden payload after schema edit: %s", typ, needle, body)
			}
		}
	}

	// Schema editor pickers must still omit surviving hidden bookkeeping fields.
	for _, tc := range []struct {
		typ    string
		hidden []string
	}{
		{"trip", []string{"trip_split_group"}},
		{"plan", []string{"trip_cost_share", "booking_link"}},
	} {
		for _, fold := range []string{"card", "view:" + newSlot} {
			v := drawPage(t, app, state{S: spID, D: tc.typ, F: fold}, 18)
			for _, sec := range v.Sections {
				for _, it := range sec.Items {
					if it.Type != wire.ComponentField {
						continue
					}
					for _, ch := range it.Choices {
						val := strings.TrimPrefix(ch.Value, choicePrefix)
						if slices.Contains(tc.hidden, val) {
							t.Fatalf("editor %s fold %s field %s offered hidden key %q after schema edit", tc.typ, fold, it.Name, val)
						}
					}
				}
			}
		}
	}
}

func TestHardeningEditorCardSaveWithExistingHiddenPill(t *testing.T) {
	st, spID, _, _ := setupMinimalTravelWithSecrets(t)
	// Simulate pre-upgrade card configurations that already contain hidden ledger/calendar fields.
	if err := st.Update(func(b *kernel.Base, now time.Time) error {
		sp, err := b.Space(spID)
		if err != nil {
			return err
		}
		trip := cloneType(typeIn(sp, "trip"))
		trip.Card.Lead = "trip_split_group"
		trip.Card.Pills = []string{"start", "trip_split_group"}
		if err := sp.PutType(trip, now); err != nil {
			return err
		}
		plan := cloneType(typeIn(sp, "plan"))
		plan.Card.Pills = []string{"date", "booking_link"}
		return sp.PutType(plan, now)
	}); err != nil {
		t.Fatal(err)
	}

	app := newApp(st)
	hiddenTripName := travel.Label("en", "field.trip_split_group")
	hiddenPlanName := travel.Label("en", "field.booking_link")

	// Opening the card fold must not expose hidden field names in c_pills or cardSummary.
	tripCardView := drawPage(t, app, state{S: spID, D: "trip", F: "card"}, 18)
	var renderedTripPills string
	for _, sec := range tripCardView.Sections {
		for _, it := range sec.Items {
			if it.Type == wire.ComponentRow && it.Title == "列表里的样子" && strings.Contains(it.Subtitle, hiddenTripName) {
				t.Fatalf("cardSummary exposed hidden field %q: %q", hiddenTripName, it.Subtitle)
			}
			if it.Type == wire.ComponentField && it.Name == "c_pills" {
				renderedTripPills = it.Value
			}
		}
	}
	if renderedTripPills != "Start" {
		t.Fatalf("rendered trip c_pills = %q, want %q", renderedTripPills, "Start")
	}

	// Submitting the rendered form values to update lead and progress must succeed.
	res := act(t, app, state{S: spID, D: "trip", F: "card"}, "cardsave", map[string]string{
		"c_lead":  "=start",
		"c_pills": renderedTripPills,
		"c_of":    "=budget",
		"c_over":  "=",
	})
	if res.Toast != "已保存" {
		t.Fatalf("expected card save changing lead/progress to succeed, got toast %q", res.Toast)
	}
	savedTrip := mustType(t, st, spID, "trip")
	if savedTrip.Card.Lead != "start" || !slices.Equal(savedTrip.Card.Pills, []string{"start"}) || savedTrip.Card.Progress == nil || savedTrip.Card.Progress.Of != "budget" {
		t.Fatalf("unexpected saved trip card: %+v", savedTrip.Card)
	}

	// Once removed, explicitly submitting the hidden field name must be refused.
	refused := act(t, app, state{S: spID, D: "trip", F: "card"}, "cardsave", map[string]string{
		"c_pills": "Start、" + hiddenTripName,
	})
	if refused.Toast == "" || refused.Toast == "已保存" {
		t.Fatalf("expected re-adding hidden pill to be refused, got toast %q", refused.Toast)
	}

	// On plan with an existing hidden booking_link pill:
	// (a) rendered c_pills omits booking_link;
	// (b) submitting a stale pre-upgrade c_pills containing booking_link while changing lead/progress still succeeds
	//     and strips booking_link;
	// (c) submitting a partial form omitting c_pills while changing lead also succeeds cleanly.
	planCardView := drawPage(t, app, state{S: spID, D: "plan", F: "card"}, 18)
	var renderedPlanPills string
	for _, sec := range planCardView.Sections {
		for _, it := range sec.Items {
			if it.Type == wire.ComponentField && it.Name == "c_pills" {
				renderedPlanPills = it.Value
			}
		}
	}
	if renderedPlanPills != "Date" {
		t.Fatalf("rendered plan c_pills = %q, want %q", renderedPlanPills, "Date")
	}

	stale := act(t, app, state{S: spID, D: "plan", F: "card"}, "cardsave", map[string]string{
		"c_lead":  "=place",
		"c_pills": "Date、" + hiddenPlanName,
		"c_of":    "=cost",
		"c_over":  "=",
	})
	if stale.Toast != "已保存" {
		t.Fatalf("expected stale pre-upgrade card submit to succeed, got toast %q", stale.Toast)
	}
	savedPlan := mustType(t, st, spID, "plan")
	if savedPlan.Card.Lead != "place" || !slices.Equal(savedPlan.Card.Pills, []string{"date"}) || savedPlan.Card.Progress == nil || savedPlan.Card.Progress.Of != "cost" {
		t.Fatalf("unexpected saved plan card: %+v", savedPlan.Card)
	}

	// Re-add hidden pill directly via PutType and verify partial save (omitting c_pills) cleans it up too.
	if err := st.Update(func(b *kernel.Base, now time.Time) error {
		sp, err := b.Space(spID)
		if err != nil {
			return err
		}
		plan := cloneType(typeIn(sp, "plan"))
		plan.Card.Pills = []string{"booking_link"}
		return sp.PutType(plan, now)
	}); err != nil {
		t.Fatal(err)
	}
	partial := act(t, app, state{S: spID, D: "plan", F: "card"}, "cardsave", map[string]string{
		"c_lead": "=date",
	})
	if partial.Toast != "已保存" {
		t.Fatalf("expected partial card save to succeed, got toast %q", partial.Toast)
	}
	savedPlan = mustType(t, st, spID, "plan")
	if savedPlan.Card.Lead != "date" || len(savedPlan.Card.Pills) != 0 {
		t.Fatalf("expected partial save to strip hidden pill, got %+v", savedPlan.Card)
	}
}
