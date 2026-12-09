package compat

import (
	"context"
	"time"
)

const (
	globalFenceWaitBudget = 90 * time.Second
	queuedRequestBudget   = 10 * time.Minute
)

func operationBudget(action string) time.Duration {
	switch action {
	case "servers:quality", "routes:geodata", "routes:catalog-update", SourceRefreshAction:
		return 30 * time.Minute
	default:
		return 6 * time.Minute
	}
}

func (c *Coordinator) expireWaitingRequests(ctx context.Context) {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			c.mu.Lock()
			c.expireQueuedLocked(now)
			c.mu.Unlock()
		}
	}
}

func (c *Coordinator) expireQueuedLocked(now time.Time) {
	retained := c.live[:0]
	for _, r := range c.live {
		if r.State != "queued" || now.Sub(r.SubmittedAt) < queuedRequestBudget {
			retained = append(retained, r)
			continue
		}
		r.State, r.Stage, r.FinishedAt = "failed", "finished", now
		r.ErrorCode, r.Message = "QUEUE_WAIT_TIMEOUT", queueWaitTimeoutText
		// The receipt stores an explicit unconfirmed outcome if persistence fails.
		_ = c.addReceiptLocked(r)
	}
	clear(c.live[len(retained):])
	c.live = retained
}
