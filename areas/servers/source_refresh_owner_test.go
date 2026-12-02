package servers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/BROadmin/broray/internal/compat"
	"github.com/BROadmin/broray/modules/reserve"
	"github.com/BROadmin/broray/modules/xray"
)

type sourceRefreshPreparer interface {
	PrepareSourceRefresh(context.Context, string, []string, []string) (string, error)
}

func TestSourceRefreshOwnerIntegration(t *testing.T) {
	for _, kind := range []string{"enabled-active", "enabled-active-surviving-backup", "enabled-active-unhealthy-backup", "enabled-active-mixed-backups", "enabled-active-unconfirmed-cleanup", "all-reserve-removed", "all-reserve-removed-rejected", "enabled-unexpected", "selection-failure", "enabled-stopped", "enabled-backup", "unrelated", "disabled-active", "empty", "all-rejected", "foreign-candidate", "absent-preferences", "foreign-member", "foreign-interface", "unfenced"} {
		t.Run(kind, func(t *testing.T) {
			f, description := reserveDisableFixture(t)
			owner, ok := any(f.e.d.Svc).(sourceRefreshPreparer)
			if !ok {
				t.Fatal("SOURCE_REFRESH_OWNER_ABSENT")
			}
			oldID, nextID := f.plan.node.ID, f.backup
			uncertainCleanup := kind == "enabled-active-unconfirmed-cleanup"
			mixedBackups := kind == "enabled-active-mixed-backups" || uncertainCleanup
			noReachableBackup := kind == "enabled-active-unhealthy-backup"
			allReserveRemoved := kind == "all-reserve-removed" || kind == "all-reserve-removed-rejected"
			candidatesRejected := kind == "all-rejected" || kind == "all-reserve-removed-rejected"
			verifyReserveRestore := kind == "enabled-active-surviving-backup" || noReachableBackup || mixedBackups
			sourceID := "refreshed-source"
			third := f.e.addServer(t, "trojan://pw@127.0.0.1:3#C")
			setSource := func(id string) {
				t.Helper()
				p := RecordPath(f.e.d, id)
				raw, err := os.ReadFile(p)
				if err != nil {
					t.Fatal(err)
				}
				var rec Record
				if err = json.Unmarshal(raw, &rec); err != nil {
					t.Fatal(err)
				}
				rec["source"] = map[string]any{"type": "subscription", "subscriptionId": sourceID}
				raw, err = json.Marshal(rec)
				if err != nil {
					t.Fatal(err)
				}
				if err = os.WriteFile(p, raw, 0600); err != nil {
					t.Fatal(err)
				}
			}
			removed, candidates := []string{oldID}, []string{nextID, third}
			if allReserveRemoved {
				other := f.e.addServer(t, "trojan://pw@127.0.0.1:4#Other")
				removed, candidates = []string{oldID, third, other}, []string{nextID}
				prefs := reservePreferences{SchemaVersion: 1, Enabled: true, PrimaryServerID: oldID, BackupServerIDs: []string{third, other}}
				if err := compat.WriteJSON(reservePreferencesFile(f.e.d), prefs); err != nil {
					t.Fatal(err)
				}
			}
			restoredBackups := []string{third}
			unhealthy := ""
			if verifyReserveRestore {
				other := f.e.addServer(t, "trojan://pw@127.0.0.1:4#Other")
				if mixedBackups {
					candidates = append(candidates, other)
					restoredBackups = []string{other, third}
					unhealthy = third
				} else {
					removed = append(removed, other)
				}
				prefs := reservePreferences{SchemaVersion: 1, Enabled: true, PrimaryServerID: oldID, BackupServerIDs: []string{other, third}}
				if err := compat.WriteJSON(reservePreferencesFile(f.e.d), prefs); err != nil {
					t.Fatal(err)
				}
				f.e.s.xrayProcess = func() (int, string, bool) {
					pid := f.process.RuntimeSnapshot().PID
					start, ok := procStart(pid)
					return pid, start, ok
				}
				f.e.s.reserveReadinessProbe = func(ctx context.Context, id string) (reserve.Sample, error) {
					if uncertainCleanup && id == unhealthy {
						return reserve.Sample{}, errReserveProbeCleanup
					}
					return f.e.s.probeReserveBackupWith(ctx, id, func(ctx context.Context, target reserve.ProbeTarget) reserve.ProbeOutcome {
						result := reserveVerifiedOutcome(ctx, target)
						if (noReachableBackup || id == unhealthy) && result.Verdict == "healthy" {
							result.Verdict = "unhealthy"
						}
						return result
					})
				}
			}
			if kind == "enabled-backup" {
				removed = []string{nextID}
				candidates = []string{oldID, third}
			}
			if kind == "unrelated" {
				removed = []string{third}
				candidates = []string{oldID, nextID}
			}
			if kind == "empty" {
				removed = []string{oldID, nextID, third}
				candidates = nil
			}
			if kind == "disabled-active" || kind == "absent-preferences" {
				if err := f.e.s.disableReserve(f.ctx, f.binding, f.plan.revision); err != nil {
					t.Fatal(err)
				}
			}
			for _, id := range removed {
				if kind != "foreign-member" {
					setSource(id)
				}
			}
			for _, id := range candidates {
				if kind != "foreign-candidate" || id != nextID {
					setSource(id)
				}
			}
			if kind == "absent-preferences" {
				if err := os.Remove(reservePreferencesFile(f.e.d)); err != nil {
					t.Fatal(err)
				}
			}
			if kind == "enabled-stopped" {
				if err := f.process.Stop(f.ctx); err != nil {
					t.Fatal(err)
				}
			}
			if kind == "enabled-unexpected" {
				reserveTerminateOwnedFixture(t, f)
			}
			verify := f.e.d.Svc.KeeneticVerifyInterfaceTarget
			f.e.d.Svc.KeeneticVerifyInterfaceConfiguration = func(ctx context.Context, want string) (compat.OwnedInterfaceTarget, error) {
				if kind == "foreign-interface" {
					return compat.OwnedInterfaceTarget{}, errors.New("foreign interface")
				}
				return verify(ctx, want)
			}
			if kind == "foreign-interface" {
				f.e.d.Svc.KeeneticVerifyInterfaceTarget = f.e.d.Svc.KeeneticVerifyInterfaceConfiguration
			}
			f.e.d.Svc.KeeneticOrdinaryDescription = func() (string, error) {
				if ActiveID(f.e.d) == nextID {
					return "BROray - B", nil
				}
				return "BROray - A", nil
			}
			f.e.d.Svc.KeeneticPreviewOrdinaryDescription = func(name string) (string, error) { return "BROray - " + name, nil }
			f.e.d.Svc.KeeneticSyncOwnedDescription = func(context.Context) error {
				*description = "BROray - A"
				if ActiveID(f.e.d) == nextID {
					*description = "BROray - B"
				}
				if verifyReserveRestore {
					prefs, err := readReservePreferences(f.e.d)
					if err != nil {
						return err
					}
					if prefs.Enabled {
						*description = "BROray - mix-auto"
					}
				}
				return nil
			}
			f.e.d.Svc.XrayValidateConfig = func(ctx context.Context, cfg []byte) error {
				if kind == "selection-failure" {
					return errors.New("validator unavailable")
				}
				if candidatesRejected {
					return compat.ErrXrayCandidateRejected
				}
				p := filepath.Join(t.TempDir(), "candidate.json")
				if err := os.WriteFile(p, cfg, 0600); err != nil {
					return err
				}
				return xray.Test(ctx, f.e.d.Root.XrayBinary(), p)
			}
			records := map[string][]byte{}
			for _, id := range []string{oldID, nextID, third} {
				p := RecordPath(f.e.d, id)
				raw, err := os.ReadFile(p)
				if err != nil {
					t.Fatal(err)
				}
				records[p] = raw
			}
			before := f.process.RuntimeSnapshot()
			prefsBefore, err := readReservePreferences(f.e.d)
			if err != nil {
				t.Fatal(err)
			}
			ctx := f.ctx
			if kind == "unfenced" {
				ctx = context.Background()
			}
			var restore compat.SourceRefreshReserveRestore
			if verifyReserveRestore {
				restore, err = f.e.s.captureSourceRefreshReserve(ctx)
				if err != nil || restore == nil {
					t.Fatal("could not capture enabled reserve", err)
				}
				if err := f.e.s.PrepareSourceRefreshCatalog(ctx, sourceID, removed); err != nil {
					t.Fatal("catalog pre-write preparation", err)
				}
			}
			chosen, err := owner.PrepareSourceRefresh(ctx, sourceID, removed, candidates)
			if (candidatesRejected || kind == "empty") && !errors.Is(err, compat.ErrXrayCandidateRejected) {
				t.Fatal("refresh caller cannot distinguish exhausted candidates", err)
			}
			failed := kind == "empty" || candidatesRejected || kind == "foreign-candidate" || kind == "selection-failure" || kind == "foreign-member" || kind == "foreign-interface" || kind == "unfenced"
			if (err != nil) != failed {
				t.Fatal("preparation result", kind, chosen, err)
			}
			if restore != nil {
				working := f.process.RuntimeSnapshot()
				needsAttention, err := restore(ctx, chosen)
				if needsAttention != (noReachableBackup || uncertainCleanup) ||
					(!uncertainCleanup && err != nil) || (uncertainCleanup && !errors.Is(err, errReserveProbeCleanup)) {
					t.Fatal("reserve restoration outcome", needsAttention, err)
				}
				if f.process.RuntimeSnapshot() != working {
					t.Fatal("reserve restoration interrupted the verified replacement")
				}
			}
			prefs, e := readReservePreferences(f.e.d)
			if e != nil {
				t.Fatal(e)
			}
			after := f.process.RuntimeSnapshot()
			if failed {
				if kind == "selection-failure" || kind == "empty" || candidatesRejected {
					if prefs.Enabled || prefs.PrimaryServerID != prefsBefore.PrimaryServerID || len(prefs.BackupServerIDs) != len(prefsBefore.BackupServerIDs) || !reserveRosterContains(prefs, oldID) || after != before || ActiveID(f.e.d) != oldID {
						t.Fatal("post-disable failure pruned/restarted/lost catalog authority")
					}
				} else if prefs.Revision != prefsBefore.Revision || after != before || ActiveID(f.e.d) != oldID {
					t.Fatal("refusal mutated reserve/runtime")
				}
			} else {
				if kind == "unrelated" {
					if prefs.Revision != prefsBefore.Revision || !prefs.Enabled || after != before || chosen != oldID {
						t.Fatal("unrelated source changed reserve")
					}
				} else if verifyReserveRestore {
					if chosen != ActiveID(f.e.d) || chosen == oldID || !after.Running || !after.Wanted {
						t.Fatal("the refreshed source did not leave a working replacement")
					}
					if prefs.Enabled == (noReachableBackup || uncertainCleanup) || prefs.PrimaryServerID != chosen || !slices.Equal(prefs.BackupServerIDs, restoredBackups) {
						t.Fatalf("complete refresh silently disabled a viable previously enabled reserve: enabled=%v backups=%d", prefs.Enabled, len(prefs.BackupServerIDs))
					}
					for _, id := range removed {
						if reserveRosterContains(prefs, id) {
							t.Fatal("removed source node remained in the refreshed roster")
						}
					}
				} else {
					if prefs.Enabled {
						t.Fatal("affected reserve left enabled")
					}
					if allReserveRemoved && (prefs.PrimaryServerID != "" || len(prefs.BackupServerIDs) != 0) {
						t.Fatal("confirmed removal did not empty the reserve roster")
					}
					for _, id := range removed {
						if reserveRosterContains(prefs, id) {
							t.Fatal("removed node retained in roster", id)
						}
					}
					if kind == "absent-preferences" && prefs.Exists {
						t.Fatal("absent preferences created")
					}
					if kind == "enabled-backup" {
						if chosen != oldID || after != before || prefs.PrimaryServerID != "" || len(prefs.BackupServerIDs) != 1 || prefs.BackupServerIDs[0] != oldID {
							t.Fatal("backup removal lost active/remaining roster")
						}

					} else {
						if chosen != nextID || ActiveID(f.e.d) != nextID {
							t.Fatal("remaining server not selected")
						}
						_, reasonState, reasonErr := sourceStateObject(stateFile(f.e.d))
						wantReason := "Выбран сервер из обновлённой подписки."
						if kind == "enabled-stopped" {
							wantReason += " Сохранена ручная остановка подключения."
						}
						if reasonErr != nil || reasonState["lastReason"] != wantReason {
							t.Fatalf("refresh status reason=%v want=%s err=%v", reasonState["lastReason"], wantReason, reasonErr)
						}
						if kind == "enabled-stopped" {
							if after.Running || after.Wanted || after.Generation != before.Generation {
								t.Fatal("manual stop lost")
							}
						} else if !after.Running || after.Generation != before.Generation+1 {
							t.Fatal("replacement restarted incorrectly")
						}
					}
				}
			}
			for p, want := range records {
				got, e := os.ReadFile(p)
				if e != nil || !bytes.Equal(got, want) {
					t.Fatal("preparation deleted/changed catalog", p, e)
				}
			}
			if pending, e := reserve.TransactionPending(f.ctx, f.e.d.Root); e != nil || pending {
				t.Fatal("unexpected transaction", pending, e)
			}
		})
	}
}

func TestSourceRefreshOwnerMissingProvider(t *testing.T) {
	services := &compat.Services{}
	if _, err := services.PrepareSourceRefresh(context.Background(), "source", nil, nil); !errors.Is(err, compat.ErrServiceUnavailable) {
		t.Fatal("missing owner accepted", err)
	}
}
