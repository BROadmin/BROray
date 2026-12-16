package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"

	"github.com/BROadmin/broray/areas/subscriptions"
	"github.com/BROadmin/broray/internal/app"
	"github.com/BROadmin/broray/internal/compat"
	"github.com/BROadmin/broray/internal/platform"
	"github.com/BROadmin/broray/internal/queuereceipts"
	"github.com/BROadmin/broray/internal/update"
	"github.com/BROadmin/broray/modules/reserve"
)

func inspectSourceRefreshOperatorPlan(ctx context.Context, root platform.Root, plan operatorPlan, holder compat.Holder, owner operatorImage) (operatorPlan, error) {
	fail := func(code string) (operatorPlan, error) {
		return operatorPlan{}, &subscriptions.SourceRefreshRecoveryError{Code: code}
	}
	if !validOperatorRecoveryOwner(holder) {
		return fail("REFRESH_OWNER_UNCONFIRMED")
	}
	if err := ordinaryRecoveryAllowed(root); err != nil {
		return fail("UPDATE_STATE_UNCONFIRMED")
	}
	selection, profile, err := reserve.PendingTransactions(ctx, root)
	if err != nil {
		return fail("NATIVE_JOURNAL_UNREADABLE")
	}
	if selection || profile {
		return fail("NATIVE_TRANSACTION_PRESENT")
	}
	if reserve.CheckProbeWorkspaces(root) != nil {
		return fail("PROBE_WORKSPACE_UNCONFIRMED")
	}
	proof, err := subscriptions.InspectSourceRefreshRecovery(&compat.Deps{Root: root}, holder.StartedAt)
	if err != nil {
		return operatorPlan{}, err
	}
	target, err := os.Readlink(root.Current())
	version := filepath.Base(target)
	if err != nil || !update.ValidVersion(version) || target != filepath.Join("versions", version) {
		return fail("INSTALLED_SLOT_UNCONFIRMED")
	}
	plan.currentPath = filepath.Join(root.Dir, target, "broray")
	binary, err := operatorProof(plan.currentPath, "installed-binary", 128<<20)
	if err != nil {
		return fail("INSTALLED_BINARY_UNCONFIRMED")
	}
	cfg, err := operatorProof(root.ConfigFile(), "application-config", 1<<20)
	if err != nil {
		return fail("APPLICATION_CONFIG_UNCONFIRMED")
	}
	receipts, err := queuereceipts.Inspect(root)
	if err != nil || !receipts.Exists || receipts.Unchanged() != nil {
		return fail("REQUEST_RECEIPTS_UNCONFIRMED")
	}
	if err := checkSourceRefreshOperatorOwner(root, owner); err != nil {
		return operatorPlan{}, err
	}
	plan.Action, plan.CurrentTarget = holder.Action, target
	plan.SourceRefresh, plan.currentSHA = &proof, binary.SHA256
	plan.Images = []operatorImage{owner, binary, cfg}
	return hashOperatorPlan(plan)
}

func checkSourceRefreshOperatorOwner(root platform.Root, expected operatorImage) error {
	actual, err := operatorProof(filepath.Join(root.Run(), "global-operation.json"), "owner", 64<<10)
	if err != nil || actual != expected {
		return &subscriptions.SourceRefreshRecoveryError{Code: "REFRESH_OWNER_CHANGED"}
	}
	return nil
}

func continueStoppedSourceRefresh(ctx context.Context, d *compat.Deps, worker *platform.Lock, plan operatorPlan) error {
	expectedOwner := plan.Images[0]
	if err := checkSourceRefreshOperatorOwner(d.Root, expectedOwner); err != nil {
		return err
	}
	proof := *plan.SourceRefresh
	called := false
	recover := func(authority compat.ReserveRecoveryAuthority) error {
		called = true
		check := authority.Check
		authority.Check = func() error {
			if !worker.Owns(filepath.Join(d.Root.Run(), "operator-recovery.lock")) {
				return errOperatorPlan
			}
			if err := checkSourceRefreshOperatorOwner(d.Root, expectedOwner); err != nil {
				return err
			}
			return check()
		}
		if reserve.CheckProbeWorkspaces(d.Root) != nil {
			return &subscriptions.SourceRefreshRecoveryError{Code: "PROBE_WORKSPACE_UNCONFIRMED"}
		}
		return subscriptions.RecoverSourceRefresh(compat.WithFence(ctx), d, d.DaemonGuard, authority, proof.MarkerPending, proof)
	}
	if proof.MarkerPending {
		return d.Lock.ReconcileDaemonSourceCatalog(d.Root, d.DaemonGuard, recover)
	}
	if err := d.Lock.ReconcileDaemonReserveChecked(d.Root, d.DaemonGuard, false, recover); err != nil {
		return err
	}
	if !called {
		return &subscriptions.SourceRefreshRecoveryError{Code: "REFRESH_OWNER_CHANGED"}
	}
	return nil
}

// sourceRefreshDiagnostic is allowlisted. It uses the same inspector as the
// operator worker and exposes neither proof fingerprints nor private inputs.
func sourceRefreshDiagnostic(ctx context.Context, root platform.Root, attempt error) map[string]any {
	holder, owner, err := readOperatorRecoveryOwner(root)
	var failed *subscriptions.SourceRefreshRecoveryError
	if holder.Action != compat.SourceRefreshAction && !errors.As(attempt, &failed) {
		return nil
	}
	result := map[string]any{"action": compat.SourceRefreshAction, "repairAvailable": false}
	if attempt != nil {
		result["lastAttemptCode"] = "RECOVERY_ATTEMPT_UNCONFIRMED"
		if errors.As(attempt, &failed) {
			result["lastAttemptCode"] = failed.Code
			if failed.PreparedCode != "" {
				result["lastPreparedCode"] = failed.PreparedCode
			}
		}
	}
	if err != nil {
		result["reasonCode"] = "REFRESH_OWNER_UNCONFIRMED"
		return result
	}
	base := operatorPlan{SchemaVersion: 1, ToolVersion: app.Version, ToolRevision: app.Revision}
	plan, err := inspectSourceRefreshOperatorPlan(ctx, root, base, holder, owner)
	if err == nil {
		result["repairAvailable"] = true
		result["method"] = plan.SourceRefresh.Method
		return result
	}
	result["reasonCode"] = "RECOVERY_PLAN_UNCONFIRMED"
	if errors.As(err, &failed) {
		result["reasonCode"] = failed.Code
		if failed.PreparedCode != "" {
			result["preparedCode"] = failed.PreparedCode
		}
	}
	return result
}
