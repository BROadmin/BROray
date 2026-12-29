package servers

import (
	"context"
	"github.com/BROadmin/broray/internal/compat"
	"github.com/BROadmin/broray/modules/reserve"
	"os"
	"strings"
	"testing"
	"time"
)

func TestFleetStaleAuto(t *testing.T) {
	e := newEnv(t)
	go e.d.Queue.Run(e.d.Ctx)
	a := e.addServer(t, "trojan://pw@a.example:443#A")
	if _, err := e.s.activate(a); err != nil {
		t.Fatal(err)
	}
	r, _, err := e.d.Queue.Submit(actionHealth, a, "AUTO_SWITCH", strings.Repeat("a", 64), strings.Repeat("ab", 16))
	if err != nil {
		t.Fatal(err)
	}
	waitReq(t, e, r.RequestID, "completed")
}
func TestFleetLate(t *testing.T) { fleetLate(t, false, false) }
func TestFleetModernAuto(t *testing.T) {
	t.Setenv("BRORAY_XRAY_BIN", "/xray")
	fleetLate(t, true, false)
}
func TestFleetSlowConfirmation(t *testing.T) { fleetLate(t, true, true) }
func fleetLate(t *testing.T, automatic, slow bool) {
	f := newReserveRuntimeFixture(t)
	reserveQueueAuthority(t, f)
	guardPath := f.e.d.Root.DaemonLock()
	// Acquire a dedicated daemon-owned switch fence.
	if !f.e.d.DaemonGuard.Owns(guardPath) {
		t.Fatal("test fixture lacks daemon guard")
	}
	release, ok := f.e.d.Lock.TryAcquire("operations", compat.ReserveSwitchAction, compat.ReserveOperationTarget)
	if !ok {
		t.Fatal("protect switch")
	}
	defer release()
	target := commitFixtureTarget(t, f)
	target.DescriptionLine = `    description "BROray - mix"`
	f.e.d.Svc.KeeneticVerifyInterfaceTarget = func(context.Context, string) (compat.OwnedInterfaceTarget, error) { return target, nil }
	receiptPath := f.e.d.Path("config", "interface.json")
	receipt := []byte(`{"fixture":"owned-router-receipt"}`)
	if err := os.WriteFile(receiptPath, receipt, 0600); err != nil {
		t.Fatal(err)
	}
	prefs, err := readReservePreferencesBytes(reservePreferencesFile(f.e.d))
	if err != nil {
		t.Fatal(err)
	}
	next, err := f.e.s.prepareReserveRuntime(f.ctx, f.backup, f.plan.endpoint)
	if err != nil {
		t.Fatal(err)
	}
	j, err := reserve.OpenTransactionJournal(f.e.d.Root)
	if err != nil {
		t.Fatal(err)
	}
	id, err := j.Begin(f.ctx, reserve.TransactionFiles{Config: next.config, Preferences: prefs, Active: []byte(f.backup + "\n")}, reserve.TransactionIntent{
		Action: "switch", Authority: strings.Repeat("a", 64), InterfaceName: target.Name, Upstream: target.Upstream.String(),
		PreviousDescription: "BROray - mix", NextDescription: "BROray - mix", PreviousDescriptionLine: target.DescriptionLine,
		ReceiptSHA256: compat.SHA256Hex(receipt),
	})
	if err != nil {
		j.Close()
		t.Fatal(err)
	}
	record, err := j.Read(f.ctx)
	j.Close()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.e.d.Lock.MarkReserveSwitchApplying(id); err != nil {
		t.Fatal(err)
	}
	if err := f.e.d.Lock.MarkPending(false); err != nil {
		t.Fatal(err)
	}
	if record.ID != id {
		t.Fatal("wrong fixture transaction")
	}
	proof := &reserveSwitchRecovery{record: record, previous: f.binding}
	f.e.s.reserveMon.recovery = proof

	j, err = reserve.OpenTransactionJournal(f.e.d.Root)
	if err != nil {
		t.Fatal(err)
	}
	defer j.Close()
	before, err := f.process.ReplaceIfCurrent(f.ctx, f.binding.snapshot, func() error { return j.InstallConfig(f.ctx, proof.record.ID) })
	if err != nil {
		t.Fatal(err)
	}
	if err := j.InstallSelection(f.ctx, proof.record.ID); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); {
		proof.next, err = f.e.s.observeReserveRuntime(f.ctx, next, nil)
		if err == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err != nil || proof.next.snapshot != before {
		t.Fatal("replacement fixture not bound", err)
	}
	f.e.d.Svc.KeeneticVerifyInterfaceConfiguration = func(context.Context, string) (compat.OwnedInterfaceTarget, error) { return target, nil }

	proof.next = reserveActiveBinding{process: f.process, plan: next, snapshot: before}
	f.e.s.reserveRecoveryProbe = func(_ context.Context, b reserveActiveBinding) bool { return b.snapshot == before }
	if slow {
		first := true
		f.e.d.Svc.KeeneticVerifyInterfaceTarget = func(ctx context.Context, _ string) (compat.OwnedInterfaceTarget, error) {
			if first {
				first = false
				select {
				case <-time.After(8250 * time.Millisecond):
				case <-ctx.Done():
					return compat.OwnedInterfaceTarget{}, ctx.Err()
				}
			}
			return target, nil
		}
	} else if automatic {
		value, err := f.e.s.reserveStatus()
		st, _ := value.(map[string]any)
		if err != nil || st["recoveryReason"] != "RESERVE_RUNTIME_UNCONFIRMED" || st["recoveryNextStep"] == "" {
			t.Fatal("missing recovery guidance", err)
		}
		f.e.s.reserveRecoveryProbe = func(context.Context, reserveActiveBinding) bool { return false }
		if err = f.e.s.recoverReserveSwitch(f.ctx, true, ""); err == nil || !f.e.d.Lock.Busy() {
			t.Fatal("failed traffic released fence")
		}
		f.e.s.reserveMon.recoveryRetry = time.Time{}
		f.e.s.reserveRecoveryProbe = func(_ context.Context, b reserveActiveBinding) bool { return b.snapshot == before }
	} else {
		proof.next.snapshot.Generation++
		if err := f.e.s.recoverReserveSwitch(f.ctx, false, ""); err == nil || !f.e.d.Lock.Busy() {
			t.Fatal("adopted mismatched generation")
		}
		proof.next.snapshot = before
		if err := os.WriteFile(receiptPath, []byte("{}"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := f.e.s.recoverReserveSwitch(f.ctx, false, ""); err == nil || !f.e.d.Lock.Busy() {
			t.Fatal("adopted changed receipt")
		}
		if err := os.WriteFile(receiptPath, receipt, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.e.s.recoverReserveSwitch(f.ctx, automatic, ""); err != nil {
		t.Fatal(err)
	}
	if f.process.RuntimeSnapshot() != before || f.e.d.Lock.Busy() {
		t.Fatal("unresolved or replaced")
	}
}

func TestFleetModernProcess(t *testing.T) {
	t.Setenv("BRORAY_XRAY_BIN", "/xray")
	f := newReserveRuntimeFixture(t)
	if f.binding.proofIdentity == "" {
		t.Fatal("unbound")
	}
	if _, err := reserve.VerifyProbeTarget(f.binding.target); err != nil {
		t.Fatal(err)
	}
}
func TestFleetIncomplete(t *testing.T) {
	e := newEnv(t)
	go e.d.Queue.Run(e.d.Ctx)
	a := e.addServer(t, "trojan://pw@a.example:443#A")
	if _, err := e.s.activate(a); err != nil {
		t.Fatal(err)
	}
	e.s.activeProbe = func(context.Context, string, string) map[string]any { return nil }
	r, _, err := e.d.Queue.Submit(actionHealth, a, "AUTO_SWITCH", e.s.runtimeContext(a), strings.Repeat("ab", 16))
	if err != nil {
		t.Fatal(err)
	}
	waitReq(t, e, r.RequestID, "failed")
}
