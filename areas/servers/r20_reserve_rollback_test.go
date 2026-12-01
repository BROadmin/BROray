package servers

import (
	"bytes"
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/BROadmin/broray/internal/compat"
	"github.com/BROadmin/broray/modules/reserve"
)

func TestR20CancelAfterRenameUsesIndependentMetadataRollback(t *testing.T) {
	f, description := reserveModeQueueFixture(t)
	d := f.e.d
	release, ok := d.Lock.TryAcquire("operations", compat.ReserveModeAction, compat.ReserveOperationTarget)
	if !ok {
		t.Fatal("reserve fence")
	}
	defer release()
	prefs, err := readReservePreferences(d)
	if err != nil {
		t.Fatal(err)
	}
	original, err := os.ReadFile(d.Root.XrayConfig())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(compat.WithFence(d.Ctx))
	defer cancel()
	verify := d.Svc.KeeneticVerifyInterfaceTarget
	cancelledInConfirmation, checkedRollback := false, false
	d.Svc.KeeneticVerifyInterfaceBracketed = func(c context.Context, want string, live bool, witness func(compat.OwnedInterfaceTarget) error) (compat.OwnedInterfaceTarget, error) {
		if live {
			if *description != "BROray - mix-auto" {
				t.Fatal("lost caller was simulated before the successful rename")
			}
			cancelledInConfirmation = true
			cancel()
			return compat.OwnedInterfaceTarget{}, c.Err()
		}
		end, hasDeadline := c.Deadline()
		if !hasDeadline || c.Err() != nil || time.Until(end) <= 45*time.Second || time.Until(end) > 60*time.Second {
			t.Fatal("rollback inherited cancelled/invalid deadline", end, c.Err())
		}
		checkedRollback = true
		before, err := verify(c, want)
		if err != nil {
			return compat.OwnedInterfaceTarget{}, err
		}
		if err := witness(before); err != nil {
			return compat.OwnedInterfaceTarget{}, err
		}
		return verify(c, want)
	}
	err = f.e.s.enableReserve(ctx, prefs.Revision)
	if !errors.Is(err, errReserveModeRolledBack) || !errors.Is(err, context.Canceled) || !cancelledInConfirmation || !checkedRollback {
		t.Fatal("confirmation cancellation was not recovered", err, cancelledInConfirmation, checkedRollback)
	}
	got, err := os.ReadFile(d.Root.XrayConfig())
	if err != nil || !bytes.Equal(got, original) || *description != "BROray - A" {
		t.Fatal("rollback lost original config or description", err)
	}
	restored, err := readReservePreferences(d)
	if err != nil || restored.Enabled || restored.Revision != prefs.Revision {
		t.Fatal("original settings not restored", err)
	}
	if pending, err := reserve.TransactionPending(context.Background(), d.Root); err != nil || pending {
		t.Fatal("verified rollback left its journal", pending, err)
	}
	log, err := os.ReadFile(f.e.s.logPath())
	if err != nil || !strings.Contains(string(log), "RESERVE_CONFIRMATION=FAILED check=native-interface reason=cancelled") {
		t.Fatal("lost native proof diagnosis", err, string(log))
	}
}
