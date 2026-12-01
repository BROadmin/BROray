package compat

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/BROadmin/broray/internal/platform"
)

func TestR17PendingModeQueueExplainsWaitAndRunsOnce(t *testing.T) {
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
	original, _ := d.Lock.Current()
	if err = d.Lock.MarkPending(false); err != nil {
		t.Fatal(err)
	}
	var runs atomic.Int32
	d.Queue.Define(ActionSpec{Name: "fixture:wait", Type: "server_operation", Priority: map[string]int{"*": 1}, Stages: []Stage{{Name: "work", Global: true, Run: func(*Task) error { runs.Add(1); return nil }}}})
	nonce := RandHex(16)
	first, _, err := d.Queue.Submit("fixture:wait", "target", "USER", "", nonce)
	if err != nil {
		t.Fatal(err)
	}
	duplicate, _, err := d.Queue.Submit("fixture:wait", "target", "USER", "", nonce)
	if err != nil || duplicate.RequestID != first.RequestID {
		t.Fatal("nonce replay admitted twice", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() { d.Queue.Run(ctx); close(done) }()
	defer func() {
		cancel()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Error("worker did not stop")
		}
	}()
	deadline := time.Now().Add(4 * time.Second)
	for {
		row, ok := d.Queue.Request(first.RequestID)
		if ok && row.WaitReason == "reserve_recovery_required" && row.Message != "" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("unexplained waiting", row)
		}
		time.Sleep(10 * time.Millisecond)
	}
	public := false
	for _, row := range d.Queue.QueueRows() {
		if row["requestId"] == first.RequestID && row["reason"] == "reserve_recovery_required" && row["message"] != "" {
			public = true
		}
	}
	if !public {
		t.Fatal("operations API projection hides recovery reason")
	}
	if runs.Load() != 0 {
		t.Fatal("fenced action executed")
	}
	if err = d.Lock.FinishReserveSelection(d.Root, guard, original, func(func() error) error { return nil }); err != nil {
		t.Fatal(err)
	}
	deadline = time.Now().Add(4 * time.Second)
	for {
		row, _ := d.Queue.Request(first.RequestID)
		if row.State == "completed" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("queue not resumed", row)
		}
		time.Sleep(10 * time.Millisecond)
	}
	replay, _, err := d.Queue.Submit("fixture:wait", "target", "USER", "", nonce)
	if err != nil || replay.RequestID != first.RequestID || runs.Load() != 1 {
		t.Fatal("receipt replay reran action", err, runs.Load())
	}
	if err = d.Lock.FinishReserveSelection(d.Root, guard, original, func(func() error) error { t.Fatal("duplicate finalization invoked callback"); return nil }); err == nil {
		t.Fatal("old owner finalized again")
	}
}
