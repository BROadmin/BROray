package routes

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"os"
	"regexp"
	"time"

	"github.com/BROadmin/broray/internal/compat"
	"github.com/BROadmin/broray/internal/keenetic"
	"github.com/BROadmin/broray/internal/platform"
	"github.com/BROadmin/broray/modules/routepolicy"
)

var (
	errNativeUpdateRecovery    = errors.New("DOMAIN_UPDATE_RECOVERY_REQUIRED: Восстановите предыдущий список и проверьте состояние Keenetic.")
	errNativeUpdateRolledBack  = errors.New("DOMAIN_UPDATE_ROLLED_BACK: Обновление не применено. Рабочий список восстановлен и подтверждён.")
	errNativeUpdateUnconfirmed = errors.New("DOMAIN_UPDATE_OWNERSHIP_UNCONFIRMED: Не удалось подтвердить рабочий список или интерфейс Keenetic.")
	nativeUpdateGroup          = regexp.MustCompile("^broray-[a-f0-9]{20}$")
)

type nativeUpdateTransaction struct {
	Before nativeDomainRecord `json:"before"`
	Next   nativeDomainRecord `json:"next"`
}

func (e *engine) nativeUpdateTransactionPath() string {
	return e.p("domain-update-transaction.json")
}

func (e *engine) nativeUpdateRecoveryPending() bool {
	_, err := os.Lstat(e.nativeUpdateTransactionPath())
	return !errors.Is(err, os.ErrNotExist)
}

func (e *engine) readNativeUpdateTransaction() (*nativeUpdateTransaction, error) {
	var tx nativeUpdateTransaction
	err := readDomainUpdateJSON(e.nativeUpdateTransactionPath(), 8<<20, &tx)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, errNativeUpdateRecovery
	}
	preset, ok := nativeDomainPresetByID(tx.Before.Preview.ID)
	old, next := tx.Before, tx.Next
	if !ok || preset.Retired || old.Preview.ID != next.Preview.ID || old.Description == "" ||
		old.Description != next.Description || old.Interface != next.Interface || !keenetic.ValidProxyName(old.Interface) ||
		old.Phase != "enabled" || next.Phase != "enabled" || old.Binding == nil ||
		!nativeUpdateGroup.MatchString(old.Group) || !nativeUpdateGroup.MatchString(next.Group) || old.Group == next.Group ||
		old.Binding.Group != old.Group || old.Binding.Interface != old.Interface ||
		(next.Binding != nil && (next.Binding.Group != next.Group || next.Binding.Interface != next.Interface)) ||
		len(old.Preview.Domains) == 0 || len(next.Preview.Domains) == 0 {
		return nil, errNativeUpdateRecovery
	}
	return &tx, nil
}

func (e *engine) saveNativeUpdateTransaction(tx *nativeUpdateTransaction) error {
	return writeDomainUpdateJSON(e.nativeUpdateTransactionPath(), tx)
}

func (e *engine) nativeUpdateGuard(ctx context.Context, tx *nativeUpdateTransaction, record *nativeDomainRecord) context.Context {
	return keenetic.WithDomainConfigGuard(ctx, e.T, record.StartupHash, func(hash string) error {
		record.StartupHash = hash
		return e.saveNativeUpdateTransaction(tx)
	})
}

func (e *engine) replaceNativeDomainList(ctx context.Context, before *nativeDomainRecord, preview nativeDomainPreview) error {
	if e.nativeUpdateRecoveryPending() {
		return errNativeUpdateRecovery
	}
	if before == nil || !compat.FenceHeld(ctx) || before.Binding == nil || before.Phase != "enabled" ||
		!nativeUpdateGroup.MatchString(before.Group) || before.Preview.ID != preview.ID ||
		!e.domainUpdatePreset(preview.ID) || len(preview.Domains) == 0 {
		return errNativeUpdateUnconfirmed
	}
	if pending, err := routepolicy.RecoveryPending(ctx, e.d.Root); err != nil || pending || e.rollbackBlocked() {
		return errNativeUpdateRecovery
	}
	rc := e.nativeDomainRCI()
	target, err := e.d.Svc.VerifyOwnedInterfaceConfiguration(ctx, e.interfaceDisplay())
	if rc == nil || err != nil || target.Name != before.Interface || target.Name != e.managedInterface() {
		return errNativeUpdateUnconfirmed
	}
	snapshot, err := rc.ReadDomainRoutes(ctx)
	if err != nil || !snapshot.ConfirmsDomainRoute(before.Description, before.Preview.Domains, *before.Binding) {
		return errNativeUpdateUnconfirmed
	}
	if err := checkNativeDomainIPs(snapshot, before.Interface, preview, true, false); err != nil {
		return err
	}
	var key [10]byte
	if _, err := rand.Read(key[:]); err != nil {
		return errNativeUpdateUnconfirmed
	}
	group := "broray-" + hex.EncodeToString(key[:])
	if _, exists := snapshot.Lists[group]; exists {
		return errNativeUpdateUnconfirmed
	}
	for _, binding := range snapshot.Bindings {
		if binding.Group == group {
			return errNativeUpdateUnconfirmed
		}
	}
	tx := nativeUpdateTransaction{Before: *before, Next: nativeDomainRecord{
		Group: group, Description: before.Description, Interface: before.Interface, Phase: "enabled", Preview: preview,
	}}
	nextCtx := e.nativeUpdateGuard(ctx, &tx, &tx.Next)
	dirty, err := keenetic.CheckDomainConfig(nextCtx, group, before.Interface)
	if err != nil || dirty {
		return errNativeUpdateUnconfirmed
	}
	// The guard persisted the initial startup hash with the complete intent.
	// Once that receipt exists, each failure goes through verified restoration.
	abort := func() error {
		recovery, stop := context.WithTimeout(context.WithoutCancel(ctx), 90*time.Second)
		defer stop()
		if err := e.rollbackNativeDomainUpdate(recovery, &tx, target); err != nil {
			return errNativeUpdateRecovery
		}
		return errNativeUpdateRolledBack
	}
	binding, err := rc.ChangeDomainRoute(nextCtx, group, before.Description, before.Interface, preview.Domains, nil)
	if err != nil || e.confirmNativeDomainInterface(ctx, target) != nil {
		return abort()
	}
	tx.Next.Binding = &binding
	if err := e.saveNativeUpdateTransaction(&tx); err != nil {
		return abort()
	}
	// The original list is retained until its replacement has a confirmed route
	// and saved configuration. Maintain ownership proof for each group separately.
	oldCtx := e.nativeUpdateGuard(ctx, &tx, &tx.Before)
	if err := rc.RemoveJournaledDomainRoute(oldCtx, before.Group, before.Description, before.Interface, before.Preview.Domains, before.Binding); err != nil {
		return abort()
	}
	if err := rc.ConfirmCanceledDomainRemoval(ctx, e.T, before.Group); err != nil {
		return abort()
	}
	if err := e.confirmNativeDomainInterface(ctx, target); err != nil {
		return abort()
	}
	if err := confirmWorkingDomainList(nextCtx, rc, tx.Next); err != nil {
		return abort()
	}
	if err := saveNativeDomainRecord(nativeDomainRecordPath(e.root, preview.ID), &tx.Next); err != nil {
		return abort()
	}
	if err := platform.RemoveRegularNoFollow(e.nativeUpdateTransactionPath()); err != nil {
		return errNativeUpdateRecovery
	}
	return nil
}

func confirmWorkingDomainList(ctx context.Context, rc *keenetic.RCI, record nativeDomainRecord) error {
	snapshot, err := rc.ReadDomainRoutes(ctx)
	if err != nil || record.Binding == nil || !snapshot.ConfirmsDomainRoute(record.Description, record.Preview.Domains, *record.Binding) {
		return errNativeUpdateUnconfirmed
	}
	dirty, err := keenetic.CheckDomainConfig(ctx, record.Group, record.Interface)
	if err != nil || dirty {
		return errNativeUpdateUnconfirmed
	}
	return nil
}

func (e *engine) rollbackNativeDomainUpdate(ctx context.Context, tx *nativeUpdateTransaction, target compat.OwnedInterfaceTarget) error {
	rc := e.nativeDomainRCI()
	if rc == nil || target.Name != tx.Before.Interface || e.confirmNativeDomainInterface(ctx, target) != nil {
		return errNativeUpdateRecovery
	}
	path := nativeDomainRecordPath(e.root, tx.Before.Preview.ID)
	current, err := readNativeDomainRecord(path, tx.Before.Preview.ID)
	matches := func(old nativeDomainRecord) bool {
		return current != nil && current.Group == old.Group && current.Description == old.Description &&
			current.Interface == old.Interface && current.Phase == "enabled" && sameNativeDomainPreview(current.Preview, old.Preview)
	}
	if err != nil || (!matches(tx.Before) && !matches(tx.Next)) {
		return errNativeUpdateRecovery
	}
	before, next := &tx.Before, &tx.Next
	snapshot, err := rc.ReadDomainRoutes(ctx)
	if err != nil {
		return errNativeUpdateRecovery
	}
	oldCtx := e.nativeUpdateGuard(ctx, tx, before)
	if !snapshot.ConfirmsDomainRoute(before.Description, before.Preview.Domains, *before.Binding) {
		binding, err := rc.CompleteJournaledDomainRoute(oldCtx, before.Group, before.Description, before.Interface, before.Preview.Domains)
		if err != nil {
			return errNativeUpdateRecovery
		}
		before.Binding = &binding
		if err := e.saveNativeUpdateTransaction(tx); err != nil {
			return errNativeUpdateRecovery
		}
	}
	nextCtx := e.nativeUpdateGuard(ctx, tx, next)
	if err := rc.RemoveJournaledDomainRoute(nextCtx, next.Group, next.Description, next.Interface, next.Preview.Domains, next.Binding); err != nil {
		return errNativeUpdateRecovery
	}
	if err := rc.ConfirmCanceledDomainRemoval(ctx, e.T, next.Group); err != nil {
		return errNativeUpdateRecovery
	}
	if err := confirmWorkingDomainList(oldCtx, rc, *before); err != nil || e.confirmNativeDomainInterface(ctx, target) != nil {
		return errNativeUpdateRecovery
	}
	if err := saveNativeDomainRecord(path, before); err != nil {
		return errNativeUpdateRecovery
	}
	if err := platform.RemoveRegularNoFollow(e.nativeUpdateTransactionPath()); err != nil {
		return errNativeUpdateRecovery
	}
	return nil
}

func (e *engine) recoverDomainUpdate(t *compat.Task) error {
	tx, err := e.readNativeUpdateTransaction()
	if err != nil || tx == nil || tx.Before.Preview.ID != t.Target {
		return errNativeUpdateRecovery
	}
	ctx := compat.WithFence(t.Ctx)
	target, err := e.d.Svc.VerifyOwnedInterfaceConfiguration(ctx, e.interfaceDisplay())
	if err != nil {
		return errNativeUpdateRecovery
	}
	if err := e.rollbackNativeDomainUpdate(ctx, tx, target); err != nil {
		return err
	}
	return nil
}
