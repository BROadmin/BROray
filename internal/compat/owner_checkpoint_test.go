package compat

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/BROadmin/broray/internal/platform"
)

func TestOwnerGeneration(t *testing.T) {
	for _, mode := range []string{"cut", "second-cut", "unsealed", "bad-copy", "changed-config", "other-inode", "wrong-bytes", "symlink", "installer", "operator", "child", "lost-guard", "pending", "unsupported", "old-phase"} {
		t.Run(mode, func(t *testing.T) {
			r := platform.Root{Dir: t.TempDir()}
			must := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			must(r.EnsureDirs())
			cfg := []byte("unchanged\n")
			must(os.WriteFile(r.ConfigFile(), cfg, 0600))
			guard, e := platform.TryLockNoFollow(r.DaemonLock())
			must(e)
			defer guard.Release()
			path := filepath.Join(r.Run(), ownerFile)
			cp := filepath.Join(r.Run(), ownerCopy)
			read := func(p string) []byte { t.Helper(); b, err := os.ReadFile(p); must(err); return b }
			restart := func() *GlobalLock { return NewGlobalLock(path, r.LauncherLock(), r.InstallerLock()) }
			g := restart()
			never := func(ReserveRecoveryAuthority) error { t.Fatal("unexpected replay"); return nil }
			must(g.ReconcileDaemonReserveChecked(r, guard, false, never))
			scope, action, bundle := "operations", ReserveSwitchAction, ReserveOperationTarget
			if mode == "pending" || mode == "unsupported" {
				scope, action, bundle = "routes", "export", "fixture"
			}
			_, ok := g.TryAcquire(scope, action, bundle)
			if !ok {
				t.Fatal("acquire")
			}
			if mode == "pending" || mode == "old-phase" {
				early := read(cp)
				must(g.MarkPending(true))
				if mode == "old-phase" {
					must(os.WriteFile(cp, early, 0600))
				}
			}
			original := read(path)
			guard.Release()
			guard, e = platform.TryLockNoFollow(r.DaemonLock())
			must(e)
			defer guard.Release()
			damaged := []byte("{")
			must(os.WriteFile(path, damaged, 0600))
			switch mode {
			case "unsealed":
				must(os.Remove(cp))
			case "bad-copy":
				must(os.WriteFile(cp, []byte("broken"), 0600))
			case "changed-config":
				cfg = []byte("user change")
				must(os.WriteFile(r.ConfigFile(), cfg, 0600))
			case "other-inode":
				must(platform.WriteFileAtomicNoFollow(path, damaged, 0600))
			case "wrong-bytes":
				damaged = []byte("foreign")
				must(os.WriteFile(path, damaged, 0600))
			case "symlink":
				must(os.Remove(cp))
				must(os.Symlink(r.ConfigFile(), cp))
			case "installer", "operator", "child":
				p := map[string]string{"installer": r.InstallerLock(), "operator": filepath.Join(r.Run(), "operator-recovery.lock"), "child": filepath.Join(r.Run(), "xray-child.lock")}[mode]
				l, e := platform.TryLockNoFollow(p)
				must(e)
				defer l.Release()
			case "lost-guard":
				guard.Release()
			}
			g = restart()
			restored, err := g.RestoreOwnerCheckpoint(r, guard)
			if !bytes.Equal(cfg, read(r.ConfigFile())) {
				t.Fatal("settings changed")
			}
			if mode != "cut" && mode != "second-cut" && mode != "pending" {
				if restored || !errors.Is(err, ErrOwnerCheckpoint) || !bytes.Equal(read(path), damaged) || !g.Busy() {
					t.Fatal("unsafe fallback", err)
				}
				return
			}
			must(err)
			if !restored || !g.Busy() || !bytes.Equal(original, read(path)) {
				t.Fatal("lost original authority")
			}
			if mode == "second-cut" {
				must(os.Truncate(path, 0))
				g = restart()
				ok, err = g.RestoreOwnerCheckpoint(r, guard)
				must(err)
				if !ok {
					t.Fatal("second restore")
				}
			}
			if mode == "pending" {
				cur, ok := g.Current()
				if !ok || !cur.Pending || !cur.Resumable {
					t.Fatal("pending not retained")
				}
				return
			}
			must(g.ReconcileDaemonReserveChecked(r, guard, false, never))
			if g.Busy() {
				t.Fatal("typed monitor reconciliation failed")
			}
			archives, e := filepath.Glob(filepath.Join(r.Run(), "owner-damaged-*"))
			must(e)
			found := false
			for _, p := range archives {
				if bytes.Equal(read(p), damaged) {
					found = true
				}
			}
			if !found {
				t.Fatal("original evidence lost")
			}
			if ok, err := restart().RestoreOwnerCheckpoint(r, guard); ok || err != nil {
				t.Fatal("revived old owner")
			}
		})
	}
}
