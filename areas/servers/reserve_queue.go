package servers

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"time"

	"github.com/BROadmin/broray/internal/cgi"
	"github.com/BROadmin/broray/internal/compat"
	"github.com/BROadmin/broray/internal/strictjson"
	"github.com/BROadmin/broray/modules/reserve"
)

type reserveModeContextKey struct{}

func (s *svc) defineReserveActions() {
	s.d.Queue.Define(compat.ActionSpec{Name: compat.ReserveReadinessAction, Type: "server_operation", Priority: map[string]int{"USER": 2, "SCHEDULER": 3}, Stages: []compat.Stage{{Name: "readiness", Phase: "checking", Run: s.reserveReadinessStep}}})
	s.d.Queue.Define(compat.ActionSpec{Name: compat.ReserveModeAction, Type: "server_operation", Priority: map[string]int{"*": 1}, Stages: []compat.Stage{{Name: "mode", Phase: "switching", Global: true, Protected: true, Run: s.reserveModeStep}}})
	s.d.Queue.Define(compat.ActionSpec{Name: compat.ReserveSwitchAction, Type: "server_operation", Priority: map[string]int{"*": 1}, Stages: []compat.Stage{{Name: "monitor", Phase: "checking", Global: true, Protected: true, Run: s.reserveMonitorStep}}})
	s.d.Queue.Define(compat.ActionSpec{Name: compat.ReserveSelectAction, Type: "server_operation", Priority: map[string]int{"USER": 1}, Stages: []compat.Stage{{Name: "activate", Phase: "switching", Global: true, Protected: true, Run: s.reserveSelectStep}}})
	s.d.Queue.Define(compat.ActionSpec{Name: compat.SourceReserveRearmAction, Type: "server_operation", Priority: map[string]int{"*": 3},
		Stages: []compat.Stage{{Name: "rearm", Phase: "checking", Global: true, Protected: true, Run: s.resumeSourceReserve}}})
}

func reserveOutsideRosterError() *cgi.APIError {
	return cgi.E(409, "RESERVE_SERVER_OUTSIDE_ROSTER", "Сервер вне состава резервирования VPN. Выберите действие в карточке резервирования.")
}

func (s *svc) reserveSelectStep(t *compat.Task) error {
	parts := strings.Split(t.Context, ":")
	if len(parts) != 2 && len(parts) != 4 {
		return stepError(t, "INVALID_REQUEST", "Некорректное действие резервирования.")
	}
	request := reserveSelection{server: t.Target}
	if len(parts) == 4 {
		request.mode, request.remove = parts[2], parts[3]
	}
	prefs, err := readReservePreferences(s.d)
	if err != nil || !prefs.Enabled || prefs.Revision != parts[0] {
		return stepError(t, "SETTINGS_CHANGED", "Состав или режим резервирования изменился. Обновите состояние.")
	}
	if _, problem := proposedReserveSelection(prefs, request); problem != nil {
		return stepError(t, problem.Code, problem.Message)
	}
	hash, err := fileSHA256(RecordPath(s.d, t.Target))
	if err != nil || hash != parts[1] {
		return changed(t)
	}
	if err := s.applyReserveSelection(t.Ctx, prefs.Revision, request); err != nil {
		if errors.Is(err, errReserveNoReachable) {
			return stepError(t, "RESERVE_NO_REACHABLE_SERVER", "Выбранный сервер не подтвердил соединение. Текущий сервер сохранён.")
		}
		return s.reserveQueueError(t, err)
	}
	s.resetReserveMonitor()
	if t.Op != nil && ActiveID(s.d) == request.server {
		t.Op.RecordReserveEvent("manual", "selected", "", request.server)
	}
	switch request.mode {
	case "promote":
		t.Result("Основной сервер изменён и подключён.", "")
	case "ordinary":
		t.Result("Резервирование выключено. Сервер подключён в обычном режиме.", "")
	default:
		t.Result("Сервер из состава резервирования подключён.", "")
	}
	return nil
}

func (s *svc) handleReserveMode(c *cgi.Req) {
	if _, ok := compat.OpsBody(c); !ok {
		return
	}
	v, err := strictjson.Decode(c.Body())
	m, ok := v.(map[string]any)
	bad := func() {
		cgi.WriteErr(c.W, cgi.E(400, "INVALID_REQUEST", "Некорректные параметры резервирования."))
	}
	if err != nil || !ok || len(m) != 3 {
		bad()
		return
	}
	enabled, eok := m["enabled"].(bool)
	revision, rok := m["expectedRevision"].(string)
	nonce, nok := m["nonce"].(string)
	if !eok || !rok || !nok || len(revision) != 64 || len(nonce) != 32 {
		bad()
		return
	}
	if _, err := hex.DecodeString(revision); err != nil {
		bad()
		return
	}
	if _, known := s.d.Queue.Lookup(nonce); !known {
		// A pre-ledger request cannot acquire a fabricated new receipt after
		// upgrading. Its old opaque token is explicitly expired, not retried.
		raw, readErr := readReservePreferencesBytes(reservePreferencesFile(s.d))
		legacyRevision := ""
		if readErr == nil {
			legacyRevision = compat.SHA256Hex(append([]byte("reserve-file\x00"), raw...))
		} else if errors.Is(readErr, os.ErrNotExist) {
			legacyRevision = compat.SHA256Hex([]byte("reserve-absent\x00"))
		}
		if revision == legacyRevision {
			cgi.WriteErr(c.W, cgi.E(409, "SETTINGS_CHANGED", "Запрос предыдущего сеанса не подтверждён. Сохраните диагностику и обновите состояние; старый запрос не выполнялся повторно."))
			return
		}
	}
	mode := "off:"
	if enabled {
		mode = "on:"
	}
	r, coalesced, err := s.d.Queue.Submit(compat.ReserveModeAction, compat.ReserveOperationTarget, "USER", mode+revision, nonce)
	if err != nil {
		compat.WriteOpsError(c.W, err)
		return
	}
	receipt := r.Receipt(coalesced)
	receipt["accepted"] = true
	cgi.WriteJSON(c.W, 202, receipt)
}

func (s *svc) reserveModeStep(t *compat.Task) error {
	parts := strings.Split(t.Context, ":")
	if len(parts) != 2 || (parts[0] != "on" && parts[0] != "off") {
		return stepError(t, "INVALID_REQUEST", "Некорректный режим резервирования.")
	}
	want := parts[0] == "on"
	prefs, err := readReservePreferences(s.d)
	if err != nil || prefs.Revision != parts[1] && (want || !s.consumeSourceRearmOff(t, parts[1])) {
		return stepError(t, "SETTINGS_CHANGED", "Настройки резервирования изменились. Обновите состояние.")
	}
	if !want && t.Source == "USER" {
		if err := s.cancelSourceRearm(); err != nil {
			return s.reserveQueueError(t, err)
		}
	}
	if want == prefs.Enabled {
		if !want {
			t.Result("Режим резервирования уже установлен.", "")
			return nil
		}
		config, err := reserveRuntimeFile(s.d.Root.XrayConfig(), 2<<20)
		if err != nil {
			return s.reserveQueueError(t, err)
		}
		if _, present := reserve.DiagnosticEndpoint(config); present {
			t.Result("Режим резервирования уже установлен.", "")
			return nil
		}
	}
	ctx := context.WithValue(t.Ctx, reserveModeContextKey{}, true)
	if want {
		err = s.enableReserve(ctx, prefs.Revision)
	} else {
		var config []byte
		config, err = reserveRuntimeFile(s.d.Root.XrayConfig(), 2<<20)
		if err == nil {
			endpoint, ok := reserve.DiagnosticEndpoint(config)
			if !ok {
				err = errReserveRuntime
			} else {
				var plan reserveRuntimePlan
				plan, err = s.prepareReserveRuntime(ctx, ActiveID(s.d), endpoint)
				if err == nil {
					if s.d.App != nil && s.d.App.Xray != nil && !s.d.App.Xray.RuntimeSnapshot().Running {
						err = s.disableReserveStopped(ctx, plan, prefs.Revision)
					} else {
						var binding reserveActiveBinding
						binding, err = s.bindReserveRuntime(ctx, plan, nil)
						if err == nil {
							err = s.disableReserve(ctx, binding, prefs.Revision)
						}
					}
				}
			}
		}
	}
	if err != nil {
		if errors.Is(err, errReserveNoReachable) {
			return stepError(t, "RESERVE_NO_REACHABLE_SERVER", "Ни один сервер состава не подтвердил соединение. Текущий сервер сохранён.")
		}
		return s.reserveQueueError(t, err)
	}
	s.resetReserveMonitor()
	t.Result("Режим резервирования изменён.", "")
	return nil
}

func (s *svc) resetReserveMonitor() {
	m := s.reserveMon
	m.mu.Lock()
	defer m.mu.Unlock()
	m.reset()
}

func (m *reserveMonitor) reset() {
	m.activeEvidence.Store(nil)
	// Cleanup uncertainty is never cleared by changing preferences.
	if m.blocked {
		return
	}
	m.state = reserve.State{}
	m.authority = ""
	m.binding = nil
	m.lastFailure = nil
	m.retryRevision = ""
	m.retryAfter = time.Time{}
	if m.selectionRecovery != nil {
		_ = m.selectionRecovery.journal.Close()
		m.selectionRecovery = nil
	}
	m.recovery = nil
	m.recoveryRetry = time.Time{}
	m.lastRecoveryCheck = ""
}

func (s *svc) reserveQueueError(t *compat.Task, err error) error {
	switch {
	case errors.Is(err, errReserveModeRolledBack), errors.Is(err, errReserveSwitchRolledBack):
		t.Op.RecordRollback(true, errors.Is(err, errReserveRollbackVPNVerified))
	case errors.Is(err, errReserveRollbackUnconfirmed):
		t.Op.RecordRollback(false, false)
	}
	if errors.Is(err, errReserveProbeCleanup) || errors.Is(err, reserve.ErrProbeWorkspaceUnconfirmed) {
		return errors.Join(errReserveTransactionPending, err)
	}
	if errors.Is(err, errReserveTransactionPending) {
		return err
	}
	if errors.Is(err, errReserveModeRolledBack) {
		t.Result("Режим не изменён. Восстановлены предыдущие настройки резервирования.", "RESERVE_MODE_ROLLED_BACK")
		return err
	}
	if errors.Is(err, errReserveSwitchRolledBack) {
		t.Result("Переключение не удалось. Восстановлена предыдущая конфигурация подключения.", "RESERVE_SWITCH_ROLLED_BACK")
		return err
	}
	var monitorFailure reserveMonitorFailure
	if errors.As(err, &monitorFailure) {
		t.Result("Проверка резервирования остановлена. Причина записана в диагностику.", string(monitorFailure))
		return err
	}
	t.Result("Состояние подключения не подтверждено. Проверьте серверы и повторите действие.", "RESERVE_RUNTIME_UNCONFIRMED")
	return err
}

func (s *svc) reserveMonitorStep(t *compat.Task) error {
	prefs, err := readReservePreferences(s.d)
	if err != nil || !prefs.Enabled || prefs.Revision != t.Context {
		return stepError(t, "SETTINGS_CHANGED", "Настройки резервирования изменились.")
	}
	result, err := s.monitorReserve(t.Ctx, s.reserveMon)
	if err == nil && result.Intent != nil {
		if t.Op != nil {
			t.Op.Phase("switching")
		}
		err = s.switchReserve(t.Ctx, s.reserveMon, result)
		if t.Op != nil {
			intent := result.Intent
			switch {
			case err == nil:
				t.Op.RecordReserveEvent("automatic", "switched", intent.Reason, intent.To)
			case errors.Is(err, errReserveRollbackVPNVerified):
				t.Op.RecordReserveEvent("automatic", "restored", intent.Reason, intent.From)
			case errors.Is(err, errReserveSwitchRolledBack):
				t.Op.RecordReserveEvent("automatic", "configuration-restored", intent.Reason, intent.From)
			}
		}
		if err != nil && !errors.Is(err, errReserveTransactionPending) && !errors.Is(err, errReserveSwitchRolledBack) {
			s.resetReserveMonitor()
		}
	} else if err == nil && result.WANPaused && t.Op != nil {
		t.Op.RecordReserveEvent("wan", "paused", "wan-unavailable", result.Sample.ServerID)
	} else if err == nil && result.WaitingServer != "" && t.Op != nil {
		t.Op.RecordReserveEvent("deferred", "waiting", "no-ready-backup", result.WaitingServer)
	}
	if err != nil {
		m := s.reserveMon
		m.mu.Lock()
		m.retryRevision = prefs.Revision
		m.retryAfter = s.now().Add(reserve.DefaultPolicy().ActiveInterval)
		m.mu.Unlock()
		return s.reserveQueueError(t, err)
	}
	t.Result("Проверка резервирования завершена.", "")
	return nil
}

func (s *svc) enqueueReserveDue() error {
	if s.d.Queue.Paused() || s.coreMaintenanceBlocked() || s.d.Lock.Busy() {
		return nil
	}
	prefs, err := readReservePreferences(s.d)
	if err != nil {
		return err
	}
	if !prefs.Enabled {
		return nil
	}
	m := s.reserveMon
	if !m.mu.TryLock() {
		return nil
	}
	now := s.now()
	backoff := m.retryRevision == prefs.Revision && now.Before(m.retryAfter)
	due := !m.blocked && !backoff && (m.authority == "" || m.binding == nil || m.binding.plan.revision != prefs.Revision || m.scheduler.Due(m.state, now, reserve.DefaultPolicy()))
	m.mu.Unlock()
	if !due {
		return nil
	}
	_, err = s.d.Queue.Enqueue(compat.ReserveSwitchAction, compat.ReserveOperationTarget, "RESERVE_MONITOR", prefs.Revision)
	return err
}

func (s *svc) reserveLoop(ctx context.Context) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	var nextSourceRearm time.Time
	for {
		if _, pending := s.d.Lock.PendingReserveTransaction(); pending {
			if !s.d.Queue.Paused() {
				_ = s.recoverReserveSwitch(ctx, true, "")
			}
		} else {
			now := s.now()
			if !now.Before(nextSourceRearm) && !s.d.Queue.Paused() && !s.d.Lock.Busy() &&
				!s.coreMaintenanceBlocked() && s.d.App != nil && s.d.App.Xray != nil && s.d.App.Xray.Running() {
				if rearm, raw, err := readSourceRearm(s.d); err == nil && rearm.Pending {
					nextSourceRearm = now.Add(30 * time.Second)
					if _, err := s.d.Queue.Enqueue(compat.SourceReserveRearmAction, compat.ReserveOperationTarget,
						compat.SourceReserveRearmOwner, compat.SHA256Hex(raw)); err != nil {
						s.logf("SOURCE_RESERVE_REARM_ENQUEUE=UNCONFIRMED")
					}
				}
			}
			if err := s.enqueueReserveDue(); err != nil {
				s.logf("RESERVE_MONITOR_ENQUEUE=UNCONFIRMED")
			}
		}
		s.enqueueReserveReadinessRetry()
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (s *svc) reserveStatus() (any, error) {
	prefs, err := readReservePreferences(s.d)
	if err != nil {
		return nil, err
	}
	active := ActiveID(s.d)
	repairRequired := false
	if prefs.Enabled {
		config, e := reserveRuntimeFile(s.d.Root.XrayConfig(), 2<<20)
		if e == nil {
			_, present := reserve.DiagnosticEndpoint(config)
			repairRequired = !present
		}
	}
	owner, pending := s.d.Lock.PendingReserveTransaction()
	receiptRecovery := s.d.Queue.ReserveReceiptsRecoveryRequired()
	_, switchPending := s.d.Lock.PendingReserveSwitch()
	status := map[string]any{"settings": prefs, "activeServerId": active, "paused": s.d.Queue.Paused(),
		"recoveryRequired": pending || receiptRecovery || s.d.Lock.Ambiguous(), "runtimeRepairRequired": repairRequired,
		"transactionRecoveryAvailable": switchPending,
		"recoveryAction":               owner.Action, "recoveryReason": "", "recoveryNextStep": "",
		"autoSwitchEnabled": s.reserveStatusAutoSwitch(), "checking": true, "state": nil}
	if rearm, _, err := readSourceRearm(s.d); err == nil && rearm.Pending {
		status["sourceRearmPending"] = true
	}
	if event := s.d.Queue.Journal().LastReserveEvent(); event != nil {
		status["lastEvent"] = event
	}
	if report := s.reserveReadiness.Load(); report != nil && report.Revision == prefs.Revision && s.readinessCurrent(report.input) {
		status["readiness"] = report
	}
	if s.d.Lock.Ambiguous() {
		status["recoveryReason"] = "RESERVE_RECOVERY_OWNER_UNCONFIRMED"
		status["recoveryNextStep"] = "Владелец операции не подтверждён. Сохраните диагностику; изменения заблокированы до штатного восстановления."
	}
	if pending && switchPending && !s.d.Lock.Ambiguous() {
		status["recoveryReason"] = "RESERVE_RUNTIME_UNCONFIRMED"
		status["recoveryNextStep"] = "Проверьте доступность выбранного сервера и повторите восстановление резерва. До подтверждения трафика изменения заблокированы."
	}
	if pending && !switchPending {
		status["recoveryReason"] = "RESERVE_RECOVERY_PROOF_UNAVAILABLE"
		status["recoveryNextStep"] = "Сохраните диагностику. Владелец и журнал должны быть подтверждены до штатного восстановления."
	}
	if receiptRecovery && !pending && !s.d.Lock.Ambiguous() {
		status["transactionRecoveryAvailable"] = false
		status["recoveryReason"] = "RESERVE_RECEIPTS_UNCONFIRMED"
		status["recoveryNextStep"] = "Квитанции предыдущих запросов не подтверждены. Сохраните диагностику; повторное выполнение и автоматическая очистка недопустимы."
	}
	m := s.reserveMon
	if !m.mu.TryLock() {
		return status, nil
	}
	if pending && m.selectionRecovery != nil && m.selectionRecovery.owner.Action == owner.Action && m.selectionRecovery.owner.StartedAt == owner.StartedAt {
		status["transactionRecoveryAvailable"] = true
		status["recoveryReason"] = "RESERVE_SELECTION_ROLLBACK_REQUIRED"
		status["recoveryNextStep"] = "Проверьте восстановление предыдущих настроек; VPN может ненадолго прерваться."
	}
	state, err := json.Marshal(m.state)
	blocked := m.blocked
	m.mu.Unlock()
	if err != nil {
		return nil, err
	}
	status["recoveryRequired"] = pending || receiptRecovery || blocked || s.d.Lock.Ambiguous()
	status["checking"], status["state"] = false, json.RawMessage(state)
	return status, nil
}

func (s *svc) reserveStatusAutoSwitch() any {
	raw, err := reserveRuntimeFile(autoSwitchFile(s.d), 1<<20)
	if errors.Is(err, os.ErrNotExist) {
		return false
	}
	if err != nil {
		return nil
	}
	value, err := strictjson.Decode(raw)
	config, ok := value.(map[string]any)
	if err != nil || !ok {
		return nil
	}
	switch config["enabled"] {
	case true, "true":
		return true
	case false, "false":
		return false
	default:
		return nil
	}
}
