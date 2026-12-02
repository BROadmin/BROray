package subscriptions

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/BROadmin/broray/areas/servers"
	"github.com/BROadmin/broray/internal/compat"
	"github.com/BROadmin/broray/internal/platform"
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
				return RecoverPreparedSourceRefresh(e.d.Ctx, e.d, guard, a)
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
