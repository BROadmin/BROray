//go:build linux && !brorayfake

package main

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/BROadmin/broray/internal/control"
	"github.com/BROadmin/broray/internal/platform"
	"github.com/BROadmin/broray/internal/queuereceipts"
	"github.com/BROadmin/broray/modules/reserve"
)

func TestR18UnconfirmedStartupKeepsRecoveryManagement(t *testing.T) {
	dir, err := os.MkdirTemp("", "br-r18-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	root := platform.Root{Dir: dir}
	if err = root.EnsureDirs(); err != nil {
		t.Fatal(err)
	}
	if err = queuereceipts.InitializeFresh(root); err != nil {
		t.Fatal(err)
	}
	if err = os.MkdirAll(filepath.Join(root.Data(), "config", "system"), 0700); err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	listener.Close()
	cfg := platform.DefaultConfig()
	cfg.ListenAddress = "127.0.0.1"
	cfg.WebPort = port
	cfg.Keenetic.RCIURL = "http://127.0.0.1:1"
	cfg.Keenetic.WriteTransport = "rci"
	if err = platform.SaveConfig(root, cfg); err != nil {
		t.Fatal(err)
	}
	journal := filepath.Join(root.Config(), reserve.TransactionJournalFile)
	raw := []byte(`{"unfinished":true}`)
	if err = os.WriteFile(journal, raw, 0600); err != nil {
		t.Fatal(err)
	}
	output, err := os.Create(filepath.Join(dir, "daemon-output"))
	if err != nil {
		t.Fatal(err)
	}
	defer output.Close()
	child := exec.Command(os.Args[0], "-test.run=^TestAvailabilityDaemonHelper$")
	child.Env = append(os.Environ(), "BRORAY_AVAILABILITY_CHILD=1", "BRORAY_AVAILABILITY_ROOT="+dir, "BRORAY_AVAILABILITY_PORT="+strconv.Itoa(port))
	child.Stdout = output
	child.Stderr = output
	if err = child.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- child.Wait() }()
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_ = control.Shutdown(ctx, root)
		select {
		case <-done:
		case <-time.After(4 * time.Second):
			_ = child.Process.Kill()
			<-done
		}
	}()
	lan := &http.Client{Timeout: time.Second}
	deadline := time.Now().Add(8 * time.Second)
	for {
		response, e := lan.Get("http://127.0.0.1:" + strconv.Itoa(port) + "/")
		if e == nil {
			response.Body.Close()
			if response.StatusCode == 200 {
				break
			}
		}
		if time.Now().After(deadline) {
			logs, _ := os.ReadFile(filepath.Join(dir, "daemon-output"))
			t.Fatalf("recovery management disappeared on unconfirmed journal: %s", logs)
		}
		time.Sleep(25 * time.Millisecond)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if version, e := control.Ping(ctx, root); e == nil {
		t.Fatal("rescue console falsely reported normal runtime ready", version)
	}
	ctl := &http.Client{Timeout: time.Second, Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", root.DaemonSocket())
	}}}
	response, err := ctl.Get("http://broray/api/recovery/status.cgi")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(io.LimitReader(response.Body, 65536))
	response.Body.Close()
	if response.StatusCode != 200 || !bytes.Contains(body, []byte(`"recoveryRequired":true`)) {
		t.Fatal("recovery status unavailable", response.StatusCode, string(body))
	}
	response, err = lan.Get("http://127.0.0.1:" + strconv.Itoa(port) + "/api/recovery/status.cgi")
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != 401 {
		t.Fatal("recovery status lacks session authentication", response.StatusCode)
	}
	response, err = ctl.Post("http://broray/api/servers/reserve-mode.cgi", "application/json", bytes.NewBufferString(`{"enabled":true}`))
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != 503 {
		t.Fatal("normal mutation accessible in recovery-only management", response.StatusCode)
	}
	after, err := os.ReadFile(journal)
	if err != nil || !bytes.Equal(raw, after) {
		t.Fatal("unconfirmed startup replaced evidence", err)
	}
	if _, err = os.Stat(filepath.Join(root.State(), "background-automation.json")); !os.IsNotExist(err) {
		t.Fatal("ordinary area mutated automation during rescue", err)
	}
	guard, err := platform.TryLock(root.DaemonLock())
	if err == nil {
		guard.Release()
		t.Fatal("management lost exact daemon kernel ownership")
	}
}
