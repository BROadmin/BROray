package compat

import (
	"context"
	"github.com/BROadmin/broray/internal/platform"
	"sync/atomic"
	"testing"
	"time"
)

func TestR17NonceReceiptSurvivesCoordinatorRestart(t *testing.T) {
	for _, action := range []string{ReserveModeAction, ReserveSelectAction} {
		t.Run(action, func(t *testing.T) {
			d := testDeps(t)
			guard, err := platform.TryLock(d.Root.DaemonLock())
			if err != nil {
				t.Fatal(err)
			}
			defer guard.Release()
			if err = d.Lock.ReconcileDaemonReserve(d.Root, guard, false, nil); err != nil {
				t.Fatal(err)
			}
			var runs atomic.Int32
			spec := ActionSpec{Name: action, Type: "server_operation", Priority: map[string]int{"USER": 1}, Stages: []Stage{{Name: "work", Global: true, Protected: true, Run: func(*Task) error { runs.Add(1); return nil }}}}
			d.Queue.Define(spec)
			nonce := RandHex(16)
			target := ReserveOperationTarget
			if action == ReserveSelectAction {
				target = "server-a"
			}
			first, _, err := d.Queue.Submit(action, target, "USER", "original-bound-intent", nonce)
			if err != nil {
				t.Fatal(err)
			}
			drain := func(c *Coordinator) {
				ctx, cancel := context.WithCancel(context.Background())
				done := make(chan struct{})
				go func() { c.Run(ctx); close(done) }()
				defer func() {
					cancel()
					select {
					case <-done:
					case <-time.After(3 * time.Second):
						t.Error("worker did not drain")
					}
				}()
				deadline := time.Now().Add(4 * time.Second)
				for time.Now().Before(deadline) {
					if r, ok := c.Lookup(nonce); ok && r.State == "completed" {
						return
					}
					time.Sleep(10 * time.Millisecond)
				}
				t.Fatal("request not completed")
			}
			drain(d.Queue)
			if runs.Load() != 1 {
				t.Fatal(runs.Load())
			}
			// Transaction rollback can restore the same revision; global ownership is
			// correctly clear. A process restart must not turn old HTTP into new intent.
			d.Queue = NewCoordinator(d)
			d.Queue.Define(spec)
			duplicate, _, err := d.Queue.Submit(action, target, "USER", "original-bound-intent", nonce)
			if err != nil {
				t.Fatal(err)
			}
			if duplicate.RequestID != first.RequestID {
				t.Fatal("receipt identity changed")
			}
			drain(d.Queue)
			if runs.Load() != 1 {
				t.Fatalf("same nonce executed %d times after restart", runs.Load())
			}
		})
	}
}
