package compat

import (
	"context"
	"testing"

	"github.com/BROadmin/broray/internal/platform"
)

func TestR18OperatorContinuationIsDurableAndNeverQueued(t *testing.T) {
	d := testDeps(t)
	guard, err := platform.TryLock(d.Root.DaemonLock())
	if err != nil {
		t.Fatal(err)
	}
	defer guard.Release()
	d.DaemonGuard = guard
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
	original, _ := d.Lock.Current()
	plan, nonce := SHA256Hex([]byte("exact-plan")), RandHex(16)
	first, created, err := d.Queue.AdmitOperatorRecovery(ReserveModeAction, plan, nonce)
	if err != nil || !created {
		t.Fatal("admission", err)
	}
	if len(d.Queue.live) != 0 {
		t.Fatal("repair entered normal action queue")
	}
	duplicate, created, err := d.Queue.AdmitOperatorRecovery(ReserveModeAction, plan, nonce)
	if err != nil || created || first.RequestID != duplicate.RequestID {
		t.Fatal("duplicate admission", err)
	}
	if _, _, err = d.Queue.AdmitOperatorRecovery(ReserveModeAction, SHA256Hex([]byte("other-plan")), nonce); err == nil {
		t.Fatal("nonce rebound to different plan")
	}
	// Simulate a daemon/worker boundary. Failed/admitted is an explicit
	// protected continuation receipt, not a pending normal action to replay.
	d.Queue = NewCoordinator(d)
	calls := 0
	err = d.Queue.ContinueOperatorRecovery(context.Background(), ReserveModeAction, plan, nonce, func(context.Context) error {
		calls++
		return d.Lock.FinishReserveSelection(d.Root, guard, original, func(func() error) error { return nil })
	})
	if err != nil || calls != 1 {
		t.Fatal("continuation", err, calls)
	}
	d.Queue = NewCoordinator(d)
	replay, created, e := d.Queue.AdmitOperatorRecovery(ReserveModeAction, plan, nonce)
	if e != nil || created || replay.State != "completed" {
		t.Fatal("completed receipt lost after fence release", e)
	}
	if err = d.Queue.ContinueOperatorRecovery(context.Background(), ReserveModeAction, plan, nonce, func(context.Context) error { calls++; return nil }); err == nil || calls != 1 {
		t.Fatal("lost response replayed recovery", err, calls)
	}
	if len(d.Queue.live) != 0 {
		t.Fatal("restart queued original action")
	}
}

func TestR18ClaimedContinuationNeverReexecutesAfterCrash(t *testing.T) {
	d := testDeps(t)
	guard, err := platform.TryLock(d.Root.DaemonLock())
	if err != nil {
		t.Fatal(err)
	}
	defer guard.Release()
	d.DaemonGuard = guard
	if err = d.Lock.ReconcileDaemonReserve(d.Root, guard, false, nil); err != nil {
		t.Fatal(err)
	}
	release, ok := d.Lock.TryAcquire("operations", ReserveSelectAction, ReserveOperationTarget)
	if !ok {
		t.Fatal("acquire")
	}
	defer release()
	if err = d.Lock.MarkPending(false); err != nil {
		t.Fatal(err)
	}
	plan, nonce := SHA256Hex([]byte("exact-plan")), RandHex(16)
	if _, _, err = d.Queue.AdmitOperatorRecovery(ReserveSelectAction, plan, nonce); err != nil {
		t.Fatal(err)
	}
	func() {
		defer func() {
			if recover() == nil {
				t.Error("fixture did not interrupt claimed worker")
			}
		}()
		_ = d.Queue.ContinueOperatorRecovery(context.Background(), ReserveSelectAction, plan, nonce, func(context.Context) error { panic("isolated simulated worker interruption") })
	}()
	d.Queue = NewCoordinator(d)
	calls := 0
	if err = d.Queue.ContinueOperatorRecovery(context.Background(), ReserveSelectAction, plan, nonce, func(context.Context) error { calls++; return nil }); err == nil || calls != 0 || !d.Lock.Busy() {
		t.Fatal("interrupted claim replayed or lost fence", err, calls)
	}
}

func TestR3511ProvenWorkerLaunchFailurePreservesReceiptAndFence(t *testing.T) {
	d := testDeps(t)
	guard, err := platform.TryLock(d.Root.DaemonLock())
	if err != nil {
		t.Fatal(err)
	}
	defer guard.Release()
	d.DaemonGuard = guard
	if err := d.Lock.ReconcileDaemonReserve(d.Root, guard, false, nil); err != nil {
		t.Fatal(err)
	}
	release, ok := d.Lock.TryAcquire("operations", ReserveModeAction, ReserveOperationTarget)
	if !ok {
		t.Fatal("acquire")
	}
	defer release()
	if err := d.Lock.MarkPending(false); err != nil {
		t.Fatal(err)
	}
	plan, nonce := SHA256Hex([]byte("exact-plan")), RandHex(16)
	if _, created, err := d.Queue.AdmitOperatorRecovery(ReserveModeAction, plan, nonce); err != nil || !created {
		t.Fatal("admission", err)
	}
	if _, err := d.Queue.RecordOperatorRecoveryLaunchFailure(plan, nonce); err != nil {
		t.Fatal(err)
	}
	d.Queue = NewCoordinator(d)
	receipt, found, err := ReadProtectedRequestReceipt(d.Root, nonce)
	if err != nil || !found || receipt.WaitReason != recoveryLaunchFailed || !d.Lock.Busy() {
		t.Fatalf("status: %+v, %v", receipt, err)
	}
	if duplicate, created, err := d.Queue.AdmitOperatorRecovery(ReserveModeAction, plan, nonce); err != nil || created || duplicate.WaitReason != recoveryLaunchFailed {
		t.Fatalf("duplicate: %+v, %v", duplicate, err)
	}
	calls := 0
	err = d.Queue.ContinueOperatorRecovery(context.Background(), ReserveModeAction, plan, nonce, func(context.Context) error { calls++; return nil })
	if err == nil || calls != 0 || !d.Lock.Busy() {
		t.Fatalf("failed worker resumed: %v, %d", err, calls)
	}
}
