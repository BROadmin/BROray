package compat

import (
	"context"

	"testing"
	"time"

	"github.com/BROadmin/broray/internal/platform"
)

func TestFleetObservationBudget(t *testing.T) {
	d := testDeps(t)
	guard, err := platform.TryLock(d.Root.DaemonLock())
	if err != nil {
		t.Fatal(err)
	}
	defer guard.Release()
	if err = d.Lock.ReconcileDaemonReserve(d.Root, guard, false, nil); err != nil {
		t.Fatal(err)
	}
	release, ok := d.Lock.TryAcquire("operations", ReserveModeAction, ReserveOperationTarget)
	if !ok {
		t.Fatal("acquire")
	}
	defer release()
	left := make(chan time.Duration, 1)
	if err = d.Lock.MarkPending(false); err != nil {
		t.Fatal(err)
	}
	c := d.Queue
	c.Define(ActionSpec{Name: "dot:auto-check", Type: "dns_operation", Priority: map[string]int{"*": 5},
		Stages: []Stage{{Name: "probe", Run: func(t *Task) error { deadline, _ := t.Ctx.Deadline(); left <- time.Until(deadline); return nil }}}})
	const refresh = SourceRefreshAction
	c.Define(ActionSpec{Name: refresh, Type: "subscription_update", Priority: map[string]int{"*": 4}, Stages: []Stage{
		{Name: "fetch", Run: func(t *Task) error { t.Set("payload", "prepared"); return nil }},
		{Name: "parse", Run: func(*Task) error { return nil }},
		{Name: "apply", Global: true, Protected: true, Run: func(task *Task) error {
			if task.Get("payload") != "prepared" {
				t.Error("prepared catalog was lost")
			}
			return nil
		}},
	}})
	sub, err := c.Enqueue(refresh, "source-a", "SUBSCRIPTION_AUTO", "revision-a")
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.Enqueue("dot:auto-check", "selected", "SCHEDULER", "revision-dns")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); c.Run(ctx) }()
	defer func() { cancel(); <-done }()

	select {
	case dur := <-left:
		if dur < 5*time.Minute {
			t.Fatal("DNS inherited short apply wait", dur)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("DNS did not run")
	}
	if r, _ := c.Request(sub.RequestID); r.State != "running" || r.Stage != "apply" || !d.Lock.Busy() {
		t.Fatal("apply escaped")
	}
}
