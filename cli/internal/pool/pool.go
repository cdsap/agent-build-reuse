package pool

import (
	"context"
	"sync"
)

// ForEach runs fn concurrently across items using at most workers goroutines.
// On the first non-nil error (or parent context cancellation), sibling workers
// observe a cancelled child context and stop claiming remaining items.
func ForEach[T any](ctx context.Context, workers int, items []T, fn func(context.Context, int, T) error) error {
	if len(items) == 0 {
		return nil
	}
	return ForEachIndex(ctx, workers, len(items), func(c context.Context, idx int) error {
		return fn(c, idx, items[idx])
	})
}

// ForEachIndex runs fn concurrently for every index in [0, count) using at most
// workers goroutines, cancelling siblings on the first non-nil error.
func ForEachIndex(ctx context.Context, workers, count int, fn func(context.Context, int) error) error {
	if count <= 0 {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if workers <= 0 {
		workers = 1
	}
	if workers > count {
		workers = count
	}

	childCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	var (
		mu       sync.Mutex
		nextIdx  int
		firstErr error
		wg       sync.WaitGroup
	)

	claim := func() (int, bool) {
		mu.Lock()
		defer mu.Unlock()
		if firstErr != nil || nextIdx >= count || childCtx.Err() != nil {
			return 0, false
		}
		i := nextIdx
		nextIdx++
		return i, true
	}

	recordErr := func(err error) {
		if err == nil {
			return
		}
		mu.Lock()
		if firstErr == nil {
			firstErr = err
			cancel()
		}
		mu.Unlock()
	}

	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				idx, ok := claim()
				if !ok {
					return
				}
				if err := fn(childCtx, idx); err != nil {
					recordErr(err)
					return
				}
			}
		}()
	}
	wg.Wait()

	if firstErr != nil {
		return firstErr
	}
	return ctx.Err()
}
