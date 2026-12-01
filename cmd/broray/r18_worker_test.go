//go:build linux && !brorayfake

package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/BROadmin/broray/internal/app"
	"github.com/BROadmin/broray/internal/compat"
	"github.com/BROadmin/broray/internal/control"
	"github.com/BROadmin/broray/internal/platform"
	"github.com/BROadmin/broray/internal/queuereceipts"
	"github.com/BROadmin/broray/modules/reserve"
)

func startR18FixtureDaemon(t *testing.T, f operatorRecoveryFixture) {
	t.Helper()
	child := exec.Command(os.Args[0], "-test.run=^TestAvailabilityDaemonHelper$")
	child.Env = append(os.Environ(), "BRORAY_AVAILABILITY_CHILD=1", "BRORAY_AVAILABILITY_ROOT="+f.root.Dir, "BRORAY_AVAILABILITY_PORT="+strconv.Itoa(f.cfg.WebPort))
	output, err := os.Create(filepath.Join(f.root.Dir, "r18-daemon-output"))
	if err != nil {
		t.Fatal(err)
	}
	child.Stdout, child.Stderr = output, output
	if err = child.Start(); err != nil {
		output.Close()
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- child.Wait() }()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_ = control.Shutdown(ctx, f.root)
		select {
		case <-done:
		case <-time.After(4 * time.Second):
			_ = child.Process.Kill()
			<-done
		}
		output.Close()
	})
	deadline := time.Now().Add(8 * time.Second)
	client := &http.Client{Timeout: time.Second}
	for time.Now().Before(deadline) {
		response, e := client.Get("http://127.0.0.1:" + strconv.Itoa(f.cfg.WebPort) + "/")
		if e == nil {
			response.Body.Close()
			if response.StatusCode == 200 {
				return
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	raw, _ := os.ReadFile(filepath.Join(f.root.Dir, "r18-daemon-output"))
	t.Fatalf("fixture daemon management unavailable: %s", raw)
}

func assertR18RefusedColdRepair(t *testing.T, f operatorRecoveryFixture) {
	t.Helper()
	got, err := os.ReadFile(f.global)
	if err != nil || !bytes.Equal(got, f.oldOwner) {
		t.Fatal("unconfirmed recovery changed fence", err)
	}
	_, _, writes := f.native()
	if len(writes) != 0 {
		t.Fatal("changed recovery proof authorized router writes", writes)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if version, err := control.Ping(ctx, f.root); err == nil {
		t.Fatal("unconfirmed recovery reached normal runtime", version)
	}
	if _, err = os.Stat(filepath.Join(f.root.Config(), reserve.TransactionJournalFile)); err != nil {
		t.Fatal("recovery journal lost", err)
	}
}

func TestR18ColdSwitchOwnerCannotBorrowModeJournal(t *testing.T) {
	testReserveDaemonRecoveryHook(t, "enable", func(f operatorRecoveryFixture) { startR18FixtureDaemon(t, f); assertR18RefusedColdRepair(t, f) }, nil, compat.ReserveSwitchAction)
}

func TestR18ColdRecoveryRechecksNativeBoundary(t *testing.T) {
	for _, kind := range []string{"owner-change", "journal-change"} {
		t.Run(kind, func(t *testing.T) {
			injected := false
			testReserveDaemonRecoveryHook(t, "enable", func(f operatorRecoveryFixture) {
				startR18FixtureDaemon(t, f)
				assertR18RefusedColdRepair(t, f)
				if !injected {
					t.Fatal("native boundary not reached")
				}
			}, func(root platform.Root) {
				if injected {
					return
				}
				injected = true
				path := filepath.Join(root.Run(), "global-operation.json")
				if kind == "journal-change" {
					path = filepath.Join(root.Config(), reserve.TransactionJournalFile)
				}
				raw, err := os.ReadFile(path)
				if err != nil {
					t.Error(err)
					return
				}
				if err = os.Rename(path, path+".owned-original"); err != nil {
					t.Error(err)
					return
				}
				if err = os.WriteFile(path, raw, 0600); err != nil {
					t.Error(err)
				}
			})
		})
	}
}

func prepareR18WorkerLayout(t *testing.T, f operatorRecoveryFixture) {
	t.Helper()
	dir := filepath.Join(f.root.Versions(), "3.5.10")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	program, err := os.ReadFile(os.Getenv("BRORAY_R17_BIN"))
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(dir, "broray"), program, 0755); err != nil {
		t.Fatal(err)
	}
	if err = os.Symlink(filepath.Join("versions", "3.5.10"), f.root.Current()); err != nil {
		t.Fatal(err)
	}
	if err = queuereceipts.InitializeFresh(f.root); err != nil {
		t.Fatal(err)
	}
}

func TestR18StoppedOperatorRepairsAndAdmitsNextRequest(t *testing.T) {
	testReserveDaemonRecoveryHook(t, "enable", func(f operatorRecoveryFixture) {
		prepareR18WorkerLayout(t, f)
		cfg := f.cfg
		makeDeps := func() *compat.Deps {
			return compat.NewDeps(context.Background(), app.New(f.root, cfg, log.New(io.Discard, "", 0)))
		}
		originalNonce := compat.RandHex(16)
		originalContext := "on:original-revision"
		d := makeDeps()
		d.Queue.Define(compat.ActionSpec{Name: compat.ReserveModeAction, Type: "server_operation", Priority: map[string]int{"USER": 1}})
		original, _, err := d.Queue.Submit(compat.ReserveModeAction, compat.ReserveOperationTarget, "USER", originalContext, originalNonce)
		if err != nil {
			t.Fatal(err)
		}
		plan, err := inspectOperatorRecovery(context.Background(), f.root)
		if err != nil {
			t.Fatal("plan", err)
		}
		second, err := inspectOperatorRecovery(context.Background(), f.root)
		if err != nil || second.Hash != plan.Hash {
			t.Fatal("unstable read-only plan", err)
		}
		nonce := compat.RandHex(16)
		if err = repairOperatorRecovery(f.root, plan.Hash, nonce, false); err != nil {
			t.Fatal("stopped typed repair", err)
		}
		if _, err = os.Stat(f.global); !os.IsNotExist(err) {
			t.Fatal("confirmed fence remains", err)
		}
		if _, err = os.Stat(filepath.Join(f.root.Config(), reserve.TransactionJournalFile)); !os.IsNotExist(err) {
			t.Fatal("confirmed journal remains", err)
		}
		config, err := os.ReadFile(f.root.XrayConfig())
		if err != nil || !bytes.Equal(config, f.oldConfig) {
			t.Fatal("configuration not restored", err)
		}
		prefs, err := os.ReadFile(filepath.Join(f.root.Data(), "config", "system", "server-reserve.json"))
		if err != nil || !bytes.Equal(prefs, f.oldPrefs) {
			t.Fatal("roster not restored", err)
		}
		d = makeDeps()
		receipt, ok := d.Queue.Lookup(nonce)
		if !ok || receipt.State != "completed" || receipt.WaitReason != "operator_recovery_finished" {
			t.Fatal("durable repair receipt absent", receipt)
		}
		old, ok := d.Queue.Lookup(originalNonce)
		if !ok || old.RequestID != original.RequestID || old.InputHash != original.InputHash || old.ErrorCode != "REQUEST_OUTCOME_UNCONFIRMED" {
			t.Fatal("original nonce history lost", old)
		}
		var originalRuns, otherRuns atomic.Int32
		d.Queue.Define(compat.ActionSpec{Name: compat.ReserveModeAction, Type: "server_operation", Priority: map[string]int{"USER": 1}, Stages: []compat.Stage{{Name: "apply", Global: true, Protected: true, Run: func(*compat.Task) error { originalRuns.Add(1); return errors.New("original action replayed") }}}})
		replayed, _, err := d.Queue.Submit(compat.ReserveModeAction, compat.ReserveOperationTarget, "USER", originalContext, originalNonce)
		if err != nil || replayed.State != "failed" {
			t.Fatal("original nonce was readmitted", err)
		}
		d.Queue.Define(compat.ActionSpec{Name: "fixture:next", Type: "server_operation", Priority: map[string]int{"USER": 1}, Stages: []compat.Stage{{Name: "apply", Global: true, Run: func(*compat.Task) error { otherRuns.Add(1); return nil }}}})
		nextNonce := compat.RandHex(16)
		next, _, err := d.Queue.Submit("fixture:next", "target", "USER", "", nextNonce)
		if err != nil {
			t.Fatal(err)
		}
		duplicate, _, err := d.Queue.Submit("fixture:next", "target", "USER", "", nextNonce)
		if err != nil || duplicate.RequestID != next.RequestID {
			t.Fatal("next nonce duplicated", err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() { d.Queue.Run(ctx); close(done) }()
		defer func() {
			cancel()
			select {
			case <-done:
			case <-time.After(2 * time.Second):
				t.Error("worker did not stop")
			}
		}()
		deadline := time.Now().Add(4 * time.Second)
		for time.Now().Before(deadline) {
			row, _ := d.Queue.Request(next.RequestID)
			if row != nil && row.State == "completed" {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		if otherRuns.Load() != 1 || originalRuns.Load() != 0 {
			t.Fatal("queue did not advance exactly once", otherRuns.Load(), originalRuns.Load())
		}
	}, nil)
}

func TestR18StaleOperatorPlanHasNoEffects(t *testing.T) {
	testReserveDaemonRecoveryHook(t, "enable", func(f operatorRecoveryFixture) {
		prepareR18WorkerLayout(t, f)
		plan, err := inspectOperatorRecovery(context.Background(), f.root)
		if err != nil {
			t.Fatal(err)
		}
		ledger := filepath.Join(f.root.State(), queuereceipts.File)
		before, err := os.ReadFile(ledger)
		if err != nil {
			t.Fatal(err)
		}
		if err = os.Rename(f.global, f.global+".original"); err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(f.global, f.oldOwner, 0600); err != nil {
			t.Fatal(err)
		}
		if err = repairOperatorRecovery(f.root, plan.Hash, compat.RandHex(16), false); err == nil {
			t.Fatal("stale plan adopted replacement inode")
		}
		after, err := os.ReadFile(ledger)
		if err != nil || !bytes.Equal(before, after) {
			t.Fatal("stale plan altered original receipts", err)
		}
		got, err := os.ReadFile(f.root.XrayConfig())
		if err != nil || !bytes.Equal(got, f.nextConfig) {
			t.Fatal("stale plan changed configuration", err)
		}
		_, _, writes := f.native()
		if len(writes) != 0 {
			t.Fatal("stale plan made native writes", writes)
		}
	}, nil)
}

func TestR18LegacyRepairFirstIsRefusedBeforeAnyStop(t *testing.T) {
	testReserveDaemonRecoveryHook(t, "enable", func(f operatorRecoveryFixture) {
		prepareR18WorkerLayout(t, f)
		legacy, err := os.ReadFile(os.Getenv("BRORAY_R16_BIN"))
		if err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(filepath.Join(f.root.Versions(), "3.5.10", "broray"), legacy, 0755); err != nil {
			t.Fatal(err)
		}
		plan, err := inspectOperatorRecovery(context.Background(), f.root)
		if err != nil {
			t.Fatal(err)
		}
		if err = repairOperatorRecovery(f.root, plan.Hash, compat.RandHex(16), true); err == nil || !strings.Contains(err.Error(), "RECOVERY_LEGACY_CODE_UPGRADE_REQUIRED") {
			t.Fatal("legacy unsafe order not refused", err)
		}
		owner, err := os.ReadFile(f.global)
		if err != nil || !bytes.Equal(owner, f.oldOwner) {
			t.Fatal("legacy refusal changed fence", err)
		}
		config, err := os.ReadFile(f.root.XrayConfig())
		if err != nil || !bytes.Equal(config, f.nextConfig) {
			t.Fatal("legacy refusal changed data", err)
		}
		_, _, writes := f.native()
		if len(writes) != 0 {
			t.Fatal("legacy refusal made native writes", writes)
		}
	}, nil)
}
