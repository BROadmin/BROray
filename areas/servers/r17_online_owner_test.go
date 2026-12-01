package servers

import (
	"context"
	"errors"
	"github.com/BROadmin/broray/internal/compat"
	"github.com/BROadmin/broray/modules/reserve"
	"os"
	"path/filepath"
	"testing"
)

func TestR17OnlineRollbackRejectsOwnerLossBeforeCleanup(t *testing.T) {
	f, desc := reserveModeQueueFixture(t)
	release, ok := f.e.d.Lock.TryAcquire("operations", compat.ReserveModeAction, compat.ReserveOperationTarget)
	if !ok {
		t.Fatal("acquire")
	}
	defer release()
	prefs, e := readReservePreferences(f.e.d)
	if e != nil {
		t.Fatal(e)
	}
	f.e.d.Svc.KeeneticSyncOwnedDescription = func(context.Context) error { return errors.New("temporary metadata refusal") }
	if e = f.e.s.enableReserve(compat.WithFence(f.e.d.Ctx), prefs.Revision); !errors.Is(e, errReserveTransactionPending) {
		t.Fatal("pending proof", e)
	}
	if e = f.e.d.Lock.MarkPending(false); e != nil {
		t.Fatal(e)
	}
	swapped := false
	f.e.d.Svc.KeeneticSyncOwnedDescription = func(context.Context) error {
		if swapped {
			return errors.New("no repeat")
		}
		swapped = true
		p := filepath.Join(f.e.d.Root.Run(), "global-operation.json")
		b, e := os.ReadFile(p)
		if e != nil {
			return e
		}
		if e = os.Rename(p, p+".original"); e != nil {
			return e
		}
		if e = os.WriteFile(p, b, 0600); e != nil {
			return e
		}
		*desc = "BROray - A"
		return nil
	}
	e = f.e.s.recoverReserveSwitch(f.e.d.Ctx, true, "")
	if !swapped || e == nil || !f.e.d.Lock.Busy() {
		t.Fatal("owner loss must retain fence", swapped, e)
	}
	p := filepath.Join(f.e.d.Root.Config(), reserve.TransactionJournalFile)
	if _, e = os.Lstat(p); e != nil {
		t.Fatal("online rollback removed journal after exact owner loss", e)
	}
}
