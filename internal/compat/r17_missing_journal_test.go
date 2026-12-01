package compat

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/BROadmin/broray/internal/platform"
)

func TestR17StartupDoesNotReleaseReserveOwnerWithoutJournal(t *testing.T) {
	for _, action := range []string{ReserveModeAction, ReserveSelectAction, ReserveSwitchAction} {
		t.Run(action, func(t *testing.T) {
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
			now := time.Now()
			owner := Holder{Scope: "operations", Action: action, BundleID: ReserveOperationTarget, StartedAt: now, UpdatedAt: now, Pending: true, DaemonOwnedReserve: true}
			if err = platform.WriteJSONAtomic(path, owner, 0600); err != nil {
				t.Fatal(err)
			}
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			g := NewGlobalLock(path, root.LauncherLock(), root.InstallerLock())
			called := false
			err = g.ReconcileDaemonReserve(root, guard, false, func() error { called = true; return nil })
			after, readErr := os.ReadFile(path)
			if err == nil || called || readErr != nil || !bytes.Equal(before, after) || !g.Busy() {
				t.Fatal("journal absence released retained reserve owner", err, readErr, called)
			}
		})
	}
}
