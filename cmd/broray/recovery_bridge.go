package main

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/BROadmin/broray/areas/subscriptions"
	"github.com/BROadmin/broray/internal/compat"
	"github.com/BROadmin/broray/internal/installer"
	"github.com/BROadmin/broray/internal/platform"
	"golang.org/x/sys/unix"
)

func operatorReceiptView(request *compat.Request) map[string]any {
	phase, terminal := "outcome_unconfirmed", true
	switch request.WaitReason {
	case "operator_recovery_admitted":
		phase, terminal = "admitted", false
	case "operator_recovery_claimed":
		phase, terminal = "execution_unconfirmed", false
	case "operator_recovery_launch_failed":
		phase = "worker_not_started"
	case "operator_recovery_finished":
		if request.State == "completed" {
			phase = "confirmed"
		} else {
			phase = "recovery_required"
		}
	}
	return map[string]any{"nonce": request.Nonce, "requestId": request.RequestID, "phase": phase, "terminal": terminal, "operationConfirmed": phase == "confirmed", "originalActionResubmitted": false}
}

func readOperatorStatus(root platform.Root, nonce string) (map[string]any, error) {
	request, found, err := compat.ReadProtectedRequestReceipt(root, nonce)
	if err != nil {
		return nil, &compat.QueueError{Code: "STATE_UNAVAILABLE"}
	}
	if !found {
		return nil, &compat.QueueError{Code: "REQUEST_UNCONFIRMED"}
	}
	if !strings.HasPrefix(request.Context, "operator-recovery:v1:") {
		return nil, &compat.QueueError{Code: "REQUEST_MISMATCH"}
	}
	return operatorReceiptView(request), nil
}

func configureOperatorRecovery(d *compat.Deps) {
	d.OperatorRecovery = &compat.OperatorRecoveryHooks{
		Plan: func() (map[string]any, error) {
			if err := ordinaryRecoveryAllowed(d.Root); err != nil {
				return nil, err
			}
			ctx, cancel := context.WithTimeout(d.Ctx, 15*time.Second)
			defer cancel()
			plan, err := inspectOperatorRecovery(ctx, d.Root)
			if err != nil {
				return nil, err
			}
			return map[string]any{"planHash": plan.Hash, "action": plan.Action, "requiresInterruption": true}, nil
		},
		Start:  func(nonce, plan string) (map[string]any, error) { return spawnOperatorRecovery(d, nonce, plan) },
		Status: func(nonce string) (map[string]any, error) { return readOperatorStatus(d.Root, nonce) },
		SourceRefreshDiagnostic: func(ctx context.Context) map[string]any {
			owner, held := d.Lock.Current()
			if !held || !owner.Pending || owner.Action != compat.SourceRefreshAction {
				return nil
			}
			return sourceRefreshDiagnostic(ctx, d.Root, nil)
		},
	}
	compat.InstallOperatorRecoveryAPI(d)
}

func ordinaryRecoveryAllowed(root platform.Root) error {
	j, err := installer.LoadJournal(root)
	if err != nil {
		return &compat.QueueError{Code: "STATE_UNAVAILABLE"}
	}
	if j != nil && j.Maintenance != nil && !j.Terminal() {
		return &compat.QueueError{Code: "UPDATE_MAINTENANCE_RECOVERY_REQUIRED"}
	}
	return nil
}

func spawnOperatorRecovery(d *compat.Deps, nonce, expected string) (map[string]any, error) {
	if !validRecoveryHex(nonce, 32) || !validRecoveryHex(expected, 64) {
		return nil, &compat.QueueError{Code: "REQUEST_MISMATCH"}
	}
	prior, found, err := compat.ReadProtectedRequestReceipt(d.Root, nonce)
	if err != nil {
		return nil, &compat.QueueError{Code: "STATE_UNAVAILABLE"}
	}
	if found {
		if prior.Context != "operator-recovery:v1:"+expected {
			return nil, &compat.QueueError{Code: "REQUEST_MISMATCH"}
		}
		return operatorReceiptView(prior), nil
	}
	if err := ordinaryRecoveryAllowed(d.Root); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(d.Ctx, 15*time.Second)
	defer cancel()
	plan, err := inspectOperatorRecovery(ctx, d.Root)
	if err != nil || plan.Hash != expected {
		// This explicit refusal is produced strictly before admission. A
		// previously admitted nonce still requires ordinary receipt handling.
		var sourceFailure *subscriptions.SourceRefreshRecoveryError
		if err == nil || errors.As(err, &sourceFailure) {
			return nil, &compat.QueueError{Code: "RECOVERY_PLAN_NOT_ADMITTED"}
		}
		return nil, &compat.QueueError{Code: "RECOVERY_BLOCKED"}
	}
	request, admitted, err := d.Queue.AdmitOperatorRecovery(plan.Action, expected, nonce)
	if err != nil {
		return nil, err
	}
	if !admitted {
		return operatorReceiptView(request), nil
	}
	if err := launchOperatorRecovery(d, nonce, expected); err != nil {
		d.Log.Printf("operator recovery worker %s: %v", nonce, err)
		failed, err := d.Queue.RecordOperatorRecoveryLaunchFailure(expected, nonce)
		if err != nil {
			return nil, err
		}
		return operatorReceiptView(failed), nil
	}
	return operatorReceiptView(request), nil
}

func launchOperatorRecovery(d *compat.Deps, nonce, expected string) error {
	if d.Ctx.Err() != nil || d.DaemonGuard == nil || !d.DaemonGuard.Owns(d.Root.DaemonLock()) {
		return &compat.QueueError{Code: "RECOVERY_BLOCKED"}
	}
	// Execute the running verified image by inherited FD, even if its path
	// is replaced after admission. This is a separate session, not a child
	// attached to the request or the operator's terminal.
	self, err := os.Open("/proc/self/exe")
	if err != nil {
		return err
	}
	defer self.Close()
	logs, err := platform.OpenDirNoFollow(d.Root.Logs())
	if err != nil {
		return err
	}
	defer logs.Close()
	fd, err := unix.Openat(int(logs.Fd()), "operator-recovery-"+nonce+".log", unix.O_WRONLY|unix.O_CREAT|unix.O_APPEND|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0600)
	if err != nil {
		return err
	}
	output := os.NewFile(uintptr(fd), filepath.Join(d.Root.Logs(), "operator-recovery-"+nonce+".log"))
	defer output.Close()
	info, err := output.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return errors.New("RECOVERY_LOG_UNCONFIRMED")
	}
	command := exec.Command("/proc/self/fd/3", "recovery", "repair", "--plan", expected, "--nonce", nonce, "--confirm", "--restart")
	command.ExtraFiles = []*os.File{self}
	command.Env = append(os.Environ(), "BRORAY_ROOT="+d.Root.Dir)
	command.Dir = "/"
	command.Stdout, command.Stderr = output, output
	command.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err = command.Start(); err != nil {
		return err
	}
	go func() { _ = command.Wait() }()
	return nil
}
