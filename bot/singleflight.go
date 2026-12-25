package bot

import (
	"context"
	"sync"
	"time"
)

type flightCall[T any] struct {
	done chan struct{}
	val  T
	err  error
}

// singleFlight deduplicates concurrent calls by key while letting each
// caller cancel independently without aborting shared work.
type singleFlight[T any] struct {
	mu    sync.Mutex
	calls map[string]*flightCall[T]
}

// Do runs fn for key, deriving the shared timeout context from baseCtx so
// individual caller cancellations do not abort waiters while bot shutdown does.
func (g *singleFlight[T]) Do(ctx, baseCtx context.Context, key string, sharedTimeout time.Duration, fn func(context.Context) (T, error)) (T, error) {
	var zero T
	if err := ctx.Err(); err != nil {
		return zero, err
	}

	g.mu.Lock()
	if g.calls == nil {
		g.calls = make(map[string]*flightCall[T])
	}
	if call, ok := g.calls[key]; ok {
		g.mu.Unlock()
		return waitFlight(ctx, call)
	}

	call := &flightCall[T]{done: make(chan struct{})}
	g.calls[key] = call
	g.mu.Unlock()

	if baseCtx == nil {
		baseCtx = context.Background()
	}

	go func() {
		sharedCtx := baseCtx
		if sharedTimeout > 0 {
			var cancel context.CancelFunc
			sharedCtx, cancel = context.WithTimeout(baseCtx, sharedTimeout)
			defer cancel()
		}
		defer func() {
			g.mu.Lock()
			delete(g.calls, key)
			g.mu.Unlock()
			close(call.done)
		}()
		call.val, call.err = fn(sharedCtx)
	}()

	return waitFlight(ctx, call)
}

func waitFlight[T any](ctx context.Context, call *flightCall[T]) (T, error) {
	var zero T
	select {
	case <-call.done:
		return call.val, call.err
	case <-ctx.Done():
		return zero, ctx.Err()
	}
}
