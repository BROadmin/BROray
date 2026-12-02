package subscriptions

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/BROadmin/broray/areas/servers"
	"github.com/BROadmin/broray/internal/compat"
	"github.com/BROadmin/broray/internal/platform"
	"github.com/BROadmin/broray/modules/reserve"
)

func TestSourceRefreshPreparedStartupRecovery(t *testing.T) {
	for _, kind := range []string{"unchanged", "preferences-changed", "catalogue-changed",
		"receipt-missing", "receipt-invalid", "other-owner-action", "other-owner-start"} {
		t.Run(kind, func(t *testing.T) {
			e := newEnv(t)
			provider := newProvider(t, "trojan://pw@a.example:443#A\ntrojan://pw@b.example:443#B\n")
			sub := e.create(t, provider.URL+"/source", "")
			if err := e.refreshSync(t, sub); err != nil {
				t.Fatal(err)
			}
			provider.set("trojan://pw@a.example:443#A\n")
			e.d.Svc.ServersPrepareSourceRefreshCatalog = func(context.Context, string, []string) error {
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
			original, ok := e.d.Queue.Lookup(nonce)
			if !ok || original.State != "failed" || len(liveIDs(t, e)) != 2 {
				t.Fatal("fixture did not stop at the prepared refresh stage")
			}
			marker, err := sourceCatalogRecoveryMarker(e.d.Root)
			if err != nil {
				t.Fatal(err)
			}
			recipe := filepath.Join(filepath.Dir(marker.path), sourceRefreshPreparedFile)
			if _, err := os.Stat(recipe); err != nil {
				t.Fatal(err)
			}
			switch kind {
			case "preferences-changed":
				file := profileRecoveryPreferences(e.d)
				if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(file, []byte(`{"schemaVersion":1,"enabled":false,"primaryServerId":"","backupServerIds":[]}`), 0600); err != nil {
					t.Fatal(err)
				}
			case "catalogue-changed":
				id := liveIDs(t, e)[0]
				record, err := servers.ReadRecord(e.d, id)
				if err != nil {
					t.Fatal(err)
				}
				record["name"] = "Newer user-selected name"
				raw, err := servers.Marshal(record)
				if err != nil {
					t.Fatal(err)
				}
				if err := platform.WriteFileAtomicNoFollow(servers.RecordPath(e.d, id), raw, 0600); err != nil {
					t.Fatal(err)
				}
			case "receipt-missing":
				if err := os.Remove(recipe); err != nil {
					t.Fatal(err)
				}
			case "receipt-invalid":
				if err := os.WriteFile(recipe, []byte(`{"schemaVersion":1,"schemaVersion":1}`), 0600); err != nil {
					t.Fatal(err)
				}
			}
			root := e.d.Root
			if err := e.daemonGuard.Release(); err != nil {
				t.Fatal(err)
			}
			guard, err := platform.TryLockNoFollow(root.DaemonLock())
			if err != nil {
				t.Fatal(err)
			}
			defer guard.Release()
			owner := e.d.RunPath("global-operation.json")
			if kind == "other-owner-action" || kind == "other-owner-start" {
				holder, ok := e.d.Lock.Current()
				if !ok {
					t.Fatal("original refresh owner absent")
				}
				if kind == "other-owner-action" {
					holder.Action = compat.ReserveModeAction
				} else {
					holder.StartedAt = holder.StartedAt.Add(time.Nanosecond)
				}
				raw, err := json.Marshal(holder)
				if err != nil {
					t.Fatal(err)
				}
				if err := platform.WriteFileAtomicNoFollow(owner, raw, 0600); err != nil {
					t.Fatal(err)
				}
			}
			rawOwner, err := os.ReadFile(owner)
			if err != nil {
				t.Fatal(err)
			}
			restarted := compat.NewGlobalLock(owner, root.InstallerLock(), root.LauncherLock())
			called := false
			err = restarted.ReconcileDaemonSourceCatalog(root, guard, func(a compat.ReserveRecoveryAuthority) error {
				called = true
				return RecoverSourceRefresh(e.d.Ctx, e.d, guard, a, true)
			})
			if called == (kind == "other-owner-action") {
				t.Fatal("incorrect source recovery dispatch", called, err)
			}
			if kind == "unchanged" {
				if err != nil || compat.CheckSourceSyncWorkspaces(root) != nil || restarted.Busy() {
					t.Fatal("pristine refresh did not release its startup owner", err)
				}
				if _, err := os.Lstat(owner); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("confirmed old owner remains", err)
				}
				if err := platform.WriteFileAtomicNoFollow(owner, rawOwner, 0600); err != nil {
					t.Fatal(err)
				}
				secondStart := compat.NewGlobalLock(owner, root.InstallerLock(), root.LauncherLock())
				err := secondStart.ReconcileDaemonReserveChecked(root, guard, false, func(a compat.ReserveRecoveryAuthority) error {
					return RecoverSourceRefresh(e.d.Ctx, e.d, guard, a, false)
				})
				if err != nil || secondStart.Busy() {
					t.Fatal("second startup could not release the proved markerless owner", err)
				}
			} else {
				retained, readErr := os.ReadFile(owner)
				if err == nil || !marker.unchanged() || readErr != nil || !bytes.Equal(retained, rawOwner) || !restarted.Busy() {
					t.Fatal("unconfirmed refresh lost its marker or owner", err, readErr)
				}
			}
			status, ok := e.d.Queue.Lookup(nonce)
			if !ok || status.RequestID != original.RequestID || status.State != original.State || len(liveIDs(t, e)) != 2 {
				t.Fatal("recovery changed the catalogue or original receipt")
			}
		})
	}
}

func TestSourceRefreshPublishedStartupRecovery(t *testing.T) {
	for _, drift := range []bool{false, true} {
		name := "exact"
		if drift {
			name = "catalogue-drift"
		}
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			provider := newProvider(t, "trojan://pw@a.example:443#A\ntrojan://pw@b.example:443#B\n")
			sub := e.create(t, provider.URL+"/source", "")
			if err := e.refreshSync(t, sub); err != nil {
				t.Fatal(err)
			}
			for _, entry := range e.s.liveServers() {
				if entry.rec["address"] == "a.example" {
					if err := e.s.writeActive(entry.id); err != nil {
						t.Fatal(err)
					}
				}
			}
			old := servers.ActiveID(e.d)
			if old == "" {
				t.Fatal("original selection absent")
			}
			provider.set("trojan://pw@b.example:443#B\n")
			prepare := e.d.Svc.ServersPrepareSourceRefresh
			var owner []byte
			e.d.Svc.ServersPrepareSourceRefresh = func(ctx context.Context, source string, removed, candidates []string) (string, error) {
				var err error
				owner, err = os.ReadFile(e.d.RunPath("global-operation.json"))
				if err != nil {
					return "", err
				}
				return prepare(ctx, source, removed, candidates)
			}
			nonce := strings.Repeat("da", 16)
			reply := call(t, "POST", "/api/subscriptions/refresh.cgi", `{"id":"`+sub+`","nonce":"`+nonce+`"}`, queueHeaders())
			if reply.Status != 202 {
				t.Fatal(reply.Status, reply.Raw)
			}
			stop := e.startWorker()
			defer stop()
			waitFor(t, "publish replacement catalog", func() bool {
				r, _ := e.d.Queue.Request("q-" + nonce)
				return r.State == "failed" || r.State == "completed"
			})
			stop()
			receipt, ok := e.d.Queue.Lookup(nonce)
			active := servers.ActiveID(e.d)
			if !ok || receipt.State != "completed" || active == old || len(liveIDs(t, e)) != 1 || len(owner) == 0 {
				t.Fatal("fixture did not publish the replacement")
			}
			if err := e.daemonGuard.Release(); err != nil {
				t.Fatal(err)
			}
			root := e.d.Root
			path := e.d.RunPath("global-operation.json")
			if err := platform.WriteFileAtomicNoFollow(path, owner, 0600); err != nil {
				t.Fatal(err)
			}
			if drift {
				record, err := servers.ReadRecord(e.d, active)
				if err != nil {
					t.Fatal(err)
				}
				record["name"] = "Newer catalogue"
				raw, err := servers.Marshal(record)
				if err != nil {
					t.Fatal(err)
				}
				if err := platform.WriteFileAtomicNoFollow(servers.RecordPath(e.d, active), raw, 0600); err != nil {
					t.Fatal(err)
				}
			}
			guard, err := platform.TryLockNoFollow(root.DaemonLock())
			if err != nil {
				t.Fatal(err)
			}
			defer guard.Release()
			restarted := compat.NewGlobalLock(path, root.InstallerLock(), root.LauncherLock())
			err = restarted.ReconcileDaemonReserveChecked(root, guard, false, func(a compat.ReserveRecoveryAuthority) error {
				return RecoverSourceRefresh(e.d.Ctx, e.d, guard, a, false)
			})
			if (err != nil) != drift || restarted.Busy() != drift || servers.ActiveID(e.d) != active {
				t.Fatal("invalid already-published recovery result", err, restarted.Busy())
			}
			status, ok := e.d.Queue.Lookup(nonce)
			if !ok || status.RequestID != receipt.RequestID || status.State != receipt.State {
				t.Fatal("original refresh receipt was replaced")
			}
		})
	}
}

func TestSourceRefreshRetiresEveryConfirmedMissingReserveMember(t *testing.T) {
	e := newEnv(t)
	provider := newProvider(t, "trojan://pw@a.example:443#A\ntrojan://pw@b.example:443#B\ntrojan://pw@c.example:443#C\n")
	sub := e.create(t, provider.URL+"/source", "")
	if err := e.refreshSync(t, sub); err != nil {
		t.Fatal(err)
	}
	roster := liveIDs(t, e)
	if len(roster) != 3 {
		t.Fatal("original roster incomplete")
	}
	if err := e.s.writeActive(roster[0]); err != nil {
		t.Fatal(err)
	}
	prefs := profileRecoveryPreferences(e.d)
	if err := os.MkdirAll(filepath.Dir(prefs), 0700); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(map[string]any{
		"schemaVersion": 1, "enabled": true, "primaryServerId": roster[0], "backupServerIds": roster[1:],
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := platform.WriteFileAtomicNoFollow(prefs, raw, 0600); err != nil {
		t.Fatal(err)
	}
	provider.set("")
	emptyNonce := strings.Repeat("eb", 16)
	reply := call(t, "POST", "/api/subscriptions/refresh.cgi", `{"id":"`+sub+`","nonce":"`+emptyNonce+`"}`, queueHeaders())
	if reply.Status != 202 {
		t.Fatal(reply.Status, reply.Raw)
	}
	stopEmpty := e.startWorker()
	defer stopEmpty()
	waitFor(t, "reject empty subscription without retiring reserve", func() bool {
		r, _ := e.d.Queue.Request("q-" + emptyNonce)
		return r.State == "failed" || r.State == "completed"
	})
	stopEmpty()
	empty, ok := e.d.Queue.Lookup(emptyNonce)
	unchanged, err := os.ReadFile(prefs)
	if !ok || empty.State != "failed" || err != nil || !bytes.Equal(unchanged, raw) ||
		len(liveIDs(t, e)) != 3 || servers.ActiveID(e.d) != roster[0] {
		t.Fatal("empty subscription removed a reserve without evidence", empty.State, err)
	}
	e.d.Svc.ServersCaptureSourceRefreshReserve = func(context.Context) (compat.SourceRefreshReserveRestore, error) {
		return func(context.Context, string) (bool, error) {
			return true, errors.New("retired reserve roster must not be rearmed")
		}, nil
	}
	prepare := e.d.Svc.ServersPrepareSourceRefresh
	e.d.Svc.ServersPrepareSourceRefresh = func(ctx context.Context, source string, removed, candidates []string) (string, error) {
		if len(removed) != 3 || len(candidates) != 1 {
			return "", errors.New("fixture did not replace the complete roster")
		}
		selected, err := prepare(ctx, source, removed, candidates)
		if err != nil {
			return "", err
		}
		return selected, platform.WriteFileAtomicNoFollow(prefs,
			[]byte(`{"schemaVersion":1,"enabled":false,"primaryServerId":"","backupServerIds":[]}`), 0600)
	}
	provider.set("trojan://pw@new.example:443#New\n")
	nonce := strings.Repeat("ee", 16)
	reply = call(t, "POST", "/api/subscriptions/refresh.cgi", `{"id":"`+sub+`","nonce":"`+nonce+`"}`, queueHeaders())
	if reply.Status != 202 {
		t.Fatal(reply.Status, reply.Raw)
	}
	stop := e.startWorker()
	defer stop()
	waitFor(t, "retire all reserve members", func() bool {
		r, _ := e.d.Queue.Request("q-" + nonce)
		return r.State == "failed" || r.State == "completed"
	})
	stop()
	receipt, ok := e.d.Queue.Lookup(nonce)
	next := liveIDs(t, e)
	on, remaining, err := servers.SourceReserveRoster(e.d)
	if !ok || receipt.State != "completed" || len(next) != 1 || servers.ActiveID(e.d) != next[0] ||
		err != nil || on || len(remaining) != 0 {
		t.Fatal("complete refresh did not retain the replacement and retire all reserves", receipt.State, err)
	}
	row := e.record(t, sub)
	warnings := jqRaw(row["lastUpdateResult"].(map[string]any)["warnings"])
	if !strings.Contains(warnings, "все серверы состава удалены из подписки") {
		t.Fatal("reserve retirement explanation missing", warnings)
	}
	var proof sourceRefreshPublication
	data, err := os.ReadFile(e.s.sourceRefreshPublicationPath())
	if err != nil || json.Unmarshal(data, &proof) != nil || proof.ReservePending {
		t.Fatal("settled publication advertises an ineligible rearm", err)
	}
}

func TestSourceRefreshRestartsAfterPublishingWithSurvivingReserve(t *testing.T) {
	for _, kind := range []string{"complete", "partial-prune", "quality-only", "obsolete-drift"} {
		t.Run(kind, func(t *testing.T) {
			testSourceRefreshRestartsAfterPublishingWithSurvivingReserve(t, kind)
		})
	}
}

func testSourceRefreshRestartsAfterPublishingWithSurvivingReserve(t *testing.T, kind string) {
	t.Helper()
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
	obsolete := servers.RecordPath(d, ids["b.example"])
	originalObsolete, err := os.ReadFile(obsolete)
	if err != nil {
		t.Fatal(err)
	}
	quality := servers.QualityPath(d, ids["b.example"])
	if err := os.MkdirAll(filepath.Dir(quality), 0700); err != nil {
		t.Fatal(err)
	}
	oldQuality := []byte(`{"fixture":"unconfirmed quality for the old record"}`)
	if err := platform.WriteFileAtomicNoFollow(quality, oldQuality, 0600); err != nil {
		t.Fatal(err)
	}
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
	// Force publication to stop after pruning but before writing its handoff.
	handoff := d.Path("config", "system", "subscription-reserve-rearm.json")
	if err := os.WriteFile(handoff, []byte(`{"fixture":"unconfirmed"}`), 0600); err != nil {
		t.Fatal(err)
	}
	d.Svc.ServersCaptureSourceRefreshReserve = func(context.Context) (compat.SourceRefreshReserveRestore, error) {
		return func(context.Context, string) (bool, error) {
			return true, errors.New("normal runtime restoration must wait for the worker")
		}, nil
	}
	d.Svc.ServersPrepareSourceRefresh = func(_ context.Context, _ string, removed, candidates []string) (string, error) {
		if len(removed) != 2 || len(candidates) != 2 {
			return "", errors.New("fixture did not plan the combined removal")
		}
		for _, candidate := range candidates {
			if candidate != ids["c.example"] {
				if err := e.s.writeActive(candidate); err != nil {
					return "", err
				}
				return candidate, saveRoster(false, "", []string{ids["c.example"]})
			}
		}
		return "", errors.New("fixture replacement missing")
	}
	provider.set("trojan://pw@c.example:443#C\ntrojan://pw@new.example:443#New\n")
	nonce := strings.Repeat("ec", 16)
	reply := call(t, "POST", "/api/subscriptions/refresh.cgi", `{"id":"`+sub+`","nonce":"`+nonce+`"}`, queueHeaders())
	if reply.Status != 202 {
		t.Fatal(reply.Status, reply.Raw)
	}
	stop := e.startWorker()
	defer stop()
	waitFor(t, "published source awaits durable handoff", func() bool {
		r, _ := d.Queue.Request("q-" + nonce)
		return r.State == "failed" || r.State == "completed"
	})
	stop()
	original, ok := d.Queue.Lookup(nonce)
	active := servers.ActiveID(d)
	if !ok || original.State != "failed" || len(liveIDs(t, e)) != 2 || active == ids["a.example"] ||
		!errors.Is(compat.CheckSourceSyncWorkspaces(d.Root), compat.ErrSourceSyncRecoveryPending) {
		row := e.record(t, sub)
		t.Fatalf("fixture did not reach committed publication and protected handoff: queue=%s members=%d activeChanged=%t status=%s result=%s",
			original.State, len(liveIDs(t, e)), active != ids["a.example"], row["lastUpdateStatus"], jqRaw(row["lastUpdateResult"]))
	}
	ownerPath := d.RunPath("global-operation.json")
	owner, err := os.ReadFile(ownerPath)
	if err != nil {
		t.Fatal(err)
	}
	beforePrefs, err := os.ReadFile(prefs)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(handoff); err != nil {
		t.Fatal(err)
	}
	remainingObsolete := originalObsolete
	if kind == "obsolete-drift" {
		record, ok := decodeObject(originalObsolete)
		if !ok {
			t.Fatal("original obsolete record invalid")
		}
		record["name"] = "Valid but changed obsolete record"
		remainingObsolete, err = servers.Marshal(record)
		if err != nil {
			t.Fatal(err)
		}
	}
	if kind == "partial-prune" || kind == "obsolete-drift" {
		if err := platform.WriteFileAtomicNoFollow(obsolete, remainingObsolete, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if kind != "complete" {
		if err := platform.WriteFileAtomicNoFollow(quality, oldQuality, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.daemonGuard.Release(); err != nil {
		t.Fatal(err)
	}
	root := d.Root
	guard, err := platform.TryLockNoFollow(root.DaemonLock())
	if err != nil {
		t.Fatal(err)
	}
	defer guard.Release()
	restarted := compat.NewGlobalLock(ownerPath, root.InstallerLock(), root.LauncherLock())
	err = restarted.ReconcileDaemonSourceCatalog(root, guard, func(a compat.ReserveRecoveryAuthority) error {
		return RecoverSourceRefresh(d.Ctx, d, guard, a, true)
	})
	if kind == "obsolete-drift" {
		liveOld, readErr := os.ReadFile(obsolete)
		liveQuality, qualityErr := os.ReadFile(quality)
		if err == nil || !restarted.Busy() || readErr != nil || qualityErr != nil ||
			!bytes.Equal(liveOld, remainingObsolete) || !bytes.Equal(liveQuality, oldQuality) ||
			!errors.Is(compat.CheckSourceSyncWorkspaces(root), compat.ErrSourceSyncRecoveryPending) {
			t.Fatal("changed obsolete record was not protected", err, readErr, qualityErr)
		}
		return
	}
	if err != nil || restarted.Busy() || compat.CheckSourceSyncWorkspaces(root) != nil {
		t.Fatal("startup failed to hand off a proved publication", err)
	}
	if _, err := os.Lstat(obsolete); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("obsolete record survived confirmed pruning", err)
	}
	if _, err := os.Lstat(quality); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("obsolete quality survived confirmed pruning", err)
	}
	first, err := os.ReadFile(handoff)
	if err != nil || !bytes.Contains(first, []byte(`"pending":true`)) {
		t.Fatal("durable pending rearm missing", err)
	}
	if err := platform.WriteFileAtomicNoFollow(ownerPath, owner, 0600); err != nil {
		t.Fatal(err)
	}
	again := compat.NewGlobalLock(ownerPath, root.InstallerLock(), root.LauncherLock())
	err = again.ReconcileDaemonReserveChecked(root, guard, false, func(a compat.ReserveRecoveryAuthority) error {
		return RecoverSourceRefresh(d.Ctx, d, guard, a, false)
	})
	after, readErr := os.ReadFile(handoff)
	prefsAfter, prefsErr := os.ReadFile(prefs)
	status, ok := d.Queue.Lookup(nonce)
	if err != nil || again.Busy() || readErr != nil || prefsErr != nil || !bytes.Equal(first, after) ||
		!bytes.Equal(beforePrefs, prefsAfter) || servers.ActiveID(d) != active ||
		!ok || status.RequestID != original.RequestID || status.State != original.State {
		t.Fatal("repeat startup changed a proved handoff or the original selection/receipt", err)
	}
	stamp := time.Now().UTC()
	rearmOwner, err := json.Marshal(compat.Holder{
		Scope: "operations", Action: compat.SourceReserveRearmAction, BundleID: compat.ReserveOperationTarget,
		StartedAt: stamp, UpdatedAt: stamp, DaemonOwnedReserve: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := platform.WriteFileAtomicNoFollow(ownerPath, rearmOwner, 0600); err != nil {
		t.Fatal(err)
	}
	workerRestart := compat.NewGlobalLock(ownerPath, root.InstallerLock(), root.LauncherLock())
	err = workerRestart.ReconcileDaemonReserveChecked(root, guard, false, func(a compat.ReserveRecoveryAuthority) error {
		return servers.RecoverSourceRearmOwner(d.Ctx, d, guard, a)
	})
	final, readErr := os.ReadFile(handoff)
	if err != nil || workerRestart.Busy() || readErr != nil || !bytes.Equal(first, final) {
		t.Fatal("worker restart before native transaction lost pending rearm", err, readErr)
	}
}
