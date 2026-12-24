// Package standstill limits how long a request may make no progress, as httpx's timeouts do: a large photo on a slow line
// takes as long as it takes, while a service that has gone silent is given up.
package standstill

import (
	"context"
	"io"
	"time"
)

// ErrTimeout is a request that made no progress for too long.
var ErrTimeout error = timeout{}

type timeout struct{}

func (timeout) Error() string { return "no answer in time" }
func (timeout) Timeout() bool { return true }

// Watch ends its context when nothing has moved for the limit.
type Watch struct {
	ctx   context.Context
	timer *time.Timer
	limit time.Duration
}

// Start begins to watch. The request must use the returned context, and stop must be called when it is over.
func Start(parent context.Context, limit time.Duration) (ctx context.Context, w *Watch, stop func()) {
	ctx, cancel := context.WithCancelCause(parent)
	w = &Watch{ctx: ctx, limit: limit, timer: time.AfterFunc(limit, func() { cancel(ErrTimeout) })}
	return ctx, w, func() {
		w.timer.Stop()
		cancel(context.Canceled)
	}
}

// Reader is r, whose every read counts as progress: for the body sent and the body received.
func (w *Watch) Reader(r io.Reader) io.Reader { return reader{r, w} }

type reader struct {
	io.Reader
	watch *Watch
}

func (r reader) Read(p []byte) (int, error) {
	n, err := r.Reader.Read(p)
	// A timer that has fired stays so: the context is over
	if r.watch.ctx.Err() == nil {
		r.watch.timer.Reset(r.watch.limit)
	}
	return n, err
}

// Err is err, or ErrTimeout if the request failed because nothing moved.
func (w *Watch) Err(err error) error {
	if err != nil && context.Cause(w.ctx) == ErrTimeout {
		return ErrTimeout
	}
	return err
}
