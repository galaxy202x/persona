package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/persona-extensions/extensions/spaces/internal/ui"
	"github.com/nwverse/persona-extensions/pluginkit/spaces/kernel"
	"github.com/nwverse/persona-extensions/pluginkit/spaces/store"
)

// Reconnects can switch the data directory while requests are in flight.
// The extension must keep serving one complete store per request without a
// data race or a half-initialized app.
func TestConcurrentReconnectAndRequests(t *testing.T) {
	seed := func(dir, name string) {
		t.Helper()
		if err := store.Open(dir).Update(func(b *kernel.Base, _ time.Time) error {
			_, err := b.PutSpace(kernel.SpaceInput{Name: &name})
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	dirA, dirB := t.TempDir(), t.TempDir()
	seed(dirA, "Alpha")
	seed(dirB, "Bravo")
	p := program()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	initDir := func(dir string) error {
		in := &ext.Init{InitializeParams: wire.InitializeParams{Extension: &wire.ExtensionInfo{DataDir: dir}}}
		_, err := p.Init(ctx, in, nil)
		return err
	}
	if err := initDir(dirA); err != nil {
		t.Fatal(err)
	}
	page := func() *ext.UIRequest {
		r := &ext.UIRequest{}
		r.Contribution, r.Size, r.UIVersion = ui.PageUI, wire.SizeFull, 4
		return r
	}
	card := func() *ext.UIRequest {
		r := &ext.UIRequest{}
		r.Contribution, r.Size, r.UIVersion = ui.CardUI, wire.SizeCompact, 4
		return r
	}
	var renders, actions, inits, mutations atomic.Int64
	var wg sync.WaitGroup
	errs := make(chan error, 16)
	// One goroutine reconnects repeatedly between the two stores.
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 16; i++ {
			dir := dirA
			if i%2 == 1 {
				dir = dirB
			}
			if err := initDir(dir); err != nil {
				errs <- err
				return
			}
			inits.Add(1)
		}
	}()
	// One goroutine also mutates the current store to exercise the write path
	// while reconnects and reads run.
	wg.Add(1)
	go func() {
		defer wg.Done()
		req := page()
		req.Action = "create:blank"
		req.Values = map[string]string{"name": "Extra"}
		res, err := p.UI[ui.PageUI].Action(ctx, req)
		if err != nil || res == nil || res.View == nil {
			if err == nil {
				err = errors.New("mutation returned no result")
			}
			errs <- err
			return
		}
		if _, err := json.Marshal(res); err != nil {
			errs <- err
			return
		}
		mutations.Add(1)
	}()
	for worker := 0; worker < 4; worker++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 12; i++ {
				v, err := p.UI[ui.PageUI].Render(ctx, page())
				if err == nil && v == nil {
					err = errors.New("render returned no view")
				}
				if err != nil {
					errs <- err
					return
				}
				if _, err := json.Marshal(v); err != nil {
					errs <- err
					return
				}
				renders.Add(1)
				cardView, err := p.UI[ui.CardUI].Render(ctx, card())
				if err == nil && cardView == nil {
					err = errors.New("card render returned no view")
				}
				if err != nil {
					errs <- err
					return
				}
				renders.Add(1)
				req := page()
				req.Action = "unknown:x"
				res, err := p.UI[ui.PageUI].Action(ctx, req)
				if err == nil && (res == nil || res.View == nil) {
					err = errors.New("action returned no view")
				}
				if err != nil {
					errs <- err
					return
				}
				if _, err := json.Marshal(res); err != nil {
					errs <- err
					return
				}
				actions.Add(1)
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := initDir(dirA); err != nil {
		t.Fatal(err)
	}
	v, err := p.UI[ui.PageUI].Render(ctx, page())
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(raw, []byte("Alpha")) || bytes.Contains(raw, []byte("Bravo")) {
		t.Fatalf("final render did not isolate the reconnected store: %s", raw)
	}
	if renders.Load() == 0 || actions.Load() == 0 || inits.Load() == 0 || mutations.Load() == 0 {
		t.Fatalf("vacuous coverage renders=%d actions=%d inits=%d mutations=%d", renders.Load(), actions.Load(), inits.Load(), mutations.Load())
	}
	t.Logf("renders=%d actions=%d inits=%d mutations=%d", renders.Load(), actions.Load(), inits.Load(), mutations.Load())
}
