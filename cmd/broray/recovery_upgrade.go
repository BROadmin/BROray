package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/BROadmin/broray/internal/app"
	"github.com/BROadmin/broray/internal/compat"
	"github.com/BROadmin/broray/internal/control"
	"github.com/BROadmin/broray/internal/installer"
	"github.com/BROadmin/broray/internal/installstats"
	"github.com/BROadmin/broray/internal/platform"
	"github.com/BROadmin/broray/internal/update"
	"github.com/BROadmin/broray/modules/reserve"
)

func legacyMaintenancePlan(ctx context.Context, root platform.Root, expected string) (operatorPlan, error) {
	plan, err := inspectOperatorRecovery(ctx, root)
	if err != nil || plan.Hash != expected {
		return operatorPlan{}, errors.Join(errOperatorPlan, err)
	}
	abi, err := installer.RecoveryReceiptABI(plan.currentPath, plan.currentSHA)
	if err != nil || abi != 0 {
		return operatorPlan{}, errors.New("RECOVERY_GENUINE_LEGACY_BUILD_REQUIRED")
	}
	return plan, nil
}

func legacyMaintenanceInstaller(root platform.Root, expected, nonce string) *installer.MaintenanceApplyOptions {
	return &installer.MaintenanceApplyOptions{
		Binding: installer.MaintenanceBinding{PlanHash: expected, Nonce: nonce, Revision: app.Revision},
		Check: func() error {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			_, err := legacyMaintenancePlan(ctx, root, expected)
			return err
		},
		Admit: func(guard *platform.Lock) error {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			if !guard.Owns(root.DaemonLock()) {
				return errOperatorPlan
			}
			plan, err := legacyMaintenancePlan(ctx, root, expected)
			if err != nil {
				return err
			}
			cfg, err := platform.LoadConfig(root)
			if err != nil {
				return err
			}
			d := compat.NewDeps(ctx, app.New(root, cfg, log.New(os.Stderr, "recovery installer: ", log.LstdFlags)))
			d.DaemonGuard = guard
			_, _, err = d.Queue.AdmitOperatorRecovery(plan.Action, expected, nonce)
			return err
		},
	}
}

func maintenanceReceipt(root platform.Root, binding *installer.MaintenanceBinding) (*compat.Request, error) {
	request, found, err := compat.ReadProtectedRequestReceipt(root, binding.Nonce)
	if err != nil || !found || request.Context != "operator-recovery:v1:"+binding.PlanHash {
		return nil, errors.New("RECOVERY_MAINTENANCE_RECEIPT_UNCONFIRMED")
	}
	return request, nil
}

func continueLegacyMaintenance(d *compat.Deps, startup *installer.MaintenanceStartup) error {
	binding := startup.Journal.Maintenance
	request, err := maintenanceReceipt(d.Root, binding)
	if err != nil {
		return err
	}
	switch operatorReceiptView(request)["phase"] {
	case "confirmed":
		// A crash after the protected receipt was persisted must not run the
		// action again. The installed binary and update journal are still pinned.
	case "admitted":
		ctx, cancel := context.WithTimeout(d.Ctx, 75*time.Second)
		defer cancel()
		plan, err := inspectOperatorRecoveryImage(ctx, d.Root, true)
		if err != nil || plan.Hash != binding.PlanHash || plan.Action != request.Action ||
			plan.currentPath != startup.PreviousBinary || plan.currentSHA != startup.Journal.PreviousSHA256 {
			return errors.Join(errOperatorPlan, err)
		}
		worker, err := platform.TryLockNoFollow(filepath.Join(d.Root.Run(), "operator-recovery.lock"))
		if err != nil {
			return err
		}
		defer worker.Release()
		if err := startup.Check(); err != nil {
			return err
		}
		if err := d.Queue.ContinueOperatorRecovery(ctx, plan.Action, binding.PlanHash, binding.Nonce, func(ctx context.Context) error {
			return continueStoppedOperatorRecovery(ctx, d, worker, startup.Check)
		}); err != nil {
			return err
		}
	default:
		return errors.New("RECOVERY_MAINTENANCE_PREVIOUS_OUTCOME_UNCONFIRMED")
	}
	pending, err := reserve.TransactionPending(d.Ctx, d.Root)
	if _, held := d.Lock.Current(); held || d.Lock.Ambiguous() || pending || err != nil {
		return errors.Join(compat.ErrReserveTransactionPending, err)
	}
	return startup.Check()
}

func finalizeLegacyMaintenance(ctx context.Context, root platform.Root, startup *installer.MaintenanceStartup) error {
	return startup.Commit(func() error {
		request, err := maintenanceReceipt(root, startup.Journal.Maintenance)
		if err != nil || operatorReceiptView(request)["phase"] != "confirmed" {
			return errors.Join(errOperatorPlan, err)
		}
		probe, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		seen, err := control.ObserveBuild(probe, root, startup.Journal.StagedSHA256)
		if err != nil || seen.SHA256 != startup.Journal.StagedSHA256 || seen.Revision != startup.Journal.Maintenance.Revision ||
			seen.Version != startup.Journal.To || seen.Architecture != update.Platform() {
			return errors.Join(errors.New("RECOVERY_MAINTENANCE_RUNTIME_UNCONFIRMED"), err)
		}
		return nil
	})
}

func openLegacyMaintenance(root platform.Root, j *installer.Journal, guard *platform.Lock) (*installer.MaintenanceStartup, error) {
	digest, err := installstats.ExecutableDigest("/proc/self/exe")
	if err != nil || app.Version != j.To {
		return nil, errors.Join(errOperatorPlan, err)
	}
	return installer.OpenMaintenanceStartup(root, j, guard, app.Revision, digest)
}

func applyLegacyRecovery(ctx context.Context, root platform.Root, source update.Source, expected, nonce string, fetcher *update.Fetcher, progress io.Writer) error {
	plan, err := legacyMaintenancePlan(ctx, root, expected)
	if err != nil {
		return err
	}
	if filepath.Base(plan.CurrentTarget) != app.Version {
		return errors.New("RECOVERY_SAME_VERSION_MAINTENANCE_REQUIRED")
	}
	return update.Apply(ctx, update.ApplyOptions{
		Root: root, Source: source, Current: app.Version, Reinstall: true,
		OperationID: "recovery-" + nonce, Progress: update.NewEmitter(progress, "launcher"), Stderr: os.Stderr, Fetcher: fetcher,
		Recovery: &update.RecoveryInstall{PlanHash: expected, Nonce: nonce, Revision: app.Revision},
	})
}

func runLegacyRecoveryUpgrade(root platform.Root, args []string) int {
	flags := flag.NewFlagSet("recovery upgrade", flag.ContinueOnError)
	plan := flags.String("plan", "", "exact legacy recovery plan hash")
	nonce := flags.String("nonce", "", "recovery request nonce")
	channel := flags.String("channel", "", "signed channel (default: configured channel)")
	confirmed := flags.Bool("confirm", false, "allow a controlled service interruption")
	if flags.Parse(args) != nil || flags.NArg() != 0 || !*confirmed || !validRecoveryHex(*plan, 64) || !validRecoveryHex(*nonce, 32) {
		return 2
	}
	err := upgradeWithRecovery(root, *channel, *plan, *nonce)
	printJSON(map[string]any{"ok": err == nil, "error": errString(err)})
	return boolExit(err == nil)
}

func upgradeWithRecovery(root platform.Root, channel, expected, nonce string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Minute)
	defer cancel()
	cfg, err := platform.LoadConfig(root)
	if err != nil {
		return err
	}
	source, err := update.SourceFrom(cfg, channel)
	if err != nil {
		return err
	}
	j, err := installer.LoadJournal(root)
	if err != nil {
		return err
	}
	if j == nil || j.Maintenance == nil {
		if err := applyLegacyRecovery(ctx, root, source, expected, nonce, nil, os.Stdout); err != nil {
			return err
		}
		j, err = installer.LoadJournal(root)
		if err != nil {
			return err
		}
	}
	if j == nil || j.Maintenance == nil || j.Maintenance.PlanHash != expected || j.Maintenance.Nonce != nonce ||
		j.Maintenance.Revision != app.Revision || j.To != app.Version {
		return errOperatorPlan
	}
	if j.State == installer.JCommitted {
		request, err := maintenanceReceipt(root, j.Maintenance)
		if err == nil && operatorReceiptView(request)["phase"] == "confirmed" {
			return nil
		}
		return errors.Join(errOperatorPlan, err)
	}
	outcome, err := installer.Recover(installer.ApplyOptions{Root: root})
	if err != nil || outcome != installer.RecoverMaintenanceReady {
		return errors.Join(errOperatorPlan, err)
	}
	// Both updater locks have been released. The installed daemon takes its
	// normal guard and revalidates the same plan before a domain write.
	bin := filepath.Join(root.Current(), "broray")
	info, err := operatorProof(filepath.Join(root.Dir, j.NewTarget, "broray"), "installed-binary", 128<<20)
	target, linkErr := os.Readlink(root.Current())
	if err != nil || linkErr != nil || target != j.NewTarget || info.SHA256 != j.StagedSHA256 {
		return errors.Join(errOperatorPlan, err, linkErr)
	}
	command := exec.CommandContext(ctx, bin, "start")
	command.Env = append(os.Environ(), "BRORAY_ROOT="+root.Dir)
	command.Stdout, command.Stderr = os.Stderr, os.Stderr
	startErr := command.Run()
	timer := time.NewTimer(105 * time.Second)
	defer timer.Stop()
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		current, err := installer.LoadJournal(root)
		if err != nil || current == nil || current.Maintenance == nil || *current.Maintenance != *j.Maintenance {
			return errors.Join(errOperatorPlan, err)
		}
		if current.State == installer.JCommitted {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
			return errors.Join(fmt.Errorf("RECOVERY_MAINTENANCE_UNCONFIRMED: %s", current.State), startErr)
		case <-ticker.C:
		}
	}
}
