// Package triage runs AI ticket triage in the background with an in-memory worker pool.
package triage

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
)

// Handler processes one ticket. Returned errors are logged by the pool.
type Handler func(ctx context.Context, ticketID uint) error

// Pool is a fixed-size in-memory worker pool fed by a buffered channel.
//
// It is intentionally simple: jobs live only in memory, so anything still queued when the
// process stops is lost. Tickets keep triage_status=pending in the database in that case and
// can be re-enqueued on the next start.
type Pool struct {
	jobs    chan uint
	handler Handler
	workers int
	logger  *slog.Logger

	stopOnce sync.Once
	stopCh   chan struct{} // closed when Shutdown begins: no new jobs are accepted or started
	jobCtx   context.Context
	cancel   context.CancelFunc // cancels in-flight jobs if Shutdown's deadline passes
	wg       sync.WaitGroup
	started  bool
}

// NewPool creates a pool with the given number of workers and queue capacity.
func NewPool(workers, queueSize int, handler Handler, logger *slog.Logger) *Pool {
	if workers < 1 {
		workers = 1
	}
	if queueSize < 1 {
		queueSize = 1
	}
	jobCtx, cancel := context.WithCancel(context.Background())
	return &Pool{
		jobs:    make(chan uint, queueSize),
		handler: handler,
		workers: workers,
		logger:  logger,
		stopCh:  make(chan struct{}),
		jobCtx:  jobCtx,
		cancel:  cancel,
	}
}

// Start launches the workers. Call it once.
func (p *Pool) Start() {
	if p.started {
		return
	}
	p.started = true
	for i := range p.workers {
		p.wg.Add(1)
		go p.worker(i + 1)
	}
	p.logger.Info("triage worker pool started", "workers", p.workers, "queue_size", cap(p.jobs))
}

// Enqueue submits a ticket without blocking. It returns false if the queue is full or
// the pool is shutting down.
func (p *Pool) Enqueue(ticketID uint) bool {
	select {
	case <-p.stopCh:
		return false
	default:
	}
	select {
	case p.jobs <- ticketID:
		return true
	default:
		p.logger.Warn("triage queue full; ticket left pending", "ticket_id", ticketID)
		return false
	}
}

// Shutdown stops accepting and starting jobs, then waits for in-flight jobs to finish.
// If ctx expires first, in-flight jobs are canceled and ctx's error is returned.
// Jobs still waiting in the queue are dropped.
func (p *Pool) Shutdown(ctx context.Context) error {
	p.stopOnce.Do(func() { close(p.stopCh) })

	done := make(chan struct{})
	go func() {
		p.wg.Wait()
		close(done)
	}()

	select {
	case <-done:
		p.cancel()
		p.logger.Info("triage worker pool stopped", "dropped_jobs", len(p.jobs))
		return nil
	case <-ctx.Done():
		p.cancel() // ask running handlers to abort
		<-done
		p.logger.Warn("triage worker pool stopped after canceling in-flight jobs", "dropped_jobs", len(p.jobs))
		return fmt.Errorf("triage pool shutdown: %w", ctx.Err())
	}
}

func (p *Pool) worker(id int) {
	defer p.wg.Done()
	for {
		// Check for shutdown first so a stopped pool never starts another job.
		select {
		case <-p.stopCh:
			return
		default:
		}

		select {
		case <-p.stopCh:
			return
		case ticketID := <-p.jobs:
			p.run(id, ticketID)
		}
	}
}

func (p *Pool) run(workerID int, ticketID uint) {
	defer func() {
		if r := recover(); r != nil {
			p.logger.Error("triage job panicked", "worker", workerID, "ticket_id", ticketID, "panic", r)
		}
	}()

	if err := p.handler(p.jobCtx, ticketID); err != nil {
		level := slog.LevelError
		if errors.Is(err, context.Canceled) {
			level = slog.LevelWarn
		}
		p.logger.Log(p.jobCtx, level, "triage job failed", "worker", workerID, "ticket_id", ticketID, "error", err)
	}
}
