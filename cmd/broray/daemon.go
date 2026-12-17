package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/signal"
	"strconv"
	"sync"
	"syscall"
	"time"

	keeneticArea "github.com/BROadmin/broray/areas/keenetic"
	"github.com/BROadmin/broray/areas/servers"
	"github.com/BROadmin/broray/areas/subscriptions"
	"github.com/BROadmin/broray/internal/app"
	"github.com/BROadmin/broray/internal/compat"
	"github.com/BROadmin/broray/internal/control"
	"github.com/BROadmin/broray/internal/installer"
	"github.com/BROadmin/broray/internal/keenetic"
	"github.com/BROadmin/broray/internal/platform"
	"github.com/BROadmin/broray/internal/web"
	"github.com/BROadmin/broray/modules/reserve"
	"github.com/BROadmin/broray/modules/routepolicy"
	"github.com/BROadmin/broray/modules/xray"
)

// devVerifierOverride is set only by the dev build tag (dev_auth.go).
var devVerifierOverride keenetic.CredentialVerifier

// lazyVerifier resolves the management endpoint (LAN IP:80) at first use so
// the daemon can start before KeeneticOS answers RCI.
type lazyVerifier struct {
	a    *app.App
	mu   sync.Mutex
	v    *keenetic.Verifier
	host string
}

func (l *lazyVerifier) Verify(ctx context.Context, login, password string) error {
	host := l.a.Cfg.Keenetic.ManagementHost
	if host == "" {
		lan, err := l.a.LAN(ctx)
		if err != nil {
			return keenetic.ErrUnavailable
		}
		host = lan
	}
	l.mu.Lock()
	if l.v == nil || l.host != host {
		addr, err := netip.ParseAddr(host)
		if err != nil {
			l.mu.Unlock()
			return keenetic.ErrUnavailable
		}
		v, err := keenetic.NewVerifier(keenetic.ManagementEndpoint{Address: addr, Port: uint16(l.a.Cfg.Keenetic.ManagementPort)})
		if err != nil {
			l.mu.Unlock()
			return keenetic.ErrUnavailable
		}
		l.v, l.host = v, host
	}
	v := l.v
	l.mu.Unlock()
	return v.Verify(ctx, login, password)
}

func runDaemon(root platform.Root) int {
	if err := root.EnsureDirs(); err != nil {
		fmt.Fprintln(os.Stderr, "broray: "+err.Error())
		return 1
	}
	lock, err := platform.TryLock(root.DaemonLock())
	if err != nil {
		if errors.Is(err, platform.ErrLocked) {
			fmt.Fprintln(os.Stderr, "broray: daemon already running (lock held)")
			return 3
		}
		fmt.Fprintln(os.Stderr, "broray: lock: "+err.Error())
		return 1
	}
	defer lock.Release()
	// Keep the kernel lease through every pass. Only the diagnostic-only path
	// can request another attempt, before any normal workers have started.
	for delay := 15 * time.Second; lock.Owns(root.DaemonLock()); delay = min(15*time.Minute, delay*4) {
		result := daemonAttempt(root, lock, delay)
		if result != retryStartup {
			return result
		}
	}
	return 1
}

func daemonAttempt(root platform.Root, lock *platform.Lock, delay time.Duration) int {
	cfg, err := platform.LoadConfig(root)
	if err != nil {
		fmt.Fprintln(os.Stderr, "broray: config: "+err.Error())
		return 1
	}
	logf, _ := os.OpenFile(root.Logs()+"/brorayd.log", os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	var out io.Writer = os.Stderr
	if logf != nil {
		defer logf.Close()
		out = io.MultiWriter(os.Stderr, logf)
	}
	logger := log.New(out, "", log.LstdFlags)
	logger.Printf("BROray %s starting (root %s, transport %s)", app.Version, root.Dir, cfg.Keenetic.WriteTransport)
	a := app.New(root, cfg, logger)
	defer a.HTTP.CloseIdleConnections()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	deps := compat.NewDeps(ctx, a)
	deps.DaemonGuard = lock
	configureOperatorRecovery(deps)
	var maintenance *installer.MaintenanceStartup
	updateJournal, err := installer.LoadJournal(root)
	if err != nil {
		logger.Printf("update journal not confirmed: %v", err)
		return startupRecoveryConsole(ctx, a, deps, delay, "UPDATE_JOURNAL_UNCONFIRMED")
	}
	if updateJournal != nil && updateJournal.Maintenance != nil && !updateJournal.Terminal() {
		maintenance, err = openLegacyMaintenance(root, updateJournal, lock)
		if err == nil {
			defer maintenance.Close()
			err = continueLegacyMaintenance(deps, maintenance)
		}
		if err != nil {
			logger.Printf("maintenance recovery not confirmed: %v", err)
			return startupRecoveryConsole(ctx, a, deps, delay, "UPDATE_MAINTENANCE_RECOVERY_REQUIRED")
		}
	}
	if maintenance == nil && (updateJournal == nil || updateJournal.Terminal()) {
		if restored, checkpointErr := deps.Lock.RestoreOwnerCheckpoint(root, lock); checkpointErr != nil {
			logger.Printf("operation checkpoint unavailable: %v", checkpointErr)
			return startupRecoveryConsole(ctx, a, deps, delay, "OWNER_CHECKPOINT_UNCONFIRMED", checkpointErr)
		} else if restored {
			logger.Print("operation record restored, verifying transaction before startup")
		}
	}
	// Restore an interrupted reserve decision before any area's background
	// work can start a child or reconcile the interface against partial state.
	pendingReserve, pendingProfile, reserveErr := reserve.PendingTransactions(ctx, root)
	if reserveErr == nil && pendingReserve && pendingProfile {
		reserveErr = reserve.ErrTransactionUnconfirmed
	}
	if reserveErr == nil {
		reserveErr = reserve.CheckProbeWorkspaces(root)
	}
	sourceCatalogPending := reserveErr == nil && compat.CheckSourceSyncWorkspaces(root) != nil
	// A selection journal must be checked against its owner before a stale
	// DPI owner can be reconciled without a profile journal.
	if reserveErr == nil && !pendingReserve && !sourceCatalogPending {
		reserveErr = deps.Lock.ReconcileDaemonDPI(root, lock, pendingProfile, func() error {
			recoveryCtx, cancel := context.WithTimeout(compat.WithFence(ctx), 90*time.Second)
			defer cancel()
			if err := servers.RecoverDPIProfile(recoveryCtx, deps, lock); err != nil {
				return err
			}
			if pending, err := reserve.TransactionPending(recoveryCtx, root); err != nil || pending {
				return errors.Join(reserve.ErrTransactionUnconfirmed, err)
			}
			return nil
		})
	}
	restoreReserve := func(ctx context.Context, record reserve.TransactionRecord, current []byte) error {
		return keeneticArea.RestoreReserveInterface(ctx, deps, lock, record, current)
	}
	if reserveErr == nil && sourceCatalogPending {
		if pendingProfile {
			reserveErr = reserve.ErrTransactionUnconfirmed
		} else {
			reserveErr = deps.Lock.ReconcileDaemonSourceCatalog(root, lock, func(authority compat.ReserveRecoveryAuthority) error {
				recoveryCtx, cancel := context.WithTimeout(compat.WithFence(ctx), 60*time.Second)
				defer cancel()
				if authority.Action == compat.SourceRefreshAction {
					if pendingReserve {
						restore := func(ctx context.Context, r reserve.TransactionRecord, current []byte, check func() error) error {
							return keeneticArea.RestoreReserveInterface(ctx, deps, lock, r, current, check)
						}
						if err := subscriptions.RecoverRefreshDisable(recoveryCtx, deps, lock, authority, restore); err != nil {
							return err
						}
					}
					return subscriptions.RecoverSourceRefresh(recoveryCtx, deps, lock, authority, true)
				}
				return subscriptions.RecoverPendingProfileCatalog(recoveryCtx, deps, lock, restoreReserve)
			})
		}
	} else if reserveErr == nil {
		reserveErr = deps.Lock.ReconcileDaemonReserveChecked(root, lock, pendingReserve, func(authority compat.ReserveRecoveryAuthority) error {
			recoveryCtx, cancel := context.WithTimeout(compat.WithFence(ctx), 60*time.Second)
			defer cancel()
			if !pendingReserve && authority.Action == compat.SourceRefreshAction {
				return subscriptions.RecoverSourceRefresh(recoveryCtx, deps, lock, authority, false)
			}
			if !pendingReserve && authority.Action == compat.SourceReserveRearmAction {
				return servers.RecoverSourceRearmOwner(recoveryCtx, deps, lock, authority)
			}
			restore := func(ctx context.Context, record reserve.TransactionRecord, current []byte, check func() error) error {
				return keeneticArea.RestoreReserveInterface(ctx, deps, lock, record, current, check)
			}
			validate := authority.ValidateIntent
			if authority.Action == compat.SourceReserveRearmAction {
				validate = func(r reserve.TransactionRecord) error {
					if err := authority.ValidateIntent(r); err != nil {
						return err
					}
					return servers.ValidateSourceRearmJournal(deps, r)
				}
			}
			return reserve.RecoverRequiredTransactionChecked(recoveryCtx, root, lock, reserve.RecoveryAuthority{Check: authority.Check, ValidateIntent: validate, Restore: restore})
		})
	}
	if reserveErr == nil {
		if pending, err := reserve.TransactionPending(ctx, root); err != nil || pending {
			reserveErr = errors.Join(reserve.ErrTransactionUnconfirmed, err)
		}
	}
	if reserveErr != nil {
		logger.Printf("reserve recovery required; startup retained pending state: %v", reserveErr)
		return startupRecoveryConsole(ctx, a, deps, delay, "RESERVE_TRANSACTION_RECOVERY_REQUIRED", reserveErr)
	}
	xrayOwnershipErr := deps.Lock.ReconcileDaemonXray(root, lock)
	pendingPolicy, err := routepolicy.RecoveryPending(ctx, root)
	if err != nil {
		logger.Printf("policy journal check: %v", err)
		return startupRecoveryConsole(ctx, a, deps, delay, "POLICY_JOURNAL_UNCONFIRMED")
	}
	if err := deps.Lock.ReconcileDaemonPolicy(root, lock, pendingPolicy, func() error {
		return routepolicy.RecoverPolicy(ctx, root, lock)
	}); err != nil {
		logger.Printf("policy recovery aborted startup: %v", errors.Join(xrayOwnershipErr, err))
		return startupRecoveryConsole(ctx, a, deps, delay, "POLICY_RECOVERY_REQUIRED")
	}
	// Register all area endpoints before opening the listener.
	if err := compat.StartAreas(deps); err != nil {
		logger.Printf("startup aborted: %v", err)
		return 1
	}

	// Control socket (root-only, no auth).
	_ = os.Remove(root.DaemonSocket())
	sock, err := net.Listen("unix", root.DaemonSocket())
	if err != nil {
		logger.Printf("control socket: %v", err)
		return 1
	}
	_ = os.Chmod(root.DaemonSocket(), 0o600)
	stopCh := make(chan struct{}, 1)
	// The shutdown token lets an installer of any version stop this daemon
	// through the socket (design §6); it is created once and kept.
	token, err := control.EnsureToken(root)
	if err != nil {
		logger.Printf("control token: %v (authenticated shutdown unavailable)", err)
	}
	ctl := web.NewControlServer(a)
	ctlMux := http.NewServeMux()
	control.Mount(ctlMux, app.Version, token, func() {
		select {
		case stopCh <- struct{}{}:
		default:
		}
	})
	control.MountBuildObservation(ctlMux, func(ctx context.Context, expected string) (control.BuildObservation, bool) {
		return observeInstallStatisticsBuild(ctx, a, expected)
	})
	ctlMux.Handle("/", ctl)
	ctlSrv := &http.Server{Handler: ctlMux, ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = ctlSrv.Serve(sock) }()

	// LAN listener.
	bind := cfg.ListenAddress
	if bind == "" {
		lctx, lcancel := context.WithTimeout(ctx, 20*time.Second)
		if lan, err := a.LAN(lctx); err == nil {
			bind = lan
		} else {
			logger.Printf("LAN address unknown (%v); binding all interfaces", err)
			bind = "0.0.0.0"
		}
		lcancel()
	}
	addr := net.JoinHostPort(bind, strconv.Itoa(cfg.WebPort))
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		logger.Printf("listen %s: %v", addr, err)
		return 1
	}
	if maintenance != nil {
		if err := finalizeLegacyMaintenance(ctx, root, maintenance); err != nil {
			// The domain receipt was confirmed. Retain the prior executable
			// and maintenance state if the final installer proof is missing.
			logger.Printf("maintenance update commit not confirmed: %v", err)
		}
	}
	go deps.Queue.Run(ctx)
	var verifier keenetic.CredentialVerifier = &lazyVerifier{a: a}
	if devVerifierOverride != nil {
		logger.Printf("WARNING: dev credential verifier active (BRORAY_DEV_LOGIN); not a router build")
		verifier = devVerifierOverride
	}
	// No WriteTimeout: routes export/delete/resume hold one POST open for the
	// whole operation (3.x contract; the page waits up to 8 h).
	webSrv := &http.Server{Handler: web.NewServer(a, verifier), ReadHeaderTimeout: 15 * time.Second, ReadTimeout: 120 * time.Second, MaxHeaderBytes: 32 << 10}
	go serveWeb(ctx, webSrv, ln, logger)
	go runInstallStatistics(ctx, a, ln.Addr().String())
	logger.Printf("WebUI on http://%s/", addr)

	// dev1 App.Boot/App.Loops are replaced by the areas (Xray start and
	// interface reconcile: areas/xray, areas/keenetic; health, auto-switch:
	// areas/servers; subscription schedule: areas/subscriptions).

	sig := make(chan os.Signal, 2)
	signal.Notify(sig, syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP)
	defer signal.Stop(sig)
	select {
	case s := <-sig:
		logger.Printf("signal %v: stopping", s)
	case <-stopCh:
		logger.Printf("stop requested via control socket")
	}
	cancel()
	// Stop new WebUI requests before waiting for an active UDP check. Its
	// temporary-route removal has a fresh 60-second context; allow five more
	// seconds for the job to finish. The installer stop wait must exceed this
	// daemon budget (UPD-3) before a candidate is used on a router.
	_ = ln.Close()
	shut, scancel := context.WithTimeout(context.Background(), 85*time.Second)
	defer scancel()
	udpWait, udpCancel := context.WithTimeout(shut, 65*time.Second)
	udpErr := deps.Svc.WaitKeeneticUDPJobs(udpWait)
	udpCancel()
	if udpErr != nil {
		logger.Printf("UDP route cleanup before shutdown: %v", udpErr)
	}
	webShut, webCancel := context.WithTimeout(shut, 10*time.Second)
	_ = webSrv.Shutdown(webShut)
	webCancel()
	_ = a.Xray.StopFor(shut, xray.StopShutdown)
	_ = ctlSrv.Shutdown(shut)
	_ = os.Remove(root.DaemonSocket())
	logger.Printf("stopped")
	if udpErr != nil {
		return 1
	}
	return 0
}

// serveWeb keeps the HTTP listener independent from the VPN lifecycle. A fatal
// Accept error must not leave a live daemon/control socket with no WebUI. Reuse
// the handler and its sessions, rebind only the original address, and leave Xray
// and router configuration alone. Cancellation closes the current listener even
// after it has been replaced; Shutdown must never trigger a new listener.
func serveWeb(ctx context.Context, srv *http.Server, first net.Listener, logger *log.Logger) {
	addr := first.Addr().String()
	ln := first
	for {
		if ctx.Err() != nil {
			_ = ln.Close()
			return
		}
		current := ln
		stopClose := context.AfterFunc(ctx, func() { _ = current.Close() })
		err := srv.Serve(current)
		stopClose()
		if ctx.Err() != nil || errors.Is(err, http.ErrServerClosed) {
			return
		}
		logger.Printf("web listener failed: %v; restoring %s", err, addr)
		for delay := time.Second; ; delay = min(delay*2, 30*time.Second) {
			timer := time.NewTimer(delay)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
			ln, err = net.Listen("tcp", addr)
			if err == nil {
				logger.Printf("web listener restored on %s", addr)
				break
			}
			logger.Printf("web listener restore failed: %v", err)
		}
	}
}
