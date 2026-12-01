package compat

import (
	"context"
	"github.com/BROadmin/broray/internal/platform"
	"testing"
	"time"
)

func TestR17WaitReasonTracksResolvedReserveFence(t *testing.T) {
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
	if err = d.Lock.MarkPending(false); err != nil {
		t.Fatal(err)
	}
	d.Queue.Define(ActionSpec{Name: "fixture:wait-transition", Type: "server_operation", Priority: map[string]int{"*": 1}, Stages: []Stage{{Name: "work", Global: true, Run: func(*Task) error { return nil }}}})
	request, _, err := d.Queue.Submit("fixture:wait-transition", "target", "USER", "", RandHex(16))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() { d.Queue.Run(ctx); close(done) }()
	defer func() {
		cancel()
		select {
		case <-done:
		case <-time.After(4 * time.Second):
			t.Error("worker did not stop")
		}
	}()
	deadline := time.Now().Add(4 * time.Second)
	for {
		row, _ := d.Queue.Request(request.RequestID)
		if row.WaitReason == "reserve_recovery_required" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("missing initial reason")
		}
		time.Sleep(10 * time.Millisecond)
	}
	// Model the legitimate race where another protected owner takes the global
	// resource before this waiting request can acquire it after recovery.
	d.Lock.mu.Lock()
	if !d.Lock.releaseLocked() {
		d.Lock.mu.Unlock()
		t.Fatal("fixture recovery")
	}
	other, err := d.Lock.takeLocked("operations", "fixture:other-owner", "")
	d.Lock.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	defer other()
	deadline = time.Now().Add(4 * time.Second)
	for {
		row, _ := d.Queue.Request(request.RequestID)
		if row.WaitReason == "" && row.Message == "" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("resolved reserve fence still reported as blocker", row)
		}
		time.Sleep(10 * time.Millisecond)
	}
	other()
}
