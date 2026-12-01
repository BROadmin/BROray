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

func TestR17PendingActionsAreVisible(t *testing.T) {
	for _, action := range []string{compat.ReserveModeAction, compat.ReserveSelectAction, compat.ReserveSwitchAction} {
		t.Run(action, func(t *testing.T) {
			e := newEnv(t)
			guard, err := platform.TryLock(e.d.Root.DaemonLock())
			if err != nil {
				t.Fatal(err)
			}
			defer guard.Release()
			e.d.DaemonGuard = guard
			if err = e.d.Lock.ReconcileDaemonReserve(e.d.Root, guard, false, nil); err != nil {
				t.Fatal(err)
			}
			release, ok := e.d.Lock.TryAcquire("operations", action, compat.ReserveOperationTarget)
			if !ok {
				t.Fatal("acquire")
			}
			defer release()
			if err = e.d.Lock.MarkPending(false); err != nil {
				t.Fatal(err)
			}
			raw, err := e.s.reserveStatus()
			if err != nil {
				t.Fatal(err)
			}
			if raw.(map[string]any)["recoveryRequired"] != true {
				t.Fatal("pending action hidden from recovery status", raw)
			}
			summary, err := e.s.summary(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if summary["reserveRecovery"].(map[string]any)["required"] != true {
				t.Fatal("home producer hides pending recovery", summary)
			}
		})
	}
}

func TestR17CanceledEnableRollback(t *testing.T) {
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
	old, err := os.ReadFile(f.e.d.Root.XrayConfig())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(compat.WithFence(f.e.d.Ctx))
	defer cancel()
	calls := 0
	f.e.d.Svc.KeeneticSyncOwnedDescription = func(ctx context.Context) error {
		calls++
		if calls == 1 {
			cancel()
			return context.Canceled
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		*desc = "BROray - A"
		return nil
	}
	err = f.e.s.enableReserve(ctx, prefs.Revision)
	if !errors.Is(err, errReserveModeRolledBack) {
		t.Fatal("canceled caller prevented bounded owned rollback", err)
	}
	got, e := os.ReadFile(f.e.d.Root.XrayConfig())
	if e != nil || !bytes.Equal(old, got) {
		t.Fatal("original config absent", e)
	}
	if pending, e := reserve.TransactionPending(context.Background(), f.e.d.Root); e != nil || pending {
		t.Fatal("proven rollback left journal", pending, e)
	}
}

func TestR17CanceledSelectRollback(t *testing.T) {
	f, _ := reserveModeQueueFixture(t)
	initial, ok := f.e.d.Lock.TryAcquire("operations", compat.ReserveModeAction, compat.ReserveOperationTarget)
	if !ok {
		t.Fatal("initial acquire")
	}
	initialPrefs, _ := readReservePreferences(f.e.d)
	if err := f.e.s.enableReserve(compat.WithFence(f.e.d.Ctx), initialPrefs.Revision); err != nil {
		t.Fatal("select fixture enable", err)
	}
	initial()
	release, ok := f.e.d.Lock.TryAcquire("operations", compat.ReserveSelectAction, compat.ReserveOperationTarget)
	if !ok {
		t.Fatal("acquire")
	}
	defer release()
	prefs, _ := readReservePreferences(f.e.d)
	f.e.s.reserveSelectionProbe = func(ctx context.Context, id string) (reserve.Sample, error) {
		return f.e.s.probeReserveCandidate(ctx, id, false, reserveVerifiedOutcome)
	}
	ctx, cancel := context.WithCancel(f.ctx)
	defer cancel()
	target := commitFixtureTarget(t, f)
	target.DescriptionLine = `    description "BROray - mix-auto"`
	verify := func(context.Context, string) (compat.OwnedInterfaceTarget, error) { return target, nil }
	f.e.d.Svc.KeeneticVerifyInterfaceConfiguration = verify
	f.e.d.Svc.KeeneticVerifyInterfaceTarget = func(ctx context.Context, description string) (compat.OwnedInterfaceTarget, error) {
		if ActiveID(f.e.d) == f.backup {
			cancel()
			return compat.OwnedInterfaceTarget{}, context.Canceled
		}
		return verify(ctx, description)
	}
	err := f.e.s.applyReserveSelection(ctx, prefs.Revision, reserveSelection{server: f.backup, mode: "promote"})
	if !errors.Is(err, errReserveModeRolledBack) || errors.Is(err, errReserveTransactionPending) {
		t.Fatal("canceled select rollback unconfirmed", err)
	}
	if ActiveID(f.e.d) != f.plan.node.ID {
		t.Fatal("original selection absent")
	}
}

func TestR17CanceledDisableRollback(t *testing.T) {
	for _, stopped := range []bool{false, true} {
		t.Run(map[bool]string{false: "live", true: "stopped"}[stopped], func(t *testing.T) {
			f, desc := reserveDisableFixture(t)
			f.e.d.Svc.KeeneticVerifyInterfaceConfiguration = f.e.d.Svc.KeeneticVerifyInterfaceTarget
			if stopped {
				if err := f.process.Stop(f.ctx); err != nil {
					t.Fatal(err)
				}
			}
			before := f.process.RuntimeSnapshot()
			ctx, cancel := context.WithCancel(f.ctx)
			defer cancel()
			calls := 0
			f.e.d.Svc.KeeneticSyncOwnedDescription = func(ctx context.Context) error {
				calls++
				if calls == 1 {
					cancel()
					return context.Canceled
				}
				if ctx.Err() != nil {
					return ctx.Err()
				}
				*desc = "BROray - mix-auto"
				return nil
			}
			var err error
			if stopped {
				err = f.e.s.disableReserveStopped(ctx, f.plan, f.plan.revision)
			} else {
				err = f.e.s.disableReserve(ctx, f.binding, f.plan.revision)
			}
			if !errors.Is(err, errReserveModeRolledBack) || errors.Is(err, errReserveTransactionPending) {
				t.Fatal("canceled disable rollback unconfirmed", err)
			}
			if f.process.RuntimeSnapshot() != before {
				t.Fatal("disable rollback changed process intent")
			}
		})
	}
}

func TestR17RollbackRejectsChangedGlobalOwner(t *testing.T) {
	f, _ := reserveModeQueueFixture(t)
	release, ok := f.e.d.Lock.TryAcquire("operations", compat.ReserveModeAction, compat.ReserveOperationTarget)
	if !ok {
		t.Fatal("acquire")
	}
	defer release()
	prefs, _ := readReservePreferences(f.e.d)
	var atLoss []byte
	calls := 0
	f.e.d.Svc.KeeneticSyncOwnedDescription = func(context.Context) error {
		calls++
		if calls > 1 {
			return errors.New("owner remains unconfirmed")
		}
		var err error
		atLoss, err = os.ReadFile(f.e.d.Root.XrayConfig())
		if err != nil {
			return err
		}
		fence := filepath.Join(f.e.d.Root.Run(), "global-operation.json")
		raw, err := os.ReadFile(fence)
		if err != nil {
			return err
		}
		if err = os.Rename(fence, fence+".original"); err != nil {
			return err
		}
		if err = os.WriteFile(fence, raw, 0600); err != nil {
			return err
		}
		return errors.New("global owner replaced")
	}
	err := f.e.s.enableReserve(compat.WithFence(f.e.d.Ctx), prefs.Revision)
	after, e := os.ReadFile(f.e.d.Root.XrayConfig())
	if !errors.Is(err, errReserveTransactionPending) || e != nil || !bytes.Equal(after, atLoss) {
		t.Fatal("rollback wrote after losing exact global owner", err, e)
	}
}

func TestR17UnsupportedPendingRecoveryIsExplicit(t *testing.T) {
	e := newEnv(t)
	release, ok := e.d.Lock.TryAcquire("operations", "unsupported-action", "reserve")
	if !ok {
		t.Fatal("acquire")
	}
	defer release()
	if err := e.d.Lock.MarkPending(false); err != nil {
		t.Fatal(err)
	}
	if err := e.s.recoverReserveSwitch(context.Background(), false, ""); err == nil {
		t.Fatal("unsupported pending owner reported recovered")
	}
	if !e.d.Lock.Busy() {
		t.Fatal("unsupported owner lost")
	}
}

func TestR17CanceledSwitchRollback(t *testing.T) {
	f, m, result := reserveSwitchFixture(t)
	ctx, cancel := context.WithCancel(f.ctx)
	defer cancel()
	verify := f.e.d.Svc.KeeneticVerifyInterfaceTarget
	f.e.d.Svc.KeeneticVerifyInterfaceTarget = func(ctx context.Context, description string) (compat.OwnedInterfaceTarget, error) {
		if ActiveID(f.e.d) == result.Intent.To {
			cancel()
			return compat.OwnedInterfaceTarget{}, context.Canceled
		}
		return verify(ctx, description)
	}
	err := f.e.s.switchReserve(ctx, m, result)
	if !errors.Is(err, errReserveSwitchRolledBack) || errors.Is(err, errReserveTransactionPending) {
		t.Fatal("canceled switch rollback unconfirmed", err)
	}
	if ActiveID(f.e.d) != f.plan.node.ID {
		t.Fatal("original switch selection absent")
	}
}
