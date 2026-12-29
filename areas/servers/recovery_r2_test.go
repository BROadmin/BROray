package servers

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/BROadmin/broray/internal/compat"
	"github.com/BROadmin/broray/modules/reserve"
)

// A cold rollback has already relaunched the original configuration when
// the second native confirmation becomes unavailable.
func TestR2RecoverInterruptedRollback(t *testing.T) {
	f, m, result := reserveSwitchFixture(t)
	f.e.s.reserveMon = m
	initial := f.process.RuntimeSnapshot()
	ctx, cancel := context.WithCancel(f.ctx)
	defer cancel()
	verify := f.e.d.Svc.KeeneticVerifyInterfaceTarget
	var injected, rollback bool
	f.e.d.Svc.KeeneticVerifyInterfaceTarget = func(c context.Context, desc string) (compat.OwnedInterfaceTarget, error) {
		if ActiveID(f.e.d) == result.Intent.To {
			injected = true
			cancel()
			return compat.OwnedInterfaceTarget{}, context.DeadlineExceeded
		}
		v, err := verify(c, desc)
		if injected && err == nil {
			rollback = true
			v.DescriptionLine += " temporarily different"
		}
		return v, err
	}
	err := f.e.s.switchReserve(ctx, m, result)
	if !errors.Is(err, errReserveTransactionPending) || !rollback || m.recovery == nil || ActiveID(f.e.d) != f.plan.node.ID {
		t.Fatal("expected interrupted rollback", err, rollback)
	}
	restored := f.process.RuntimeSnapshot()
	if restored.Generation != initial.Generation+2 || !restored.Running {
		t.Fatal("wrong rollback generation")
	}
	if err = f.e.d.Lock.MarkPending(false); err != nil {
		t.Fatal(err)
	}
	f.e.d.Svc.KeeneticVerifyInterfaceTarget = verify
	probeOK := false
	f.e.s.reserveRecoveryProbe = func(_ context.Context, b reserveActiveBinding) bool {
		return probeOK && b.snapshot == restored && b.plan.node.ID == f.plan.node.ID
	}
	retry := func() error { m.recoveryRetry = time.Time{}; return f.e.s.recoverReserveSwitch(f.ctx, true, "") }
	checkHeld := func() {
		t.Helper()
		if err := retry(); err == nil || !f.e.d.Lock.Busy() {
			t.Fatal("unproven rollback was released")
		}
		if pending, e := reserve.TransactionPending(f.ctx, f.e.d.Root); e != nil || !pending {
			t.Fatal("pending evidence lost", e)
		}
	}
	checkHeld()
	probeOK = true
	// A different generation or a missing contemporaneous observation cannot take over.
	captured := m.recovery.rollback
	if captured != restored {
		t.Fatal("missing replacement generation")
	}
	m.recovery.rollback.Generation++
	checkHeld()
	m.recovery.rollback = captured
	m.recovery.rollback.Running = false
	checkHeld()
	m.recovery.rollback = captured
	path := f.e.d.Path("config", "interface.json")
	saved, e := os.ReadFile(path)
	if e != nil {
		t.Fatal(e)
	}
	if e = os.WriteFile(path, []byte("{}"), 0600); e != nil {
		t.Fatal(e)
	}
	checkHeld()
	if e = os.WriteFile(path, saved, 0600); e != nil {
		t.Fatal(e)
	}
	if err = retry(); err != nil {
		var check reserveProofError
		errors.As(err, &check)
		t.Fatalf("valid previous selection and replacement still blocked: %s (%v)", string(check), err)
	}
	if f.e.d.Lock.Busy() || f.process.RuntimeSnapshot() != restored || m.recovery != nil {
		t.Fatal("recovery changed child or retained lock")
	}
	if pending, e := reserve.TransactionPending(f.ctx, f.e.d.Root); e != nil || pending {
		t.Fatal("journal not finished", e)
	}
}
