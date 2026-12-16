//go:build linux && !brorayfake

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/BROadmin/broray/internal/compat"
	"github.com/BROadmin/broray/internal/platform"
	"github.com/BROadmin/broray/internal/queuereceipts"
)

func sourceRefreshFixture(t *testing.T) (operatorRecoveryFixture, time.Time, string) {
	t.Helper()
	dir, err := os.MkdirTemp("", "br-source-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	f := operatorRecoveryFixture{root: platform.Root{Dir: dir}, cfg: platform.DefaultConfig()}
	if err := f.root.EnsureDirs(); err != nil {
		t.Fatal(err)
	}
	if err := queuereceipts.InitializeFresh(f.root); err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f.cfg.WebPort = listener.Addr().(*net.TCPAddr).Port
	listener.Close()
	f.cfg.ListenAddress = "127.0.0.1"
	f.cfg.Keenetic.RCIURL = "http://127.0.0.1:1"
	if err := platform.SaveConfig(f.root, f.cfg); err != nil {
		t.Fatal(err)
	}
	start := time.Now().UTC()
	f.global = filepath.Join(f.root.Run(), "global-operation.json")
	f.oldOwner, err = json.Marshal(compat.Holder{Scope: "operations", Action: compat.SourceRefreshAction,
		BundleID: compat.ReserveOperationTarget, DaemonOwnedReserve: true, Pending: true, StartedAt: start, UpdatedAt: start})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f.global, f.oldOwner, 0600); err != nil {
		t.Fatal(err)
	}
	workspace := filepath.Join(f.root.Tmp(), "server-subscription-sync."+strings.Repeat("a", 32))
	if err := os.Mkdir(workspace, 0700); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(workspace, "rollback-required")
	if err := os.WriteFile(marker, []byte("private-fixture-source\n"), 0600); err != nil {
		t.Fatal(err)
	}
	return f, start, marker
}

func TestSourceRefreshRecoveryReportExplainsRetainedOwner(t *testing.T) {
	f, _, marker := sourceRefreshFixture(t)
	recipe := filepath.Join(filepath.Dir(marker), "refresh-prepared.json")
	if err := os.WriteFile(recipe, []byte(`{"private":"https://private.example/secret-token"}`), 0600); err != nil {
		t.Fatal(err)
	}
	startR18FixtureDaemon(t, f)
	client := &http.Client{Timeout: time.Second, Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", f.root.DaemonSocket())
	}}}
	var response *http.Response
	var err error
	for deadline := time.Now().Add(4 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		response, err = client.Get("http://broray/api/recovery/report.cgi")
		if err == nil {
			break
		}
	}
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, 65536))
	if err != nil || response.StatusCode != 200 {
		t.Fatal("report unavailable", response.StatusCode, err)
	}
	for _, field := range []string{`"reportKind":"broray-recovery-diagnostics"`, `"sourceRefreshRecovery":`,
		`"reasonCode":"PUBLICATION_MISSING"`, `"preparedCode":"PREPARED_PROOF_INVALID"`, `"repairAvailable":false`} {
		if !bytes.Contains(body, []byte(field)) {
			t.Errorf("missing %s in %s", field, body)
		}
	}
	for _, private := range []string{"private-fixture-source", "private.example", "secret-token", f.root.Dir} {
		if bytes.Contains(body, []byte(private)) {
			t.Fatal("report exposes private proof data")
		}
	}
	raw, err := os.ReadFile(f.global)
	if err != nil || !bytes.Equal(raw, f.oldOwner) {
		t.Fatal("report changed owner", err)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatal("report changed rollback marker", err)
	}
}

func TestSourceRefreshOperatorRepairsOnlyVerifiedState(t *testing.T) {
	for _, mode := range []string{"prepared", "published", "stale-plan"} {
		t.Run(mode, func(t *testing.T) {
			f, start, marker := sourceRefreshFixture(t)
			const id, url = "private-fixture-source", "https://private.example/secret-token"
			dir := filepath.Join(f.root.Data(), "config", "subscriptions")
			if err := os.MkdirAll(dir, 0700); err != nil {
				t.Fatal(err)
			}
			source := map[string]any{"schemaVersion": 1, "id": id, "name": "Fixture", "url": url,
				"enabled": true, "autoUpdateEnabled": false, "updateIntervalMinutes": 60,
				"lastUpdateStatus": "never", "serversReceived": 0, "createdAt": "", "updatedAt": ""}
			sourcePath := filepath.Join(dir, id+".json")
			if err := compat.WriteJSON(sourcePath, source); err != nil {
				t.Fatal(err)
			}
			authority, err := compat.CanonicalSHA256(map[string]any{"sourceId": id, "createdAt": "", "revision": nil, "input": map[string]any{
				"Fetch":   map[string]any{"URL": url, "Hwid": "", "UserAgent": "", "SendDevice": false, "Accept": "", "Origin": "", "FinalURL": nil},
				"Enabled": true, "FetchJSON": false, "FetchClash": false,
			}})
			if err != nil {
				t.Fatal(err)
			}
			snapshot, err := json.Marshal(map[string]string{"source": authority, "active": "", "staged-active-profile": "",
				"xray-config": "", "reserve-preferences": "", "interface": "", "autoswitch-preferences": ""})
			if err != nil {
				t.Fatal(err)
			}
			proof := map[string]any{"schemaVersion": 1, "sourceId": id, "ownerStart": start, "snapshot": compat.SHA256Hex(snapshot)}
			proofPath := filepath.Join(filepath.Dir(marker), "refresh-prepared.json")
			if mode == "published" {
				proof["reservePending"] = false
				proofPath = filepath.Join(f.root.Run(), "subscription-refresh-publication.json")
				if err := os.Remove(marker); err != nil {
					t.Fatal(err)
				}
			}
			if err := compat.WriteJSON(proofPath, proof); err != nil {
				t.Fatal(err)
			}
			slot := filepath.Join("versions", "3.5.13")
			if err := os.MkdirAll(filepath.Join(f.root.Dir, slot), 0700); err != nil {
				t.Fatal(err)
			}
			binary, err := os.ReadFile(os.Getenv("BRORAY_R17_BIN"))
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(f.root.Dir, slot, "broray"), binary, 0755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(slot, f.root.Current()); err != nil {
				t.Fatal(err)
			}
			original, err := os.ReadFile(sourcePath)
			if err != nil {
				t.Fatal(err)
			}
			plan, err := inspectOperatorRecovery(context.Background(), f.root)
			if err != nil || plan.Action != compat.SourceRefreshAction || plan.Hash == "" {
				t.Fatal("verified source refresh cannot be planned", err)
			}
			if mode == "stale-plan" {
				if err := compat.WriteJSON(proofPath, proof); err != nil {
					t.Fatal(err)
				}
			}
			nonce := compat.RandHex(16)
			err = repairOperatorRecovery(f.root, plan.Hash, nonce, false)
			if mode == "stale-plan" {
				if err == nil {
					t.Fatal("replacement proof authorized an old plan")
				}
				raw, readErr := os.ReadFile(f.global)
				if readErr != nil || !bytes.Equal(raw, f.oldOwner) {
					t.Fatal("stale plan changed the owner", readErr)
				}
				if _, err := os.Stat(marker); err != nil {
					t.Fatal("stale plan removed the rollback marker", err)
				}
				return
			}
			if err != nil {
				t.Fatal("verified source refresh cannot be repaired", err)
			}
			for _, absent := range []string{f.global, marker} {
				if _, err := os.Stat(absent); !os.IsNotExist(err) {
					t.Fatal("confirmed repair retained owner or marker", err)
				}
			}
			status, err := readOperatorStatus(f.root, nonce)
			if err != nil || status["operationConfirmed"] != true || status["originalActionResubmitted"] != false {
				t.Fatal("repair receipt missing or misleading", status, err)
			}
			if raw, err := os.ReadFile(sourcePath); err != nil || !bytes.Equal(raw, original) {
				t.Fatal("repair changed the subscription", err)
			}
		})
	}
}
