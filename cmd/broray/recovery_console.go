package main

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"sync"
	"syscall"
	"time"

	"github.com/BROadmin/broray/internal/app"
	"github.com/BROadmin/broray/internal/compat"
	"github.com/BROadmin/broray/internal/control"
	"github.com/BROadmin/broray/internal/keenetic"
	"github.com/BROadmin/broray/internal/platform"
	"github.com/BROadmin/broray/internal/web"
	"github.com/BROadmin/broray/modules/reserve"
)

// runRecoveryConsole retains runDaemon's kernel guard and serves only
// authenticated diagnostics and the narrow typed operator-recovery API.
// It never starts normal areas, their loops, or Xray;
// a management listener is deliberately not normal daemon readiness.
func runRecoveryConsole(ctx context.Context, a *app.App, d *compat.Deps, reason string, attempt ...error) int {
	// A separate repair worker must never promote itself into the daemon.
	return startupRecoveryConsole(ctx, a, d, 0, reason, attempt...)
}

const retryStartup = -1

func startupRecoveryConsole(ctx context.Context, a *app.App, d *compat.Deps, delay time.Duration, reason string, attempt ...error) int {
	if !d.DaemonGuard.Owns(a.Root.DaemonLock()) {
		return 1
	}
	a.Xray.RecordBootDecision("skipped", "recovery_required")
	var admission sync.Mutex
	retryNow := make(chan struct{}, 1)
	var restarting bool
	var lastRequest time.Time
	var tick <-chan time.Time
	var timer *time.Timer
	if delay > 0 {
		timer = time.NewTimer(delay)
		defer timer.Stop()
		tick = timer.C
	}
	status := func() map[string]any {
		next := "Сохраните диагностический отчёт. Требуется штатное восстановление исходной транзакции; удаление блокировки не подтверждает откат."
		if len(attempt) > 0 {
			switch {
			case errors.Is(attempt[0], platform.ErrLocked):
				next = "Другая операция ещё удерживает доступ. Дождитесь её завершения."
			case errors.Is(attempt[0], compat.ErrOwnerCheckpoint):
				next = "Не удалось подтвердить копию записи о прерванной операции. Исходные данные сохранены. Скачайте диагностический отчёт."
			case errors.Is(attempt[0], reserve.ErrProbeWorkspaceUnconfirmed):
				next = "Не удалось подтвердить остановку проверки сервера. Сохраните отчёт. Если проверка зависла, перезагрузите роутер для повторного автоматического восстановления."
			case errors.Is(attempt[0], compat.ErrSourceSyncRecoveryPending):
				next = "Не удалось подтвердить состояние подписки и резерва. Скачайте отчёт для проверки данных восстановления. Сохраните блокировку и рабочие файлы."
			}
		}
		if reason == "UPDATE_MAINTENANCE_RECOVERY_REQUIRED" {
			next = "Обновление ожидает подтверждения исходной транзакции. Проверьте квитанцию запроса обновления и скачайте отчёт. Повторное выполнение исходного действия заблокировано."
		}
		if delay > 0 {
			next += " BROray автоматически повторит восстановление. Если данные повреждены, сохраните отчёт и используйте проверенную резервную копию."
		}
		return map[string]any{"recoveryRequired": true, "managementReady": true, "runtimeReady": false,
			"reason": reason, "globalOperation": d.Lock.JSON(), "version": app.Version,
			"nextStep": next, "canRetry": delay > 0}
	}
	api := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/recovery/retry.cgi" {
			if r.Method != http.MethodPost || r.Header.Get("X-BROray-Request") != "operations" || !compat.OriginAllowed(r) {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			admission.Lock()
			defer admission.Unlock()
			if delay <= 0 || restarting || time.Since(lastRequest) < 3*time.Minute || d.Lock.ExternalBusy() {
				w.WriteHeader(http.StatusConflict)
				return
			}
			restarting = true
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusAccepted)
			_ = json.NewEncoder(w).Encode(map[string]bool{"accepted": true})
			retryNow <- struct{}{}
			return
		}
		if r.URL.Path == "/api/operations/recovery-start.cgi" && r.Method == http.MethodPost {
			// Do not race an admitted manual repair while its worker is starting.
			admission.Lock()
			defer admission.Unlock()
			if restarting {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			defer func() { lastRequest = time.Now() }()
		}
		if compat.ServeOperatorRecovery(w, r) {
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		if r.Method != http.MethodGet || (r.URL.Path != "/api/recovery/status.cgi" && r.URL.Path != "/api/recovery/report.cgi") {
			w.WriteHeader(http.StatusServiceUnavailable)
			_ = json.NewEncoder(w).Encode(map[string]any{"success": false, "error": map[string]string{"code": "RECOVERY_REQUIRED", "message": "Изменения заблокированы до подтверждённого восстановления."}})
			return
		}
		data := status()
		if r.URL.Path == "/api/recovery/report.cgi" {
			data["reportKind"], data["schemaVersion"] = "broray-recovery-diagnostics", 1
			data["xrayLifecycle"] = a.Xray.LifecycleReport()
			var sourceAttempt error
			if len(attempt) != 0 {
				sourceAttempt = attempt[0]
			}
			if source := sourceRefreshDiagnostic(r.Context(), a.Root, sourceAttempt); source != nil {
				data["sourceRefreshRecovery"] = source
			}
			w.Header().Set("Content-Disposition", `attachment; filename="broray-recovery.json"`)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"success": true, "data": data})
	})
	var verifier keenetic.CredentialVerifier = &lazyVerifier{a: a}
	if devVerifierOverride != nil {
		verifier = devVerifierOverride
	}
	lanHandler := web.NewServer(a, verifier)
	lanHandler.Recovery = api
	bind := a.Cfg.ListenAddress
	if bind == "" {
		probe, cancel := context.WithTimeout(ctx, 20*time.Second)
		lan, err := a.LAN(probe)
		cancel()
		if err != nil {
			a.Log.Printf("recovery LAN address unknown: %v", err)
			bind = "0.0.0.0"
		} else {
			bind = lan
		}
	}
	listener, err := net.Listen("tcp", net.JoinHostPort(bind, strconv.Itoa(a.Cfg.WebPort)))
	if err != nil {
		a.Log.Printf("recovery management listen: %v", err)
		if tick != nil {
			select {
			case <-ctx.Done():
			case <-tick:
				return retryStartup
			}
		}
		return 1
	}
	defer listener.Close()
	server := &http.Server{Handler: lanHandler, ReadHeaderTimeout: 15 * time.Second, ReadTimeout: 30 * time.Second, WriteTimeout: 30 * time.Second, MaxHeaderBytes: 32 << 10}
	go serveWeb(ctx, server, listener, a.Log)
	stop := make(chan struct{}, 1)
	requestStop := func() {
		select {
		case stop <- struct{}{}:
		default:
		}
	}
	ctlHandler := web.NewControlServer(a)
	ctlHandler.Recovery = api
	mux := http.NewServeMux()
	token, tokenErr := control.EnsureToken(a.Root)
	if tokenErr != nil {
		a.Log.Printf("recovery control token unavailable: %v", tokenErr)
	}
	control.Mount(mux, app.Version, token, requestStop)
	mux.Handle("/", ctlHandler)
	controlServer := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == control.PingPath {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusServiceUnavailable)
			_ = json.NewEncoder(w).Encode(map[string]any{"success": false, "data": status()})
			return
		}
		mux.ServeHTTP(w, r)
	}), ReadHeaderTimeout: 10 * time.Second}
	// An existing path can belong to an unconfirmed listener. Keep LAN
	// diagnostics available rather than unlinking that path to bypass it.
	socket, socketErr := net.Listen("unix", a.Root.DaemonSocket())
	if socketErr != nil {
		a.Log.Printf("recovery control path retained: %v", socketErr)
	} else {
		if unix, ok := socket.(*net.UnixListener); ok {
			unix.SetUnlinkOnClose(false)
		}
		owned, statErr := os.Lstat(a.Root.DaemonSocket())
		_ = os.Chmod(a.Root.DaemonSocket(), 0600)
		defer func() {
			_ = socket.Close()
			current, err := os.Lstat(a.Root.DaemonSocket())
			if statErr == nil && err == nil && os.SameFile(owned, current) {
				_ = os.Remove(a.Root.DaemonSocket())
			}
		}()
		go func() { _ = controlServer.Serve(socket) }()
	}
	a.Log.Printf("recovery-only management on http://%s/; normal runtime NOT ready: %s", listener.Addr(), reason)
	sig := make(chan os.Signal, 2)
	signal.Notify(sig, syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP)
	defer signal.Stop(sig)
	retry := false
waiting:
	for {
		select {
		case <-ctx.Done():
			break waiting
		case <-stop:
			break waiting
		case <-sig:
			break waiting
		case <-retryNow:
			retry = true
			break waiting
		case <-tick:
			if !admission.TryLock() {
				timer.Reset(delay)
				continue
			}
			// The manual worker has a three-minute deadline and holds both
			// installer and launcher exclusions before requesting shutdown.
			if time.Since(lastRequest) < 3*time.Minute || d.Lock.ExternalBusy() {
				admission.Unlock()
				timer.Reset(delay)
				continue
			}
			restarting = true
			admission.Unlock()
			retry = true
			break waiting
		}
	}
	shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	lanErr := server.Shutdown(shutdown)
	ctlErr := controlServer.Shutdown(shutdown)
	if retry && lanErr == nil && ctlErr == nil && d.DaemonGuard.Owns(a.Root.DaemonLock()) {
		select {
		case <-ctx.Done():
		case <-stop:
		case <-sig:
		default:
			return retryStartup
		}
	}
	return 1
}
