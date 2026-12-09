// Package xray ports the 3.x "xray" WebUI area (contract:
// docs/contracts/keenetic-xray.md §3): status, lifecycle, config check,
// pinned-version catalog, the asynchronous install job, diagnostics and the
// Xray log rotation. It also provides Services.XrayApplyConfig/XrayRunning.
package xray

import (
	"context"
	"errors"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/BROadmin/broray/internal/cgi"
	"github.com/BROadmin/broray/internal/compat"
	"github.com/BROadmin/broray/modules/reserve"
)

func init() { compat.Area("xray", 50, setup) }

type service struct {
	d      *compat.Deps
	lifeMu sync.Mutex // start/stop/restart, config apply and the binary swap

	cacheMu         sync.Mutex
	cache           map[string]any
	cacheAt         time.Time
	cachePID        string
	cacheGeneration uint64
	cacheRefresh    *statusRefresh

	jobs                   sync.WaitGroup
	resourceProbe          func() (storageResources, error)
	archiveHeaderValidator func([]byte) error // synthetic executable fixtures only
}

var (
	current atomic.Pointer[service]
	regOnce sync.Once
)

func newService(d *compat.Deps) *service { return &service{d: d} }

func setup(d *compat.Deps) error {
	s := newService(d)
	current.Store(s)
	regOnce.Do(register)
	d.Svc.XrayApplyConfig = func(ctx context.Context, cfg []byte) error { return current.Load().ApplyConfig(ctx, cfg) }
	d.Svc.XrayValidateConfig = func(ctx context.Context, cfg []byte) error { return current.Load().ValidateConfig(ctx, cfg) }
	d.Svc.XrayValidateStagedConfig = func(ctx context.Context, cfg []byte, assets *os.File) error {
		return current.Load().ValidateStagedConfig(ctx, cfg, assets)
	}
	d.Svc.XrayRunning = func() bool { return d.App.Xray.Running() }
	compat.RegisterSnapshot("xray", func(ctx context.Context) (map[string]any, error) {
		return current.Load().statusCached(ctx), ctx.Err()
	})
	if d.Maintenance {
		d.App.Xray.RecordBootDecision("skipped", "maintenance")
		return nil
	}
	d.App.Xray.RecordBootDecision("pending", "checking_prerequisites")
	s.recoverInstall()
	go s.logMaintenance(d.Ctx)
	go func() {
		s.bootstrapInstall(d.Ctx)
		s.bootStart(d.Ctx)
	}()
	return nil
}

func register() {
	cgi.RegisterRaw("/api/xray/status.cgi", func(c *cgi.Req) {
		// The 3.x CGI prints the pre-enveloped status as is.
		cgi.WriteJSON(c.W, 200, map[string]any{"success": true, "data": current.Load().statusCached(c.R.Context()), "error": nil})
	})
	for _, a := range []string{"start", "stop", "restart"} {
		action := a
		cgi.Register("/api/xray/"+action+".cgi", func(c *cgi.Req) (any, error) { return current.Load().handleLifecycle(c, action) }, cgi.POST())
	}
	cgi.Register("/api/xray/check-config.cgi", func(c *cgi.Req) (any, error) { return current.Load().handleCheckConfig(c) }, cgi.POST())
	cgi.Register("/api/xray/update-check.cgi", func(c *cgi.Req) (any, error) { return current.Load().handleUpdateCheck(c) }, cgi.POST())
	cgi.Register("/api/xray/diagnostics.cgi", func(c *cgi.Req) (any, error) { return current.Load().handleDiagnostics(c) })
	invalid := cgi.TooLarge(cgi.E(400, "XRAY_INSTALL_REQUEST_INVALID", "Некорректный запрос выбора версии Xray. Обновите список версий."))
	cgi.RegisterRaw("/api/xray/install.cgi", func(c *cgi.Req) { current.Load().handleLaunch(c, "install") }, cgi.POST(), cgi.Limit(4096), invalid)
	cgi.RegisterRaw("/api/xray/update.cgi", func(c *cgi.Req) { current.Load().handleLaunch(c, "update") }, cgi.POST())
	cgi.RegisterRaw("/api/xray/reinstall.cgi", func(c *cgi.Req) { current.Load().handleLaunch(c, "reinstall") }, cgi.POST())
	cgi.RegisterRaw("/api/xray/uninstall.cgi", func(c *cgi.Req) { current.Load().handleLaunch(c, "uninstall") }, cgi.POST(), cgi.Limit(4096), invalid)
	cgi.Register("/api/xray/operation-status.cgi", func(c *cgi.Req) (any, error) { return current.Load().handleOperationStatus(c) })
}

// bootStart is 3.x S24broray start at boot: run Xray when its binary and
// config exist. Deviation: also requires an active server (config/active-server),
// so a deactivated BROray stays stopped after a router restart.
func (s *service) bootStart(ctx context.Context) {
	record := s.d.App.Xray.RecordBootDecision
	if s.maintenanceBlocksAuto() {
		record("skipped", "maintenance")
		return
	}
	for _, check := range []struct{ path, missing string }{
		{s.d.Root.XrayBinary(), "binary_missing"},
		{s.d.Root.XrayConfig(), "config_missing"},
		{s.d.Path("config", "active-server"), "no_active_server"},
	} {
		if _, err := os.Stat(check.path); err != nil {
			reason := "prerequisite_read_failed"
			if os.IsNotExist(err) {
				reason = check.missing
			}
			record("skipped", reason)
			return
		}
	}
	if s.d.App.Xray.Running() {
		record("skipped", "already_running")
		return
	}
	record("pending", "waiting_for_clock")
	waitClock(ctx, s.d.Log.Printf)
	if out, err := s.lifecycle(ctx, "boot-start"); err != nil {
		result, reason := "failed", "process_start_failed"
		switch {
		case ctx.Err() != nil:
			result, reason = "skipped", "cancelled"
		case errors.Is(err, reserve.ErrProfileBootHeld):
			result, reason = "skipped", "profile_stopped"
		case errors.Is(err, errMaintenanceRequired):
			result, reason = "skipped", "maintenance"
		case errors.Is(err, errConfigValidation):
			reason = "config_validation_failed"
		case errors.Is(err, errProcessNotRunning):
			reason = "process_not_running"
		}
		record(result, reason)
		s.d.Log.Printf("xray: boot start failed: %v %s", err, out)
		return
	}
	record("running", "")
	s.d.Log.Printf("xray: started at boot")
}

// Boot clock guard (CODEX-REPORT-EMU, XRAY_26_10_31_ARMV7_VM_INIT_PANIC):
// Xray 26.10.31 panics at start when the system clock is near 1970 (it
// derives the uTLS Chrome version from the date). A router without a
// battery clock may start BROray before NTP; wait for a sane clock, then
// start anyway.
var (
	clockNow      = time.Now
	clockMinYear  = 2025
	clockWaitStep = 5 * time.Second
	clockWaitMax  = 10 * time.Minute
)

func waitClock(ctx context.Context, logf func(string, ...any)) {
	if clockNow().Year() >= clockMinYear {
		return
	}
	logf("xray: system clock %s is not set yet; waiting up to %s for NTP before starting Xray", clockNow().UTC().Format(time.RFC3339), clockWaitMax)
	deadline := time.Now().Add(clockWaitMax)
	for clockNow().Year() < clockMinYear && time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return
		case <-time.After(clockWaitStep):
		}
	}
	if clockNow().Year() < clockMinYear {
		logf("xray: clock still not set after %s; starting Xray anyway", clockWaitMax)
	}
}
