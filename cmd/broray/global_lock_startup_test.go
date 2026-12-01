//go:build linux && !brorayfake

package main

import (
	"bytes"
	"context"
	"net"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/BROadmin/broray/internal/control"
	"github.com/BROadmin/broray/internal/installer"
	"github.com/BROadmin/broray/internal/platform"
)

func malformedGlobalLockRoot(t *testing.T) (platform.Root, []byte) {
	t.Helper()
	root := recoveryStartupTestRoot(t)
	if err := root.EnsureDirs(); err != nil {
		t.Fatal(err)
	}
	content := []byte("{broken")
	if err := os.WriteFile(root.Run()+"/global-operation.json", content, 0o600); err != nil {
		t.Fatal(err)
	}
	return root, content
}

func TestRunDaemonKeepsDiagnosticOnlyOnAmbiguousGlobalLock(t *testing.T) {
	root, content := malformedGlobalLockRoot(t)
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	listener.Close()
	config := platform.DefaultConfig()
	config.ListenAddress = "127.0.0.1"
	config.WebPort = port
	if err := platform.SaveConfig(root, config); err != nil {
		t.Fatal(err)
	}
	child := exec.Command(os.Args[0], "-test.run=^TestAvailabilityDaemonHelper$")
	child.Env = append(os.Environ(), "BRORAY_AVAILABILITY_CHILD=1", "BRORAY_AVAILABILITY_ROOT="+root.Dir, "BRORAY_AVAILABILITY_PORT="+strconv.Itoa(port))
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- child.Wait() }()
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		_ = control.Shutdown(ctx, root)
		cancel()
		select {
		case <-done:
		case <-time.After(4 * time.Second):
			_ = child.Process.Kill()
			<-done
		}
	}()
	assertDiagnosticOnlyStartup(t, root, "RESERVE_TRANSACTION_RECOVERY_REQUIRED")
	got, err := os.ReadFile(root.Run() + "/global-operation.json")
	if err != nil || !bytes.Equal(got, content) {
		t.Fatalf("ambiguous ownership record changed: %q, %v", got, err)
	}
}

func TestMaintenanceCleanupStopsOnAmbiguousGlobalLock(t *testing.T) {
	root, content := malformedGlobalLockRoot(t)
	err := installer.AreaCleanup(context.Background(), root)
	if err == nil || !strings.Contains(err.Error(), "ambiguous global operation lock") {
		t.Fatalf("maintenance cleanup did not reject ambiguous ownership: %v", err)
	}
	got, readErr := os.ReadFile(root.Run() + "/global-operation.json")
	if readErr != nil || !bytes.Equal(got, content) {
		t.Fatalf("ambiguous ownership record changed: %q, %v", got, readErr)
	}
}
