package compat

// RecoveryStatus is a diagnostic projection, never authorization to release
// a fence. The domain independently revalidates every proof on each attempt.
func (c *Coordinator) RecoveryStatus() map[string]any {
	status := map[string]any{"required": false, "available": false, "reason": "none", "nextStep": ""}
	if c.d.Lock.Ambiguous() {
		status["required"], status["reason"] = true, "OWNER_UNCONFIRMED"
		status["nextStep"] = "Владелец блокировки не подтверждён. Сохраните диагностический отчёт; требуется проверка исходного журнала."
		return status
	}
	h, held := c.d.Lock.Current()
	if !held || !h.Pending {
		return status
	}
	status["required"], status["action"], status["reason"] = true, h.Action, "DOMAIN_RECOVERY_REQUIRED"
	status["nextStep"] = "Откройте страницу незавершённой операции и сохраните диагностический отчёт."
	if _, supported := c.d.Lock.PendingReserveTransaction(); !supported || c.d.Svc == nil || c.d.Svc.ServersReserveRecoveryStatus == nil {
		return status
	}
	domain, err := c.d.Svc.ServersReserveRecoveryStatus()
	if err != nil {
		status["reason"] = "RECOVERY_STATUS_UNAVAILABLE"
		return status
	}
	status["available"] = domain["transactionRecoveryAvailable"] == true
	if reason, ok := domain["recoveryReason"].(string); ok {
		status["reason"] = reason
	}
	if next, ok := domain["recoveryNextStep"].(string); ok {
		status["nextStep"] = next
	}
	return status
}
