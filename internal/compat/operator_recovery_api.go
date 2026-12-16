package compat

import (
	"context"
	"encoding/json"
	"net/http"
	"sync"
	"sync/atomic"

	"github.com/BROadmin/broray/internal/cgi"
	"github.com/BROadmin/broray/internal/strictjson"
)

type OperatorRecoveryHooks struct {
	Plan                    func() (map[string]any, error)
	Start                   func(string, string) (map[string]any, error)
	Status                  func(string) (map[string]any, error)
	SourceRefreshDiagnostic func(context.Context) map[string]any
}

var operatorRecoveryDeps atomic.Pointer[Deps]
var operatorRecoveryAPIOnce sync.Once

// Dedicated authenticated CGIs are reachable before normal areas can start.
// They never resubmit the original operation to the normal action queue.
func InstallOperatorRecoveryAPI(d *Deps) {
	operatorRecoveryDeps.Store(d)
	operatorRecoveryAPIOnce.Do(func() {
		cgi.RegisterRaw("/api/operations/recovery-plan.cgi", handleOperatorPlan, cgi.Methods(http.MethodGet))
		cgi.RegisterRaw("/api/operations/recovery-start.cgi", handleOperatorStart, cgi.POST(), cgi.Limit(1024))
		cgi.RegisterRaw("/api/operations/recovery-status.cgi", handleOperatorStatus, cgi.POST(), cgi.Limit(128))
	})
}

func ServeOperatorRecovery(w http.ResponseWriter, r *http.Request) bool {
	switch r.URL.Path {
	case "/api/operations/recovery-plan.cgi", "/api/operations/recovery-start.cgi", "/api/operations/recovery-status.cgi":
		return cgi.Serve(w, r, r.URL.Path, nil)
	}
	return false
}

func operatorHooks(c *cgi.Req) *OperatorRecoveryHooks {
	d := operatorRecoveryDeps.Load()
	if d == nil || d.OperatorRecovery == nil {
		WriteOps(c.W, 503, map[string]any{"ok": false, "errorCode": "STATE_UNAVAILABLE", "message": "Восстановление сейчас недоступно. Сохраните диагностику."})
		return nil
	}
	return d.OperatorRecovery
}

func writeOperatorResult(c *cgi.Req, status int, data map[string]any, err error) {
	if err != nil {
		code := "RECOVERY_BLOCKED"
		if queue, ok := err.(*QueueError); ok {
			code = queue.Code
		}
		status = 409
		if code == "STATE_UNAVAILABLE" {
			status = 503
		}
		message := "Восстановление не подтверждено. Проверьте незавершённую операцию и сохраните диагностический отчёт."
		if code == "UPDATE_MAINTENANCE_RECOVERY_REQUIRED" {
			message = "Обновление ожидает подтверждения исходной операции. Проверьте квитанцию и сохраните диагностический отчёт."
		}
		WriteOps(c.W, status, map[string]any{"ok": false, "errorCode": code, "message": message})
		return
	}
	if data == nil {
		data = map[string]any{}
	}
	data["ok"] = true
	WriteOps(c.W, status, data)
}

func handleOperatorPlan(c *cgi.Req) {
	if _, ok := OpsBody(c); !ok {
		return
	}
	hooks := operatorHooks(c)
	if hooks == nil {
		return
	}
	if hooks.Plan == nil {
		writeOperatorResult(c, 503, nil, &QueueError{"STATE_UNAVAILABLE"})
		return
	}
	data, err := hooks.Plan()
	writeOperatorResult(c, 200, data, err)
}

func handleOperatorStart(c *cgi.Req) {
	body, ok := operatorBody(c)
	if !ok {
		return
	}
	var nonce, plan string
	var confirm bool
	if len(body) != 3 || json.Unmarshal(body["nonce"], &nonce) != nil || !nonceRe.MatchString(nonce) || json.Unmarshal(body["planHash"], &plan) != nil || !validRecoveryPlan(plan) || json.Unmarshal(body["confirmInterruption"], &confirm) != nil || !confirm {
		cgi.WriteErr(c.W, cgi.E(400, "INVALID_REQUEST", "Требуется подтверждение точного плана восстановления и возможного прерывания VPN."))
		return
	}
	hooks := operatorHooks(c)
	if hooks == nil {
		return
	}
	if hooks.Start == nil {
		writeOperatorResult(c, 503, nil, &QueueError{"STATE_UNAVAILABLE"})
		return
	}
	data, err := hooks.Start(nonce, plan)
	writeOperatorResult(c, 202, data, err)
}

func handleOperatorStatus(c *cgi.Req) {
	body, ok := operatorBody(c)
	if !ok {
		return
	}
	var nonce string
	if len(body) != 1 || json.Unmarshal(body["nonce"], &nonce) != nil || !nonceRe.MatchString(nonce) {
		cgi.WriteErr(c.W, cgi.E(400, "INVALID_REQUEST", "Некорректный идентификатор восстановления."))
		return
	}
	hooks := operatorHooks(c)
	if hooks == nil {
		return
	}
	if hooks.Status == nil {
		writeOperatorResult(c, 503, nil, &QueueError{"STATE_UNAVAILABLE"})
		return
	}
	data, err := hooks.Status(nonce)
	writeOperatorResult(c, 200, data, err)
}

// OpsBody checks the existing operations transport contract. Recovery also
// requires unambiguous fields: encoding/json otherwise keeps the last value
// of a repeated key, including a key written using JSON escapes.
func operatorBody(c *cgi.Req) (map[string]json.RawMessage, bool) {
	body, ok := OpsBody(c)
	if !ok {
		return nil, false
	}
	if _, err := strictjson.Decode(c.Body()); err != nil {
		cgi.WriteErr(c.W, cgi.E(400, "INVALID_REQUEST", "Повторяющиеся или неоднозначные поля запроса не поддерживаются."))
		return nil, false
	}
	return body, true
}
