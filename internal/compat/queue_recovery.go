package compat

import (
	"context"
	"errors"
	"time"
)

func (c *Coordinator) acquireWithReserveObservations(ctx, stage context.Context, waiting *Task, target string) (Release, error) {
	for {
		_, pending := c.d.Lock.PendingReserveTransaction()
		if pending || c.d.Lock.Ambiguous() {
			c.mu.Lock()
			waiting.req.WaitReason = "reserve_recovery_required"
			waiting.req.Message = "Изменения ожидают восстановления незавершённой операции. Откройте резервирование или диагностику."
			c.mu.Unlock()
		} else {
			c.mu.Lock()
			if waiting.req.WaitReason == "reserve_recovery_required" {
				waiting.req.WaitReason, waiting.req.Message = "", ""
			}
			c.mu.Unlock()
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		// The acquisition limit only governs the lock. A nested measurement
		// has its own action budget and still inherits stage cancellation.
		if pending && c.runReserveObservation(stage, waiting) {
			continue
		}
		// Preserve the prepared subscription in its task and wake promptly on
		// recovery. The existing mutation gate still admits its apply stage.
		probe, cancel := context.WithTimeout(ctx, time.Second)
		release, err := c.d.Lock.Acquire(probe, "operations", waiting.Action, target)
		cancel()
		if !errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil {
			if err == nil {
				c.mu.Lock()
				if waiting.req.WaitReason != "" {
					waiting.req.WaitReason, waiting.req.Message = "", ""
				}
				c.mu.Unlock()
			}
			return release, err
		}
	}
}

// A blocked apply can yield the same worker to a scheduled observation. Only
// actions which publish their own measurement data and never apply settings
// are eligible. No parallel queue worker or alternate mutation gate is used.
func (c *Coordinator) runReserveObservation(ctx context.Context, waiting *Task) bool {
	c.mu.Lock()
	if c.running != waiting.req || c.paused || waiting.Op.CancelRequested() {
		c.mu.Unlock()
		return false
	}
	var selected *Request
	for _, r := range c.live {
		if r.State != "queued" || !(r.Action == "dot:auto-check" && r.Source == "SCHEDULER" ||
			r.Action == "servers:quality" && r.Source == "SERVER_CHECK_AUTO") {
			continue
		}
		stages := c.spec[r.Action].Stages
		if len(stages) != 1 || stages[0].Global || stages[0].Protected {
			continue
		}
		if selected == nil || r.Priority < selected.Priority || r.Priority == selected.Priority && r.Seq < selected.Seq {
			selected = r
		}
	}
	if selected == nil {
		c.mu.Unlock()
		return false
	}
	parentCancel := c.cancel
	spec, op := c.startRequestLocked(selected, "cooperative")
	c.cancel = nil
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		c.running, c.cancel = waiting.req, parentCancel
		c.mu.Unlock()
		if waiting.Op.CancelRequested() && parentCancel != nil {
			parentCancel()
		}
	}()
	c.journal.Append(op, "started", "pending", "")
	_ = c.execute(ctx, selected, spec, op)
	return true
}
