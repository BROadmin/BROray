package subscriptions

import (
	"context"
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/BROadmin/broray/areas/servers"
	"github.com/BROadmin/broray/internal/compat"
	"github.com/BROadmin/broray/internal/platform"
	"github.com/BROadmin/broray/modules/reserve"
)

func TestSourceRefreshPendingSurvivesUpdateAndQueue(t *testing.T) {
	for _, queued := range []bool{false, true} {
		name := "direct-update"
		if queued {
			name = "actual-queue"
		}
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			provider := newProvider(t, "trojan://pw@a.example:443#A\ntrojan://pw@b.example:443#B\n")
			sub := e.create(t, provider.URL+"/source", "")
			if err := e.refreshSync(t, sub); err != nil {
				t.Fatal(err)
			}
			old := ""
			for _, f := range e.s.liveServers() {
				if f.rec["address"] == "a.example" {
					old = f.id
				}
			}
			if old == "" {
				t.Fatal("fixture old source absent")
			}
			if err := e.s.writeActive(old); err != nil {
				t.Fatal(err)
			}
			provider.set("trojan://pw@b.example:443#B\n")
			var calls atomic.Int32
			e.d.Svc.ServersPrepareSourceRefresh = func(ctx context.Context, source string, removed, candidates []string) (string, error) {
				calls.Add(1)
				if !compat.FenceHeld(ctx) || source != sub || len(removed) != 1 || removed[0] != old || len(candidates) != 1 {
					return "", errors.New("wrong refresh owner scope")
				}
				if queued {
					holder, ok := e.d.Lock.Current()
					if !ok || !holder.DaemonOwnedReserve || holder.Action != compat.SourceRefreshAction || holder.BundleID != compat.ReserveOperationTarget {
						return "", errors.New("wrong durable refresh owner")
					}
				}
				if err := e.s.writeActive(candidates[0]); err != nil {
					return "", err
				}
				return "", errors.Join(compat.ErrReserveTransactionPending, errors.New("synthetic uncertainty after selection"))
			}
			if !queued {
				err := e.refreshSync(t, sub)
				assertSourceRefreshPending(t, e, err)
			} else {
				nonce := strings.Repeat("ac", 16)
				reply := call(t, "POST", "/api/subscriptions/refresh.cgi", `{"id":"`+sub+`","nonce":"`+nonce+`"}`, queueHeaders())
				if reply.Status != 202 {
					t.Fatal(reply.Status, reply.Raw)
				}
				stop := e.startWorker()
				waitFor(t, "pending refresh terminal", func() bool {
					r, _ := e.d.Queue.Request("q-" + nonce)
					return r.State == "failed" || r.State == "completed"
				})
				stop()
				request, _ := e.d.Queue.Request("q-" + nonce)
				if request.State != "failed" {
					t.Fatal("uncertain refresh reported completed", request.State)
				}
				holder, ok := e.d.Lock.Current()
				if !ok || !holder.DaemonOwnedReserve || holder.Action != compat.SourceRefreshAction || holder.BundleID != compat.ReserveOperationTarget {
					t.Fatal("queue released pending source owner")
				}
				assertSourceRefreshPending(t, e, compat.ErrReserveTransactionPending)
			}
			if calls.Load() != 1 || servers.ActiveID(e.d) == old || len(liveIDs(t, e)) != 2 {
				t.Fatal("pending update rolled back selection or removed recovery records")
			}
			if _, err := servers.ReadRecord(e.d, old); err != nil {
				t.Fatal("old profile removed before successful owner confirmation", err)
			}
			if _, err := servers.ReadRecord(e.d, servers.ActiveID(e.d)); err != nil {
				t.Fatal("current selected profile absent", err)
			}
		})
	}
}

func TestSourceRefreshRestoresReserveAfterCatalogCommit(t *testing.T) {
	for _, kind := range []string{"restored", "unavailable", "uncertain"} {
		t.Run(kind, func(t *testing.T) {
			e := newEnv(t)
			provider := newProvider(t, "trojan://pw@a.example:443#A\ntrojan://pw@b.example:443#B\n")
			sub := e.create(t, provider.URL+"/source", "")
			if err := e.refreshSync(t, sub); err != nil {
				t.Fatal(err)
			}
			old := ""
			for _, f := range e.s.liveServers() {
				if f.rec["address"] == "a.example" {
					old = f.id
				}
			}
			if old == "" {
				t.Fatal("original source member missing")
			}
			if err := e.s.writeActive(old); err != nil {
				t.Fatal(err)
			}
			oldPath := servers.RecordPath(e.d, old)
			provider.set("trojan://pw@b.example:443#B\n")
			var captures, restores atomic.Int32
			e.d.Svc.ServersCaptureSourceRefreshReserve = func(ctx context.Context) (compat.SourceRefreshReserveRestore, error) {
				captures.Add(1)
				if !compat.FenceHeld(ctx) || servers.ActiveID(e.d) != old {
					return nil, errors.New("capture lost original fenced selection")
				}
				if _, err := os.Stat(oldPath); err != nil {
					return nil, err
				}
				return func(ctx context.Context, active string) (bool, error) {
					restores.Add(1)
					_, oldErr := os.Stat(oldPath)
					markers, markerErr := filepath.Glob(filepath.Join(e.d.Root.Tmp(), sourceRecoveryPrefix+"*", sourceRecoveryMarker))
					if !compat.FenceHeld(ctx) || active == old || active != servers.ActiveID(e.d) || !errors.Is(oldErr, os.ErrNotExist) || markerErr != nil || len(markers) != 1 {
						return false, errors.New("restore did not see the durable, verified new catalog")
					}
					if kind == "uncertain" {
						return true, compat.ErrReserveTransactionPending
					}
					return kind == "unavailable", nil
				}, nil
			}
			nonce := strings.Repeat("d4", 16)
			request := func() resp {
				return call(t, "POST", "/api/subscriptions/refresh.cgi", `{"id":"`+sub+`","nonce":"`+nonce+`"}`, queueHeaders())
			}
			if reply := request(); reply.Status != 202 {
				t.Fatal(reply.Status, reply.Raw)
			}
			stop := e.startWorker()
			defer stop()
			waitFor(t, "reserve restoration refresh", func() bool {
				receipt, _ := e.d.Queue.Request("q-" + nonce)
				return receipt.State == "failed" || receipt.State == "completed"
			})
			receipt, _ := e.d.Queue.Request("q-" + nonce)
			// This lookup backs the operations status endpoint. The fixture
			// initializes only subscriptions and does not register that area.
			status, ok := e.d.Queue.Lookup(nonce)
			if !ok || status.RequestID != receipt.RequestID || status.State != receipt.State {
				t.Fatal("original nonce did not return its terminal receipt", ok, status.State)
			}
			if captures.Load() != 1 || restores.Load() != 1 || len(liveIDs(t, e)) != 1 {
				t.Fatal("capture or restore replayed or catalog kept stale members")
			}
			if kind == "uncertain" {
				if receipt.State != "failed" {
					t.Fatal("uncertain reserve update reported completion")
				}
				assertSourceRefreshPending(t, e, compat.ErrReserveTransactionPending)
				return
			}
			row := e.record(t, sub)
			warnings := row["lastUpdateResult"].(map[string]any)["warnings"]
			if receipt.State != "completed" || strings.Contains(jqRaw(warnings), "Резервирование не восстановлено") != (kind == "unavailable") {
				t.Fatal("reserve result missing or incorrect", receipt.State, warnings)
			}
		})
	}
}

func TestSourceRefreshRearmsReserveAfterRejectedReplacement(t *testing.T) {
	t.Run("protected-handoff", func(t *testing.T) { testSourceRefreshRejectedReplacement(t, false) })
	t.Run("handoff-write-rejected", func(t *testing.T) { testSourceRefreshRejectedReplacement(t, true) })
}

func testSourceRefreshRejectedReplacement(t *testing.T, blockHandoff bool) {
	t.Helper()
	e := newEnv(t)
	provider := newProvider(t, "trojan://pw@a.example:443#A\ntrojan://pw@b.example:443#B\ntrojan://pw@c.example:443#C\n")
	sub := e.create(t, provider.URL+"/source", "")
	if err := e.refreshSync(t, sub); err != nil {
		t.Fatal(err)
	}
	nodes := map[string]string{}
	for _, record := range e.s.liveServers() {
		address, _ := record.rec["address"].(string)
		nodes[address] = record.id
	}
	old, b, c := nodes["a.example"], nodes["b.example"], nodes["c.example"]
	if old == "" || b == "" || c == "" || len(nodes) != 3 {
		t.Fatal("original three-node catalog not present")
	}
	catalog := map[string]string{}
	for _, id := range []string{old, b, c} {
		raw, err := os.ReadFile(servers.RecordPath(e.d, id))
		if err != nil {
			t.Fatal(err)
		}
		catalog[id] = string(raw)
	}
	if err := e.s.writeActive(old); err != nil {
		t.Fatal(err)
	}
	prefs := e.d.Path("config", "system", "server-reserve.json")
	enabled := `{"schemaVersion":1,"enabled":true,"primaryServerId":"` + old + `","backupServerIds":["` + b + `","` + c + `"]}`
	disabled := strings.Replace(enabled, "\"enabled\":true", "\"enabled\":false", 1)
	writeFile(t, prefs, enabled)
	provider.set("trojan://pw@new.example:443#Replacement\n")
	config, err := reserve.AttachHealthInbound([]byte(`{"inbounds":[{"tag":"socks","listen":"127.0.0.1","port":19880,"protocol":"socks"}],"outbounds":[{"tag":"proxy","protocol":"trojan","settings":{"servers":[{"address":"a.example","port":443,"password":"pw"}]}}],"routing":{"rules":[]}}`), netip.MustParseAddrPort("127.0.0.1:19881"))
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, e.d.Root.XrayConfig(), string(config))
	rearmPath := e.d.Path("config", "system", "subscription-reserve-rearm.json")
	if blockHandoff {
		if err := os.Mkdir(rearmPath, 0700); err != nil {
			t.Fatal(err)
		}
	}
	e.d.Svc.ServersCaptureSourceRefreshReserve = func(ctx context.Context) (compat.SourceRefreshReserveRestore, error) {
		raw, err := os.ReadFile(prefs)
		if !compat.FenceHeld(ctx) || err != nil || string(raw) != enabled {
			return nil, errors.New("original reserve intent not captured")
		}
		return func(context.Context, string) (bool, error) {
			return false, errors.New("reserve must use the separately guarded worker")
		}, nil
	}
	e.d.Svc.ServersPrepareSourceRefreshCatalog = func(ctx context.Context, source string, changed []string) error {
		if !compat.FenceHeld(ctx) || source != sub || len(changed) != 3 {
			return errors.New("bad source preparation scope")
		}
		return os.WriteFile(prefs, []byte(disabled), 0600)
	}
	e.d.Svc.ServersPrepareSourceRefresh = func(ctx context.Context, source string, removed, candidates []string) (string, error) {
		if !compat.FenceHeld(ctx) || source != sub || len(removed) != 3 || len(candidates) != 1 {
			return "", errors.New("replace did not offer exactly one candidate after removing the original group")
		}
		return "", compat.ErrXrayCandidateRejected
	}
	nonce := strings.Repeat("c7", 16)
	if reply := call(t, "POST", "/api/subscriptions/refresh.cgi", `{"id":"`+sub+`","nonce":"`+nonce+`"}`, queueHeaders()); reply.Status != 202 {
		t.Fatal(reply.Status, reply.Raw)
	}
	stop := e.startWorker()
	waitFor(t, "definitive rejection with original catalog", func() bool {
		request, _ := e.d.Queue.Request("q-" + nonce)
		return request.State == "failed" || request.State == "completed"
	})
	stop()
	request, ok := e.d.Queue.Request("q-" + nonce)
	code := "ACTIVE_SERVER_CONFLICT"
	if blockHandoff {
		code = "RESERVE_TRANSACTION_RECOVERY_REQUIRED"
	}
	if !ok || request.State != "failed" || request.ErrorCode != code {
		t.Fatalf("rejected replacement needs its original failed receipt, got %v %s %s", ok, request.State, request.ErrorCode)
	}
	if ids := liveIDs(t, e); len(ids) != 3 || servers.ActiveID(e.d) != old {
		t.Fatal("rejection changed original roster or selected profile", len(ids))
	}
	for id, before := range catalog {
		current, err := os.ReadFile(servers.RecordPath(e.d, id))
		if err != nil || string(current) != before {
			t.Fatal("rollback lost original record", err)
		}
	}
	raw, err := os.ReadFile(prefs)
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != disabled {
		t.Fatal("catalog rollback directly enabled reserve without the guarded worker")
	}
	proof, err := os.ReadFile(e.s.sourceRefreshPublicationPath())
	if err != nil {
		t.Fatal(err)
	}
	if blockHandoff {
		holder, held := e.d.Lock.Current()
		marker, markerErr := sourceCatalogRecoveryMarker(e.d.Root)
		if !held || holder.Action != compat.SourceRefreshAction || !holder.DaemonOwnedReserve || markerErr != nil ||
			string(marker.raw) != sub+"\n" {
			t.Fatal("failed handoff lost the source recovery owner or its marker", held, markerErr)
		}
		prior, resolved := decodeObject(proof)
		if !resolved || prior["reservePending"] != true {
			t.Fatal("failed handoff discarded the confirmed rollback proof")
		}
		if err := os.Remove(rearmPath); err != nil {
			t.Fatal(err)
		}
		if err := e.daemonGuard.Release(); err != nil {
			t.Fatal(err)
		}
		root := e.d.Root
		guard, err := platform.TryLockNoFollow(root.DaemonLock())
		if err != nil {
			t.Fatal(err)
		}
		defer guard.Release()
		restarted := compat.NewGlobalLock(e.d.RunPath("global-operation.json"), root.InstallerLock(), root.LauncherLock())
		err = restarted.ReconcileDaemonSourceCatalog(root, guard, func(a compat.ReserveRecoveryAuthority) error {
			return RecoverSourceRefresh(e.d.Ctx, e.d, guard, a, true)
		})
		if err != nil || restarted.Busy() || compat.CheckSourceSyncWorkspaces(root) != nil {
			t.Fatal("startup could not finish the exact settled rollback", err)
		}
		reopened := compat.NewCoordinator(e.d)
		if same, ok := reopened.Lookup(nonce); !ok || same.RequestID != request.RequestID ||
			same.State != request.State || same.ErrorCode != request.ErrorCode || !same.FinishedAt.Equal(request.FinishedAt) {
			t.Fatal("recovery altered the original terminal subscription receipt")
		}
	}
	work, err := os.ReadFile(rearmPath)
	if err != nil {
		t.Fatal("catalog rollback lost reserve rearm", err)
	}
	receipt, ok := decodeObject(work)
	if !ok || receipt["pending"] != true || receipt["publication"] != compat.SHA256Hex(proof) ||
		receipt["configSha256"] != compat.SHA256Hex(config) || receipt["disabledSha256"] != compat.SHA256Hex(raw) {
		t.Fatal("reserve handoff did not bind the exact restored runtime inputs")
	}
	records, ok := receipt["records"].(map[string]any)
	if !ok || len(records) != len(catalog) {
		t.Fatal("reserve handoff did not contain exactly the original roster")
	}
	for id, before := range catalog {
		if records[id] != compat.SHA256Hex([]byte(before)) {
			t.Fatal("reserve handoff record differs from restored catalog")
		}
	}
	if _, held := e.d.Lock.Current(); held && !blockHandoff {
		t.Fatal("terminal rollback retained a settled source owner")
	}
}
