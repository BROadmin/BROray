//go:build linux && !brorayfake

package main

import (
	"context"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/BROadmin/broray/internal/platform"
)

func TestOwnerGenerationRetry(t *testing.T) {
	r := recoveryStartupTestRoot(t)
	if err := r.EnsureDirs(); err != nil {
		t.Fatal(err)
	}
	cfg := platform.DefaultConfig()
	cfg.ListenAddress, cfg.WebPort = "127.0.0.1", dpiStartupPort(t)
	if err := platform.SaveConfig(r, cfg); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(r.Run(), "global-operation.json")
	if err := os.WriteFile(path, []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	guard, err := platform.TryLockNoFollow(r.DaemonLock())
	if err != nil {
		t.Fatal(err)
	}
	defer guard.Release()
	done := make(chan int, 1)
	go func() { done <- daemonAttempt(r, guard, 30*time.Second) }()
	assertDiagnosticOnlyStartup(t, r, "OWNER_CHECKPOINT_UNCONFIRMED")
	tr := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", r.DaemonSocket())
	}}
	defer tr.CloseIdleConnections()
	c := &http.Client{Transport: tr, Timeout: 3 * time.Second}
	send := func(origin string, expected int) {
		req, _ := http.NewRequest("POST", "http://broray/api/recovery/retry.cgi", nil)
		req.Header.Set("X-BROray-Request", "operations")
		req.Header.Set("Origin", origin)
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != expected {
			t.Fatalf("status %d expected %d", resp.StatusCode, expected)
		}
	}
	send("https://foreign.invalid", 403)
	other, err := platform.TryLockNoFollow(r.InstallerLock())
	if err != nil {
		t.Fatal(err)
	}
	send("http://broray", 409)
	other.Release()
	send("http://broray", 202)
	select {
	case n := <-done:
		if n != retryStartup {
			t.Fatalf("retry %d", n)
		}
	case <-time.After(7 * time.Second):
		t.Fatal("no immediate retry")
	}
	if raw, err := os.ReadFile(path); err != nil || string(raw) != "{" || !guard.Owns(r.DaemonLock()) {
		t.Fatal("unconfirmed owner discarded")
	}
}
