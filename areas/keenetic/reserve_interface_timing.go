package keenetic

import (
	"context"
	"time"
)

// Remains local to a single verification. No CLI output, command arguments,
// names, addresses or error strings enter the daemon log.
type interfaceTiming struct {
	start         time.Time
	stage         string
	lock, witness time.Duration
	before, after nativeReadTimes
}
type nativeReadTimes struct{ running, startup, link time.Duration }

func (v *interfaceTiming) enter(ctx context.Context, s *service) error {
	start := time.Now()
	defer func() { v.lock = time.Since(start) }()
	if s.mu.TryLock() {
		return nil
	}
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
			if s.mu.TryLock() {
				return nil
			}
		}
	}
}

func (v *interfaceTiming) snapshot(ctx context.Context, s *service, pass string, times *nativeReadTimes) snapshots {
	return captureConfigs(ctx, func(c context.Context, source string) ([]string, error) {
		v.stage = pass + "-" + source
		if err := c.Err(); err != nil {
			return nil, err
		}
		start := time.Now()
		lines, err := s.captureConfig(c, source)
		elapsed := time.Since(start)
		if source == "running" {
			times.running = elapsed
		} else {
			times.startup = elapsed
		}
		return lines, err
	})
}

func (v *interfaceTiming) ready(ctx context.Context, s *service, pass string, times *nativeReadTimes, name, description string) bool {
	v.stage = pass + "-interface"
	if ctx.Err() != nil {
		return false
	}
	start := time.Now()
	ready := s.runtimeReady(ctx, name, description)
	times.link = time.Since(start)
	return ready
}

func (v *interfaceTiming) report(s *service, ctx context.Context, live bool, err error) {
	total := time.Since(v.start)
	if s.d.Log == nil || (err == nil && total < time.Second) {
		return
	}
	result := "ok"
	if err != nil {
		result = "failed"
		switch ctx.Err() {
		case context.DeadlineExceeded:
			result = "deadline"
		case context.Canceled:
			result = "cancelled"
		}
	}
	// -1 means the stage was not reached. A sub-millisecond read is 0.
	ms := func(d time.Duration) int64 {
		if d == 0 {
			return -1
		}
		return d.Milliseconds()
	}
	s.d.Log.Printf("RESERVE_INTERFACE_TIMING live=%t stage=%s result=%s total_ms=%d lock_ms=%d "+
		"before_running_ms=%d before_startup_ms=%d before_interface_ms=%d witness_ms=%d "+
		"after_running_ms=%d after_startup_ms=%d after_interface_ms=%d",
		live, v.stage, result, total.Milliseconds(), ms(v.lock), ms(v.before.running), ms(v.before.startup), ms(v.before.link),
		ms(v.witness), ms(v.after.running), ms(v.after.startup), ms(v.after.link))
}
