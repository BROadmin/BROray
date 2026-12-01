//go:build linux && !brorayfake

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/BROadmin/broray/internal/control"
	"github.com/BROadmin/broray/internal/platform"
)

func recoveryStartupTestRoot(t *testing.T) platform.Root {
	t.Helper()
	dir, err := os.MkdirTemp("", "br-recovery-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return platform.Root{Dir: dir}
}

func assertDiagnosticOnlyStartup(t *testing.T, root platform.Root, reason string) {
	t.Helper()
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", root.DaemonSocket())
	}}
	defer transport.CloseIdleConnections()
	client := &http.Client{Timeout: time.Second, Transport: transport}
	var status *http.Response
	var err error
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(40 * time.Millisecond) {
		status, err = client.Get("http://broray/api/recovery/status.cgi")
		if err == nil {
			break
		}
	}
	if err != nil || status == nil {
		t.Fatal("diagnostic control socket unavailable", err)
	}
	defer status.Body.Close()
	var body struct {
		Success bool
		Data    struct {
			RecoveryRequired, ManagementReady, RuntimeReady bool
			Reason                                          string
		}
	}
	if err := json.NewDecoder(status.Body).Decode(&body); err != nil || status.StatusCode != 200 ||
		!body.Success || !body.Data.RecoveryRequired || !body.Data.ManagementReady || body.Data.RuntimeReady || body.Data.Reason != reason {
		t.Fatal("startup did not enter the expected diagnostic-only mode", status.StatusCode, body, err)
	}
	ping, err := client.Get("http://broray" + control.PingPath)
	if err != nil {
		t.Fatal(err)
	}
	ping.Body.Close()
	if ping.StatusCode != 503 {
		t.Fatal("diagnostic-only control reports normal readiness", ping.StatusCode)
	}
	write, err := client.Post("http://broray/api/servers/reserve-mode.cgi", "application/json", bytes.NewBufferString("{}"))
	if err != nil {
		t.Fatal(err)
	}
	write.Body.Close()
	if write.StatusCode != 503 {
		t.Fatal("diagnostic-only startup accepted a normal mutation", write.StatusCode)
	}
}
