package compat

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/BROadmin/broray/internal/queuereceipts"
	"golang.org/x/sys/unix"
)

func receiptRow(action, nonce, state string, seq int64) *Request {
	r := &Request{RequestID: "q-" + nonce, Nonce: nonce, Action: action, Target: ReserveOperationTarget, Source: "USER", Context: fmt.Sprint(seq), State: state, Seq: seq}
	r.InputHash = SHA256Hex([]byte(r.Action + "\n" + r.Target + "\n" + r.Source + "\n" + r.Context))
	return r
}
func TestR17ReceiptMaximumAdmissionAndPinnedRetention(t *testing.T) {
	d := testDeps(t)
	s := d.Queue.reserveReceipts
	for i := 0; i < receiptLimit+queueLimit+1; i++ {
		state := "completed"
		if i >= receiptLimit {
			state = "queued"
		}
		if i == receiptLimit+queueLimit {
			state = "running"
		}
		r := receiptRow(ReserveModeAction, RandHex(16), state, int64(i+1))
		s.rows = append(s.rows, r)
		s.aliases[r.Nonce] = r
	}
	if err := s.persist(); err != nil {
		t.Fatal("valid 128+64+1 snapshot refused", err)
	}
	proof, err := queuereceipts.Inspect(d.Root)
	if err != nil || !proof.Exists {
		t.Fatal("installer rejected full queue", err)
	}
	loaded := newReserveReceiptStore(d.Root)
	if loaded.err != nil {
		t.Fatal(loaded.err)
	}
	unknown := 0
	for _, r := range loaded.rows {
		if r.ErrorCode == reserveOutcomeUnknown {
			unknown++
			if r.WaitReason != "request_outcome_unconfirmed" {
				t.Fatal("old waiting reason leaked")
			}
		}
	}
	if unknown != queueLimit+1 {
		t.Fatal("unfinished admissions lost", unknown)
	}
	// Ordinary completion/cancellation churn cannot evict an unresolved owner receipt.
	pin := s.rows[0]
	pin.State = "failed"
	pin.ErrorCode = "RESERVE_TRANSACTION_RECOVERY_REQUIRED"
	for i := 0; i < receiptLimit+5; i++ {
		r := receiptRow(ReserveSelectAction, RandHex(16), "cancelled", int64(1000+i))
		if err := s.remember(r, r.Nonce); err != nil {
			t.Fatal(err)
		}
	}
	if s.aliases[pin.Nonce] != pin {
		t.Fatal("pending recovery receipt evicted")
	}
	release, ok := d.Lock.TryAcquire("routes", "export", "foreign")
	if !ok {
		t.Fatal("fixture owner")
	}
	d.Queue.resolveReceiptRetentionLocked()
	if s.resolved[pin] {
		t.Fatal("foreign live owner ignored")
	}
	release()
	d.Queue.resolveReceiptRetentionLocked()
	if !s.resolved[pin] {
		t.Fatal("absence proof did not permit ordinary retention")
	}
}

func TestR17ReceiptDiskFullNeverAdmitsOrReexecutes(t *testing.T) {
	for _, when := range []string{"admission", "completion"} {
		t.Run(when, func(t *testing.T) {
			d := testDeps(t)
			ledger, err := os.ReadFile(filepath.Join(d.Root.State(), reserveReceiptsFile))
			if err != nil {
				t.Fatal(err)
			}
			if err = unix.Mount("tmpfs", d.Root.State(), "tmpfs", 0, "size=64k,mode=0700"); err != nil {
				t.Fatal("required isolated tmpfs fault fixture unavailable", err)
			}
			t.Cleanup(func() {
				if err := unix.Unmount(d.Root.State(), 0); err != nil {
					t.Error(err)
				}
			})
			if err = os.WriteFile(filepath.Join(d.Root.State(), reserveReceiptsFile), ledger, 0600); err != nil {
				t.Fatal(err)
			}
			d.Queue = NewCoordinator(d)
			q := d.Queue
			q.Define(ActionSpec{Name: ReserveModeAction})
			nonce := RandHex(16)
			if when == "completion" {
				if _, _, err = q.Submit(ReserveModeAction, ReserveOperationTarget, "USER", "intent", nonce); err != nil {
					t.Fatal(err)
				}
			}
			fill, err := os.OpenFile(filepath.Join(d.Root.State(), "owned-fill"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
			if err != nil {
				t.Fatal(err)
			}
			for i := 0; i < 256; i++ {
				_, err = fill.Write(make([]byte, 4096))
				if err != nil {
					break
				}
			}
			if closeErr := fill.Close(); closeErr != nil {
				t.Fatal(closeErr)
			}
			if !errors.Is(err, unix.ENOSPC) {
				t.Fatal("fixture did not reach actual ENOSPC", err)
			}
			if when == "admission" {
				if _, _, err = q.Submit(ReserveModeAction, ReserveOperationTarget, "USER", "intent", nonce); err == nil {
					t.Fatal("disk-full admission accepted")
				}
				if len(q.live) != 0 {
					t.Fatal("unpersisted action entered worker")
				}
			} else {
				r := q.byNonce[nonce]
				r.State = "completed"
				if err = q.reserveReceipts.remember(r, nonce); err == nil {
					t.Fatal("disk-full terminal persistence falsely confirmed")
				}
				loaded := NewCoordinator(d)
				loaded.Define(ActionSpec{Name: ReserveModeAction})
				replay, _, err := loaded.Submit(ReserveModeAction, ReserveOperationTarget, "USER", "intent", nonce)
				if err != nil || replay.ErrorCode != reserveOutcomeUnknown || len(loaded.live) != 0 {
					t.Fatal("uncertain completion replayed", replay, err)
				}
			}
		})
	}
}
