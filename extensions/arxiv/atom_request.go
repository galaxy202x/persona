package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"
)

// One queue for all requests to the public API in this extension
// process. Hold the slot until the response body has been closed.
type atomQueue struct {
	slot  chan struct{}
	next  time.Time
	clock func() time.Time
	pause func(context.Context, time.Duration) error
}

const atomRequestInterval = 3 * time.Second

func publicQueue() *atomQueue {
	return &atomQueue{slot: make(chan struct{}, 1), clock: time.Now, pause: func(ctx context.Context, delay time.Duration) error {
		timer := time.NewTimer(delay)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
			return nil
		}
	}}
}

func (q *atomQueue) acquire(ctx context.Context) (func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if q == nil {
		return func() {}, nil
	}
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case q.slot <- struct{}{}:
	}
	release := func() { <-q.slot }
	if delay := q.next.Sub(q.clock()); delay > 0 {
		if err := q.pause(ctx, delay); err != nil {
			release()
			return nil, err
		}
	}
	if err := ctx.Err(); err != nil {
		release()
		return nil, err
	}
	q.next = q.clock().Add(atomRequestInterval)
	return release, nil
}

func (c *client) atom(ctx context.Context, query url.Values, limit int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+"/api/query", nil)
	if err != nil {
		return nil, errUnavailable
	}
	req.URL.RawQuery = query.Encode()
	req.Header.Set("Accept", "application/atom+xml")
	release, err := c.queue.acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	res, err := c.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errUnavailable
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("arXiv returned HTTP %d", res.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errUnavailable
	}
	if int64(len(data)) > limit {
		return nil, errors.New("arXiv returned an oversized response")
	}
	return data, nil
}
