package servers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/BROadmin/broray/internal/compat"
	"github.com/BROadmin/broray/modules/reserve"
	"github.com/BROadmin/broray/modules/xray"
)

var errReserveTransactionPending = compat.ErrReserveTransactionPending
var errReserveSwitchRolledBack = errors.New("RESERVE_SWITCH_ROLLED_BACK")

// A complete read on both sides of the listener proof took 21.06 s on
// KN-1811. Allow two slow running-config reads without lengthening the
// socket bind wait or the queue's overall deadline. Rollback needs both
// a pre-replacement ownership proof and a post-replacement live proof.
const (
	reserveSwitchConfirmTimeout  = 40 * time.Second
	reserveSwitchRollbackTimeout = 2*reserveSwitchConfirmTimeout + 20*time.Second
	reserveSwitchRecoveryTimeout = reserveSwitchConfirmTimeout + 10*time.Second
)

// The queue integration must retain its global/daemon-owned reserve fence on
// errReserveTransactionPending. A verified live rollback may release the fence;
// otherwise cold recovery restores these images before any area starts.
func (s *svc) switchReserve(ctx context.Context, m *reserveMonitor, result reserveMonitorResult) (retErr error) {
	if m == nil || !s.reserveRuntimeFence(ctx) || !m.mu.TryLock() {
		return errReserveRuntime
	}
	defer m.mu.Unlock()
	if m.owner != s || m.blocked || result.Intent == nil || m.state.Pending == nil || *result.Intent != *m.state.Pending {
		return errReserveRuntime
	}
	if pending, err := reserve.TransactionPending(ctx, s.d.Root); err != nil || pending {
		return errors.Join(errReserveTransactionPending, err)
	}
	intent, guard := *result.Intent, result.Guard
	if intent.Token == 0 || intent.From == intent.To || intent.From != m.state.ActiveID || intent.ActiveIdentity != m.state.ActiveIdentity ||
		guard.identity != intent.ActiveIdentity || guard.plan.node.ID != intent.From {
		return errReserveRuntime
	}
	previous := m.binding
	if intent.Reason == "active-failed" || intent.Reason == "auto-choice" {
		previous = m.lastFailure
	} else if intent.Reason != "primary-recovered" && intent.Reason != "roster-recovered" {
		return errReserveRuntime
	}
	if previous == nil || previous.process != guard.process || previous.snapshot != guard.snapshot || previous.identity != guard.identity ||
		previous.proofIdentity != guard.proofIdentity || !sameReservePlan(previous.plan, guard.plan) {
		return errReserveRuntime
	}
	prefs, err := readReservePreferences(s.d)
	if err != nil || !prefs.Enabled || !prefs.Configured {
		return errReserveRuntime
	}
	plans := map[string]reserveRuntimePlan{}
	authority := ""
	for _, id := range append([]string{prefs.PrimaryServerID}, prefs.BackupServerIDs...) {
		plan, err := s.prepareReserveRuntime(ctx, id, guard.plan.endpoint)
		if err != nil || plan.revision != prefs.Revision {
			return errReserveRuntime
		}
		plans[id] = plan
		authority += id + "\x00" + plan.revision + plan.recordSHA + plan.settingsSHA + plan.configSHA
	}
	if !reserveRosterContains(prefs, intent.From) {
		plan, err := s.prepareReserveRuntime(ctx, intent.From, guard.plan.endpoint)
		if err != nil {
			return err
		}
		plans[intent.From] = plan
	}
	autoPolicyCurrent := func() bool {
		if intent.Reason != "auto-choice" {
			return result.AutoConfigSHA == ""
		}
		h, err := fileSHA256(autoSwitchFile(s.d))
		return err == nil && h == result.AutoConfigSHA
	}
	if intent.Reason == "auto-choice" {
		if !autoPolicyCurrent() || reserveRosterContains(prefs, intent.To) ||
			!reserve.AllRosterUnavailable(m.state, time.Now(), reserve.DefaultPolicy()) {
			return errReserveRuntime
		}
		plan, err := s.prepareReserveRuntimeFor(ctx, intent.To, guard.plan.endpoint, true)
		if err != nil {
			return err
		}
		plans[intent.To] = plan
	}
	if intent.Reason == "roster-recovered" && (prefs.Emergency == nil || !reserveRosterContains(prefs, intent.To)) {
		return errReserveRuntime
	}
	next, ok := plans[intent.To]
	if !ok || authority != m.authority || !sameReservePlan(plans[intent.From], guard.plan) || next.node.Fingerprint != intent.Fingerprint {
		return errReserveRuntime
	}
	// These checks contain no Process calls and may run under its mutex in
	// the local installation callback. Runtime proof is checked separately.
	inputsFor := func(checkCtx context.Context, active, revision string) bool {
		for id, plan := range plans {
			plan.revision = revision
			if !s.reservePlanInputs(checkCtx, plan, true, id == active) {
				return false
			}
		}
		return true
	}
	inputs := func(active, revision string) bool { return inputsFor(ctx, active, revision) }
	ready := func() bool {
		now := time.Now()
		v := m.state.Samples[intent.To]
		policy := reserve.DefaultPolicy()
		return !intent.IssuedAt.After(now) && now.Sub(intent.IssuedAt) <= policy.SampleAge &&
			v.Verified && v.Verdict == "healthy" && v.Identity != "" && v.Fingerprint == next.node.Fingerprint &&
			!v.FinishedAt.After(now) && now.Sub(v.FinishedAt) <= policy.ReadinessTTL
	}
	current := func() bool {
		if !inputs(intent.From, prefs.Revision) || !autoPolicyCurrent() || !ready() || guard.process == nil || s.d.App == nil || s.d.App.Xray != guard.process || !s.reserveCoreMatches(guard.target.Process) {
			return false
		}
		snapshot := guard.process.RuntimeSnapshot()
		return snapshot == guard.snapshot || snapshot.ConfirmsUnexpectedExit(guard.snapshot)
	}
	if !current() {
		return errReserveRuntime
	}
	if err := s.d.Svc.ValidateXrayConfig(ctx, next.config); err != nil {
		return err
	}
	if !current() {
		return errReserveRuntime
	}
	receiptPath := s.d.Path("config", "interface.json")
	receipt, err := reserveRuntimeFile(receiptPath, 64<<10)
	if err != nil {
		return err
	}
	sameReceipt := func() bool {
		raw, err := reserveRuntimeFile(receiptPath, 64<<10)
		return err == nil && bytes.Equal(raw, receipt)
	}
	description, err := s.recordedReserveInterfaceDescription()
	if err != nil {
		return err
	}
	target, err := s.switchInterfaceOwner(ctx, description)
	if err != nil || target.Name == "" || !reservePrimaryMatches(guard.plan.config, target.Upstream) || !reservePrimaryMatches(next.config, target.Upstream) || !sameReceipt() || !current() {
		return errReserveRuntime
	}
	prefBytes, err := readReservePreferencesBytes(reservePreferencesFile(s.d))
	if err != nil || reservePreferencesRevision(prefBytes, true) != prefs.Revision {
		return errReserveRuntime
	}
	nextBytes := prefBytes
	if intent.Reason == "auto-choice" || prefs.Emergency != nil {
		nextPrefs := prefs.reservePreferences
		nextPrefs.Emergency = nil
		if intent.Reason == "auto-choice" {
			nextPrefs.Emergency = &reserveEmergency{ServerID: next.node.ID, Fingerprint: next.node.Fingerprint}
		}
		nextBytes, err = json.Marshal(nextPrefs)
		if err != nil {
			return err
		}
	}
	nextRevision := reservePreferencesRevision(nextBytes, true)
	j, err := reserve.OpenTransactionJournal(s.d.Root)
	if err != nil {
		return err
	}
	defer j.Close()
	id, err := j.Begin(ctx, reserve.TransactionFiles{Config: next.config, Preferences: nextBytes, Active: []byte(intent.To + "\n")}, reserve.TransactionIntent{
		Action: "switch", Authority: compat.SHA256Hex([]byte(authority + guard.identity)), InterfaceName: target.Name, Upstream: target.Upstream.String(),
		PreviousDescription: description, PreviousDescriptionLine: target.DescriptionLine, NextDescription: description, ReceiptSHA256: compat.SHA256Hex(receipt),
	})
	var replaced xray.RuntimeSnapshot
	var rollbackRecord reserve.TransactionRecord
	var rollbackOwner compat.Holder
	hot := guard.plan.hotSlot != "" && next.hotSlot != "" && bytes.Equal(guard.plan.config, next.config) &&
		guard.process.RuntimeSnapshot() == guard.snapshot
	if id != "" {
		defer func() {
			if retErr == nil {
				return
			}
			if replaced.Running {
				var restored reserveActiveBinding
				rollbackErr := s.runReserveRollback(ctx, j, rollbackOwner, func(rollbackCtx context.Context) error {
					var err error
					restored, err = s.rollbackReserveSwitch(rollbackCtx, j, rollbackRecord, m.recovery, replaced, target, hot, func(rollbackCtx context.Context) bool {
						return (inputsFor(rollbackCtx, "", prefs.Revision) || inputsFor(rollbackCtx, "", nextRevision)) && sameReceipt()
					})
					return err
				})
				if rollbackErr == nil {
					m.state, _ = reserve.Advance(m.state, reserve.Event{Kind: "switch-result", Token: intent.Token, Verified: true, Success: false, CurrentID: intent.From, CurrentIdentity: restored.identity}, time.Now(), reserve.DefaultPolicy())
					m.binding, m.lastFailure = &restored, nil
					retErr = errors.Join(errReserveSwitchRolledBack, retErr)
					if restored.plan.hotSlot != "" || s.probeRestoredReserveTraffic(ctx, restored) {
						retErr = errors.Join(errReserveRollbackVPNVerified, retErr)
					}
					return
				}
				retErr = errors.Join(retErr, errReserveRollbackUnconfirmed, rollbackErr)
			}
			retErr = errors.Join(errReserveTransactionPending, retErr)
		}()
	}
	if err != nil {
		return err
	}
	r, err := j.Read(ctx)
	if err != nil || r.ID != id || r.Previous.Config.SHA256 != guard.plan.configSHA || !bytes.Equal(r.Previous.Preferences.Data, prefBytes) {
		return errReserveRuntime
	}
	m.recovery = &reserveSwitchRecovery{record: r, previous: guard}
	if !current() || !sameReceipt() {
		return errReserveRuntime
	}
	rollbackOwner, err = s.d.Lock.MarkReserveSwitchApplying(id)
	if err != nil {
		return err
	}
	rollbackRecord = r
	snapshot := guard.snapshot
	if !hot {
		snapshot, err = guard.process.ReplaceIfCurrent(ctx, guard.snapshot, func() error {
			if !inputs(intent.From, prefs.Revision) || !autoPolicyCurrent() || !ready() || !sameReceipt() || !s.reserveCoreMatches(guard.target.Process) {
				return errReserveRuntime
			}
			return j.InstallConfig(ctx, id)
		})
		if err != nil {
			return err
		}
	} else if guard.process.RuntimeSnapshot() != snapshot {
		return errReserveRuntime
	}
	replaced = snapshot
	if err := j.InstallSelection(ctx, id); err != nil {
		return err
	}
	next.revision = nextRevision
	// Keep the exact replacement generation even if the listener is not ready yet.
	// A hot switch cannot be proven from the generation alone.
	if !hot {
		m.recovery.next = reserveActiveBinding{process: guard.process, plan: next, snapshot: snapshot}
	}
	committedGuard := guard
	committedGuard.plan.revision = nextRevision
	logFailure := func(check reserveProofError, err error) {
		reason := "unconfirmed"
		switch {
		case errors.Is(err, context.DeadlineExceeded):
			reason = "deadline"
		case errors.Is(err, context.Canceled):
			reason = "cancelled"
		}
		s.logf("RESERVE_SWITCH_CONFIRMATION=FAILED check=%s reason=%s", string(check), reason)
	}
	// The child can need a short interval to bind its sockets. A different
	// generation is never accepted while waiting, including automatic restart.
	var binding reserveActiveBinding
	deadline := time.Now().Add(reserveSelectionConfirmTimeout)
	retry := 20 * time.Millisecond
	for {
		if guard.process.RuntimeSnapshot() != snapshot || !inputs(intent.To, nextRevision) || !sameReceipt() {
			logFailure("binding-inputs", ctx.Err())
			return errReserveRuntime
		}
		binding, err = s.bindReserveRuntime(ctx, next, nil)
		if err == nil && binding.snapshot == snapshot {
			break
		}
		if !time.Now().Before(deadline) {
			logFailure("xray-binding", context.DeadlineExceeded)
			return errReserveRuntime
		}
		select {
		case <-ctx.Done():
			logFailure("xray-binding", ctx.Err())
			return ctx.Err()
		case <-time.After(retry):
			if retry < 250*time.Millisecond {
				retry = min(2*retry, 250*time.Millisecond)
			}
		}
	}
	m.recovery.next = binding
	err = j.Confirm(ctx, id, func(ctx context.Context, r reserve.TransactionRecord) error {
		if !inputs(intent.To, nextRevision) || !autoPolicyCurrent() || !sameReceipt() || r.ID != id {
			logFailure("confirmation-inputs", ctx.Err())
			return errReserveRuntime
		}
		if err := s.verifyReserveSwitchCommit(ctx, committedGuard, binding, target, r.Intent.NextDescription); err != nil {
			var check reserveProofError
			if !errors.As(err, &check) {
				check = "runtime-proof"
			}
			logFailure(check, err)
			return errReserveRuntime
		}
		if !s.confirmReserveHotTraffic(ctx, binding) {
			logFailure("vpn-probe", ctx.Err())
			return errReserveRuntime
		}
		if !inputs(intent.To, nextRevision) || !sameReceipt() {
			logFailure("confirmation-inputs-after", ctx.Err())
			return errReserveRuntime
		}
		return nil
	})
	if err != nil {
		return err
	}
	m.recovery = nil
	m.activeEvidence.Store(nil)
	m.state, _ = reserve.Advance(m.state, reserve.Event{Kind: "switch-result", Token: intent.Token, Verified: true, Success: true, CurrentID: intent.To, CurrentIdentity: binding.identity}, time.Now(), reserve.DefaultPolicy())
	m.binding, m.lastFailure = &binding, nil
	return nil
}

// Cap each preflight separately so rollback cannot consume its entire
// allowance in a single native read. Always honor a shorter parent.
func (s *svc) switchInterfaceOwner(ctx context.Context, description string) (compat.OwnedInterfaceTarget, error) {
	ctx, cancel := context.WithTimeout(ctx, reserveSwitchConfirmTimeout)
	defer cancel()
	target, err := s.d.Svc.VerifyOwnedInterfaceConfiguration(ctx, description)
	if err == nil && ctx.Err() != nil {
		return compat.OwnedInterfaceTarget{}, ctx.Err()
	}
	return target, err
}

func (s *svc) verifyReserveSwitchCommit(ctx context.Context, previous, next reserveActiveBinding, target compat.OwnedInterfaceTarget, description string) error {
	ctx, cancel := context.WithTimeout(ctx, reserveSwitchConfirmTimeout)
	defer cancel()
	valid := func() bool {
		return previous.process != nil && next.process == previous.process &&
			next.process.RuntimeSnapshot() == next.snapshot &&
			s.reserveCoreMatches(previous.target.Process) && s.reserveCoreMatches(next.target.Process) &&
			s.reservePlanInputs(ctx, previous.plan, true, false) && s.reservePlanInputs(ctx, next.plan, true, true)
	}
	for {
		if !valid() {
			return errors.Join(reserveProofError("runtime-inputs"), ctx.Err())
		}
		proof, err := s.verifyReserveCommit(ctx, next, description)
		if err == nil {
			if err := ctx.Err(); err != nil {
				return errors.Join(reserveProofError("native-interface"), err)
			}
			if proof.Interface != target {
				return errors.Join(reserveProofError("interface-target-changed"), ctx.Err())
			}
			if !valid() {
				return errors.Join(reserveProofError("runtime-inputs-after"), ctx.Err())
			}
			return nil
		}
		select {
		case <-ctx.Done():
			return errors.Join(err, ctx.Err())
		case <-time.After(200 * time.Millisecond):
		}
	}
}
