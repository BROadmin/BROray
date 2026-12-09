package routes

import (
	"context"
	"errors"

	"github.com/BROadmin/broray/internal/compat"
	"github.com/BROadmin/broray/internal/platform"
)

const (
	defaultAccessID          = "default-access"
	defaultAccessGroup       = "broray-default-access"
	defaultAccessDescription = "BROray - Default access"
)

// Legacy installations can still have an owned default access group.
func (e *engine) defaultAccessPath() string { return e.p("default-access-native.json") }

func (e *engine) readDefaultAccess() (*nativeDomainRecord, error) {
	record, err := readNativeDomainRecord(e.defaultAccessPath(), defaultAccessID)
	if err != nil || record == nil {
		return record, err
	}
	if record.Group != defaultAccessGroup || record.Description != defaultAccessDescription ||
		record.Preview.Revision != "builtin" ||
		record.Preview.Hash != premiumListHash(record.Preview.Domains) ||
		record.Binding != nil && (record.Binding.Group != record.Group || record.Binding.Interface != record.Interface) {
		return nil, errors.New("unconfirmed default access receipt")
	}
	return record, nil
}

func (e *engine) uninstallDefaultAccess(ctx context.Context) error {
	if !compat.FenceHeld(ctx) {
		release, acquired := e.lock.TryAcquire("routes", "uninstall:default-access", defaultAccessID)
		if !acquired {
			return errors.New("ROUTES_OPERATION_BUSY: default access")
		}
		defer release()
		ctx = compat.WithFence(ctx)
	}
	record, err := e.readDefaultAccess()
	if err != nil || record == nil {
		return err
	}
	rc := e.nativeDomainRCI()
	if rc == nil {
		return errors.New("cannot verify removal of default access without RCI")
	}
	if record.Phase == "enabled" {
		record.Phase = "removing"
		if err := saveNativeDomainRecord(e.defaultAccessPath(), record); err != nil {
			return err
		}
	}
	if err := rc.RemoveJournaledDomainRoute(ctx, record.Group, record.Description, record.Interface, record.Preview.Domains, record.Binding); err != nil {
		return err
	}
	return platform.RemoveRegularNoFollow(e.defaultAccessPath())
}
