package compat

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"strings"

	"github.com/BROadmin/broray/internal/cgi"
	"github.com/BROadmin/broray/internal/keenetic"
)

const (
	NativeDomainMismatchCode             = "NATIVE_DOMAIN_ROUTER_MISMATCH"
	NativeDomainInterfaceUnconfirmedCode = "NATIVE_DOMAIN_INTERFACE_UNCONFIRMED"
	NativeDomainInterfaceChangedCode     = "NATIVE_DOMAIN_INTERFACE_CHANGED"
)

type NativeDomainDiagnostic struct {
	Change     string                       `json:"change"`
	Preset     string                       `json:"preset,omitempty"`
	Group      string                       `json:"group,omitempty"`
	Comparison keenetic.DomainRouteMismatch `json:"comparison"`
}

var diagnosticNativeGroup = regexp.MustCompile(`^broray-[0-9a-f]{20}$`)

func nativeDomainDiagnostic(value any) *NativeDomainDiagnostic {
	var details NativeDomainDiagnostic
	switch v := value.(type) {
	case NativeDomainDiagnostic:
		details = v
	case *NativeDomainDiagnostic:
		if v == nil {
			return nil
		}
		details = *v
	case map[string]any: // a replayed journal event
		raw, err := json.Marshal(v)
		if err != nil || len(raw) > journalRecord || json.Unmarshal(raw, &details) != nil {
			return nil
		}
	default:
		return nil
	}
	if !enumHas(details.Change, "resume_apply", "disable", "resume_remove", "cancel") {
		return nil
	}
	if !enumHas(details.Preset, "telegram", "whatsapp", "youtube", "chatgpt", "facebook", "instagram", "meta", "tiktok", "speedtest", "claude", "netflix", "wikipedia") {
		details.Preset = ""
	}
	if !diagnosticNativeGroup.MatchString(details.Group) {
		details.Group = ""
	}
	comparison := details.Comparison
	for _, count := range []int{comparison.ExpectedEntries, comparison.ObservedEntries, comparison.MissingEntries,
		comparison.UnexpectedEntries, comparison.InvalidEntries, comparison.ExcludedEntries, comparison.BindingCount} {
		if count < 0 || count > 1000000 {
			return nil
		}
	}
	return &details
}

func nativeDomainErrorDetails(err error, action string) *NativeDomainDiagnostic {
	var api *cgi.APIError
	if action != "routes:native-domain" || !errors.As(err, &api) || api.Code != NativeDomainMismatchCode {
		return nil
	}
	return nativeDomainDiagnostic(api.Details)
}

// Only these fixed messages are stored by class and exposed in the diagnostic
// report. An operation can return a server response, URI or credential in its
// error text, even if the error has a familiar prefix.
var diagnosticErrorText = map[string]string{
	"XRAY_APPLY_FAILED":                          "Новая конфигурация Xray не запустилась.",
	"XRAY_CONFIG_INVALID":                        "Конфигурация Xray не прошла проверку.",
	"POLICY_APPLY_FAILED":                        "Не удалось применить изменения маршрутизации.",
	"GEODATA_VPN_CHECK_FAILED":                   "Проверка VPN после применения геоданных завершилась ошибкой.",
	"POLICY_RECOVERY_REQUIRED":                   "Изменения маршрутизации требуют восстановления.",
	NativeDomainInterfaceUnconfirmedCode:         "Не удалось подтвердить принадлежность интерфейса BROray.",
	NativeDomainInterfaceChangedCode:             "При применении списка изменился интерфейс BROray.",
	"NATIVE_DOMAIN_SAVE_UNCONFIRMED":             "Не удалось подтвердить сохранение конфигурации Keenetic.",
	"NATIVE_DOMAIN_IP_ROUTE_CONFLICT":            "IP-адрес списка конфликтует с существующим маршрутом или недопустим для этого набора.",
	"NATIVE_DOMAIN_CANCEL_PRESENT":               "В Keenetic остался список или его привязка.",
	NativeDomainMismatchCode:                     "Список или его маршрут в Keenetic отличается от сохранённого состояния BROray.",
	"OPERATION_FAILED":                           "Подробности исходной ошибки недоступны.",
	"OPERATION_TIMEOUT":                          "Истекло время выполнения операции.",
	"QUEUE_WAIT_TIMEOUT":                         "Истекло время ожидания разрешения на выполнение операции.",
	"XRAY_CANDIDATE_REJECTED":                    "Xray отклонил новую конфигурацию.",
	"XRAY_CONFIG_REJECTED":                       "Xray отклонил конфигурацию сервера.",
	"XRAY_RUNTIME_CHANGED":                       "Рабочий процесс Xray изменился во время операции.",
	"XRAY_STOP_UNCONFIRMED":                      "Остановка рабочего процесса Xray не подтверждена.",
	"FAILOVER_ROLLBACK_UNCONFIRMED":              "Восстановление прежней конфигурации Xray после автопереключения не подтверждено.",
	"RESERVE_RUNTIME_UNCONFIRMED":                "Не удалось подтвердить состояние подключения.",
	"RESERVE_MONITOR_AUTHORITY_UNCONFIRMED":      "Не подтверждены условия запуска проверки резервирования.",
	"RESERVE_MONITOR_BUSY":                       "Другая проверка резервирования ещё выполняется.",
	"RESERVE_MONITOR_CONFIG_UNREADABLE":          "Не удалось прочитать действующую конфигурацию Xray до сетевой пробы.",
	"RESERVE_MONITOR_ENDPOINT_MISSING":           "В действующей конфигурации Xray нет подтверждённого входа для сетевой пробы.",
	"RESERVE_MONITOR_ACTIVE_MISMATCH":            "Активный сервер не совпадает с текущими настройками резервирования.",
	"RESERVE_MONITOR_PRIMARY_PLAN_UNCONFIRMED":   "Не подтверждена конфигурация основного сервера для проверки.",
	"RESERVE_MONITOR_BACKUP_PLAN_UNCONFIRMED":    "Не подтверждена конфигурация запасного сервера для проверки.",
	"RESERVE_MONITOR_EMERGENCY_PLAN_UNCONFIRMED": "Не подтверждена конфигурация сервера автовыбора для проверки.",
	"RESERVE_MONITOR_ACTIVE_BINDING_UNCONFIRMED": "Не подтверждена связь активного сервера с рабочим процессом Xray.",
	"RESERVE_MONITOR_STATE_UNCONFIRMED":          "Не удалось подтвердить внутреннее состояние проверки резервирования.",
	"RESERVE_MONITOR_EVIDENCE_CHANGED":           "Состояние подключения изменилось во время проверки резервирования.",
	"RESERVE_MONITOR_INTENT_UNCONFIRMED":         "Не удалось подтвердить условия переключения. Переключение не запущено.",
	"RESERVE_NO_REACHABLE_SERVER":                "Ни один доступный для выбора сервер не подтвердил соединение.",
	"RESERVE_TRANSACTION_RECOVERY_REQUIRED":      "Требуется восстановление незавершённого изменения резервирования.",
	"SETTINGS_CHANGED":                           "Настройки изменились во время операции.",
	"SERVER_CATALOG_CHANGED":                     "Список серверов изменился во время операции.",
	"SERVER_SOURCE_REMOVE_FAILED":                "Не удалось подтвердить удаление серверов источника.",
	"SUBSCRIPTION_PROFILE_CHANGED":               "Ожидающие параметры или активный сервер изменились.",
	"SUBSCRIPTION_PROFILE_APPLY_FAILED":          "Не удалось применить ожидающие параметры подписки.",
	"SUBSCRIPTION_PROFILE_VPN_ROLLED_BACK":       "Связь с новыми параметрами подписки не подтверждена.",
	"SUBSCRIPTION_FETCH_FAILED":                  "Не удалось получить данные подписки.",
	"HTTP_ERROR":                                 "Не удалось скачать подписку.",
	"DOWNLOAD_TIMEOUT":                           "Сервер подписки не ответил вовремя.",
	"SUBSCRIPTION_DEVICE_LIMIT_REACHED":          "Достигнут лимит устройств подписки.",
	"SUBSCRIPTION_DEVICE_ID_REJECTED":            "Провайдер отклонил идентификатор клиента подписки.",
	"ROUTING_POLICY_INVALID":                     "Не удалось сформировать действующую политику маршрутизации.",
	"GEODATA_SCHEDULE_UNCONFIRMED":               "Не удалось подтвердить настройки обновления геоданных.",
}

// XrayConfigRollback carries previous-config evidence separately from VPN
// traffic proof. Err retains the original error handling contract.
type XrayConfigRollback struct {
	Err      error
	Restored bool
}

func (e *XrayConfigRollback) Error() string { return e.Err.Error() }
func (e *XrayConfigRollback) Unwrap() error { return e.Err }

// PreserveXrayRollback keeps structured evidence when an area substitutes its
// existing user-visible error for the lower-level diagnostic.
func PreserveXrayRollback(original, public error) error {
	var rollback *XrayConfigRollback
	if errors.As(original, &rollback) {
		return &XrayConfigRollback{Err: public, Restored: rollback.Restored}
	}
	return public
}

func diagnosticCause(err error, action string, budget *int) string {
	if err == nil || *budget <= 0 {
		return ""
	}
	*budget = *budget - 1
	if err == errQueueWaitTimeout {
		return "QUEUE_WAIT_TIMEOUT"
	}
	if action == ReserveSwitchAction {
		// A monitor guard wraps the generic runtime sentinel for callers, but
		// the diagnostic report can identify its allowlisted outer cause.
		code := err.Error()
		if strings.HasPrefix(code, "RESERVE_MONITOR_") && diagnosticErrorText[code] != "" {
			return code
		}
	}
	switch nested := err.(type) {
	case *XrayConfigRollback:
		return "XRAY_APPLY_FAILED"
	case interface{ Unwrap() []error }:
		fallback := ""
		for _, cause := range nested.Unwrap() {
			if code := diagnosticCause(cause, action, budget); code != "" {
				if code != "RESERVE_TRANSACTION_RECOVERY_REQUIRED" {
					return code
				}
				fallback = code
			}
			if *budget <= 0 {
				break
			}
		}
		return fallback
	case interface{ Unwrap() error }:
		if code := diagnosticCause(nested.Unwrap(), action, budget); code != "" {
			return code
		}
	}
	if err == context.DeadlineExceeded {
		return "OPERATION_TIMEOUT"
	}
	code, _, _ := strings.Cut(err.Error(), ":")
	if (code == "HTTP_ERROR" || code == "DOWNLOAD_TIMEOUT") && action != SourceRefreshAction {
		return ""
	}
	if code != "OPERATION_FAILED" && diagnosticErrorText[code] != "" {
		return code
	}
	return ""
}

func diagnosticAction(action string) any {
	switch action {
	case ReserveModeAction, ReserveSelectAction, ReserveSwitchAction, SourceRefreshAction, SourceRemovalAction, SourceProfileApplyAction, SourceReserveRearmAction,
		"servers:activate", "servers:deactivate", "servers:active-health", "servers:check", "servers:failover",
		"servers:quality", "routes:geodata", "routes:policy", "routes:native-domain":
		return action
	default:
		return nil
	}
}

func failureReport(ev map[string]any) map[string]any {
	if ev["event"] != "failed" {
		return nil
	}
	id, _ := ev["operationId"].(string)
	if !ValidOperationID(id) {
		return nil
	}
	code, _ := ev["failureCode"].(string)
	if diagnosticErrorText[code] == "" {
		code, _ = ev["errorCode"].(string)
		if diagnosticErrorText[code] == "" {
			code = "OPERATION_FAILED"
		}
	}
	action, _ := ev["operationAction"].(string)
	phase, _ := ev["failedPhase"].(string)
	var phaseValue, config, vpn any
	if enumHas(phase, publicPhases...) && phase != "finished" {
		phaseValue = phase
	}
	if ev["configurationRollback"] == "restored" {
		config = "restored"
		vpn = "unconfirmed"
		if ev["vpnRecovery"] == "verified" {
			vpn = "verified"
		}
	} else if ev["configurationRollback"] == "unconfirmed" {
		config, vpn = "unconfirmed", "unconfirmed"
	}
	typ, _ := ev["operationType"].(string)
	publicType := PublicType(typ)
	publicAction := diagnosticAction(action)
	if publicType == "unknown" && publicAction != nil {
		publicType = PublicType(action)
	}
	var configText, vpnText any
	switch config {
	case "restored":
		configText = "Предыдущая конфигурация восстановлена."
	case "unconfirmed":
		configText = "Откат конфигурации не подтверждён."
	}
	switch vpn {
	case "verified":
		vpnText = "Восстановление VPN подтверждено."
	case "unconfirmed":
		vpnText = "Восстановление не подтверждено."
	}
	report := map[string]any{"operationId": id, "operationType": publicType, "action": publicAction,
		"failedAt": PublicTimestamp(ev["timestamp"]), "phase": phaseValue, "errorCode": code, "errorText": diagnosticErrorText[code],
		"configurationRollback": config, "configurationRollbackText": configText, "vpnRecovery": vpn, "vpnRecoveryText": vpnText}
	if action == "routes:native-domain" {
		if d, ok := ev["nativeRouteDetails"].(map[string]any); ok {
			change, _ := d["change"].(string)
			step, _ := d["step"].(string)
			outcome, _ := d["routerOutcome"].(string)
			if details := nativeRouteDetails(change, step, outcome); details != nil {
				report["nativeRouteDetails"] = details
			}
		}
	}
	if code == NativeDomainMismatchCode && action == "routes:native-domain" {
		if details := nativeDomainDiagnostic(ev["nativeDomainMismatch"]); details != nil {
			report["nativeDomainMismatch"] = details
		}
	}
	return report
}
