package compat

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/BROadmin/broray/internal/platform"
)

func TestReservePowerLossAfterEnteringApplyRetainsOwner(t *testing.T) {
	root := platform.Root{Dir: t.TempDir()}
	if err := root.EnsureDirs(); err != nil {
		t.Fatal(err)
	}
	guard, err := platform.TryLock(root.DaemonLock())
	if err != nil {
		t.Fatal(err)
	}
	defer guard.Release()
	path := filepath.Join(root.Run(), "global-operation.json")
	neverRecover := func(ReserveRecoveryAuthority) error { return errors.New("unexpected recovery attempt") }
	old := NewGlobalLock(path, root.LauncherLock(), root.InstallerLock())
	if err := old.ReconcileDaemonReserveChecked(root, guard, false, neverRecover); err != nil {
		t.Fatal(err)
	}
	if _, ok := old.TryAcquire("operations", ReserveSwitchAction, ReserveOperationTarget); !ok {
		t.Fatal("reserve monitor not acquired")
	}
	applying, err := old.MarkReserveSwitchApplying()
	if err != nil {
		t.Fatal(err)
	}
	if err := old.RunWithOwner(applying, func(check func() error) error { return check() }); err != nil {
		t.Fatal("switch cannot roll back under its armed owner", err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	restarted := NewGlobalLock(path, root.LauncherLock(), root.InstallerLock())
	err = restarted.ReconcileDaemonReserveChecked(root, guard, false, neverRecover)
	after, readErr := os.ReadFile(path)
	if err == nil || err.Error() != "reserve recovery journal absent; retained owner requires diagnosis" ||
		readErr != nil || !bytes.Equal(before, after) || !restarted.Busy() {
		t.Fatalf("lost an ambiguous reserve switch: %v, %v", err, readErr)
	}
}
