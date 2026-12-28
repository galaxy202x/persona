package rules

import (
	"cmp"
	"encoding/json"
	"slices"

	"github.com/nwverse/persona-extensions/extensions/household/internal/model"
)

const (
	MaxSupplyItems     = 8
	maxSupplyPurchases = 128
)

// A supply plan is a what-if calculation. An open shopping line may
// reduce the addition to the list but cannot fill a gap before the trip.
type SupplyRequest struct {
	Days   int          `json:"days"`
	ShopOn model.Day    `json:"shop_on"`
	Items  []SupplyItem `json:"items"`
}

type SupplyItem struct {
	ID      string  `json:"item_id"`
	Unit    string  `json:"unit,omitempty"`
	Pack    float64 `json:"pack_size,omitempty"`
	Reserve float64 `json:"reserve,omitempty"`
}

func (q SupplyRequest) Validate() error {
	invalid := model.InvalidParams(model.MealProblem("invalid_supply"))
	if q.Days < 1 || q.Days > MaxMealDays || len(q.Items) < 1 || len(q.Items) > MaxSupplyItems {
		return invalid
	}
	if _, ok := model.ParseDay(string(q.ShopOn)); !ok {
		return invalid
	}
	seen := map[string]bool{}
	for _, item := range q.Items {
		pack, ok := measured(item.Pack)
		reserve, valid := measured(item.Reserve)
		if !ok || !valid || pack.Units() != item.Pack || reserve.Units() != item.Reserve ||
			!ValidStockID(item.ID) || seen[item.ID] || item.Unit != "" && !validUnit(item.Unit) {
			return invalid
		}
		seen[item.ID] = true
	}
	return nil
}

type SupplyPlan struct {
	Today        model.Day   `json:"today"`
	Through      model.Day   `json:"through"`
	ShopOn       model.Day   `json:"shop_on"`
	Meals        int         `json:"scheduled_meals"`
	Unscheduled  int         `json:"undated_meals"`
	UnknownMeals int         `json:"meals_without_known_ingredients"`
	BeforeTrip   int         `json:"items_short_before_trip"`
	Addable      int         `json:"addable_items"`
	Complete     bool        `json:"complete"`
	Items        []SupplyRow `json:"items"`
	Revision     string      `json:"revision,omitempty"`
}

type SupplyRow struct {
	ID           string       `json:"item_id"`
	Name         string       `json:"name,omitempty"`
	Unit         string       `json:"unit,omitempty"`
	Category     string       `json:"category,omitempty"`
	Expires      model.Day    `json:"expires,omitempty"`
	Pack         Quantity     `json:"pack_size,omitempty"`
	Reserve      Quantity     `json:"reserve"`
	Issue        MeasureIssue `json:"issue,omitempty"`
	PendingLines int          `json:"open_purchases"`
	CanAdd       bool         `json:"can_add"`
	*SupplyProjection
	Proposal *SupplyProposal `json:"shopping_scenario,omitempty"`
}

type SupplyProjection struct {
	Opening     Quantity     `json:"estimated_today"`
	DailyUse    Quantity     `json:"routine_demand"`
	MealUse     Quantity     `json:"meal_demand"`
	FromStock   Quantity     `json:"from_stock"`
	Expired     Quantity     `json:"lost_to_expiry"`
	FirstGap    model.Day    `json:"first_gap,omitempty"`
	BeforeShort Quantity     `json:"short_before_trip"`
	AfterShort  Quantity     `json:"short_from_trip"`
	Remaining   Quantity     `json:"remaining_without_trip"`
	Pending     Quantity     `json:"known_pending"`
	Dates       []SupplyDate `json:"without_trip"`
}

type SupplyDate struct {
	Date      model.Day `json:"date"`
	Daily     Quantity  `json:"routine"`
	Meals     Quantity  `json:"meals"`
	Expired   Quantity  `json:"expired"`
	Short     Quantity  `json:"short"`
	Remaining Quantity  `json:"remaining"`
}

type SupplyProposal struct {
	ReserveGap Quantity `json:"reserve_gap"`
	Ungrouped  Quantity `json:"before_pack_rounding"`
	Packs      int64    `json:"packs,omitempty"`
	Add        Quantity `json:"add_to_list"`
	Surplus    Quantity `json:"extra_from_rounding"`
	Closing    Quantity `json:"projected_remaining"`
}

// The old stock is used first. New supplies are assumed to be usable
// through the horizon. Keep the original expiry on the original stock.
func projectSupply(item model.Item, dates []SupplyDate, today, shop model.Day) (*SupplyProjection, MeasureIssue) {
	opening, issue := pantryBalance(item, today)
	if issue != "" {
		return nil, issue
	}
	daily, _ := measured(item.Daily)
	since := cmp.Or(item.Counted, item.Updated)
	if daily > 0 {
		if _, ok := model.ParseDay(string(since)); !ok || since > today {
			return nil, InvalidStock
		}
	}
	if item.Expires != "" {
		if _, ok := model.ParseDay(string(item.Expires)); !ok {
			return nil, InvalidStock
		}
	}
	row := &SupplyProjection{Opening: opening, Remaining: opening, Dates: dates}
	for i := range dates {
		d := &dates[i]
		if item.Expires != "" && d.Date > item.Expires {
			d.Expired = row.Remaining
			row.Expired += d.Expired
			row.Remaining = 0
		}
		// Estimate(today) already accounts for elapsed days since the
		// count. The next daily decrement belongs to tomorrow.
		if i > 0 {
			d.Daily = daily
		}
		row.DailyUse += d.Daily
		row.MealUse += d.Meals
		demand := d.Daily + d.Meals
		take := min(demand, row.Remaining)
		d.Short = demand - take
		row.FromStock += take
		row.Remaining -= take
		d.Remaining = row.Remaining
		if d.Short > 0 && row.FirstGap == "" {
			row.FirstGap = d.Date
		}
		if d.Date < shop {
			row.BeforeShort += d.Short
		} else {
			row.AfterShort += d.Short
		}
	}
	return row, ""
}

func (row *SupplyRow) propose(purchases []model.Buy) {
	if len(purchases) > maxSupplyPurchases {
		row.Issue = UnknownPurchase
		return
	}
	for _, p := range purchases {
		amount, ok := measured(p.Amount)
		if !ok || amount <= 0 || p.Unit != row.Unit {
			row.Issue = UnknownPurchase
			continue
		}
		row.Pending += amount
	}
	if row.Issue != "" {
		return
	}
	// The trip cannot remedy an earlier shortage. Closing reserve is
	// separate from consumption and is considered only once.
	reserve := max(0, row.Reserve-row.Remaining)
	exact := max(0, row.AfterShort+reserve-row.Pending)
	proposal := &SupplyProposal{ReserveGap: reserve, Ungrouped: exact, Add: exact}
	if row.Pack > 0 && exact > 0 {
		packs := (exact + row.Pack - 1) / row.Pack
		proposal.Packs = int64(packs)
		proposal.Add = packs * row.Pack
		proposal.Surplus = proposal.Add - exact
	}
	if proposal.Add > maxMeasuredUnits*1000 {
		row.Issue = InvalidAmount
		return
	}
	proposal.Closing = row.Remaining + row.Pending + proposal.Add - row.AfterShort
	row.Proposal = proposal
	row.CanAdd = proposal.Add > 0
}

type supplyDemand struct {
	dates []SupplyDate
	issue MeasureIssue
}

func (q SupplyRequest) demand(k kitchen, plan *SupplyPlan, meals []model.Meal) (map[string]*supplyDemand, error) {
	demand := map[string]*supplyDemand{}
	for _, input := range q.Items {
		d := &supplyDemand{dates: make([]SupplyDate, q.Days)}
		for i := range d.dates {
			d.dates[i].Date = plan.Today.Add(i)
		}
		demand[input.ID] = d
	}
	lines := 0
	for _, meal := range meals {
		if _, ok := k.recipes[meal.RecipeID]; !ok || meal.RecipeID == "" {
			plan.UnknownMeals++
			continue
		}
		sheet, err := k.sheet(meal.RecipeID)
		if err != nil {
			return nil, err
		}
		if sheet.Issue != "" {
			plan.UnknownMeals++
		}
		lines += len(sheet.Ingredients)
		if lines > maxMealLines {
			return nil, model.Conflict(model.MealProblem("too_many"))
		}
		for _, ingredient := range sheet.Ingredients {
			d := demand[ingredient.ItemID]
			if d == nil {
				continue
			}
			if ingredient.Issue != "" {
				d.issue = ingredient.Issue
				continue
			}
			d.dates[meal.Date.Sub(plan.Today)].Meals += ingredient.Amount
		}
	}
	return demand, nil
}

type supplyPending struct {
	Item   string
	ID     string
	Amount Quantity
}

func PlanSupply(home *model.Home, today model.Day, q SupplyRequest) (SupplyPlan, error) {
	var none SupplyPlan
	if err := q.Validate(); err != nil {
		return none, err
	}
	window, meals, err := (MealWindow{Days: q.Days}).selectMeals(home, today)
	if err != nil {
		return none, err
	}
	if _, ok := model.ParseDay(string(window.Through)); !ok || q.ShopOn < today || q.ShopOn > window.Through {
		return none, model.InvalidParams(model.MealProblem("supply_date"))
	}
	plan := SupplyPlan{Today: today, Through: window.Through, ShopOn: q.ShopOn, Complete: true, Meals: len(meals), Unscheduled: window.Unscheduled}
	kitchen := kitchenOf(home)
	demand, err := q.demand(kitchen, &plan, meals)
	if err != nil {
		return none, err
	}
	var pending []supplyPending
	for _, in := range q.Items {
		item, found := kitchen.items[in.ID]
		pack, _ := measured(in.Pack)
		reserve, _ := measured(in.Reserve)
		purchases := kitchen.purchases[in.ID]
		row := SupplyRow{ID: in.ID, Name: item.Title, Unit: in.Unit, Category: item.Category, Pack: pack,
			Reserve: reserve, Expires: item.Expires, PendingLines: len(purchases)}
		d := demand[in.ID]
		switch {
		case !found:
			row.Issue = MissingItem
		case in.Unit != item.Unit:
			row.Issue = UnitChanged
		case plan.UnknownMeals > 0 || plan.Unscheduled > 0:
			row.Issue = "unknown_meal_demand"
		case d.issue != "":
			row.Issue = d.issue
		default:
			row.SupplyProjection, row.Issue = projectSupply(item, d.dates, today, q.ShopOn)
			if row.SupplyProjection != nil {
				if row.BeforeShort > 0 {
					plan.BeforeTrip++
				}
				row.propose(purchases)
				if row.Issue == "" {
					for _, buy := range purchases {
						qty, _ := measured(buy.Amount)
						pending = append(pending, supplyPending{item.ID, buy.ID, qty})
					}
				}
			}
		}
		if row.CanAdd {
			plan.Addable++
		}
		if row.Issue != "" {
			plan.Complete = false
		}
		plan.Items = append(plan.Items, row)
	}
	if data, err := json.Marshal(plan); err != nil || len(data) > 48<<10 {
		return none, model.Conflict(model.MealProblem("too_many"))
	}
	slices.SortFunc(pending, func(a, b supplyPending) int {
		return cmp.Or(cmp.Compare(a.Item, b.Item), cmp.Compare(a.ID, b.ID), cmp.Compare(a.Amount, b.Amount))
	})
	// Count a replacement purchase as a change even if its amount is
	// identical. Keep purchase notes, prices and other items out.
	plan.Revision, err = planRevision("supply-trip-v1", struct {
		Plan    SupplyPlan
		Pending []supplyPending
	}{plan, pending})
	if err != nil {
		return none, err
	}
	return plan, nil
}

func (q SupplyRequest) ValidateSelection(ids []string) error {
	invalid := model.InvalidParams(model.MealProblem("supply_selection"))
	if len(ids) == 0 || len(ids) > len(q.Items) {
		return invalid
	}
	remaining := map[string]bool{}
	for _, item := range q.Items {
		remaining[item.ID] = true
	}
	for _, id := range ids {
		if !remaining[id] {
			return invalid
		}
		delete(remaining, id)
	}
	return nil
}

func (p SupplyPlan) Selected(revision string, ids []string) ([]SupplyRow, error) {
	if revision == "" || revision != p.Revision {
		return nil, model.Conflict(model.MealProblem("supply_changed"))
	}
	var rows []SupplyRow
	for _, row := range p.Items {
		if !slices.Contains(ids, row.ID) {
			continue
		}
		if !row.CanAdd || row.Issue != "" || row.Proposal == nil || row.Proposal.Add <= 0 {
			return nil, model.Conflict(model.MealProblem("supply_selection"))
		}
		rows = append(rows, row)
	}
	if len(rows) == 0 || len(rows) != len(ids) {
		return nil, model.InvalidParams(model.MealProblem("supply_selection"))
	}
	return rows, nil
}
