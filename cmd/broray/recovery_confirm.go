package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"log"
	"os"
	"path/filepath"
	"time"

	keeneticArea "github.com/BROadmin/broray/areas/keenetic"
	"github.com/BROadmin/broray/internal/app"
	"github.com/BROadmin/broray/internal/compat"
	"github.com/BROadmin/broray/internal/installer"
	"github.com/BROadmin/broray/internal/platform"
	"github.com/BROadmin/broray/modules/reserve"
)

func runConfirmMaintenanceRollback(root platform.Root, args []string) int {
	flags := flag.NewFlagSet("recovery confirm-rollback", flag.ContinueOnError)
	plan := flags.String("plan-file", "", "original operator plan JSON")
	record := flags.String("journal-file", "", "exact original reserve transaction JSON")
	nonce := flags.String("nonce", "", "original maintenance nonce")
	installed := flags.String("installed-sha", "", "verified SHA-256 of installed release")
	confirm := flags.Bool("confirm", false, "confirm the stopped rollback evidence")
	preflight := flags.Bool("check", false, "validate saved plans and current file identity without stopping BROray")
	if flags.Parse(args) != nil || len(flags.Args()) != 0 || *confirm == *preflight || !validRecoveryHex(*nonce, 32) ||
		!validRecoveryHex(*installed, 64) || !filepath.IsAbs(*plan) || !filepath.IsAbs(*record) {
		return 2
	}
	err := confirmMaintenanceRollbackChecked(root, *plan, *record, *nonce, *installed, *preflight)
	printJSON(map[string]any{"ok": err == nil, "error": errString(err), "preflight": *preflight, "originalActionResubmitted": false})
	return boolExit(err == nil)
}

func loadConfirmationInputs(planPath, journalPath string) (operatorPlan, reserve.TransactionRecord, map[string]operatorImage, error) {
	var plan operatorPlan
	var record reserve.TransactionRecord
	var raw bytes.Buffer
	if _, err := operatorProof(planPath, "saved-plan", 64<<10, &raw); err != nil {
		return plan, record, nil, err
	}
	if json.Unmarshal(raw.Bytes(), &plan) != nil || plan.SchemaVersion != 1 || !validRecoveryHex(plan.Hash, 64) ||
		len(plan.Images) != 8 || plan.ToolVersion != "3.5.10" || plan.ToolRevision != "r18" ||
		plan.CurrentTarget != "versions/3.5.10" {
		return plan, record, nil, errOperatorPlan
	}
	hash := plan.Hash
	plan.Hash = ""
	body, err := json.Marshal(plan)
	plan.Hash = hash
	if err != nil || compat.SHA256Hex(body) != hash {
		return plan, record, nil, errOperatorPlan
	}
	images := make(map[string]operatorImage, len(plan.Images))
	for _, image := range plan.Images {
		if _, exists := images[image.Name]; exists || !validRecoveryHex(image.SHA256, 64) {
			return plan, record, nil, errOperatorPlan
		}
		images[image.Name] = image
	}
	for _, name := range []string{"owner", "journal", "xray-config", "native-receipt", "preferences", "active-selection", "application-config", "installed-binary"} {
		if images[name].Name != name {
			return plan, record, nil, errOperatorPlan
		}
	}
	raw.Reset()
	copyImage, err := operatorProof(journalPath, "saved-journal", 4<<20, &raw)
	if err != nil || copyImage.SHA256 != images["journal"].SHA256 || json.Unmarshal(raw.Bytes(), &record) != nil ||
		record.ID != plan.JournalID || record.Phase != "prepared" {
		return plan, record, nil, errOperatorPlan
	}
	if err := (compat.ReserveRecoveryAuthority{Action: plan.Action, Check: func() error { return nil }}).ValidateIntent(record); err != nil {
		return plan, record, nil, err
	}
	return plan, record, images, nil
}

func confirmMaintenanceRollbackChecked(root platform.Root, planPath, journalPath, nonce, installed string, preflight bool) (result error) {
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Second)
	defer cancel()
	plan, record, images, err := loadConfirmationInputs(planPath, journalPath)
	if err != nil {
		return err
	}
	checkMaintenance := func() (*installer.Journal, error) {
		j, err := installer.LoadJournal(root)
		if err != nil || j == nil || j.Maintenance == nil || j.Maintenance.PlanHash != plan.Hash ||
			j.Maintenance.Nonce != nonce || j.Maintenance.Revision != plan.ToolRevision ||
			j.PreviousSHA256 != images["installed-binary"].SHA256 || j.StagedSHA256 != installed ||
			j.NewTarget != plan.CurrentTarget || j.PreviousTarget != plan.CurrentTarget ||
			(j.State != installer.JMaintenanceReady && j.State != installer.JCommitted) {
			return nil, errors.Join(errOperatorPlan, err)
		}
		slot := filepath.Join(root.Dir, plan.CurrentTarget)
		target, targetErr := os.Readlink(root.Current())
		current, currentErr := operatorProof(filepath.Join(slot, "broray"), "installed-binary", 128<<20)
		if targetErr != nil || currentErr != nil || target != plan.CurrentTarget || current.SHA256 != installed {
			return nil, errOperatorPlan
		}
		if j.State != installer.JCommitted {
			previous, err := operatorProof(filepath.Join(slot, "broray.old"), "installed-binary", 128<<20)
			if err != nil || previous != images["installed-binary"] {
				return nil, errOperatorPlan
			}
		}
		return j, nil
	}
	checkFiles := func() error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		got, err := operatorProof(root.ConfigFile(), "application-config", 1<<20)
		if err != nil || got != images["application-config"] {
			return errOperatorPlan
		}
		for _, file := range []struct {
			path string
			want reserve.TransactionImage
		}{
			{root.XrayConfig(), record.Previous.Config},
			{filepath.Join(root.Data(), "config", "system", "server-reserve.json"), record.Previous.Preferences},
			{filepath.Join(root.Data(), "config", "active-server"), record.Previous.Active},
		} {
			image, err := operatorProof(file.path, "previous", 4<<20)
			if err != nil || !file.want.Exists || image.SHA256 != file.want.SHA256 || compat.SHA256Hex(file.want.Data) != file.want.SHA256 {
				return errOperatorPlan
			}
		}
		return nil
	}
	paths := map[string]string{
		"owner":   filepath.Join(root.Run(), "global-operation.json"),
		"journal": filepath.Join(root.Config(), reserve.TransactionJournalFile),
	}
	checkOriginal := func(name string) (bool, error) {
		now, err := operatorProof(paths[name], name, 4<<20)
		if errors.Is(err, os.ErrNotExist) {
			// A missing parent, dangling symlink or a denied read is not absence.
			parent, dirErr := platform.OpenDirNoFollow(filepath.Dir(paths[name]))
			if dirErr != nil {
				return false, dirErr
			}
			_ = parent.Close()
			if _, err = os.Lstat(paths[name]); errors.Is(err, os.ErrNotExist) {
				return false, nil
			}
		}
		if err != nil || now != images[name] {
			return false, errOperatorPlan
		}
		return true, nil
	}
	j, err := checkMaintenance()
	if err != nil {
		return err
	}
	request, err := maintenanceReceipt(root, j.Maintenance)
	if err != nil || request.Action != plan.Action || request.WaitReason != "operator_recovery_finished" {
		return errOperatorPlan
	}
	if j.State == installer.JCommitted && request.State == "completed" {
		return nil
	}
	if request.State != "failed" && request.State != "completed" {
		return errOperatorPlan
	}
	if err := checkFiles(); err != nil {
		return err
	}
	for _, name := range []string{"owner", "journal"} {
		if _, err := checkOriginal(name); err != nil {
			return err
		}
	}
	if preflight {
		return nil
	}
	guard, stopped, err := stopOperatorDaemon(root, 35*time.Second)
	if err != nil {
		return err
	}
	defer func() {
		_ = guard.Release()
		if stopped || result == nil {
			if err := runOperatorStart(root); result == nil && err != nil {
				result = err
			}
		}
		if result == nil {
			commitCtx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			for {
				current, err := checkMaintenance()
				if err != nil {
					result = err
					return
				}
				if current.State == installer.JCommitted {
					return
				}
				select {
				case <-commitCtx.Done():
					result = fmtConfirmationPending
					return
				case <-time.After(200 * time.Millisecond):
				}
			}
		}
	}()
	start, err := checkMaintenance()
	if err != nil {
		return err
	}
	m, err := installer.OpenMaintenanceStartup(root, start, guard, plan.ToolRevision, installed)
	if err != nil {
		return err
	}
	defer m.Close()
	work, err := platform.TryLockNoFollow(filepath.Join(root.Run(), "operator-recovery.lock"))
	if err != nil {
		return err
	}
	defer work.Release()
	cfg, err := platform.LoadConfig(root)
	if err != nil {
		return err
	}
	a := app.New(root, cfg, log.New(os.Stderr, "confirm rollback: ", log.LstdFlags))
	d := compat.NewDeps(ctx, a)
	d.DaemonGuard = guard
	check := func() error {
		if !work.Owns(filepath.Join(root.Run(), "operator-recovery.lock")) {
			return errOperatorPlan
		}
		if err := m.Check(); err != nil {
			return err
		}
		return checkFiles()
	}
	verifyNative := func(ctx context.Context, transaction reserve.TransactionRecord, current []byte, extra func() error) error {
		return keeneticArea.VerifyRestoredReserveInterface(ctx, d, guard, transaction, current, func() error {
			if err := extra(); err != nil {
				return err
			}
			proof, err := operatorProof(filepath.Join(root.Data(), "config", "interface.json"), "native-receipt", 64<<10)
			if err != nil || proof.SHA256 != compat.SHA256Hex(current) || (proof.SHA256 != record.Receipt.SHA256 && proof != images["native-receipt"]) {
				return errOperatorPlan
			}
			return check()
		})
	}
	readOldReceipt := func() ([]byte, error) {
		var raw bytes.Buffer
		p := filepath.Join(root.Data(), "config", "interface.json")
		proof, err := operatorProof(p, "native-receipt", 64<<10, &raw)
		if err != nil || proof.SHA256 != record.Receipt.SHA256 {
			return nil, errOperatorPlan
		}
		return raw.Bytes(), nil
	}
	owner, err := checkOriginal("owner")
	if err != nil {
		return err
	}
	pending, err := checkOriginal("journal")
	if err != nil || pending && !owner {
		return errOperatorPlan
	}
	if owner {
		if err := d.Lock.ReconcileDaemonReserveChecked(root, guard, true, func(authority compat.ReserveRecoveryAuthority) error {
			if authority.Action != plan.Action {
				return errOperatorPlan
			}
			proveOwner := func() error {
				current, err := checkOriginal("owner")
				if err != nil || !current {
					return errOperatorPlan
				}
				return authority.Check()
			}
			if err := proveOwner(); err != nil {
				return err
			}
			if !pending {
				raw, err := readOldReceipt()
				if err != nil {
					return err
				}
				return verifyNative(compat.WithFence(ctx), record, raw, proveOwner)
			}
			if current, err := checkOriginal("journal"); err != nil || !current {
				return errOperatorPlan
			}
			return reserve.RecoverRequiredTransactionChecked(compat.WithFence(ctx), root, guard, reserve.RecoveryAuthority{
				Check: func() error {
					if err := proveOwner(); err != nil {
						return err
					}
					return check()
				},
				ValidateIntent: func(r reserve.TransactionRecord) error {
					if r.ID != record.ID || r.Phase != "prepared" {
						return errOperatorPlan
					}
					return authority.ValidateIntent(r)
				},
				Restore: verifyNative,
			})
		}); err != nil {
			return err
		}
	}
	pending, profile, err := reserve.PendingTransactions(ctx, root)
	if err != nil || pending || profile || reserve.CheckProbeWorkspaces(root) != nil || compat.CheckSourceSyncWorkspaces(root) != nil {
		return errOperatorPlan
	}
	raw, err := readOldReceipt()
	if err != nil {
		return err
	}
	if err := verifyNative(compat.WithFence(ctx), record, raw, check); err != nil {
		return err
	}
	return d.Queue.ConfirmOperatorRollback(ctx, plan.Action, plan.Hash, nonce)
}

var fmtConfirmationPending = errors.New("RECOVERY_MAINTENANCE_RUNTIME_UNCONFIRMED")
