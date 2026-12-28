package ui

import (
	"context"
	"math"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/persona-extensions/extensions/token-usage/internal/budget"
	"github.com/nwverse/persona-extensions/extensions/token-usage/internal/hub"
	"github.com/nwverse/persona-extensions/extensions/token-usage/internal/store"
	"github.com/nwverse/persona-extensions/extensions/token-usage/internal/usage"
)

func TestCSVRowsSaturateOverflowingBuckets(t *testing.T) {
	st := &store.State{Format: 2, Days: []store.Day{{Date: "2026-11-13", Machine: "m-a", Buckets: []store.Bucket{
		{Minute: fixedNow().Unix(), Model: "alpha", Input: math.MaxInt64, Requests: math.MaxInt},
		{Minute: fixedNow().Unix() + 60, Model: "alpha", Input: math.MaxInt64, Requests: 1},
	}}}}
	rows := csvRows(st, pageState{Days: 7}, fixedNow(), loc, enTexts)
	if len(rows) != 1 {
		t.Fatalf("csvRows returned %d rows, want 1", len(rows))
	}
	if rows[0][4] != strconv.FormatInt(math.MaxInt64, 10) {
		t.Fatalf("CSV input = %q, want saturated MaxInt64", rows[0][4])
	}
	if rows[0][8] != strconv.Itoa(math.MaxInt) {
		t.Fatalf("CSV requests = %q, want saturated MaxInt", rows[0][8])
	}
}

func TestOverviewTrendAndRankingSaturateOverflow(t *testing.T) {
	trend := make([]usage.DayTotal, 61)
	for i := range trend {
		trend[i].Date = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).AddDate(0, 0, i).Format(time.DateOnly)
	}
	trend[0].Input = math.MaxInt64
	trend[1].Input = math.MaxInt64
	chart := trendChart(usage.Range{Days: len(trend), Trend: trend}, enTexts)
	if len(chart.Series) != 1 || len(chart.Series[0].Points) == 0 {
		t.Fatalf("trend chart = %+v", chart)
	}
	first := chart.Series[0].Points[0]
	if first.Value <= 0 || first.Display != formatTokens(math.MaxInt64) {
		t.Fatalf("weekly trend point = %+v, want saturated %s", first, formatTokens(math.MaxInt64))
	}

	shares := make([]usage.Share, topN+1)
	for i := range shares {
		shares[i] = usage.Share{Name: "model-" + strconv.Itoa(i), Tokens: usage.Tokens{Input: math.MaxInt64}}
	}
	section := ranking("By Model", "model", shares, enTexts)
	if len(section.Items) != topN+1 {
		t.Fatalf("ranking rows = %d, want %d with folded rest", len(section.Items), topN+1)
	}
	firstRow := section.Items[0]
	if firstRow.Ratio == nil || *firstRow.Ratio != 1 {
		t.Fatalf("ranking ratio = %v, want 1 for saturated shares", firstRow.Ratio)
	}
	lastRow := section.Items[topN]
	if lastRow.Label != enTexts.other {
		t.Fatalf("last ranking row = %+v, want folded other row", lastRow)
	}
}

func TestGatewayRatioHidesNonFinitePercent(t *testing.T) {
	huge := 1e308
	nan := math.NaN()
	inf := math.Inf(1)
	accounts := []hub.GatewayAccount{
		{Provider: "p1", Name: "huge", Status: "active", Windows: []hub.GatewayWindow{{Kind: "weekly", UsedRatio: &huge}}},
		{Provider: "p2", Name: "nan", Status: "active", Windows: []hub.GatewayWindow{{Kind: "weekly", UsedRatio: &nan}}},
		{Provider: "p3", Name: "inf", Status: "active", Windows: []hub.GatewayWindow{{Kind: "weekly", UsedRatio: &inf}}},
	}
	call := func(ctx context.Context, method string, out any) error {
		*(out.(*hub.GatewayAccounts)) = hub.GatewayAccounts{Accounts: accounts}
		return nil
	}
	a := New(filledStore(), budget.Open(""), hub.New("http://hub.example", "tok", call), fixedNow, func() *time.Location { return loc })
	v, err := a.Page(context.Background(), &ext.UIRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatalf("gateway view invalid: %v", err)
	}
	text := flatten(v)
	if strings.Contains(text, "Inf") || strings.Contains(text, "NaN") {
		t.Fatalf("gateway view shows a non-finite ratio:\n%s", text)
	}
}
