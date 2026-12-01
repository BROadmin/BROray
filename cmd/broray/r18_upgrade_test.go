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
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/BROadmin/broray/internal/app"
	"github.com/BROadmin/broray/internal/compat"
	"github.com/BROadmin/broray/internal/control"
	"github.com/BROadmin/broray/internal/installer"
	"github.com/BROadmin/broray/internal/platform"
	"github.com/BROadmin/broray/internal/update"
	"github.com/BROadmin/broray/modules/reserve"
)

func testRecoveryChannel(t *testing.T, binary []byte) update.Source {
	t.Helper()
	key, err := update.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(update.TrustExtra(update.TrustedKey{Name: "r18 isolated", PublicKey: key.Public().Encode(), Channels: []string{"test"}, Test: true}))
	dir := t.TempDir()
	path := filepath.Join(dir, "manifest.json")
	now := time.Now().UTC()
	manifest := update.Manifest{SchemaVersion: 1, Channel: "test", IssuedAt: now.Add(-time.Hour), ExpiresAt: now.Add(time.Hour),
		Releases: []update.Release{{Version: "3.5.10", Installer: map[string]update.Artifact{
			update.Platform(): {URL: "broray", Size: int64(len(binary)), SHA256: compat.SHA256Hex(binary)},
		}}}, Revoked: []string{}}
	raw, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	for file, data := range map[string][]byte{path: raw, path + ".sig": key.Sign(raw, "timestamp:1\tfile:manifest.json\thashed", "test"), filepath.Join(dir, "broray"): binary} {
		if err := os.WriteFile(file, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	return update.Source{Channel: "test", URL: "file://" + path, AllowTestKeys: true}
}

func TestR18LegacyMaintenanceSignedFlow(t *testing.T) {
	fixture := os.Getenv("BRORAY_R18_BIN")
	if fixture == "" {
		t.Skip("requires separately compiled maintenance test ELF")
	}
	next, err := os.ReadFile(fixture)
	if err != nil {
		t.Fatal(err)
	}
	old, err := os.ReadFile(os.Getenv("BRORAY_R16_BIN"))
	if err != nil {
		t.Fatal(err)
	}
	beforeVersion := app.Version
	app.Version = "3.5.10"
	t.Cleanup(func() { app.Version = beforeVersion })
	testReserveDaemonRecoveryHook(t, "enable", func(f operatorRecoveryFixture) {
		dir := filepath.Join(f.root.Versions(), app.Version)
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
		bin := filepath.Join(dir, "broray")
		if err := os.WriteFile(bin, old, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join("versions", app.Version), f.root.Current()); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
		defer cancel()
		plan, err := inspectOperatorRecovery(ctx, f.root)
		if err != nil {
			t.Fatal(err)
		}
		nonce := compat.RandHex(16)
		startLog := new(bytes.Buffer)
		if err := applyLegacyRecovery(ctx, f.root, testRecoveryChannel(t, old), plan.Hash, nonce, nil, io.Discard); err == nil {
			t.Fatal("signed channel accepted a build that cannot perform maintenance")
		}
		if current, err := os.ReadFile(bin); err != nil || !bytes.Equal(current, old) {
			t.Fatal("wrong signed build modified current", err)
		}
		if j, err := installer.LoadJournal(f.root); err != nil || j != nil {
			t.Fatal("wrong signed build created an update journal", j, err)
		}
		if err := applyLegacyRecovery(ctx, f.root, testRecoveryChannel(t, next), plan.Hash, nonce, nil, startLog); err != nil {
			t.Fatalf("signed maintenance install failed: %v\n%s", err, startLog)
		}
		j, err := installer.LoadJournal(f.root)
		if err != nil || j == nil || j.State != installer.JMaintenanceReady || j.Terminal() || j.StatisticsReady {
			t.Fatal("maintenance must wait for runtime and domain proof", j, err)
		}
		if backup, err := os.ReadFile(bin + ".old"); err != nil || !bytes.Equal(backup, old) {
			t.Fatal("exact old build lost before recovery", err)
		}
		if got, err := os.ReadFile(f.global); err != nil || !bytes.Equal(got, f.oldOwner) {
			t.Fatal("install modified reserve ownership before domain recovery", err)
		}
		if _, _, writes := f.native(); len(writes) != 0 {
			t.Fatal("install made native writes while updater locks were held", writes)
		}
		receipt, err := maintenanceReceipt(f.root, j.Maintenance)
		if err != nil || operatorReceiptView(receipt)["phase"] != "admitted" {
			t.Fatal("missing durable admission before the new build starts", receipt, err)
		}
		cmd := exec.CommandContext(ctx, bin, "daemon")
		cmd.Env = append(os.Environ(), "BRORAY_ROOT="+f.root.Dir)
		cmd.Stdout, cmd.Stderr = io.Discard, io.Discard
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() { done <- cmd.Wait() }()
		t.Cleanup(func() {
			stop, stopCancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer stopCancel()
			_ = control.Shutdown(stop, f.root)
			select {
			case <-done:
			case <-time.After(4 * time.Second):
				// This is the test's own child, not a router process.
				_ = cmd.Process.Kill()
				<-done
			}
		})
		deadline := time.Now().Add(25 * time.Second)
		for time.Now().Before(deadline) {
			j, err = installer.LoadJournal(f.root)
			if err == nil && j != nil && j.State == installer.JCommitted {
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
		if err != nil || j == nil || j.State != installer.JCommitted {
			log, _ := os.ReadFile(filepath.Join(f.root.Logs(), "brorayd.log"))
			t.Fatalf("maintenance did not commit: %v, %v\n%s", j, err, log)
		}
		receipt, err = maintenanceReceipt(f.root, j.Maintenance)
		if err != nil || operatorReceiptView(receipt)["phase"] != "confirmed" {
			t.Fatal("protected recovery receipt not completed", receipt, err)
		}
		for _, path := range []string{f.global, filepath.Join(f.root.Config(), reserve.TransactionJournalFile)} {
			if _, err := os.Lstat(path); !os.IsNotExist(err) {
				t.Fatal("confirmed transaction left a fence", filepath.Base(path), err)
			}
		}
		cleanupDeadline := time.Now().Add(5 * time.Second)
		for {
			if _, err := os.Lstat(bin + ".old"); os.IsNotExist(err) {
				break
			} else if err != nil || time.Now().After(cleanupDeadline) {
				t.Fatal("confirmed installer did not finish owned backup cleanup", err)
			}
			time.Sleep(50 * time.Millisecond)
		}
		if config, err := os.ReadFile(f.root.XrayConfig()); err != nil || !bytes.Equal(config, f.oldConfig) {
			t.Fatal("rollback did not restore old configuration", err)
		}
		seen, err := control.ObserveBuild(ctx, f.root, compat.SHA256Hex(next))
		if err != nil || seen.Revision != app.Revision {
			t.Fatal("real fixture build not observed through normal control", seen, err)
		}
		testQueueAfterLegacyRecovery(t, ctx, f.root, f.oldPrefs)
	}, nil)
}

func testQueueAfterLegacyRecovery(t *testing.T, ctx context.Context, root platform.Root, oldPrefs []byte) {
	t.Helper()
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", root.DaemonSocket())
	}}
	defer transport.CloseIdleConnections()
	client := &http.Client{Timeout: 5 * time.Second, Transport: transport}
	call := func(path string, body any, dest any) int {
		t.Helper()
		method := http.MethodGet
		var payload io.Reader
		if body != nil {
			method = http.MethodPost
			data, err := json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
			payload = bytes.NewReader(data)
		}
		request, err := http.NewRequestWithContext(ctx, method, "http://broray/api/"+path+".cgi", payload)
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("X-BROray-Request", "operations")
		request.Header.Set("Origin", "http://broray")
		response, err := client.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		if err := json.NewDecoder(io.LimitReader(response.Body, 1<<20)).Decode(dest); err != nil {
			t.Fatal(err)
		}
		return response.StatusCode
	}
	var reserveState struct {
		Success bool
		Data    struct {
			RecoveryRequired bool
			Settings         struct {
				Revision string
				Enabled  bool
			}
		}
	}
	if code := call("servers/reserve-status", nil, &reserveState); code != 200 || !reserveState.Success ||
		reserveState.Data.RecoveryRequired || reserveState.Data.Settings.Enabled || reserveState.Data.Settings.Revision == "" {
		t.Fatal("reserve status is not restored", code, reserveState)
	}
	legacyRevision := compat.SHA256Hex(append([]byte("reserve-file\x00"), oldPrefs...))
	var refused map[string]any
	if code := call("servers/reserve-mode", map[string]any{"enabled": true, "expectedRevision": legacyRevision, "nonce": compat.RandHex(16)}, &refused); code != 409 {
		t.Fatal("legacy mode revision admitted after update", code, refused)
	}
	nonce := compat.RandHex(16)
	params := map[string]any{"enabled": false, "expectedRevision": reserveState.Data.Settings.Revision, "nonce": nonce}
	type receiptView struct{ RequestID, State string }
	var queued receiptView
	if code := call("servers/reserve-mode", params, &queued); code != 202 || queued.RequestID == "" {
		t.Fatal("next protected queue request was not admitted", code, queued)
	}
	var checked receiptView
	for deadline := time.Now().Add(8 * time.Second); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		if code := call("operations/status", map[string]string{"nonce": nonce}, &checked); code != 200 || checked.RequestID != queued.RequestID {
			t.Fatal("next request receipt disappeared", code, checked)
		}
		if checked.State == "completed" || checked.State == "failed" {
			break
		}
	}
	if checked.State != "completed" {
		t.Fatal("next protected request did not complete", checked)
	}
	var repeated receiptView
	if code := call("servers/reserve-mode", params, &repeated); code != 202 || repeated != checked {
		t.Fatal("same nonce did not return the same completed receipt", code, repeated, checked)
	}
	var snapshot struct {
		Operations []struct{ RequestID, OperationID string }
	}
	if code := call("operations/status", nil, &snapshot); code != 200 {
		t.Fatal("operation snapshot unavailable", code)
	}
	opID := ""
	for _, row := range snapshot.Operations {
		if row.RequestID == queued.RequestID {
			if opID != "" {
				t.Fatal("same nonce created more than one operation")
			}
			opID = row.OperationID
		}
	}
	var journal struct {
		Events []struct{ OperationID, Event string }
	}
	if code := call("operations/events", nil, &journal); code != 200 || opID == "" {
		t.Fatal("next operation has no trace", code, snapshot)
	}
	starts := 0
	for _, row := range journal.Events {
		if row.OperationID == opID && row.Event == "started" {
			starts++
		}
	}
	if starts != 1 {
		t.Fatal("next operation must execute exactly once", starts)
	}
}
