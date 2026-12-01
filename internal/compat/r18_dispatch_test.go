package compat

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/BROadmin/broray/internal/platform"
)

func TestR18GenericRecoveryDispatchesOnlyTypedOwner(t *testing.T) {
	for _, action := range []string{ReserveModeAction, ReserveSelectAction, ReserveSwitchAction, DPIProfileAction, "foreign:action"} {
		for _, outcome := range []string{"complete", "unconfirmed", "updater", "confirmation"} {
			t.Run(action+"/"+outcome, func(t *testing.T) {
				d := testDeps(t)
				guard, err := platform.TryLock(d.Root.DaemonLock())
				if err != nil {
					t.Fatal(err)
				}
				defer guard.Release()
				if err = d.Lock.ReconcileDaemonReserve(d.Root, guard, false, nil); err != nil {
					t.Fatal(err)
				}
				release, ok := d.Lock.TryAcquire("operations", action, ReserveOperationTarget)
				if !ok {
					t.Fatal("acquire")
				}
				defer release()
				original, _ := d.Lock.Current()
				if err = d.Lock.MarkPending(false); err != nil {
					t.Fatal(err)
				}
				fenceBefore, err := os.ReadFile(d.RunPath("global-operation.json"))
				if err != nil {
					t.Fatal(err)
				}
				ledgerBefore, err := os.ReadFile(filepath.Join(d.Root.State(), reserveReceiptsFile))
				if err != nil {
					t.Fatal(err)
				}
				calls := 0
				d.Svc.ServersRecoverReserve = func(ctx context.Context, confirmed string) (string, error) {
					calls++
					if ctx.Err() != nil {
						t.Fatal("manual recovery inherits unrelated canceled context")
					}
					if outcome == "unconfirmed" {
						return "", errors.New("runtime proof unavailable")
					}
					if outcome == "confirmation" {
						return SHA256Hex([]byte("exact-journal")), nil
					}
					if action == ReserveSwitchAction {
						owner, _ := d.Lock.Current()
						return "", d.Lock.FinishReserveSwitch(d.Root, guard, owner, func() error { return nil })
					}
					return "", d.Lock.FinishReserveSelection(d.Root, guard, original, func(func() error) error { return nil })
				}
				out, err := d.Queue.EmergencyRecover(func() string {
					if outcome == "updater" {
						return "updater_pending"
					}
					return ""
				})
				supported := action == ReserveModeAction || action == ReserveSelectAction || action == ReserveSwitchAction
				if supported && outcome == "complete" {
					if err != nil || out["ok"] != true || out["result"] != "recovered" || d.Lock.Busy() || calls != 1 {
						t.Fatal("typed repair not dispatched", out, err, calls)
					}
					if _, err = d.Queue.EmergencyRecover(nil); err != nil || calls != 1 {
						t.Fatal("completed repair invoked twice", err, calls)
					}
				} else {
					if err == nil || out["ok"] != false || !d.Lock.Busy() {
						t.Fatal("unsafe recovery success", out, err)
					}
					after, e := os.ReadFile(d.RunPath("global-operation.json"))
					if e != nil || !bytes.Equal(fenceBefore, after) {
						t.Fatal("failed proof changed original fence", e)
					}
					if (!supported || outcome == "updater") && calls != 0 {
						t.Fatal("borrowed foreign/protected updater owner", calls)
					}
					if supported && outcome == "confirmation" && out["confirmRestartFor"] != SHA256Hex([]byte("exact-journal")) {
						t.Fatal("journal confirmation missing", out)
					}
				}
				ledgerAfter, e := os.ReadFile(filepath.Join(d.Root.State(), reserveReceiptsFile))
				if e != nil || !bytes.Equal(ledgerBefore, ledgerAfter) {
					t.Fatal("repair recreated or changed original action receipts", e)
				}
				if !d.Queue.Paused() {
					t.Fatal("automation resumed implicitly")
				}
			})
		}
	}
}
