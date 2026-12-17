//go:build linux && !brorayfake

package main

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/BROadmin/broray/internal/compat"
	"github.com/BROadmin/broray/internal/control"
	"github.com/BROadmin/broray/internal/platform"
)

func TestR8RetryExternalOwner(t *testing.T) {
	core := os.Getenv("BRORAY_XRAY_BIN")
	if core == "" {
		t.Fatal("requires the pinned Xray fixture")
	}
	root := recoveryStartupTestRoot(t)
	if err := root.EnsureDirs(); err != nil {
		t.Fatal(err)
	}
	router := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer router.Close()
	port, socksPort := dpiStartupPort(t), dpiStartupPort(t)
	cfg := platform.DefaultConfig()
	cfg.ListenAddress, cfg.WebPort = "127.0.0.1", port
	cfg.SocksPort = socksPort
	cfg.Keenetic.RCIURL, cfg.Keenetic.WriteTransport = router.URL, "rci"
	if err := platform.SaveConfig(root, cfg); err != nil {
		t.Fatal(err)
	}
	xrayConfig := []byte(fmt.Sprintf(`{"log":{"loglevel":"none"},"inbounds":[{"listen":"127.0.0.1","port":%d,"protocol":"socks"}],"outbounds":[{"protocol":"freedom"}]}`, socksPort))
	if err := os.WriteFile(root.XrayConfig(), xrayConfig, 0600); err != nil {
		t.Fatal(err)
	}
	active := filepath.Join(root.Data(), "config", "active-server")
	if err := os.MkdirAll(filepath.Dir(active), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(active, []byte("previous\n"), 0600); err != nil {
		t.Fatal(err)
	}
	coreBytes, err := os.ReadFile(core)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(root.XrayBinary(), coreBytes, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root.Run(), "global-operation.json")
	guard, err := platform.TryLock(root.DaemonLock())
	if err != nil {
		t.Fatal(err)
	}
	defer guard.Release()
	owner := compat.NewGlobalLock(path, root.InstallerLock(), root.LauncherLock())
	neverRecover := func(compat.ReserveRecoveryAuthority) error { return fmt.Errorf("unexpected recovery") }
	if err := owner.ReconcileDaemonReserveChecked(root, guard, false, neverRecover); err != nil {
		t.Fatal(err)
	}
	if _, ok := owner.TryAcquire("operations", compat.ReserveSwitchAction, compat.ReserveOperationTarget); !ok {
		t.Fatal("could not start reserve monitor")
	}
	// A detached installer holds the exclusion briefly after daemon startup.
	installer, err := platform.TryLockNoFollow(root.InstallerLock())
	if err != nil {
		t.Fatal(err)
	}
	defer installer.Release()
	original, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	observed := false
	guard.Release()
	cmd := exec.Command(os.Args[0], "-test.run=^TestAvailabilityDaemonHelper$")
	cmd.Env = append(os.Environ(), "BRORAY_AVAILABILITY_CHILD=1", "BRORAY_AVAILABILITY_ROOT="+root.Dir,
		"BRORAY_AVAILABILITY_PORT="+strconv.Itoa(port))
	logFile := filepath.Join(root.Dir, "startup.log")
	output, err := os.Create(logFile)
	if err != nil {
		t.Fatal(err)
	}
	defer output.Close()
	cmd.Stdout, cmd.Stderr = output, output
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if control.Shutdown(ctx, root) != nil {
			_ = cmd.Process.Kill()
		}
		_ = cmd.Wait()
	})
	deadline := time.Now().Add(38 * time.Second)
	for {
		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		_, pingErr := control.Ping(ctx, root)
		cancel()
		socks, dialErr := net.DialTimeout("tcp4", net.JoinHostPort("127.0.0.1", strconv.Itoa(socksPort)), 200*time.Millisecond)
		if dialErr == nil {
			_ = socks.Close()
		}
		log, _ := os.ReadFile(logFile)
		if !observed && bytes.Contains(log, []byte("recovery-only management")) {
			if pingErr == nil || dialErr == nil {
				t.Fatal("normal service enabled under external exclusion")
			}
			got, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(got, original) {
				t.Fatal("competing owner removed", err)
			}
			if err := installer.Release(); err != nil {
				t.Fatal(err)
			}
			observed = true
		}
		if bytes.Contains(log, []byte("reserve recovery journal absent")) {
			t.Fatalf("interrupted reserve monitor blocked normal startup: %s", log)
		}
		if pingErr == nil && dialErr == nil {
			if !observed {
				t.Fatal("missed recovery console")
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("daemon and Xray did not come up: ping %v, SOCKS %v, log %s", pingErr, dialErr, log)
		}
		time.Sleep(25 * time.Millisecond)
	}
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Fatal("interrupted reserve owner was not released", err)
	}
	for path, want := range map[string][]byte{root.XrayConfig(): xrayConfig, active: []byte("previous\n")} {
		if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, want) {
			t.Fatal("startup changed retained settings", path, err)
		}
	}
}

func TestR8RetryBrokenAndStop(t *testing.T) {
	root := recoveryStartupTestRoot(t)
	if err := root.EnsureDirs(); err != nil {
		t.Fatal(err)
	}
	cfg := platform.DefaultConfig()
	cfg.ListenAddress, cfg.WebPort = "127.0.0.1", dpiStartupPort(t)
	if err := platform.SaveConfig(root, cfg); err != nil {
		t.Fatal(err)
	}
	guard, err := platform.TryLockNoFollow(root.DaemonLock())
	if err != nil {
		t.Fatal(err)
	}
	defer guard.Release()
	path := filepath.Join(root.Run(), "global-operation.json")
	if err := os.WriteFile(path, []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	if got := daemonAttempt(root, guard, 200*time.Millisecond); got != retryStartup {
		t.Fatalf("no retry %d", got)
	}
	original, err := os.ReadFile(path)
	if err != nil || string(original) != "{" || !guard.Owns(root.DaemonLock()) {
		t.Fatal("guard or evidence lost", err)
	}
	done := make(chan int, 1)
	go func() { done <- daemonAttempt(root, guard, 5*time.Second) }()
	deadline := time.Now().Add(4 * time.Second)
	for {
		c, cancel := context.WithTimeout(context.Background(), time.Second)
		err = control.Shutdown(c, root)
		cancel()
		if err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("no control shutdown", err)
		}
		time.Sleep(25 * time.Millisecond)
	}
	select {
	case result := <-done:
		if result == retryStartup {
			t.Fatal("ignored administrator stop")
		}
	case <-time.After(7 * time.Second):
		t.Fatal("stop timeout")
	}
}
