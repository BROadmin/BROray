package installer

import (
	"context"
	"errors"
	"github.com/BROadmin/broray/internal/compat"
	"github.com/BROadmin/broray/internal/platform"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestUninstall3514AfterStop(t *testing.T) {
	root, _ := ownedUninstallFixture(t)
	path := filepath.Join(root.Run(), "global-operation.json")
	owner := compat.NewGlobalLock(path)
	if _, ok := owner.TryAcquire("system", "uninstall", ""); !ok {
		t.Fatal("owner")
	}
	daemon, err := platform.TryLockNoFollow(root.DaemonLock())
	if err != nil {
		t.Fatal(err)
	}
	defer daemon.Release()
	const fixture = "#!/bin/sh\ncase \"$*\" in\n'ctl stop') touch \"$BRORAY_ROOT/stop-signal\";;\nstart) touch \"$BRORAY_ROOT/restarted\";;\nesac\n"
	t.Setenv("BRORAY_ROOT", root.Dir)
	if err = os.WriteFile(filepath.Join(root.Current(), "broray"), []byte(fixture), 0755); err != nil {
		t.Fatal(err)
	}
	old := AreaCleanup
	defer func() { AreaCleanup = old }()
	AreaCleanup = func(context.Context, platform.Root) error { return errors.New("simulated NDMS refusal") }
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < 200; i++ {
			if _, err := os.Stat(filepath.Join(root.Dir, "stop-signal")); err == nil {
				daemon.Release()
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
	}()
	pin, digest, e := owner.UninstallOwner()
	if e != nil {
		t.Fatal(e)
	}
	defer pin.Close()
	_, err = Uninstall(WithUninstallOwner(context.Background(), pin, digest), root, false)
	<-done
	if err == nil || !strings.Contains(err.Error(), "simulated NDMS refusal") {
		t.Fatalf("failure not injected: %v", err)
	}
	if _, err = os.Stat(filepath.Join(root.Dir, "restarted")); err != nil {
		t.Fatal("did not restart", err)
	}
	if sentinelCount(t, root.Dir) != 1 {
		t.Fatal("data lost")
	}
	next := compat.NewGlobalLock(path)
	if next.Busy() {
		t.Fatalf("restart cannot retry: %v", next.JSON())
	}
}

func TestUninstall3514RefuseUnbound(t *testing.T) {
	for _, kind := range []string{"foreign", "damaged", "replaced", "live", "missing-fd", "wrong-hash", "changed-bytes", "stopped"} {
		t.Run(kind, func(t *testing.T) {
			root, _ := ownedUninstallFixture(t)
			path := filepath.Join(root.Run(), "global-operation.json")
			owner := compat.NewGlobalLock(path)
			if _, ok := owner.TryAcquire("system", "uninstall", ""); !ok {
				t.Fatal("owner")
			}
			pin, digest, err := owner.UninstallOwner()
			if err != nil {
				t.Fatal(err)
			}
			defer pin.Close()
			if kind != "stopped" {
				guard, e := platform.TryLockNoFollow(root.DaemonLock())
				if e != nil {
					t.Fatal(e)
				}
				defer guard.Release()
			}
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			ctx := context.Background()
			switch kind {
			case "foreign":
				raw = []byte("{\"scope\":\"routes\"}")
			case "damaged":
				raw = []byte("{")
			case "live":
				guard, e := platform.TryLockNoFollow(root.InstallerLock())
				if e != nil {
					t.Fatal(e)
				}
				defer guard.Release()
			case "changed-bytes":
				raw = append(raw, ' ')
				if e := os.WriteFile(path, raw, 0600); e != nil {
					t.Fatal(e)
				}
			case "wrong-hash":
				digest = "invalid"
			}
			if kind == "replaced" || kind == "foreign" || kind == "damaged" {
				if err = platform.WriteFileAtomic(path, raw, 0600); err != nil {
					t.Fatal(err)
				}
			}
			if kind != "missing-fd" {
				ctx = WithUninstallOwner(ctx, pin, digest)
			}
			_, err = Uninstall(ctx, root, false)
			after, e := os.ReadFile(path)
			if err == nil || e != nil || string(after) != string(raw) || sentinelCount(t, root.Dir) != 1 {
				t.Fatalf("owner changed: %v %v", err, e)
			}
		})
	}
}

func TestUninstall3514Exec(t *testing.T) {
	if dir := os.Getenv("BRORAY_TEST_HANDOFF_DIR"); dir != "" {
		pin := os.NewFile(3, "handoff")
		if pin == nil {
			t.Fatal("missing fd")
		}
		defer pin.Close()
		root := platform.Root{Dir: dir}
		ctx := WithUninstallOwner(context.Background(), pin, os.Getenv("BRORAY_TEST_HANDOFF_DIGEST"))
		if _, err := captureUninstallOwner(ctx, root, true); err != nil {
			t.Fatal(err)
		}
		return
	}
	root, _ := ownedUninstallFixture(t)
	owner := compat.NewGlobalLock(filepath.Join(root.Run(), "global-operation.json"))
	release, ok := owner.TryAcquire("system", "uninstall", "")
	if !ok {
		t.Fatal("owner")
	}
	defer release()
	pin, digest, err := owner.UninstallOwner()
	if err != nil {
		t.Fatal(err)
	}
	defer pin.Close()
	cmd := exec.Command(os.Args[0], "-test.run=^TestUninstall3514Exec$")
	cmd.ExtraFiles = []*os.File{pin}
	cmd.Env = append(os.Environ(), "BRORAY_TEST_HANDOFF_DIR="+root.Dir, "BRORAY_TEST_HANDOFF_DIGEST="+digest)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("child: %v %s", err, out)
	}
}
