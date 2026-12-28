package ops

import (
	"time"

	"github.com/nwverse/persona-extensions/extensions/household/internal/model"
	"github.com/nwverse/persona-extensions/extensions/household/internal/rules"
	"github.com/nwverse/persona-extensions/pluginkit/spaces/kernel"
)

type SupplyAddition struct {
	BuyID       string         `json:"buy_id"`
	ItemID      string         `json:"item_id"`
	Name        string         `json:"name"`
	Unit        string         `json:"unit,omitempty"`
	Amount      rules.Quantity `json:"amount"`
	Pending     rules.Quantity `json:"existing_pending"`
	BeforeShort rules.Quantity `json:"short_before_trip"`
	Pack        rules.Quantity `json:"pack_size,omitempty"`
	Packs       int64          `json:"packs,omitempty"`
}

type SupplyReceipt struct {
	ShopOn  model.Day        `json:"shop_on"`
	Through model.Day        `json:"through"`
	Added   []SupplyAddition `json:"added"`
}

// AddSupply appends a pending purchase for each selected row. The
// shopping date is an estimate and confers no delivery or reservation.
func AddSupply(b *kernel.Base, req rules.SupplyRequest, revision string, ids []string, now time.Time, loc *time.Location) (SupplyReceipt, error) {
	var out SupplyReceipt
	if err := req.ValidateSelection(ids); err != nil {
		return out, err
	}
	err := tx(b, now, loc, func(nb *kernel.Base, sp *kernel.Space, today model.Day) error {
		plan, err := rules.PlanSupply(model.Load(sp, loc), today, req)
		if err != nil {
			return err
		}
		rows, err := plan.Selected(revision, ids)
		if err != nil {
			return err
		}
		if len(sp.Entities)+len(rows) > kernel.MaxEntities {
			return model.Conflict(model.MealProblem("supply_capacity"))
		}
		out.ShopOn, out.Through = plan.ShopOn, plan.Through
		for _, row := range rows {
			values := map[string]any{
				"item": []string{row.ID}, "amount": row.Proposal.Add.Units(), "reason": model.ReasonManual,
			}
			if row.Unit != "" {
				values["unit"] = row.Unit
			}
			if row.Category != "" {
				values["category"] = row.Category
			}
			buy, err := sp.PutEntity(nb, kernel.EntityInput{Type: model.TBuy, Title: strPtr(row.Name),
				Status: strPtr(model.BuyTodo), Values: values}, now)
			if err != nil {
				return err
			}
			out.Added = append(out.Added, SupplyAddition{
				BuyID: buy.ID, ItemID: row.ID, Name: row.Name, Unit: row.Unit, Amount: row.Proposal.Add,
				Pending: row.Pending, BeforeShort: row.BeforeShort, Pack: row.Pack, Packs: row.Proposal.Packs,
			})
		}
		return nil
	})
	if err != nil {
		return SupplyReceipt{}, err
	}
	return out, nil
}
