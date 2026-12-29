package servers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"time"

	"github.com/BROadmin/broray/internal/cgi"
	"github.com/BROadmin/broray/internal/compat"
	"github.com/BROadmin/broray/modules/reserve"
	"github.com/BROadmin/broray/modules/xray"
)

type reserveSwitchRecovery struct {
	record         reserve.TransactionRecord
	previous, next reserveActiveBinding
	rollback       xray.RuntimeSnapshot
}

var errReserveRecoveryBusy = errors.New("RESERVE_RECOVERY_IN_PROGRESS")

type reserveRestartConfirmation struct{ id string }

func (*reserveRestartConfirmation) Error() string { return "RESERVE_RECOVERY_CONFIRM_RESTART" }

func (s *svc) recoverReserveSwitch(ctx context.Context, automatic bool, confirmedID string) error {
	m := s.reserveMon
	if !m.mu.TryLock() {
		if _, pending := s.d.Lock.PendingReserveTransaction(); !pending {
			return nil // the normal monitor may already be checking the restored VPN
		}
		return errReserveRecoveryBusy
	}
	defer m.mu.Unlock()
	owner, ok := s.d.Lock.PendingReserveTransaction()
	if !ok {
		current, held := s.d.Lock.Current()
		if s.d.Lock.Ambiguous() || held && current.Pending {
			return errReserveRuntime
		}
		return nil // an already completed recovery is idempotent
	}
	if automatic && s.now().Before(m.recoveryRetry) {
		return nil
	}
	m.recoveryRetry = s.now().Add(30 * time.Second)
	timeout := 8 * time.Second
	// Include the bracketed interface verification and traffic probe in the
	// switch budget. Parent cancellation still wins.
	if owner.Action == compat.ReserveSwitchAction {
		timeout = reserveSwitchRecoveryTimeout
	} else if confirmedID != "" {
		timeout = 24 * time.Second
	}
	ctx, cancel := context.WithTimeout(compat.WithFence(ctx), timeout)
	defer cancel()
	if !automatic {
		// A manual repair preserves the operator's automation-pause setting.
		ctx = context.WithValue(ctx, reserveModeContextKey{}, true)
	}
	var err error
	if owner.Action == compat.ReserveModeAction || owner.Action == compat.ReserveSelectAction {
		err = s.finishReserveSelectionRecovery(ctx, owner, m.selectionRecovery, automatic, confirmedID)
	} else if owner.Action == compat.ReserveSwitchAction {
		err = s.finishReserveRecovery(ctx, owner, m.recovery, automatic, confirmedID)
	} else {
		err = errReserveRuntime
	}
	if err != nil {
		var check reserveProofError
		if !errors.As(err, &check) {
			check = "runtime"
		}
		if !automatic || m.lastRecoveryCheck != check {
			s.logf("RESERVE_ONLINE_RECOVERY=UNCONFIRMED check=%s", string(check))
			m.lastRecoveryCheck = check
		}
		return err
	}
	if m.selectionRecovery != nil {
		_ = m.selectionRecovery.journal.Close()
		m.selectionRecovery = nil
	}
	m.reset()
	source := "USER"
	if automatic {
		source = "RESERVE_MONITOR"
	}
	op := s.d.Queue.StartOperation("", "server_operation", "servers:reserve-recovery", source, "protected", "")
	op.RecordReserveEvent("recovery", "completed", "", "")
	op.Finish(nil)
	s.logf("RESERVE_ONLINE_RECOVERY=COMPLETED source=%s", source)
	return nil
}

func (s *svc) finishReserveRecovery(ctx context.Context, owner compat.Holder, proof *reserveSwitchRecovery, automatic bool, confirmedID string) error {
	if proof == nil || !s.d.DaemonGuard.Owns(s.d.Root.DaemonLock()) || !s.reserveRuntimeFence(ctx) {
		return errReserveRuntime
	}
	j, err := reserve.OpenTransactionJournal(s.d.Root)
	if err != nil {
		return err
	}
	defer j.Close()
	r, err := j.Read(ctx)
	expected := proof.record
	expected.Phase = r.Phase // the durable confirmation may have outlived cleanup
	if err != nil || !reflect.DeepEqual(r, expected) || (owner.SwitchJournalID != "" && owner.SwitchJournalID != r.ID) || r.Intent.Action != "switch" ||
		!reserve.IsInterfaceDescription(r.Intent.PreviousDescription) || r.Intent.NextDescription != r.Intent.PreviousDescription {
		return errReserveRuntime
	}
	active := ActiveID(s.d)
	forward := active != "" && active == strings.TrimSpace(string(r.Next.Active.Data))
	binding, image := proof.previous, r.Previous
	if forward {
		binding, image = proof.next, r.Next
	}
	if binding.process == nil || active != binding.plan.node.ID || binding.plan.configSHA != image.Config.SHA256 ||
		!image.Active.Exists || active != strings.TrimSpace(string(image.Active.Data)) || (!forward && r.Phase != "prepared") {
		return errReserveRuntime
	}
	receiptCurrent := func() bool {
		data, err := reserveRuntimeFile(s.d.Path("config", "interface.json"), 64<<10)
		return err == nil && bytes.Equal(data, r.Receipt.Data) && compat.SHA256Hex(data) == r.Intent.ReceiptSHA256
	}
	if !receiptCurrent() {
		return reserveProofError("receipt")
	}
	if proof.rollback.Running {
		// A rollback can return the original files but never the original child.
		// Only the recorded replacement is eligible for a fresh read-only proof.
		if forward || owner.SwitchJournalID != r.ID || r.Phase != "prepared" || proof.rollback == binding.snapshot ||
			binding.process.RuntimeSnapshot() != proof.rollback {
			return reserveProofError("rollback-generation")
		}
		observed, err := s.observeReserveRuntime(ctx, binding.plan, nil)
		if err != nil || observed.process != binding.process || observed.snapshot != proof.rollback {
			return reserveProofError("rollback-listener")
		}
		binding = observed
	} else if forward && binding.proofIdentity == "" {
		if owner.SwitchJournalID != r.ID || r.Phase != "prepared" || binding.plan.hotSlot != "" || binding.process != proof.previous.process ||
			binding.snapshot == proof.previous.snapshot || binding.process.RuntimeSnapshot() != binding.snapshot {
			return reserveProofError("replacement")
		}
		observed, err := s.observeReserveRuntime(ctx, binding.plan, nil)
		if err != nil || observed.process != binding.process || observed.snapshot != binding.snapshot {
			return reserveProofError("listener")
		}
		binding = observed
	}
	verified, err := s.verifyReserveCommit(ctx, binding, r.Intent.PreviousDescription)
	if err != nil {
		return err
	}
	if verified.Interface.Name != r.Intent.InterfaceName || verified.Interface.Upstream.String() != r.Intent.Upstream ||
		verified.Interface.DescriptionLine != r.Intent.PreviousDescriptionLine {
		return errReserveRuntime
	}
	verifySlot := func() bool {
		return binding.plan.hotSlot == "" || binding.process.VerifyReserveOutboundIfCurrent(ctx, binding.snapshot, binding.plan.hotSlot) == nil
	}
	slotOK := verifySlot()
	trafficOK := slotOK && s.reserveRecoveryProbe(ctx, binding)
	if !trafficOK || !verifySlot() {
		if automatic || !forward || binding.plan.hotSlot != "" || r.Phase != "prepared" || ctx.Err() != nil {
			if ctx.Err() != nil {
				return reserveProofError("deadline-or-cancelled")
			}
			if !slotOK || trafficOK {
				return reserveProofError("outbound")
			}
			return reserveProofError("traffic")
		}
		return s.confirmedReserveRollback(ctx, owner, j, r, proof, binding, verified.Interface, confirmedID)
	}
	return s.d.Lock.FinishReserveSwitch(s.d.Root, s.d.DaemonGuard, owner, func() error {
		return binding.process.GuardCurrentRuntime(ctx, binding.snapshot, func() error {
			identity, err := reserve.VerifyProbeTarget(binding.target)
			if err != nil || identity != binding.proofIdentity || !s.reservePlanCurrent(binding.plan, true, true) ||
				!receiptCurrent() || !s.reserveCoreMatches(binding.target.Process) {
				return errReserveRuntime
			}
			return j.FinishOnlineSwitch(ctx, r, forward)
		})
	})
}

func (s *svc) confirmedReserveRollback(ctx context.Context, owner compat.Holder, j *reserve.TransactionJournal,
	r reserve.TransactionRecord, proof *reserveSwitchRecovery, replacement reserveActiveBinding, target compat.OwnedInterfaceTarget, confirmedID string) error {
	previous := proof.previous
	receiptCurrent := func() bool {
		raw, err := reserveRuntimeFile(s.d.Path("config", "interface.json"), 64<<10)
		return err == nil && bytes.Equal(raw, r.Receipt.Data) && compat.SHA256Hex(raw) == r.Intent.ReceiptSHA256
	}
	if previous.process == nil || previous.process != replacement.process || previous.snapshot == replacement.snapshot ||
		previous.plan.hotSlot != "" || previous.plan.configSHA != r.Previous.Config.SHA256 ||
		!receiptCurrent() || !s.reservePlanCurrent(replacement.plan, true, true) ||
		s.d.Svc.ValidateXrayConfig(ctx, previous.plan.config) != nil {
		return errReserveRuntime
	}
	if confirmedID == "" {
		return &reserveRestartConfirmation{id: r.ID}
	}
	if confirmedID != r.ID {
		return errReserveRuntime
	}
	return s.d.Lock.FinishReserveSwitch(s.d.Root, s.d.DaemonGuard, owner, func() error {
		_, err := s.rollbackReserveSwitch(ctx, j, r, proof, replacement.snapshot, target, false, func(context.Context) bool { return receiptCurrent() })
		return err
	})
}

// The domain mutex, captured owner, journal and runtime proofs define a
// repair, not the HTTP connection. Repeated repair cannot replay the action.
func (s *svc) manualReserveRecovery(ctx context.Context, confirmedID string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, reserveSwitchRecoveryTimeout)
	defer cancel()
	err := s.recoverReserveSwitch(ctx, false, confirmedID)
	var confirmation *reserveRestartConfirmation
	if errors.As(err, &confirmation) {
		return confirmation.id, nil
	}
	return "", err
}

func (s *svc) handleReserveRecovery(c *cgi.Req) {
	body, ok := compat.OpsBody(c)
	if !ok {
		return
	}
	var confirmedID string
	if len(body) != 0 && (len(body) != 1 || json.Unmarshal(body["confirmRestartFor"], &confirmedID) != nil || len(confirmedID) != 64) {
		cgi.WriteErr(c.W, cgi.E(400, "INVALID_REQUEST", "Некорректное подтверждение восстановления резервирования."))
		return
	}
	if _, pending := s.d.Lock.PendingReserveTransaction(); !pending && s.d.Queue.ReserveReceiptsRecoveryRequired() {
		cgi.WriteErr(c.W, cgi.E(503, "RESERVE_RECEIPTS_UNCONFIRMED", "Квитанции запросов не подтверждены. Сохраните диагностику; автоматическая очистка недопустима."))
		return
	}
	confirmation, err := s.manualReserveRecovery(s.d.Ctx, confirmedID)
	if confirmation != "" {
		cgi.WriteErr(c.W, cgi.Ed(409, "RESERVE_RECOVERY_CONFIRM_RESTART", "Восстановить предыдущий сервер? VPN может ненадолго прерваться.", map[string]string{"confirmRestartFor": confirmation}))
		return
	}
	if err != nil {
		if errors.Is(err, errReserveRecoveryBusy) {
			cgi.WriteErr(c.W, cgi.E(409, "RESERVE_RECOVERY_IN_PROGRESS", "Проверка резервирования уже выполняется."))
			return
		}
		cgi.WriteErr(c.W, cgi.E(409, "RESERVE_TRANSACTION_RECOVERY_REQUIRED", "Восстановление без перезапуска не подтверждено. Нажмите «Восстановить работу», чтобы проверить доступность другого способа."))
		return
	}
	if s.d.Queue.ReserveReceiptsRecoveryRequired() {
		cgi.WriteErr(c.W, cgi.E(503, "RESERVE_RECEIPTS_UNCONFIRMED", "Транзакция восстановлена, но квитанции запросов не подтверждены. Сохраните диагностику."))
		return
	}
	cgi.WriteOK(c.W, map[string]bool{"recovered": true})
}
