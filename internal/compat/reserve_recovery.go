package compat

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"time"

	"github.com/BROadmin/broray/internal/platform"
	"github.com/BROadmin/broray/internal/strictjson"
	"github.com/BROadmin/broray/modules/reserve"
)

const ReserveModeAction = "servers:reserve-mode"
const ReserveSwitchAction = "servers:reserve-switch"
const ReserveSelectAction = "servers:reserve-select"
const DPIProfileAction = "servers:dpi-profile"

// Source removal shares the durable selection journal and its recovery owner.
const SourceRemovalAction = "subscriptions:remove-source"
const SourceRefreshAction = "subscriptions:refresh"
const SourceProfileApplyAction = "subscriptions:apply-profile"
const SourceReserveRearmAction = "servers:source-reserve-rearm"
const SourceReserveRearmOwner = "SOURCE_RESERVE_REARM"
const ReserveOperationTarget = "reserve"

// PendingReserveTransaction reports every retained reserve-domain owner. It
// grants no recovery authority and never adopts an ambiguous/on-disk owner.
func (g *GlobalLock) PendingReserveTransaction() (Holder, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.ambiguous || !g.daemonOwned || g.cur == nil || !g.cur.Pending ||
		!g.cur.DaemonOwnedReserve || !daemonReserveHolder(g.cur) {
		return Holder{}, false
	}
	return *g.cur, true
}

func (g *GlobalLock) PendingReserveSwitch() (Holder, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.ambiguous || !g.daemonOwned || g.cur == nil || !g.cur.Pending ||
		!g.cur.DaemonOwnedReserve || !daemonReserveHolder(g.cur) || g.cur.Action != ReserveSwitchAction {
		return Holder{}, false
	}
	return *g.cur, true
}

// FinishReserveSwitch preserves the exact in-process fence until a verified
// journal finalization succeeds. The callback must not call GlobalLock methods.
func (g *GlobalLock) FinishReserveSwitch(root platform.Root, daemon *platform.Lock, owner Holder, finish func() error) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if !daemon.Owns(root.DaemonLock()) || !g.daemonOwned || g.ambiguous || g.cur == nil || *g.cur != owner ||
		!owner.Pending || !owner.DaemonOwnedReserve || !daemonReserveHolder(&owner) || owner.Action != ReserveSwitchAction ||
		g.file != filepath.Join(root.Run(), "global-operation.json") || g.ownerMatchesLocked() != nil || finish == nil {
		return ErrReserveTransactionPending
	}
	// Retain both kernel locks throughout the local finalization. Never adopt a
	// launcher or installer operation that starts while online proof is running.
	installer, err := platform.TryLockNoFollow(root.InstallerLock())
	if err != nil {
		return err
	}
	defer installer.Release()
	launcher, err := platform.TryLockNoFollow(root.LauncherLock())
	if err != nil {
		return err
	}
	defer launcher.Release()
	if err := CheckSourceSyncWorkspaces(root); err != nil {
		return err
	}
	if err := reserve.CheckProbeWorkspaces(root); err != nil {
		return err
	}
	if err := finish(); err != nil {
		return err
	}
	if !daemon.Owns(root.DaemonLock()) || !installer.Owns(root.InstallerLock()) || !launcher.Owns(root.LauncherLock()) || !g.releaseLocked() {
		return ErrReserveTransactionPending
	}
	return platform.SyncDir(root.Run())
}

func (g *GlobalLock) FinishReserveSelection(root platform.Root, daemon *platform.Lock, original Holder, finish func(func() error) error) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if !daemon.Owns(root.DaemonLock()) || !g.daemonOwned || g.ambiguous || g.cur == nil ||
		!g.cur.Pending || !g.cur.DaemonOwnedReserve || !daemonReserveHolder(g.cur) ||
		(original.Action != ReserveModeAction && original.Action != ReserveSelectAction) ||
		g.cur.Action != original.Action || g.cur.Scope != original.Scope || g.cur.BundleID != original.BundleID ||
		g.cur.token != original.token || g.cur.StartedAt != original.StartedAt ||
		g.file != filepath.Join(root.Run(), "global-operation.json") || g.ownerMatchesLocked() != nil || finish == nil {
		return ErrReserveTransactionPending
	}
	installer, err := platform.TryLockNoFollow(root.InstallerLock())
	if err != nil {
		return err
	}
	defer installer.Release()
	launcher, err := platform.TryLockNoFollow(root.LauncherLock())
	if err != nil {
		return err
	}
	defer launcher.Release()
	if err := CheckSourceSyncWorkspaces(root); err != nil {
		return err
	}
	if err := reserve.CheckProbeWorkspaces(root); err != nil {
		return err
	}
	check := func() error {
		if !daemon.Owns(root.DaemonLock()) || !installer.Owns(root.InstallerLock()) || !launcher.Owns(root.LauncherLock()) {
			return ErrReserveTransactionPending
		}
		if g.ownerMatchesLocked() != nil {
			g.ambiguous = true
			return ErrReserveTransactionPending
		}
		return nil
	}
	if err := check(); err != nil {
		return err
	}
	if err := finish(check); err != nil {
		return err
	}
	if check() != nil || !g.releaseLocked() {
		return ErrReserveTransactionPending
	}
	return platform.SyncDir(root.Run())
}

func daemonReserveHolder(h *Holder) bool {
	return h.Scope == "operations" && h.BundleID == ReserveOperationTarget &&
		!h.Resumable && !h.DaemonOwnedXray && !h.DaemonOwnedPolicy &&
		reserveQueueAction(h.Action)
}

// ReconcileDaemonReserve retains the old fence throughout recovery, before any
// area or child starts. The callback must not call GlobalLock methods.
func (g *GlobalLock) ReconcileDaemonReserve(root platform.Root, guard *platform.Lock, pending bool, recoverReserve func() error) error {
	return g.reconcileDaemonReserve(root, guard, pending, false, false, recoverReserve)
}

func sourceOperation(action string) bool {
	return action == SourceRefreshAction || action == SourceProfileApplyAction || action == SourceRemovalAction
}
func validBinding(v string) bool {
	if len(v) != 64 {
		return false
	}
	raw, err := hex.DecodeString(v)
	return err == nil && v == hex.EncodeToString(raw)
}

// A durable rollback marker now guards subsequent catalogue changes.
func (g *GlobalLock) MarkSourceCatalogStarted() error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.cur == nil || !g.cur.SourcePreCatalog {
		return nil
	}
	if _, err := g.reserveQueueOwnerLocked(g.cur.Action, 0); err != nil {
		return err
	}
	g.cur.SourcePreCatalog = false
	if err := g.persistLocked(); err != nil {
		g.ambiguous = true
		return err
	}
	return nil
}

type ReserveRecoveryAuthority struct {
	SourceOperation string
	SwitchJournalID string
	Action          string
	StartedAt       time.Time
	Check           func() error
}

// ValidateIntent preserves each action's actual journal contract. Mode's hot
// disable and select's promotion intentionally share selection intents.
func (a ReserveRecoveryAuthority) ValidateIntent(r reserve.TransactionRecord) error {
	allowed := false
	switch a.Action {
	case "":
		allowed = true // explicitly checked absent-fence legacy contract
	case ReserveModeAction:
		allowed = r.Intent.Action == "enable" || r.Intent.Action == "disable" || r.Intent.Action == "exit-switch"
	case ReserveSelectAction:
		allowed = r.Intent.Action == "enable" || r.Intent.Action == "exit-switch"
	case ReserveSwitchAction:
		allowed = r.Intent.Action == "switch" && (a.SwitchJournalID == "" || a.SwitchJournalID == r.ID)
	case SourceReserveRearmAction:
		allowed = r.Intent.Action == "enable"
	case SourceRemovalAction, SourceRefreshAction, SourceProfileApplyAction:
		if a.Action == SourceRemovalAction && reserve.MatchesSourceDisable(r, a.SourceOperation) && a.Check != nil {
			return a.Check()
		}
		allowed = r.Intent.Action == "source-withdraw" || r.Intent.Action == "source-replace" || r.Intent.Action == reserve.SourceProfileTransactionAction || r.Intent.Action == reserve.SourceEmergencyProfileTransactionAction
	}
	if !allowed || a.Check == nil {
		return reserve.ErrTransactionUnconfirmed
	}
	return a.Check()
}

func (g *GlobalLock) ReconcileDaemonReserveChecked(root platform.Root, guard *platform.Lock, pending bool, recoverReserve func(ReserveRecoveryAuthority) error) error {
	return g.reconcileDaemonReserve(root, guard, pending, false, false, nil, recoverReserve)
}

// ReconcileDaemonDPI uses the same retained owner protocol, but only a DPI
// operation may authorize a profile recovery. Its callback must not call
// GlobalLock methods, start the main child, or recover a selection journal.
func (g *GlobalLock) ReconcileDaemonDPI(root platform.Root, guard *platform.Lock, pending bool, recoverProfile func() error) error {
	return g.reconcileDaemonReserve(root, guard, pending, true, false, recoverProfile)
}

// ReconcileDaemonSourceCatalog holds the exact persisted source owner while
// the corresponding subscription handler proves and retires its marker.
func (g *GlobalLock) ReconcileDaemonSourceCatalog(root platform.Root, guard *platform.Lock, recoverSource func(ReserveRecoveryAuthority) error) error {
	return g.reconcileDaemonReserve(root, guard, true, false, true, nil, recoverSource)
}

func (g *GlobalLock) reconcileDaemonReserve(root platform.Root, guard *platform.Lock, pending, profile, sourceCatalog bool, recoverReserve func() error, bound ...func(ReserveRecoveryAuthority) error) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	fail := errors.New("reserve recovery ownership not confirmed")
	if len(bound) > 1 || len(bound) == 1 && bound[0] == nil {
		return fail
	}
	hasRecovery := recoverReserve != nil || len(bound) == 1
	var h Holder
	runRecovery := func(expected os.FileInfo, raw []byte, action string, startedAt time.Time) error {
		if len(bound) == 0 {
			return recoverReserve()
		}
		check := func() error {
			if !guard.Owns(root.DaemonLock()) {
				return fail
			}
			current, data, err := readGlobalLockRecord(g.file)
			if expected == nil {
				if errors.Is(err, os.ErrNotExist) {
					return nil
				}
				return fail
			}
			if err != nil || !os.SameFile(expected, current) || sha256.Sum256(raw) != sha256.Sum256(data) {
				return fail
			}
			return nil
		}
		if err := check(); err != nil {
			return err
		}
		return bound[0](ReserveRecoveryAuthority{Action: action, StartedAt: startedAt, Check: check, SourceOperation: h.SourceOperation, SwitchJournalID: h.SwitchJournalID})
	}
	if !guard.Owns(root.DaemonLock()) || filepath.Clean(g.file) != filepath.Join(root.Run(), "global-operation.json") {
		return fail
	}
	if err := CheckSourceSyncWorkspaces(root); err != nil && !sourceCatalog {
		return err
	}
	g.daemonOwned = true
	st, data, err := readGlobalLockRecord(g.file)
	if errors.Is(err, os.ErrNotExist) {
		if sourceCatalog || g.ambiguous || g.cur != nil {
			return fail
		}
		if !pending {
			return nil
		}
		if !hasRecovery || g.externalBusyLocked() {
			return fail
		}
		if err := runRecovery(nil, nil, "", time.Time{}); err != nil {
			return err
		}
		if err := CheckSourceSyncWorkspaces(root); err != nil {
			return err
		}
		if !guard.Owns(root.DaemonLock()) || g.externalBusyLocked() {
			return fail
		}
		if _, _, err := readGlobalLockRecord(g.file); !errors.Is(err, os.ErrNotExist) {
			return fail
		}
		return nil
	}
	if err != nil {
		return err
	}
	if json.Unmarshal(data, &h) != nil {
		return fail
	}
	// Other recovery classes retain their handling when no matching journal
	// exists. Profile and selection journals must never borrow each other's owner.
	if !pending && (!h.DaemonOwnedReserve || (h.Action == DPIProfileAction) != profile) {
		return nil
	}
	v, err := strictjson.Decode(data)
	fields, ok := v.(map[string]any)
	if err != nil || !ok {
		return fail
	}
	for key, value := range fields {
		if value == nil {
			return fail
		}
		switch key {
		case "scope", "action", "bundleId", "pending", "resumable", "startedAt", "updatedAt", "daemonOwnedXray", "daemonOwnedPolicy", "daemonOwnedReserve", "reserveSwitchPreApply", "sourceOperation", "sourcePreCatalog", "switchJournalId":
		default:
			return fail
		}
	}
	if !h.DaemonOwnedReserve || !daemonReserveHolder(&h) || (h.Action == DPIProfileAction) != profile || h.StartedAt.IsZero() || h.UpdatedAt.IsZero() {
		return fail
	}
	if sourceCatalog && h.Action != SourceProfileApplyAction && h.Action != SourceRefreshAction {
		return fail
	}
	if h.ReserveSwitchPreApply && h.Action != ReserveSwitchAction {
		return fail
	}
	if h.SourceOperation != "" && (!sourceOperation(h.Action) || !validBinding(h.SourceOperation)) ||
		h.SourcePreCatalog && (h.SourceOperation == "" || h.Action != SourceRefreshAction && h.Action != SourceProfileApplyAction) ||
		h.SwitchJournalID != "" && (h.Action != ReserveSwitchAction || h.ReserveSwitchPreApply || !validBinding(h.SwitchJournalID)) {
		return fail
	}
	if h.SourcePreCatalog && pending && !sourceCatalog {
		return fail
	}
	earlySource := !pending && !sourceCatalog && h.SourcePreCatalog && !h.Pending
	settledSwitch := !pending && !h.Pending && h.SwitchJournalID != ""
	abandonedMonitor := !pending && h.Action == ReserveSwitchAction && h.ReserveSwitchPreApply && !h.Pending
	// Absence is not a commit/rollback receipt for a retained selection owner.
	if !pending && !profile && !sourceCatalog && !abandonedMonitor && !settledSwitch && (h.Action == ReserveModeAction || h.Action == ReserveSelectAction || h.Action == ReserveSwitchAction) {
		return errors.New("reserve recovery journal absent; retained owner requires diagnosis")
	}
	if g.cur != nil {
		if err := g.ownerMatchesLocked(); err != nil {
			return err
		}
	} else if !g.ambiguous {
		return fail
	}
	if g.externalBusyLocked() {
		return fail
	}
	if abandonedMonitor || earlySource || settledSwitch {
		if settledSwitch {
			if err := reserve.VerifySwitchSettlement(root, guard, h.SwitchJournalID); err != nil {
				return err
			}
		}
		if err := reserve.CheckProbeWorkspaces(root); err != nil {
			return err
		}
		if exists, err := reserve.TransactionPending(context.Background(), root); err != nil || exists {
			return errors.Join(fail, err)
		}
	} else {
		if !hasRecovery {
			return fail
		}
		if err := runRecovery(st, data, h.Action, h.StartedAt); err != nil {
			return err
		}
	}
	if err := CheckSourceSyncWorkspaces(root); err != nil {
		return err
	}
	if !guard.Owns(root.DaemonLock()) || g.externalBusyLocked() {
		return fail
	}
	g.cur, g.ownerInfo, g.ownerHash, g.ambiguous = &h, st, sha256.Sum256(data), false
	if !g.releaseLocked() {
		return fail
	}
	return platform.SyncDir(root.Run())
}
