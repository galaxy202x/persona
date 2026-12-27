package rules

import (
	"cmp"
	"encoding/json"
	"slices"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/household/internal/model"
)

// MealWindow forecasts the next Days including today, or a specific meal
// the owner is about to record today. Never deduct a future meal in advance.
type MealWindow struct {
	Days   int    `json:"days,omitempty"`
	MealID string `json:"meal_id,omitempty"`
}

type MealPlan struct {
	Today       model.Day     `json:"today"`
	Through     model.Day     `json:"through"`
	Window      MealWindow    `json:"window"`
	Meals       []PlannedMeal `json:"meals"`
	Groceries   []Grocery     `json:"groceries"`
	Unscheduled int           `json:"unscheduled"`
	Complete    bool          `json:"complete"`
	CanShop     bool          `json:"can_shop"`
	CanCook     bool          `json:"can_cook"`
	Revision    string        `json:"revision,omitempty"`
}

type PlannedMeal struct {
	ID          string           `json:"meal_id"`
	Name        string           `json:"name"`
	Date        model.Day        `json:"date"`
	Slot        string           `json:"slot,omitempty"`
	RecipeID    string           `json:"recipe_id,omitempty"`
	RecipeName  string           `json:"recipe_name,omitempty"`
	Issue       MeasureIssue     `json:"issue,omitempty"`
	Ingredients []MealIngredient `json:"ingredients"`
	Covered     bool             `json:"covered"`
}

type MealIngredient struct {
	Ingredient
	Expires    model.Day   `json:"expires,omitempty"`
	Expired    bool        `json:"expired,omitempty"`
	Allocation *Allocation `json:"allocation,omitempty"`
}

type Allocation struct {
	Available Quantity `json:"available"`
	FromStock Quantity `json:"from_stock"`
	Shortage  Quantity `json:"shortage"`
	Remaining Quantity `json:"remaining"`
}

type Grocery struct {
	ItemID      string       `json:"item_id"`
	Name        string       `json:"name"`
	Unit        string       `json:"unit"`
	Required    Quantity     `json:"required"`
	FromStock   Quantity     `json:"from_stock"`
	Shortage    Quantity     `json:"shortage"`
	FirstNeeded model.Day    `json:"first_needed,omitempty"`
	Pending     *Quantity    `json:"pending,omitempty"`
	Add         *Quantity    `json:"add,omitempty"`
	Issue       MeasureIssue `json:"issue,omitempty"`
}

func (w MealWindow) selectMeals(home *model.Home, today model.Day) (MealPlan, []model.Meal, error) {
	plan := MealPlan{Window: w, Today: today, Through: today, Complete: true, Meals: []PlannedMeal{}, Groceries: []Grocery{}}
	if _, ok := model.ParseDay(string(today)); !ok {
		return MealPlan{}, nil, model.InvalidParams(model.MealProblem("bad_window"))
	}
	if w.MealID != "" {
		if w.Days != 0 {
			return MealPlan{}, nil, model.InvalidParams(model.MealProblem("bad_window"))
		}
	} else {
		if w.Days < 1 || w.Days > MaxMealDays {
			return MealPlan{}, nil, model.InvalidParams(model.MealProblem("bad_window"))
		}
		plan.Through = today.Add(w.Days - 1)
	}
	var meals []model.Meal
	for _, m := range home.Meals {
		if m.Status != model.MealPlan || w.MealID != "" && m.ID != w.MealID {
			continue
		}
		if _, ok := model.ParseDay(string(m.Date)); !ok {
			plan.Unscheduled++
			continue
		}
		if m.Date < today || m.Date > plan.Through {
			continue
		}
		if len(meals) == maxPlanMeals {
			return MealPlan{}, nil, model.Conflict(model.MealProblem("too_many"))
		}
		meals = append(meals, m)
	}
	if w.MealID != "" && len(meals) != 1 {
		return MealPlan{}, nil, model.Conflict(model.MealProblem("meal_gone"))
	}
	slot := func(value string) int {
		if i := slices.Index(model.Slots, value); i >= 0 {
			return i
		}
		return len(model.Slots)
	}
	slices.SortFunc(meals, func(a, b model.Meal) int {
		return cmp.Or(cmp.Compare(a.Date, b.Date), cmp.Compare(slot(a.Slot), slot(b.Slot)), strings.Compare(a.ID, b.ID))
	})
	return plan, meals, nil
}

// Allocate the estimated pantry once, in meal order. Estimate includes all
// daily use since the last count. Subtract only stock already allocated
// to earlier meals, never their shortages or outstanding shopping.
type mealLedger struct {
	kitchen
	used      map[string]Quantity
	uncertain map[string]bool
	totals    map[string]*Grocery
}

func (l *mealLedger) allocate(in Ingredient, on model.Day) MealIngredient {
	item := l.items[in.ItemID]
	line := MealIngredient{Ingredient: in, Expires: item.Expires, Expired: item.Expires != "" && item.Expires < on}
	if line.Issue != "" {
		l.uncertain[in.ItemID] = true
		return line
	}
	if l.uncertain[in.ItemID] {
		line.Issue = "earlier_need_unknown"
		return line
	}
	if !item.HasQty {
		line.Issue = UnknownStock
		return line
	}
	balance, ok := measured(Estimate(item, on))
	if _, valid := measured(item.Qty); !ok || !valid || item.Counted > on {
		line.Issue = InvalidStock
		return line
	}
	if _, valid := measured(item.Daily); !valid {
		line.Issue = InvalidStock
		return line
	}
	available := max(0, balance-l.used[item.ID])
	if line.Expired {
		available = 0
	}
	take := min(available, in.Amount)
	shortage := in.Amount - take
	line.Allocation = &Allocation{Available: available, FromStock: take, Shortage: shortage, Remaining: available - take}
	l.used[item.ID] += take
	g := l.totals[item.ID]
	if g == nil {
		g = &Grocery{ItemID: item.ID, Name: item.Title, Unit: item.Unit}
		l.totals[item.ID] = g
	}
	g.Required += in.Amount
	g.FromStock += take
	g.Shortage += shortage
	if shortage > 0 && g.FirstNeeded == "" {
		g.FirstNeeded = on
	}
	return line
}

func (l *mealLedger) reconcile(g Grocery) Grocery {
	if l.uncertain[g.ItemID] {
		g.Issue = "incomplete_demand"
		return g
	}
	var pending Quantity
	for _, buy := range l.purchases[g.ItemID] {
		n, ok := measured(buy.Amount)
		if !ok || n == 0 || buy.Unit != g.Unit {
			g.Issue = UnknownPurchase
			return g
		}
		pending += n
	}
	add := max(0, g.Shortage-pending)
	if add > maxMeasuredUnits*1000 {
		g.Issue = InvalidAmount
		return g
	}
	g.Pending = &pending
	g.Add = &add
	return g
}

// Forecast is shared by the read, approval and update paths. A partial
// result can explain what needs attention without authorizing a write.
func Forecast(h *model.Home, today model.Day, window MealWindow) (MealPlan, error) {
	plan, meals, err := window.selectMeals(h, today)
	if err != nil {
		return MealPlan{}, err
	}
	log := mealLedger{kitchen: kitchenOf(h), used: map[string]Quantity{}, uncertain: map[string]bool{}, totals: map[string]*Grocery{}}
	lines := 0
	for _, m := range meals {
		row := PlannedMeal{ID: m.ID, Name: m.Title, Date: m.Date, Slot: m.Slot, RecipeID: m.RecipeID, Ingredients: []MealIngredient{}}
		if _, found := log.recipes[m.RecipeID]; !found || m.RecipeID == "" {
			row.Issue = MissingRecipe
			plan.Complete = false
		} else {
			sheet, err := log.sheet(m.RecipeID)
			if err != nil {
				return MealPlan{}, err
			}
			row.RecipeName = sheet.Name
			row.Issue = sheet.Issue
			row.Covered = sheet.Complete
			if !sheet.Complete {
				plan.Complete = false
			}
			lines += len(sheet.Ingredients)
			if lines > maxMealLines {
				return MealPlan{}, model.Conflict(model.MealProblem("too_many"))
			}
			for _, in := range sheet.Ingredients {
				line := log.allocate(in, m.Date)
				if line.Allocation == nil {
					row.Covered = false
					plan.Complete = false
					log.uncertain[in.ItemID] = true
				} else if line.Allocation.Shortage > 0 {
					row.Covered = false
				}
				row.Ingredients = append(row.Ingredients, line)
			}
		}
		plan.Meals = append(plan.Meals, row)
	}
	// Cooking concerns the selected meal's stock only. A missing pending
	// purchase amount cannot make a fully stocked meal unsafe to record.
	plan.CanCook = window.MealID != "" && plan.Complete && len(plan.Meals) == 1 && plan.Meals[0].Covered
	additions := 0
	for _, g := range log.totals {
		entry := log.reconcile(*g)
		if entry.Issue != "" {
			plan.Complete = false
		}
		if entry.Add != nil && *entry.Add > 0 {
			additions++
		}
		plan.Groceries = append(plan.Groceries, entry)
	}
	slices.SortFunc(plan.Groceries, func(a, b Grocery) int {
		if (a.FirstNeeded == "") != (b.FirstNeeded == "") {
			if a.FirstNeeded == "" {
				return 1
			}
			return -1
		}
		return cmp.Or(cmp.Compare(a.FirstNeeded, b.FirstNeeded),
			strings.Compare(a.Name, b.Name), strings.Compare(a.ItemID, b.ItemID))
	})
	if additions > MaxRecipeItems {
		return MealPlan{}, model.Conflict(model.MealProblem("too_many"))
	}
	plan.CanShop = window.MealID == "" && plan.Complete && additions > 0
	if data, err := json.Marshal(plan); err != nil || len(data) > 60<<10 {
		return MealPlan{}, model.Conflict(model.MealProblem("too_many"))
	}
	version, err := planRevision("meal-plan-v1", plan)
	if err != nil {
		return MealPlan{}, err
	}
	plan.Revision = version
	return plan, nil
}
