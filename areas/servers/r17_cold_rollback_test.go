package servers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BROadmin/broray/internal/compat"
	"github.com/BROadmin/broray/internal/platform"
	"github.com/BROadmin/broray/modules/reserve"
	"github.com/BROadmin/broray/modules/xray"
)

// Match the production GlobalLock exclusions, including a cold lease which
// already owns installer/launcher locks. A fixture without these exclusions
// cannot prove that nested rollback reuses the actual retained authority.
func TestR17ColdRollbackWithProductionExclusions(t *testing.T) {
	f, desc := reserveDisableFixture(t)
	if err := f.process.Stop(f.ctx); err != nil {
		t.Fatal(err)
	}
	f.release()
	guard, err := platform.TryLock(f.e.d.Root.DaemonLock())
	if err != nil {
		t.Fatal(err)
	}
	defer guard.Release()
	f.e.d.DaemonGuard = guard
	f.e.d.Lock = compat.NewGlobalLock(f.e.d.RunPath("global-operation.json"), f.e.d.Root.LauncherLock(), f.e.d.Root.InstallerLock())
	if err = f.e.d.Lock.ReconcileDaemonReserve(f.e.d.Root, guard, false, nil); err != nil {
		t.Fatal(err)
	}
	release, ok := f.e.d.Lock.TryAcquire("operations", compat.ReserveModeAction, compat.ReserveOperationTarget)
	if !ok {
		t.Fatal("acquire")
	}
	defer release()
	p := xray.NewProcess(f.e.d.Root)
	f.e.d.App.Xray = p
	before := p.RuntimeSnapshot()
	cfg, err := os.ReadFile(f.e.d.Root.XrayConfig())
	if err != nil {
		t.Fatal(err)
	}
	rec, err := os.ReadFile(RecordPath(f.e.d, f.plan.node.ID))
	if err != nil {
		t.Fatal(err)
	}
	hold, err := json.Marshal(map[string]any{"schemaVersion": 1, "operation": strings.Repeat("a", 64), "serverId": f.plan.node.ID, "recordSHA256": compat.SHA256Hex(rec), "configSHA256": compat.SHA256Hex(cfg)})
	if err != nil {
		t.Fatal(err)
	}
	holdPath := filepath.Join(f.e.d.Root.Config(), reserve.ProfileBootHoldFile)
	if err = os.WriteFile(holdPath, hold, 0600); err != nil {
		t.Fatal(err)
	}
	f.e.d.Svc.KeeneticVerifyInterfaceConfiguration = f.e.d.Svc.KeeneticVerifyInterfaceTarget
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
	err = f.e.s.disableReserveStopped(ctx, f.plan, f.plan.revision)
	if !errors.Is(err, errReserveModeRolledBack) || errors.Is(err, errReserveTransactionPending) {
		t.Fatal("cold-owned exclusions blocked rollback", err)
	}
	if p.RuntimeSnapshot() != before || calls != 2 {
		t.Fatal("cold intent changed or metadata not restored", calls)
	}
	prefs, e := readReservePreferences(f.e.d)
	if e != nil || !prefs.Enabled || prefs.Revision != f.plan.revision {
		t.Fatal("old reserve preferences absent", e)
	}
	got, e := os.ReadFile(holdPath)
	if e != nil || !bytes.Equal(got, hold) {
		t.Fatal("cold boot hold changed", e)
	}
	if pending, e := reserve.TransactionPending(context.Background(), f.e.d.Root); e != nil || pending {
		t.Fatal("confirmed cold rollback left journal", pending, e)
	}
	for _, path := range []string{f.e.d.Root.LauncherLock(), f.e.d.Root.InstallerLock()} {
		g, e := platform.TryLockNoFollow(path)
		if e != nil {
			t.Fatal("lease exclusion leaked", e)
		}
		_ = g.Release()
	}
}
