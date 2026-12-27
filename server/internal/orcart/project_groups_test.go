package orcart_test

import (
	"context"
	"testing"

	"github.com/nwverse/persona/server/internal/orcart"
	"github.com/nwverse/persona/server/internal/orcart/orcarttest"
)

func TestProjectGroupChangesStayOnTheVerifiedRuntime(t *testing.T) {
	f := orcarttest.New(t)
	c := &orcart.Client{MetaPath: f.MetaPath}
	ctx := t.Context()
	if _, err := c.Probe(ctx); err != nil {
		t.Fatal(err)
	}
	id := c.RuntimeID()
	const create = "projectGroup.create"
	c.ReadOnly = true
	if err := c.ChangeProjectGroup(ctx, id, create, nil, nil); err == nil {
		t.Fatal("read-only group write")
	}
	c.ReadOnly = false
	if err := c.ChangeProjectGroup(ctx, "stale", create, nil, nil); err == nil {
		t.Fatal("wrong runtime")
	}
	if err := c.ChangeProjectGroup(ctx, id, "repo.rm", nil, nil); err == nil {
		t.Fatal("unrelated method")
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if err := c.ChangeProjectGroup(canceled, id, create, nil, nil); err == nil {
		t.Fatal("canceled write")
	}
	if calls := f.Trace(); len(calls) != 0 {
		t.Fatalf("unexpected mutation: %v", calls)
	}
}
