package ui

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/pluginkit/spaces/store"
)

func TestConcurrentPageRendersShareDefaultDraftStore(t *testing.T) {
	a := New(store.Open(""), testLoc, nil)
	a.now = func() time.Time { return testNow }
	const workers = 8
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := a.Page().Render(context.Background(), request(state{}, nil, ""))
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
}
