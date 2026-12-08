package triage

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func quietLogger() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func TestPoolProcessesAllJobsConcurrently(t *testing.T) {
	var (
		mu        sync.Mutex
		seen      = map[uint]bool{}
		running   atomic.Int32
		maxActive atomic.Int32
	)
	handler := func(ctx context.Context, id uint) error {
		n := running.Add(1)
		for {
			m := maxActive.Load()
			if n <= m || maxActive.CompareAndSwap(m, n) {
				break
			}
		}
		time.Sleep(20 * time.Millisecond)
		running.Add(-1)
		mu.Lock()
		seen[id] = true
		mu.Unlock()
		return nil
	}

	p := NewPool(4, 20, handler, quietLogger())
	p.Start()
	for id := uint(1); id <= 12; id++ {
		if !p.Enqueue(id) {
			t.Fatalf("enqueue %d failed", id)
		}
	}

	deadline := time.Now().Add(3 * time.Second)
	for {
		mu.Lock()
		n := len(seen)
		mu.Unlock()
		if n == 12 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("only %d/12 jobs processed", n)
		}
		time.Sleep(5 * time.Millisecond)
	}
	if err := p.Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	if maxActive.Load() < 2 || maxActive.Load() > 4 {
		t.Fatalf("expected 2-4 concurrent workers, saw %d", maxActive.Load())
	}
}

func TestEnqueueNeverBlocksWhenQueueFull(t *testing.T) {
	release := make(chan struct{})
	started := make(chan struct{}, 1)
	p := NewPool(1, 2, func(ctx context.Context, id uint) error {
		started <- struct{}{}
		<-release
		return nil
	}, quietLogger())
	p.Start()

	p.Enqueue(1)
	<-started // worker is busy with job 1; queue (cap 2) is empty

	if !p.Enqueue(2) || !p.Enqueue(3) {
		t.Fatal("expected jobs 2 and 3 to fit in the queue")
	}
	done := make(chan bool, 1)
	go func() { done <- p.Enqueue(4) }()
	select {
	case ok := <-done:
		if ok {
			t.Fatal("expected Enqueue to report a full queue")
		}
	case <-time.After(time.Second):
		t.Fatal("Enqueue blocked on a full queue")
	}

	close(release)
	_ = p.Shutdown(context.Background())
}

func TestShutdownWaitsForInFlightJobsAndRejectsNewOnes(t *testing.T) {
	started := make(chan struct{})
	var finished atomic.Bool
	p := NewPool(1, 5, func(ctx context.Context, id uint) error {
		close(started)
		time.Sleep(100 * time.Millisecond)
		finished.Store(true)
		return nil
	}, quietLogger())
	p.Start()
	p.Enqueue(1)
	<-started

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := p.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	if !finished.Load() {
		t.Fatal("Shutdown returned before the in-flight job finished")
	}
	if p.Enqueue(2) {
		t.Fatal("Enqueue must fail after Shutdown")
	}
	// Second Shutdown is safe.
	if err := p.Shutdown(context.Background()); err != nil {
		t.Fatalf("second Shutdown: %v", err)
	}
}

func TestShutdownDeadlineCancelsInFlightJobs(t *testing.T) {
	started := make(chan struct{})
	gotCancel := make(chan error, 1)
	p := NewPool(1, 1, func(ctx context.Context, id uint) error {
		close(started)
		<-ctx.Done() // a long AI call that respects cancellation
		gotCancel <- ctx.Err()
		return ctx.Err()
	}, quietLogger())
	p.Start()
	p.Enqueue(1)
	<-started

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if err := p.Shutdown(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected deadline error, got %v", err)
	}
	select {
	case err := <-gotCancel:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected job context canceled, got %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("in-flight job was not canceled")
	}
}

func TestWorkerSurvivesPanicsAndErrors(t *testing.T) {
	var processed atomic.Int32
	p := NewPool(1, 5, func(ctx context.Context, id uint) error {
		processed.Add(1)
		switch id {
		case 1:
			panic("boom")
		case 2:
			return errors.New("ollama unavailable")
		}
		return nil
	}, quietLogger())
	p.Start()
	for id := uint(1); id <= 3; id++ {
		p.Enqueue(id)
	}

	deadline := time.Now().Add(2 * time.Second)
	for processed.Load() < 3 {
		if time.Now().After(deadline) {
			t.Fatalf("worker stopped after a panic/error; processed %d/3", processed.Load())
		}
		time.Sleep(5 * time.Millisecond)
	}
	_ = p.Shutdown(context.Background())
}
