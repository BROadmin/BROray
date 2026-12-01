//go:build linux && !brorayfake

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/BROadmin/broray/internal/app"
	"github.com/BROadmin/broray/internal/compat"
	"github.com/BROadmin/broray/internal/control"
	"github.com/BROadmin/broray/internal/installer"
	"github.com/BROadmin/broray/modules/reserve"
)

func TestR19ConfirmsAlreadyRestoredExactR18WithoutReplaying(t *testing.T) {
	r16 := os.Getenv("BRORAY_R16_BIN")
	r18 := os.Getenv("BRORAY_R18_PRODUCTION_BIN")
	if r16 == "" || r18 == "" {
		t.Skip("requires exact released r16 and r18 executable fixtures")
	}
	old, err := os.ReadFile(r16)
	if err != nil {
		t.Fatal(err)
	}
	next, err := os.ReadFile(r18)
	if err != nil {
		t.Fatal(err)
	}
	oldVersion, oldRevision := app.Version, app.Revision
	app.Version, app.Revision = "3.5.10", "r18"
	t.Cleanup(func() { app.Version, app.Revision = oldVersion, oldRevision })
	testReserveDaemonRecoveryHook(t, "enable", func(f operatorRecoveryFixture) {
		t.Setenv("BRORAY_OPT", filepath.Join(t.TempDir(), "opt"))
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
		ctx, cancel := context.WithTimeout(context.Background(), 70*time.Second)
		defer cancel()
		exact, err := inspectOperatorRecovery(ctx, f.root)
		if err != nil {
			t.Fatal(err)
		}
		planFile := filepath.Join(f.root.Tmp(), "original-plan.json")
		copyFile := filepath.Join(f.root.Tmp(), "original-journal.json")
		raw, err := json.Marshal(exact)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(planFile, raw, 0600); err != nil {
			t.Fatal(err)
		}
		pending := filepath.Join(f.root.Config(), reserve.TransactionJournalFile)
		raw, err = os.ReadFile(pending)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(copyFile, raw, 0600); err != nil {
			t.Fatal(err)
		}
		nonce := compat.RandHex(16)
		if err := applyLegacyRecovery(ctx, f.root, testRecoveryChannel(t, next), exact.Hash, nonce, nil, io.Discard); err != nil {
			t.Fatal(err)
		}
		f.failReadAfterSave()
		child := exec.CommandContext(ctx, bin, "daemon")
		child.Env = append(os.Environ(), "BRORAY_ROOT="+f.root.Dir)
		if err := child.Start(); err != nil {
			t.Fatal(err)
		}
		exited := make(chan error, 1)
		go func() { exited <- child.Wait() }()
		t.Cleanup(func() {
			shutdown, done := context.WithTimeout(context.Background(), 2*time.Second)
			defer done()
			_ = control.Shutdown(shutdown, f.root)
			select {
			case <-exited:
			case <-time.After(5 * time.Second):
				t.Error("initial r18 fixture did not stop through stock control")
			}
		})
		end := time.Now().Add(20 * time.Second)
		for {
			status, err := readOperatorStatus(f.root, nonce)
			if err == nil && status["phase"] == "recovery_required" {
				break
			}
			if time.Now().After(end) {
				logs, _ := os.ReadFile(filepath.Join(f.root.Logs(), "brorayd.log"))
				t.Fatalf("r18 must reproduce the real terminal failure: %v %v %s", status, err, logs)
			}
			time.Sleep(100 * time.Millisecond)
		}
		running, saved, writes := f.native()
		if len(writes) != 2 || running != f.oldDescription || saved != f.oldDescription {
			t.Fatal("r18 failure did not leave the intended already-restored interface", len(writes))
		}
		runConfirm := func(nonce string, check bool) error {
			tool := os.Getenv("BRORAY_R19_RESCUE_BIN")
			if tool == "" {
				return confirmMaintenanceRollbackChecked(f.root, planFile, copyFile, nonce, compat.SHA256Hex(next), check)
			}
			mode := "--confirm"
			if check {
				mode = "--check"
			}
			cmd := exec.CommandContext(ctx, tool, "recovery", "confirm-rollback", "--plan-file", planFile, "--journal-file", copyFile, "--nonce", nonce, "--installed-sha", compat.SHA256Hex(next), mode)
			cmd.Env = append(os.Environ(), "BRORAY_ROOT="+f.root.Dir)
			cmd.Stderr, cmd.Stdout = os.Stderr, os.Stdout
			return cmd.Run()
		}
		if err := runConfirm(compat.RandHex(16), false); err == nil {
			t.Fatal("foreign nonce accepted")
		}
		if err := runConfirm(nonce, true); err != nil {
			t.Fatal("read-only preflight did not identify original exact proof", err)
		}
		preflight, err := readOperatorStatus(f.root, nonce)
		if err != nil || preflight["phase"] != "recovery_required" {
			t.Fatal("read-only preflight must not alter receipt", preflight, err)
		}
		if err := runConfirm(nonce, false); err != nil {
			logs, _ := os.ReadFile(filepath.Join(f.root.Logs(), "brorayd.log"))
			t.Fatalf("proved maintenance recovery failed: %v\n%s", err, logs)
		}
		status, err := readOperatorStatus(f.root, nonce)
		if err != nil || status["phase"] != "confirmed" || status["originalActionResubmitted"] != false {
			t.Fatal("original receipt not confirmed", status, err)
		}
		if err := runConfirm(nonce, false); err != nil {
			t.Fatal("terminal receipt observation should be idempotent", err)
		}
		update, err := installer.LoadJournal(f.root)
		if err != nil || update == nil || update.State != installer.JCommitted {
			t.Fatal("exact installed r18 must commit after normal readiness", update, err)
		}
		for _, path := range []string{pending, f.global} {
			if _, err := os.Lstat(path); !os.IsNotExist(err) {
				t.Fatal("exact owned fence remains", err)
			}
		}
		_, _, observed := f.native()
		if len(observed) != len(writes) {
			t.Fatal("confirmation replayed native commands")
		}
		if restored, err := os.ReadFile(f.root.XrayConfig()); err != nil || !bytes.Equal(restored, f.oldConfig) {
			t.Fatal("did not preserve previous exact configuration", err)
		}
		testQueueAfterLegacyRecovery(t, ctx, f.root, f.oldPrefs)
	}, nil)
}
