package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestHealthPageSeparatesRefusalAndUnreadableSections(t *testing.T) {
	const day = "2026-06-05"
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	// Older releases finished days with skipped unreadable replies. The health
	// page must still render those saved reports alongside policy refusals.
	st.S.Runs = append(st.S.Runs, &store.Run{
		Kind: "daily", Period: day, Finished: "2026-06-06T03:00:00Z",
		Counts: map[string]int{"daily_refused_lines": 4},
		Refusals: []store.Refusal{
			{Step: "daily", Day: day, Name: "Orchard Refused Chat", From: 1, To: 4, Lines: 4, Outcome: store.RefusalSkipped},
			{Step: "daily", Day: day, Name: "Bakery Truncated Chat", From: 1, To: 4, Lines: 4, Outcome: store.RefusalSkipped, Cause: store.RefusalCauseUnreadable},
		},
	})
	a := &app{c: &curate.Curator{St: st, Cfg: curate.Defaults(), Live: &curate.Live{}}}
	st.Lock()
	a.c.Publish()
	st.Unlock()
	v, err := a.health(context.Background(), &ext.UIRequest{})
	if err != nil {
		t.Fatalf("health: %v", err)
	}

	var refSec, unrSec *wire.Section
	for i := range v.Sections {
		sec := &v.Sections[i]
		switch sec.Title {
		case "模型拒答 " + day:
			refSec = sec
		case "回复截断或不可解析 " + day:
			unrSec = sec
		}
	}
	if refSec == nil {
		t.Fatalf("health view missing refusal section %q", "模型拒答 "+day)
	}
	if unrSec == nil {
		t.Fatalf("health view missing unreadable section %q", "回复截断或不可解析 "+day)
	}
	refJSON, _ := json.Marshal(refSec)
	unrJSON, _ := json.Marshal(unrSec)
	if !strings.Contains(string(refJSON), "Orchard Refused Chat") || strings.Contains(string(refJSON), "Bakery Truncated") {
		t.Fatalf("refusal section mixed rows: %s", string(refJSON))
	}
	if !strings.Contains(string(unrJSON), "Bakery Truncated Ch…") || strings.Contains(string(unrJSON), "Orchard Refused") {
		t.Fatalf("unreadable section mixed rows: %s", string(unrJSON))
	}
	if !strings.Contains(refSec.Footer, "跳过 1 批，摘要没读 4 行。") {
		t.Fatalf("refusal footer = %q", refSec.Footer)
	}
	if !strings.Contains(unrSec.Footer, "跳过 1 批，摘要没读 4 行。") {
		t.Fatalf("unreadable footer = %q", unrSec.Footer)
	}
}
