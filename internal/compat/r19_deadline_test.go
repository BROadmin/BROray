package compat

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestR19DeadlineForRunningAndFenceWait(t *testing.T) {
	for _, wait := range []bool{false, true} {
		name, want := "execution", "OPERATION_TIMEOUT"
		if wait {
			name, want = "fence-wait", "QUEUE_WAIT_TIMEOUT"
		}
		t.Run(name, func(t *testing.T) {
			d := testDeps(t)
			var release func()
			if wait {
				var ok bool
				release, ok = d.Lock.TryAcquire("operations", "another:action", "different-target")
				if !ok {
					t.Fatal("fixture cannot take the known other owner")
				}
				defer release()
			}
			executed := false
			d.Queue.Define(ActionSpec{Name: "test:deadline", Type: "server_operation", Stages: []Stage{{
				Name: "check", Phase: "checking", Global: wait, Run: func(task *Task) error {
					executed = true
					<-task.Ctx.Done()
					return task.Ctx.Err()
				},
			}}})
			id := RandHex(16)
			_, _, err := d.Queue.Submit("test:deadline", "test-target", "USER", "same", id)
			if err != nil {
				t.Fatal(err)
			}
			r, spec, op := d.Queue.next()
			if r == nil {
				t.Fatal("no queued request")
			}
			ctx, stop := context.WithTimeout(context.Background(), 80*time.Millisecond)
			defer stop()
			err = d.Queue.execute(ctx, r, spec, op)
			receipt, ok := d.Queue.Lookup(id)
			if !ok || receipt.State != "failed" || receipt.ErrorCode != want || !errors.Is(err, context.DeadlineExceeded) {
				t.Fatal("deadline lost in result", receipt, err)
			}
			if op.failureCode != want {
				t.Fatalf("diagnostic report recorded %q, want %q", op.failureCode, want)
			}
			if executed == wait {
				t.Fatal("stage ran while the other owner held the fence or never ran after it was admitted")
			}
			if wait {
				holder, held := d.Lock.Current()
				if !held || holder.Action != "another:action" {
					t.Fatal("time budget released another owner")
				}
			}
		})
	}
}

func TestR19ExpiredQueuedDemandIsTerminalWhileAnotherStageDrains(t *testing.T) {
	d := testDeps(t)
	started, drain := make(chan struct{}), make(chan struct{})
	d.Queue.Define(ActionSpec{Name: "test:drain", Type: "server_operation", Stages: []Stage{{
		Name: "check", Phase: "checking", Global: true, Run: func(task *Task) error {
			close(started)
			<-drain
			return task.Ctx.Err()
		},
	}}})
	d.Queue.Define(ActionSpec{Name: "test:expire", Type: "server_operation", Stages: []Stage{{
		Name: "check", Run: func(task *Task) error {
			t.Error("expired request must never execute")
			return nil
		},
	}}})
	running, _, err := d.Queue.Submit("test:drain", "service", "USER", "same", RandHex(16))
	if err != nil {
		t.Fatal(err)
	}
	r, spec, op := d.Queue.next()
	if r == nil || r.RequestID != running.RequestID {
		t.Fatal("wanted the first queued demand")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
	defer cancel()
	execution := make(chan error, 1)
	go func() { execution <- d.Queue.execute(ctx, r, spec, op) }()
	defer func() {
		close(drain)
		select {
		case <-execution:
		case <-time.After(2 * time.Second):
			t.Error("stage did not unwind after it was allowed to drain")
		}
	}()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("first stage did not start")
	}
	id := RandHex(16)
	submitted, _, err := d.Queue.Submit("test:expire", "waiting", "USER", "same", id)
	if err != nil {
		t.Fatal(err)
	}
	d.Queue.mu.Lock()
	d.Queue.byNonce[id].SubmittedAt = time.Now().Add(-queuedRequestBudget)
	d.Queue.expireQueuedLocked(time.Now())
	d.Queue.mu.Unlock()
	receipt, ok := d.Queue.Lookup(id)
	if !ok || receipt.ErrorCode != "QUEUE_WAIT_TIMEOUT" || receipt.RequestID != submitted.RequestID {
		t.Fatal("queued expiration did not preserve the request receipt", receipt)
	}
	again, _, err := d.Queue.Submit("test:expire", "waiting", "USER", "same", id)
	if err != nil || again.RequestID != receipt.RequestID || again.State != "failed" {
		t.Fatal("repeat nonce was allowed to run again", again, err)
	}
	<-ctx.Done()
	holder, held := d.Lock.Current()
	if !held || holder.Action != "test:drain" {
		t.Fatal("deadline released a stage that was still draining")
	}
	if d.Queue.Snapshot()["complete"] != true {
		t.Fatal("diagnostics are inaccessible while the stage is draining")
	}
}

func TestR19ShutdownCancelsAdmittedRequestBeforeStartingAStage(t *testing.T) {
	d := testDeps(t)
	d.Queue.Define(ActionSpec{Name: "test:shutdown", Type: "server_operation", Stages: []Stage{{
		Name: "check", Run: func(task *Task) error {
			t.Error("stage started after the worker was cancelled")
			return nil
		},
	}}})
	id := RandHex(16)
	submitted, _, err := d.Queue.Submit("test:shutdown", "service", "USER", "same", id)
	if err != nil {
		t.Fatal(err)
	}
	r, spec, op := d.Queue.next()
	if r == nil || r.RequestID != submitted.RequestID {
		t.Fatal("wanted the admitted request")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := d.Queue.execute(ctx, r, spec, op); !errors.Is(err, context.Canceled) {
		t.Fatal("shutdown lost its cancellation", err)
	}
	receipt, ok := d.Queue.Lookup(id)
	if !ok || receipt.State != "cancelled" {
		t.Fatal("shutdown did not record a terminal cancellation", receipt)
	}
}

func TestR19ProtectedOutcomeTakesPriorityOverCancellationInOperationStatus(t *testing.T) {
	for cause, want := range map[error]string{
		ErrReserveTransactionPending: "RESERVE_TRANSACTION_RECOVERY_REQUIRED",
		errQueueWaitTimeout:          "QUEUE_WAIT_TIMEOUT",
		errOperationTimeout:          "OPERATION_TIMEOUT",
	} {
		t.Run(want, func(t *testing.T) {
			d := testDeps(t)
			op := d.Queue.StartOperation("op-q-"+RandHex(16), "server_operation", ReserveModeAction, "USER", "protected", "")
			op.Finish(errors.Join(context.Canceled, cause))
			status := op.Public()
			if status["state"] != "failed" || status["errorCode"] != want {
				t.Fatal("cancellation masked a protected outcome", status)
			}
		})
	}
}
