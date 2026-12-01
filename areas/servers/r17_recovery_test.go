package servers

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/BROadmin/broray/internal/compat"
	"github.com/BROadmin/broray/internal/platform"
	"github.com/BROadmin/broray/modules/reserve"
)

func TestR17SelectionRecoveryExactOwner(t *testing.T) {
	for _, kind := range []string{"recover", "journal-inode", "journal-missing", "parent-swap", "fence-inode", "installer", "canceled", "no-proof"} {
		t.Run(kind, func(t *testing.T) {
			f, desc := reserveModeQueueFixture(t)
			release, ok := f.e.d.Lock.TryAcquire("operations", compat.ReserveModeAction, compat.ReserveOperationTarget)
			if !ok {
				t.Fatal("acquire")
			}
			defer release()
			prefs, err := readReservePreferences(f.e.d)
			if err != nil {
				t.Fatal(err)
			}
			original, _ := os.ReadFile(f.e.d.Root.XrayConfig())
			refuse := true
			f.e.d.Svc.KeeneticSyncOwnedDescription = func(context.Context) error {
				if refuse {
					return errors.New("metadata temporarily unavailable")
				}
				*desc = "BROray - A"
				return nil
			}
			if err = f.e.s.enableReserve(compat.WithFence(f.e.d.Ctx), prefs.Revision); !errors.Is(err, errReserveTransactionPending) {
				t.Fatal("must retain failed operation", err)
			}
			if f.e.s.reserveMon.selectionRecovery == nil {
				t.Fatal("exact rollback proof lost")
			}
			if err = f.e.d.Lock.MarkPending(false); err != nil {
				t.Fatal(err)
			}
			raw, err := f.e.s.reserveStatus()
			if err != nil || raw.(map[string]any)["transactionRecoveryAvailable"] != true {
				t.Fatal("pending recovery hidden", err, raw)
			}
			before := f.process.RuntimeSnapshot()
			refuse = false
			ctx := f.e.d.Ctx
			journal := filepath.Join(f.e.d.Root.Config(), reserve.TransactionJournalFile)
			replace := func(path string) {
				t.Helper()
				b, e := os.ReadFile(path)
				if e != nil {
					t.Fatal(e)
				}
				if e = os.Rename(path, path+".original"); e != nil {
					t.Fatal(e)
				}
				if e = os.WriteFile(path, b, 0600); e != nil {
					t.Fatal(e)
				}
			}
			switch kind {
			case "journal-inode":
				replace(journal)
			case "journal-missing":
				if err = os.Rename(journal, journal+".original"); err != nil {
					t.Fatal(err)
				}
			case "fence-inode":
				replace(filepath.Join(f.e.d.Root.Run(), "global-operation.json"))
			case "parent-swap":
				if err = os.Rename(f.e.d.Root.Config(), f.e.d.Root.Config()+".original"); err != nil {
					t.Fatal(err)
				}
				if err = os.Mkdir(f.e.d.Root.Config(), 0700); err != nil {
					t.Fatal(err)
				}
			case "installer":
				guard, e := platform.TryLockNoFollow(f.e.d.Root.InstallerLock())
				if e != nil {
					t.Fatal(e)
				}
				defer guard.Release()
			case "canceled":
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				cancel()
			case "no-proof":
				_ = f.e.s.reserveMon.selectionRecovery.journal.Close()
				f.e.s.reserveMon.selectionRecovery = nil
			}
			err = f.e.s.recoverReserveSwitch(ctx, true, "")
			if kind != "recover" {
				if err == nil || !f.e.d.Lock.Busy() || f.process.RuntimeSnapshot() != before {
					t.Fatal("uncertain owner changed state", err)
				}
				return
			}
			if err != nil || f.e.d.Lock.Busy() {
				t.Fatal("owned recovery failed", err)
			}
			got, e := os.ReadFile(f.e.d.Root.XrayConfig())
			if e != nil || !bytes.Equal(got, original) || f.process.RuntimeSnapshot() != before {
				t.Fatal("recovery repeated a completed runtime replacement", e)
			}
			if err = f.e.s.recoverReserveSwitch(ctx, false, ""); err != nil || f.process.RuntimeSnapshot() != before {
				t.Fatal("repeat recovery performed work", err)
			}
			next, ok := f.e.d.Lock.TryAcquire("operations", "next-operation", "")
			if !ok {
				t.Fatal("queue still fenced")
			}
			next()
		})
	}
}

func TestR17RecoveryRequiresRestartConsent(t *testing.T) {
	f, desc := reserveModeQueueFixture(t)
	release, ok := f.e.d.Lock.TryAcquire("operations", compat.ReserveModeAction, compat.ReserveOperationTarget)
	if !ok {
		t.Fatal("acquire")
	}
	defer release()
	prefs, _ := readReservePreferences(f.e.d)
	validate := f.e.d.Svc.XrayValidateConfig
	f.e.d.Svc.KeeneticSyncOwnedDescription = func(context.Context) error {
		f.e.d.Svc.XrayValidateConfig = func(context.Context, []byte) error { return errors.New("temporarily unconfirmed validation") }
		return errors.New("metadata unavailable")
	}
	err := f.e.s.enableReserve(compat.WithFence(f.e.d.Ctx), prefs.Revision)
	if !errors.Is(err, errReserveTransactionPending) {
		t.Fatal(err)
	}
	if err = f.e.d.Lock.MarkPending(false); err != nil {
		t.Fatal(err)
	}
	before := f.process.RuntimeSnapshot()
	proof := f.e.s.reserveMon.selectionRecovery
	if proof == nil {
		t.Fatal("proof missing")
	}
	f.e.d.Svc.XrayValidateConfig = validate
	f.e.d.Svc.KeeneticSyncOwnedDescription = func(context.Context) error { *desc = "BROray - A"; return nil }
	if err = f.e.s.recoverReserveSwitch(f.e.d.Ctx, true, ""); err == nil || f.process.RuntimeSnapshot() != before {
		t.Fatal("automatic recovery restarted", err)
	}
	f.e.s.reserveMon.recoveryRetry = f.e.s.now() // manual path also remains repeatable
	err = f.e.s.recoverReserveSwitch(f.e.d.Ctx, false, "")
	var confirmation *reserveRestartConfirmation
	if !errors.As(err, &confirmation) || confirmation.id != proof.id || f.process.RuntimeSnapshot() != before {
		t.Fatal("exact restart confirmation missing", err)
	}
	if err = f.e.s.recoverReserveSwitch(f.e.d.Ctx, false, "wrong"); err == nil || f.process.RuntimeSnapshot() != before {
		t.Fatal("wrong confirmation accepted", err)
	}
	if err = f.e.s.recoverReserveSwitch(f.e.d.Ctx, false, proof.id); err != nil || f.e.d.Lock.Busy() {
		t.Fatal("confirmed recovery failed", err)
	}
	after := f.process.RuntimeSnapshot()
	if after.Generation != before.Generation+1 {
		t.Fatal("expected exactly one owned replacement", before, after)
	}
	if err = f.e.s.recoverReserveSwitch(f.e.d.Ctx, false, proof.id); err != nil || f.process.RuntimeSnapshot() != after {
		t.Fatal("repeat restarted again", err)
	}
}
