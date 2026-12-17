package subscriptions

import (
	"context"
	"encoding/json"
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BROadmin/broray/areas/servers"
	"github.com/BROadmin/broray/internal/compat"
	"github.com/BROadmin/broray/internal/platform"
	"github.com/BROadmin/broray/modules/reserve"
)

func TestR8Nested(t *testing.T) {
	for _, kind := range []string{"prepared", "committed", "retired", "foreign", "catalogue-changed", "hot", "second-cut"} {
		t.Run(kind, func(t *testing.T) {
			must := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			e := newEnv(t)
			provider := newProvider(t, "trojan://pw@a.example:443#A\ntrojan://pw@b.example:443#B\ntrojan://pw@c.example:443#C\n")
			sub := e.create(t, provider.URL+"/source", "")
			if err := e.refreshSync(t, sub); err != nil {
				t.Fatal(err)
			}
			ids := map[string]string{}
			for _, entry := range e.s.liveServers() {
				ids[jqRaw(entry.rec["address"])] = entry.id
			}
			if err := e.s.writeActive(ids["a.example"]); err != nil {
				t.Fatal(err)
			}
			d := e.d
			prefs := profileRecoveryPreferences(d)
			if err := os.MkdirAll(filepath.Dir(prefs), 0700); err != nil {
				t.Fatal(err)
			}
			saveRoster := func(enabled bool, primary string, spare []string) error {
				body, err := json.Marshal(map[string]any{
					"schemaVersion": 1, "enabled": enabled, "primaryServerId": primary, "backupServerIds": spare,
				})
				if err != nil {
					return err
				}
				return platform.WriteFileAtomicNoFollow(prefs, body, 0600)
			}
			if err := saveRoster(true, ids["a.example"], []string{ids["b.example"], ids["c.example"]}); err != nil {
				t.Fatal(err)
			}
			cfg, err := reserve.AttachHealthInbound(
				[]byte(`{"inbounds":[{"tag":"socks","port":19880}],"outbounds":[{"tag":"proxy","protocol":"trojan"}]}`),
				netip.MustParseAddrPort("127.0.0.1:19881"))
			if err != nil {
				t.Fatal(err)
			}
			if _, ok := reserve.DiagnosticEndpoint(cfg); !ok {
				t.Fatal("fixture config lacks the exact diagnostic inbound")
			}
			if err := platform.WriteFileAtomicNoFollow(d.Root.XrayConfig(), cfg, 0600); err != nil {
				t.Fatal(err)
			}

			receipt := []byte(`{"owner":"BROray","schemaVersion":2,"interfaceName":"Proxy3"}`)
			must(platform.WriteFileAtomicNoFollow(d.Path("config", "interface.json"), receipt, 0600))
			active, err := os.ReadFile(servers.ActiveFile(d))
			must(err)
			before, err := os.ReadFile(prefs)
			must(err)
			var roster map[string]any
			must(json.Unmarshal(before, &roster))
			roster["enabled"] = false
			after, err := json.Marshal(roster)
			must(err)
			provider.set("trojan://pw@a.example:443#A\ntrojan://pw@c.example:443#C\n")
			d.Svc.ServersCaptureSourceRefreshReserve = func(context.Context) (compat.SourceRefreshReserveRestore, error) {
				return func(context.Context, string) (bool, error) { return true, errors.New("interrupted") }, nil
			}
			ready := make(chan error, 1)
			d.Svc.ServersPrepareSourceRefreshCatalog = func(ctx context.Context, _ string, _ []string) error {
				ready <- func() error {
					j, err := reserve.OpenTransactionJournal(d.Root)
					if err != nil {
						return err
					}
					defer j.Close()
					desc := reserve.InterfaceDescription(true)
					intent := reserve.TransactionIntent{Action: "disable", Authority: compat.SHA256Hex([]byte("test")), InterfaceName: "Proxy3", Upstream: "192.0.2.1:2080", PreviousDescription: desc, PreviousDescriptionLine: "    description \"" + desc + "\"", NextDescription: "BROray - old", ReceiptSHA256: compat.SHA256Hex(receipt)}
					if kind == "foreign" {
						ctx = reserve.WithSourceDisable(ctx, strings.Repeat("a", 64), nil)
					}
					nextConfig := cfg
					if kind == "hot" {
						intent.Action = "exit-switch"
						nextConfig = append([]byte(" "), cfg...)
					}
					id, err := j.Begin(ctx, reserve.TransactionFiles{Config: nextConfig, Active: active, Preferences: after}, intent)
					if err != nil {
						return err
					}
					if kind == "hot" {
						if err := platform.WriteFileAtomicNoFollow(d.Root.XrayConfig(), nextConfig, 0600); err != nil {
							return err
						}
					}
					if err := j.InstallSelection(ctx, id); err != nil {
						return err
					}
					if kind == "committed" || kind == "retired" {
						r, err := j.Read(ctx)
						if err != nil {
							return err
						}
						if err := j.Confirm(ctx, id, func(context.Context, reserve.TransactionRecord) error { return nil }); err != nil {
							return err
						}
						if kind == "committed" {
							// Crash between writing the verified decision and unlinking the journal.
							r.Phase = "committed"
							data, err := json.Marshal(r)
							if err != nil {
								return err
							}
							return platform.WriteFileAtomicNoFollow(filepath.Join(d.Root.Config(), reserve.TransactionJournalFile), data, 0600)
						}
					}
					return nil
				}()
				return compat.ErrReserveTransactionPending
			}
			nonce := strings.Repeat("fc", 16)
			reply := call(t, "POST", "/api/subscriptions/refresh.cgi", `{"id":"`+sub+`","nonce":"`+nonce+`"}`, queueHeaders())
			if reply.Status != 202 {
				t.Fatal(reply.Status, reply.Raw)
			}
			stop := e.startWorker()
			defer stop()
			waitFor(t, "refresh stopped before its first mutation", func() bool {
				r, _ := e.d.Queue.Request("q-" + nonce)
				return r.State == "failed" || r.State == "completed"
			})
			stop()

			select {
			case err := <-ready:
				must(err)
			default:
				t.Fatal("disable not reached")
			}
			if kind == "catalogue-changed" {
				must(platform.WriteFileAtomicNoFollow(servers.RecordPath(d, ids["b.example"]), []byte("{}"), 0600))
			}
			root := d.Root
			must(e.daemonGuard.Release())
			guard, err := platform.TryLockNoFollow(root.DaemonLock())
			must(err)
			defer guard.Release()
			restarted := compat.NewGlobalLock(d.RunPath("global-operation.json"), root.InstallerLock(), root.LauncherLock())
			restores := 0
			err = restarted.ReconcileDaemonSourceCatalog(root, guard, func(a compat.ReserveRecoveryAuthority) error {
				if kind != "retired" {
					if err := RecoverRefreshDisable(d.Ctx, d, guard, a, func(_ context.Context, _ reserve.TransactionRecord, _ []byte, check func() error) error {
						restores++
						return check()
					}); err != nil {
						return err
					}
				}
				if kind == "second-cut" {
					return errors.New("power interrupted before marker retirement")
				}
				return RecoverSourceRefresh(d.Ctx, d, guard, a, true)
			})
			if kind == "second-cut" {
				if err == nil || !restarted.Busy() || restores != 1 {
					t.Fatal("did not preserve outer fence", err)
				}
				must(guard.Release())
				guard, err = platform.TryLockNoFollow(root.DaemonLock())
				must(err)
				defer guard.Release()
				restarted = compat.NewGlobalLock(d.RunPath("global-operation.json"), root.InstallerLock(), root.LauncherLock())
				err = restarted.ReconcileDaemonSourceCatalog(root, guard, func(a compat.ReserveRecoveryAuthority) error {
					return RecoverSourceRefresh(d.Ctx, d, guard, a, true)
				})
			}
			pending, checkErr := reserve.TransactionPending(d.Ctx, root)
			must(checkErr)
			got, readErr := os.ReadFile(prefs)
			must(readErr)
			if kind == "foreign" || kind == "catalogue-changed" {
				if err == nil || !pending || !restarted.Busy() || restores != 0 || string(got) != string(after) {
					t.Fatal("unproved recovery", err)
				}
				return
			}
			must(err)
			if pending || restarted.Busy() || compat.CheckSourceSyncWorkspaces(root) != nil || len(liveIDs(t, e)) != 3 {
				t.Fatal("unsettled refresh")
			}
			if kind == "prepared" || kind == "hot" || kind == "second-cut" {
				gotConfig, e := os.ReadFile(d.Root.XrayConfig())
				must(e)
				if string(gotConfig) != string(cfg) {
					t.Fatal("config not restored")
				}
				if string(got) != string(before) || restores != 1 {
					t.Fatal("missing rollback", restores)
				}
			} else {
				if string(got) != string(after) || restores != 0 {
					t.Fatal("undid verified commit")
				}
				_, err := os.Stat(d.Path("config", "system", "subscription-reserve-rearm.json"))
				must(err)
			}
		})
	}
}
