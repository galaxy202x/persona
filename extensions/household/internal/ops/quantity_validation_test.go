package ops

import (
	"math"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/household/internal/model"
)

func TestPurchaseRejectsNegativeAmounts(t *testing.T) {
	b := newBase()
	item := create(t, b, model.TItem, "牛奶", map[string]any{"qty": 10.0, "unit": "盒"})
	negative := create(t, b, model.TBuy, "牛奶", map[string]any{"item": []string{item.ID}, "amount": -3.0, "unit": "盒"})
	before := snapshot(t, b)
	if _, err := Purchase(b, negative.ID, true, now, shanghai); err == nil {
		t.Fatal("a negative purchase amount succeeded")
	}
	if snapshot(t, b) != before {
		t.Fatal("a refused purchase changed the base")
	}

	refill := newBase()
	refillItem := create(t, refill, model.TItem, "鸡蛋", map[string]any{"qty": 10.0, "unit": "个", "refill": -2.0})
	fromRefill := create(t, refill, model.TBuy, "鸡蛋", map[string]any{"item": []string{refillItem.ID}, "amount": 0.0, "unit": "个"})
	before = snapshot(t, refill)
	if _, err := Purchase(refill, fromRefill.ID, true, now, shanghai); err == nil {
		t.Fatal("a negative refill amount succeeded")
	}
	if snapshot(t, refill) != before {
		t.Fatal("a refused refill purchase changed the base")
	}
}

func TestUseRejectsNonFiniteAmount(t *testing.T) {
	b := newBase()
	item := create(t, b, model.TItem, "牛奶", map[string]any{"qty": 10.0, "unit": "盒"})
	before := snapshot(t, b)
	for _, amount := range []float64{math.Inf(1), math.Inf(-1), math.NaN()} {
		if _, err := Use(b, item.ID, amount, now, shanghai); err == nil {
			t.Fatalf("Use(%v) succeeded", amount)
		}
		if snapshot(t, b) != before {
			t.Fatalf("Use(%v) changed the base", amount)
		}
	}
}
