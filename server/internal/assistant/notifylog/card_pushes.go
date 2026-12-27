package notifylog

import (
	"context"
	"sync"
)

// CardPushes tracks asynchronous card deliveries through their last callback.
// The zero value accepts pushes.
type CardPushes struct {
	mu         sync.Mutex
	inflight   int
	pushClosed bool
	idle       chan struct{}
}

// Go admits a delivery before starting it. Late callers start no work.
func (p *CardPushes) Go(deliver func()) {
	p.mu.Lock()
	if p.pushClosed {
		p.mu.Unlock()
		return
	}
	p.inflight++
	p.mu.Unlock()
	go func() {
		defer p.done()
		deliver()
	}()
}

func (p *CardPushes) done() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.inflight--
	if p.inflight == 0 && p.idle != nil {
		close(p.idle)
		p.idle = nil
	}
}

// Drain waits for the next idle point. Only shutdown seals admission, even
// when ctx has expired. A later handover batch gets its own completion signal.
func (p *CardPushes) Drain(ctx context.Context, stopping bool) bool {
	p.mu.Lock()
	if stopping {
		p.pushClosed = true
	}
	if p.inflight == 0 {
		p.mu.Unlock()
		return true
	}
	if p.idle == nil {
		p.idle = make(chan struct{})
	}
	idle := p.idle
	p.mu.Unlock()
	select {
	case <-idle:
		return true
	case <-ctx.Done():
		return false
	}
}
