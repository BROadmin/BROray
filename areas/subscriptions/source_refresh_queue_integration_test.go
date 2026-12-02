package subscriptions

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/BROadmin/broray/areas/servers"
	"github.com/BROadmin/broray/internal/compat"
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
