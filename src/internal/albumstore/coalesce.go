package albumstore

import (
	"context"
	"sync"
)

// coalescer lets concurrent callers share one expensive read without ever
// seeing stale data: a caller only joins a run that has not started yet, so
// the result always includes writes that finished before the caller arrived.
// (Plain singleflight would let callers join a run already in progress.)
type coalescer struct {
	fn func() ([]byte, error)

	mu      sync.Mutex
	pending *run // created but not started; new callers join it
	last    *run // most recently created run
}

type run struct {
	done chan struct{}
	val  []byte
	err  error
}

func (c *coalescer) get(ctx context.Context) ([]byte, error) {
	c.mu.Lock()
	r := c.pending
	if r == nil {
		r = &run{done: make(chan struct{})}
		prev := c.last
		c.pending, c.last = r, r
		go c.execute(r, prev)
	}
	c.mu.Unlock()

	select {
	case <-r.done:
		return r.val, r.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (c *coalescer) execute(r, prev *run) {
	if prev != nil {
		<-prev.done
	}
	c.mu.Lock()
	c.pending = nil
	c.mu.Unlock()
	r.val, r.err = c.fn()
	close(r.done)
}
