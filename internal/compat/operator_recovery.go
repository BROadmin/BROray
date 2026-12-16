package compat

import (
	"context"
	"errors"
	"time"

	"github.com/BROadmin/broray/internal/platform"
)

const recoveryAdmission = "operator_recovery_admitted"
const recoveryClaimed = "operator_recovery_claimed"
const recoveryFinished = "operator_recovery_finished"
const recoveryLaunchFailed = "operator_recovery_launch_failed"

// ReadProtectedRequestReceipt performs no coordinator/journal initialization.
// In particular status inspection must not create data/state directories.
func ReadProtectedRequestReceipt(root platform.Root, nonce string) (*Request, bool, error) {
	if !nonceRe.MatchString(nonce) {
		return nil, false, &QueueError{"REQUEST_MISMATCH"}
	}
	store := newReserveReceiptStore(root)
	if store.err != nil {
		return nil, false, store.err
	}
	row := store.aliases[nonce]
	if row == nil {
		return nil, false, nil
	}
	copy := *row
	return &copy, true, nil
}

func recoveryContext(plan string) string { return "operator-recovery:v1:" + plan }
func recoveryInputHash(action, plan string) string {
	return SHA256Hex([]byte(action + "\n" + ReserveOperationTarget + "\nUSER\n" + recoveryContext(plan)))
}
func validRecoveryPlan(plan string) bool {
	return len(plan) == 64 && nonceRe.MatchString(plan[:32]) && nonceRe.MatchString(plan[32:])
}
func supportedOperatorRecovery(action string) bool {
	return action == ReserveModeAction || action == ReserveSelectAction || action == ReserveSwitchAction || action == SourceRefreshAction
}

// AdmitOperatorRecovery records a continuation, never an action to be queued.
// The existing receipt ABI, proof marker and bounded protected retention apply.
// A distinct context binds the repair nonce to its exact plan and domain action.
func (c *Coordinator) AdmitOperatorRecovery(action, plan, nonce string) (*Request, bool, error) {
	if !supportedOperatorRecovery(action) || !validRecoveryPlan(plan) || !nonceRe.MatchString(nonce) {
		return nil, false, &QueueError{"REQUEST_MISMATCH"}
	}
	if c.d.DaemonGuard == nil || !c.d.DaemonGuard.Owns(c.d.Root.DaemonLock()) {
		return nil, false, &QueueError{"RECOVERY_BLOCKED"}
	}
	if c.ReserveReceiptsRecoveryRequired() {
		return nil, false, &QueueError{"STATE_UNAVAILABLE"}
	}
	hash := recoveryInputHash(action, plan)
	c.mu.Lock()
	prior := c.byNonce[nonce]
	if prior == nil {
		prior = c.reserveReceipts.aliases[nonce]
	}
	if prior != nil {
		copy := *prior
		c.mu.Unlock()
		if copy.InputHash != hash || copy.Context != recoveryContext(plan) {
			return nil, false, &QueueError{"REQUEST_MISMATCH"}
		}
		return &copy, false, nil
	}
	c.mu.Unlock()
	// Do not take the global mutex while holding the receipt mutex: a domain
	// finalizer may consult coordinator state. Admission itself changes no domain.
	owner, held := c.d.Lock.Current()
	if !held || !owner.Pending || !owner.DaemonOwnedReserve || owner.Resumable || owner.DaemonOwnedXray || owner.DaemonOwnedPolicy || owner.Action != action || owner.Scope != "operations" || owner.BundleID != ReserveOperationTarget {
		return nil, false, &QueueError{"RECOVERY_BLOCKED"}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.reserveReceipts.err != nil {
		return nil, false, &QueueError{"STATE_UNAVAILABLE"}
	}
	prior = c.byNonce[nonce]
	if prior == nil {
		prior = c.reserveReceipts.aliases[nonce]
	}
	if prior != nil {
		if prior.InputHash != hash || prior.Context != recoveryContext(plan) {
			return nil, false, &QueueError{"REQUEST_MISMATCH"}
		}
		copy := *prior
		return &copy, false, nil
	}
	c.seq++
	now := time.Now().UTC()
	r := &Request{RequestID: "q-" + nonce, Nonce: nonce, Action: action, Target: ReserveOperationTarget, Source: "USER", Context: recoveryContext(plan), InputHash: hash, Priority: 1, Seq: c.seq,
		State: "failed", Stage: "finished", WaitReason: recoveryAdmission, ErrorCode: "RESERVE_TRANSACTION_RECOVERY_REQUIRED", Message: "Принято безопасное продолжение исходной транзакции; исходное действие повторно не запускается.", SubmittedAt: now, FinishedAt: now}
	if err := c.reserveReceipts.remember(r, nonce); err != nil {
		return nil, false, &QueueError{"STATE_UNAVAILABLE"}
	}
	c.byNonce[nonce] = r
	// Admission has already been durably saved. addReceiptLocked would
	// perform a second write whose failure its legacy caller ignores.
	c.receipts = append(c.receipts, r)
	if len(c.receipts) > receiptLimit {
		drop := c.receipts[0]
		c.receipts = c.receipts[1:]
		for n, x := range c.byNonce {
			if x == drop {
				delete(c.byNonce, n)
			}
		}
	}
	copy := *r
	return &copy, true, nil
}

// RecordOperatorRecoveryLaunchFailure is called only by the admission owner
// after process creation was refused. An admitted or claimed receipt alone
// does not prove that the process failed to start.
func (c *Coordinator) RecordOperatorRecoveryLaunchFailure(plan, nonce string) (*Request, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	r := c.byNonce[nonce]
	if c.reserveReceipts.err != nil || r == nil || r.Context != recoveryContext(plan) || r.WaitReason != recoveryAdmission {
		return nil, &QueueError{"STATE_UNAVAILABLE"}
	}
	before := *r
	r.WaitReason = recoveryLaunchFailed
	r.ErrorCode = "RECOVERY_WORKER_NOT_STARTED"
	r.Message = "Рабочий процесс восстановления не запустился. Перечитайте план."
	r.FinishedAt = time.Now().UTC()
	if err := c.reserveReceipts.remember(r, nonce); err != nil {
		*r = before
		return nil, &QueueError{"STATE_UNAVAILABLE"}
	}
	failed := *r
	return &failed, nil
}

// ContinueOperatorRecovery is used only by the stopped worker retaining the
// exact daemon guard. The claimed phase is durable before invoking domain
// recovery. A restart or a lost response never authorizes a second invocation.
func (c *Coordinator) ContinueOperatorRecovery(ctx context.Context, action, plan, nonce string, run func(context.Context) error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if run == nil || !supportedOperatorRecovery(action) || !validRecoveryPlan(plan) || !nonceRe.MatchString(nonce) || c.d.DaemonGuard == nil || !c.d.DaemonGuard.Owns(c.d.Root.DaemonLock()) {
		return &QueueError{"RECOVERY_BLOCKED"}
	}
	c.mu.Lock()
	r := c.byNonce[nonce]
	if c.reserveReceipts.err != nil || r == nil || r.InputHash != recoveryInputHash(action, plan) || r.Context != recoveryContext(plan) {
		c.mu.Unlock()
		return &QueueError{"STATE_UNAVAILABLE"}
	}
	if r.WaitReason != recoveryAdmission {
		c.mu.Unlock()
		return &QueueError{"REQUEST_OUTCOME_UNCONFIRMED"}
	}
	r.WaitReason = recoveryClaimed
	r.Message = "Выполняется проверяемое восстановление исходной транзакции."
	if err := c.reserveReceipts.remember(r, nonce); err != nil {
		c.mu.Unlock()
		return &QueueError{"STATE_UNAVAILABLE"}
	}
	c.mu.Unlock()
	err := run(ctx)
	if err == nil {
		_, held := c.d.Lock.Current()
		if held || c.d.Lock.Ambiguous() {
			err = ErrReserveTransactionPending
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	r.FinishedAt = time.Now().UTC()
	r.WaitReason = recoveryFinished
	if err == nil {
		r.State, r.ErrorCode, r.Message = "completed", "", "Восстановление исходной транзакции подтверждено."
	} else {
		r.State, r.ErrorCode, r.Message = "failed", "RESERVE_TRANSACTION_RECOVERY_REQUIRED", "Восстановление не подтверждено; сохранены защитные данные."
	}
	if persistErr := c.reserveReceipts.remember(r, nonce); persistErr != nil {
		return errors.Join(err, persistErr)
	}
	return err
}

// ConfirmOperatorRollback records an externally reverified rollback. The
// stopped maintenance operator supplies an exact, read-only native proof and
// finishes the corresponding transaction before calling this method.
func (c *Coordinator) ConfirmOperatorRollback(ctx context.Context, action, plan, nonce string) error {
	if ctx.Err() != nil || action == SourceRefreshAction || !supportedOperatorRecovery(action) || !validRecoveryPlan(plan) || !nonceRe.MatchString(nonce) ||
		c.d.DaemonGuard == nil || !c.d.DaemonGuard.Owns(c.d.Root.DaemonLock()) {
		return &QueueError{"RECOVERY_BLOCKED"}
	}
	if _, held := c.d.Lock.Current(); held || c.d.Lock.Ambiguous() || c.d.Lock.Busy() {
		return &QueueError{"RECOVERY_BLOCKED"}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	r := c.byNonce[nonce]
	if c.reserveReceipts.err != nil || r == nil || r.InputHash != recoveryInputHash(action, plan) ||
		r.Context != recoveryContext(plan) || r.WaitReason != recoveryFinished ||
		!c.d.DaemonGuard.Owns(c.d.Root.DaemonLock()) || ctx.Err() != nil {
		return &QueueError{"REQUEST_OUTCOME_UNCONFIRMED"}
	}
	if r.State == "completed" {
		return nil
	}
	if r.State != "failed" || r.ErrorCode != "RESERVE_TRANSACTION_RECOVERY_REQUIRED" {
		return &QueueError{"REQUEST_OUTCOME_UNCONFIRMED"}
	}
	previous := *r
	r.State, r.ErrorCode, r.FinishedAt = "completed", "", time.Now().UTC()
	r.Message = "Ранее выполненный откат проверен и подтверждён без повторного запуска исходной операции."
	if err := c.reserveReceipts.remember(r, nonce); err != nil {
		*r = previous
		return err
	}
	return nil
}
