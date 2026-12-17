package main

import (
	"context"
	"fmt"
	"github.com/BROadmin/broray/areas/subscriptions"
	"github.com/BROadmin/broray/internal/compat"
	"github.com/BROadmin/broray/internal/platform"
	"github.com/BROadmin/broray/modules/reserve"
	"os"
	"path/filepath"
	"testing"
)

func TestR8TempScan(t *testing.T) {
	root := platform.Root{Dir: t.TempDir()}
	if err := root.EnsureDirs(); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 4097; i++ {
		if err := os.WriteFile(filepath.Join(root.Tmp(), fmt.Sprintf("other-%04d", i)), nil, 0600); err != nil {
			t.Fatal(err)
		}
		switch i {
		case 3967, 3968, 3969, 4095, 4096, 4097:
			err := reserve.CheckProbeWorkspaces(root)
			t.Logf("unrelated names=%d gate=%v", i, err)
			if err != nil {
				t.Errorf("unexpected boundary at %d", i)
			}
		}
	}
}
func TestR8Interrupted(t *testing.T) {
	for _, name := range []string{"remove-disable", "refresh-disable", "refresh-before-proof", "profile-before-marker", "switch-after-confirm", "switch-drift", "switch-foreign", "monitor-empty-dir"} {
		t.Run(name, func(t *testing.T) {
			must := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			root := platform.Root{Dir: t.TempDir()}
			must(root.EnsureDirs())
			ctx := context.Background()
			path := filepath.Join(root.Run(), "global-operation.json")
			guard, err := platform.TryLock(root.DaemonLock())
			must(err)
			lock := func() *compat.GlobalLock {
				return compat.NewGlobalLock(path, root.InstallerLock(), root.LauncherLock())
			}
			old := lock()
			variant := name
			if name == "switch-drift" || name == "switch-foreign" {
				name = "switch-after-confirm"
			}
			must(old.ReconcileDaemonReserveChecked(root, guard, false, func(compat.ReserveRecoveryAuthority) error { return fmt.Errorf("unexpected previous owner") }))
			action := map[string]string{"remove-disable": compat.SourceRemovalAction, "refresh-disable": compat.SourceRefreshAction, "refresh-before-proof": compat.SourceRefreshAction, "profile-before-marker": compat.SourceProfileApplyAction, "switch-after-confirm": compat.ReserveSwitchAction, "monitor-empty-dir": compat.ReserveSwitchAction}[name]
			if _, ok := old.TryAcquire("operations", action, compat.ReserveOperationTarget); !ok {
				t.Fatal("acquire")
			}
			write := func(p, v string) { must(platform.WriteFileAtomic(p, []byte(v), 0600)) }
			if name == "monitor-empty-dir" {
				err := os.Mkdir(filepath.Join(root.Tmp(), "reserve-probe-aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee.0123456789abcdef0123456789abcdef"), 0700)
				must(err)
			}
			if name == "refresh-disable" {
				tmp, err := os.MkdirTemp(root.Tmp(), "server-subscription-sync.")
				must(err)
				write(filepath.Join(tmp, "rollback-required"), "demo\n")
			}
			if name == "remove-disable" || name == "refresh-disable" || name == "switch-after-confirm" {
				dir := filepath.Join(root.Data(), "config")
				must(os.MkdirAll(filepath.Join(dir, "system"), 0700))
				write(root.XrayConfig(), `{"old":true}`)
				write(filepath.Join(dir, "active-server"), "old\n")
				write(filepath.Join(dir, "system", "server-reserve.json"), `{"enabled":true}`)
				receipt := `{"owner":"BROray","schemaVersion":2,"interfaceName":"Proxy3"}`
				write(filepath.Join(dir, "interface.json"), receipt)
				j, err := reserve.OpenTransactionJournal(root)
				must(err)
				desc := reserve.InterfaceDescription(true)
				intent := reserve.TransactionIntent{Action: "disable", Authority: compat.SHA256Hex([]byte("test")), InterfaceName: "Proxy3", Upstream: "192.0.2.1:2080", PreviousDescription: desc, PreviousDescriptionLine: "    description \"" + desc + "\"", NextDescription: "BROray - old", ReceiptSHA256: compat.SHA256Hex([]byte(receipt))}
				next := reserve.TransactionFiles{Config: []byte(`{"old":true}`), Active: []byte("old\n"), Preferences: []byte(`{"enabled":false}`)}
				if action == compat.ReserveSwitchAction {
					intent.Action = "switch"
					intent.NextDescription = desc
					next.Active = []byte("next\n")
					next.Config = []byte(`{"next":true}`)
					next.Preferences = []byte(`{"enabled":true}`)
				}
				holder, _ := old.Current()
				if name == "remove-disable" {
					ctx = reserve.WithSourceDisable(ctx, holder.SourceOperation, nil)
				}
				id, err := j.Begin(ctx, next, intent)
				must(err)
				record, err := j.Read(ctx)
				must(err)
				if intent.Action == "disable" {
					normal := compat.ReserveRecoveryAuthority{Action: compat.ReserveModeAction, Check: func() error { return nil }}
					must(normal.ValidateIntent(record))
					normal.Action = action
					rejected := normal.ValidateIntent(record)
					t.Logf("valid disable, control reserve-mode accepted, source owner validation=%v", rejected)
					if rejected == nil {
						t.Fatal("unexpected admission")
					}
				} else {
					_, err = old.MarkReserveSwitchApplying(id)
					must(err)
					write(root.XrayConfig(), string(next.Config))
					must(j.InstallSelection(ctx, id))
					must(j.Confirm(ctx, id, func(context.Context, reserve.TransactionRecord) error { return nil }))
				}
				must(j.Close())
				if variant == "switch-drift" {
					write(root.XrayConfig(), "{}")
				}
				if variant == "switch-foreign" {
					write(filepath.Join(root.Run(), "reserve-switch-settled.v1"), "{}")
				}
			}
			must(guard.Release())
			guard, err = platform.TryLock(root.DaemonLock())
			must(err)
			defer guard.Release()
			restarted := lock()
			pending, profile, err := reserve.PendingTransactions(ctx, root)
			must(err)
			if profile {
				t.Fatal("unexpected profile journal")
			}
			probe := reserve.CheckProbeWorkspaces(root)
			catalog := compat.CheckSourceSyncWorkspaces(root) != nil
			deps := &compat.Deps{Root: root, DaemonGuard: guard, Lock: restarted}
			blocked := probe
			if blocked == nil && catalog {
				blocked = restarted.ReconcileDaemonSourceCatalog(root, guard, func(a compat.ReserveRecoveryAuthority) error {
					return subscriptions.RecoverSourceRefresh(ctx, deps, guard, a, true)
				})
			} else if blocked == nil {
				blocked = restarted.ReconcileDaemonReserveChecked(root, guard, pending, func(a compat.ReserveRecoveryAuthority) error {
					if !pending && a.Action == compat.SourceRefreshAction {
						return subscriptions.RecoverSourceRefresh(ctx, deps, guard, a, false)
					}
					return reserve.RecoverRequiredTransactionChecked(ctx, root, guard, reserve.RecoveryAuthority{Check: a.Check, ValidateIntent: a.ValidateIntent, Restore: func(context.Context, reserve.TransactionRecord, []byte, func() error) error {
						if name != "remove-disable" {
							t.Fatal("unexpected router restore")
						}
						return nil
					}})
				})
			}

			if name == "refresh-disable" || variant == "switch-drift" || variant == "switch-foreign" {
				if blocked == nil || !restarted.Busy() {
					t.Fatal("unbound journal admitted")
				}
				return
			}
			must(blocked)
			if restarted.Busy() {
				t.Fatal("owner retained")
			}
			if _, err := os.Lstat(path); !os.IsNotExist(err) {
				t.Fatal("owner remains", err)
			}
			if pending, err := reserve.TransactionPending(ctx, root); pending || err != nil {
				t.Fatal("journal remains", err)
			}
		})
	}
}

func TestR8ProbeGuard(t *testing.T) {
	for _, kind := range []string{"current", "legacy", "symlink", "mode", "malformed"} {
		t.Run(kind, func(t *testing.T) {
			root := platform.Root{Dir: t.TempDir()}
			if err := root.EnsureDirs(); err != nil {
				t.Fatal(err)
			}
			name := filepath.Join(root.Tmp(), "reserve-probe-aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee.0123456789abcdef0123456789abcdef")
			var err error
			switch kind {
			case "current":
				dir, e := platform.OpenDirNoFollow(root.Tmp())
				if e != nil {
					t.Fatal(e)
				}
				defer dir.Close()
				_, err = reserve.CreateProbeWorkspace(dir)
			case "legacy":
				_, err = os.MkdirTemp(root.Tmp(), "reserve-probe-")
			case "symlink":
				err = os.Symlink(root.Run(), name)
			case "malformed":
				err = os.Mkdir(name+"a", 0700)
			case "mode":
				err = os.Mkdir(name, 0755)
			}
			if err != nil {
				t.Fatal(err)
			}
			if reserve.CheckProbeWorkspaces(root) == nil {
				t.Fatal("ambiguous probe accepted")
			}
		})
	}
}
