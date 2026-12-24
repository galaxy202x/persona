package projecttodo

import (
	"context"
	"testing"
	"time"
)

// What after-effects report once their time is up was not observed done: nothing of it is taken (every follow-up is then
// recorded as manual).
func TestEffectsPastTheirLimitReportNothing(t *testing.T) {
	report := map[string]string{"todo_row_set": "fulfilled"}
	late := func(ctx context.Context) map[string]string { <-ctx.Done(); return report }
	if marks := runEffects(context.Background(), time.Millisecond, late); marks != nil {
		t.Fatalf("taken after the limit: %v", marks)
	}
	gone, cancel := context.WithCancel(context.Background())
	cancel()
	inTime := func(ctx context.Context) map[string]string {
		if ctx.Err() != nil {
			t.Error("the request's cancellation reached the after-effects")
		}
		return report
	}
	if marks := runEffects(gone, time.Minute, inTime); marks["todo_row_set"] != "fulfilled" {
		t.Fatalf("in time: %v", marks)
	}
}
