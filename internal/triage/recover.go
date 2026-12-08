package triage

import (
	"context"
	"log/slog"
)

// RecoveryStore is what Recover needs from the ticket repository.
type RecoveryStore interface {
	ResetStuckTriage(ctx context.Context) (int64, error)
	ListPendingTriage(ctx context.Context, limit int) ([]uint, error)
}

// Enqueuer accepts ticket IDs without blocking.
type Enqueuer interface {
	Enqueue(ticketID uint) bool
}

// Recover re-queues triage work lost by a previous shutdown or crash. Call it once at startup,
// after the pool has started and before serving traffic:
//   - tickets left in processing are reset to pending (no worker of this process owns them);
//   - pending tickets are enqueued, oldest first, up to the queue capacity.
//
// Tickets that do not fit stay pending and are picked up on a later restart or re-triage.
func Recover(ctx context.Context, store RecoveryStore, queue Enqueuer, capacity int, logger *slog.Logger) error {
	reset, err := store.ResetStuckTriage(ctx)
	if err != nil {
		return err
	}
	ids, err := store.ListPendingTriage(ctx, capacity)
	if err != nil {
		return err
	}

	queued := 0
	for _, id := range ids {
		if !queue.Enqueue(id) {
			break
		}
		queued++
	}
	if reset > 0 || queued > 0 {
		logger.Info("recovered pending triage", "reset_from_processing", reset, "requeued", queued)
	}
	return nil
}
