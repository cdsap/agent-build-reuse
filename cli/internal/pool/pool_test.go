package pool

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

func TestForEachProcessesAllItemsConcurrently(t *testing.T) {
	items := make([]int, 200)
	for i := range items {
		items[i] = i + 1
	}
	out := make([]int, len(items))
	err := ForEach(context.Background(), 8, items, func(_ context.Context, idx, v int) error {
		out[idx] = v * 2
		return nil
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	for i, v := range out {
		if v != (i+1)*2 {
			t.Fatalf("out[%d] = %d, want %d", i, v, (i+1)*2)
		}
	}
}

func TestForEachCancelsSiblingsOnFirstError(t *testing.T) {
	sentinel := errors.New("boom")
	var processed atomic.Int32
	items := make([]int, 100)
	err := ForEach(context.Background(), 4, items, func(ctx context.Context, idx, _ int) error {
		processed.Add(1)
		if idx == 0 {
			return sentinel
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(150 * time.Millisecond):
			return nil
		}
	})
	if !errors.Is(err, sentinel) {
		t.Fatalf("expected sentinel error, got %v", err)
	}
	if processed.Load() >= 50 {
		t.Fatalf("expected early cancellation, processed=%d", processed.Load())
	}
}

func TestForEachRespectsAlreadyCancelledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var ran atomic.Int32
	err := ForEach(ctx, 4, []string{"a", "b", "c"}, func(_ context.Context, _ int, _ string) error {
		ran.Add(1)
		return nil
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
	if ran.Load() != 0 {
		t.Fatalf("expected 0 executions on cancelled ctx, got %d", ran.Load())
	}
}

func TestForEachEmptyAndZeroWorkers(t *testing.T) {
	if err := ForEach[int](nil, 0, nil, func(_ context.Context, _, _ int) error { return nil }); err != nil {
		t.Fatalf("empty ForEach returned error: %v", err)
	}
	var sum atomic.Int32
	if err := ForEachIndex(nil, 0, 5, func(_ context.Context, i int) error {
		sum.Add(int32(i))
		return nil
	}); err != nil {
		t.Fatalf("ForEachIndex(0 workers) returned error: %v", err)
	}
	if sum.Load() != 10 {
		t.Fatalf("expected sum 10, got %d", sum.Load())
	}
}
