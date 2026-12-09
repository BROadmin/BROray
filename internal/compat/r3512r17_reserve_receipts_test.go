package compat

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

func TestR3512R17UnconfirmedCancelAtENOSPC(t *testing.T) {
	d := testDeps(t)
	ledgerPath := filepath.Join(d.Root.State(), reserveReceiptsFile)
	ledger, err := os.ReadFile(ledgerPath)
	if err != nil {
		t.Fatal(err)
	}
	if err = unix.Mount("tmpfs", d.Root.State(), "tmpfs", 0, "size=64k,mode=0700"); err != nil {
		t.Fatal("isolated tmpfs fixture unavailable", err)
	}
	t.Cleanup(func() {
		if err := unix.Unmount(d.Root.State(), 0); err != nil {
			t.Error(err)
		}
	})
	if err = os.WriteFile(ledgerPath, ledger, 0600); err != nil {
		t.Fatal(err)
	}
	d.Queue = NewCoordinator(d)
	d.Queue.Define(ActionSpec{Name: ReserveModeAction})
	nonce := RandHex(16)
	req, _, err := d.Queue.Submit(ReserveModeAction, ReserveOperationTarget, "USER", "audit-cancel", nonce)
	if err != nil {
		t.Fatal(err)
	}
	alias := RandHex(16)
	if _, coalesced, err := d.Queue.Submit(req.Action, req.Target, req.Source, req.Context, alias); err != nil || !coalesced {
		t.Fatal("failed to attach the existing request alias", coalesced, err)
	}
	fill, err := os.OpenFile(filepath.Join(d.Root.State(), "audit-fill"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 32; i++ {
		_, err = fill.Write(make([]byte, 4096))
		if err != nil {
			break
		}
	}
	if closeErr := fill.Close(); closeErr != nil {
		t.Fatal(closeErr)
	}
	if !errors.Is(err, unix.ENOSPC) {
		t.Fatal("expected actual ENOSPC", err)
	}

	for i := 0; i < 2; i++ {
		cancelled, cancelErr := d.Queue.CancelRequest(req.RequestID)
		var qerr *QueueError
		if cancelled != nil || !errors.As(cancelErr, &qerr) || qerr.Code != reserveOutcomeUnknown {
			t.Fatalf("cancel returned an unsupported acknowledgement: %v %v", cancelled, cancelErr)
		}
	}
	after := NewCoordinator(d)
	for _, q := range []*Coordinator{d.Queue, after} {
		if len(q.live) != 0 {
			t.Fatal("cancelled or unconfirmed work was replayed")
		}
		for _, n := range []string{nonce, alias} {
			got, found := q.Lookup(n)
			if !found || got.RequestID != req.RequestID || got.State != "failed" || got.ErrorCode != reserveOutcomeUnknown {
				t.Fatalf("missing unconfirmed receipt: %v %v", got, found)
			}
		}
	}
}

func TestR3512R17ConfirmedCancelSurvivesRestart(t *testing.T) {
	d, req := receiptFixture(t)
	cancelled, err := d.Queue.CancelRequest(req.RequestID)
	if err != nil || cancelled.State != "cancelled" {
		t.Fatalf("healthy cancellation failed: %v %v", cancelled, err)
	}
	after := NewCoordinator(d)
	saved, ok := after.Lookup(req.Nonce)
	if !ok || saved.RequestID != req.RequestID || saved.State != "cancelled" || len(after.live) != 0 {
		t.Fatalf("healthy cancellation not durable: %v %v", saved, ok)
	}
}
