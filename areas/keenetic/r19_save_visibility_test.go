package keenetic

import (
	"context"
	"errors"
	"testing"

	"github.com/BROadmin/broray/internal/compat"
	kn "github.com/BROadmin/broray/internal/keenetic"
)

type delayedSavedConfig struct {
	*fakeRouter
	beforeSave []string
	saved      bool
	reads      int
	fail       bool
}

func (r *delayedSavedConfig) Parse(ctx context.Context, cmds []string) ([]kn.Result, error) {
	result, err := r.fakeRouter.Parse(ctx, cmds)
	if len(cmds) == 1 && cmds[0] == "system configuration save" && err == nil && len(result) == 1 && result[0].OK {
		r.saved = true
	}
	return result, err
}

func (r *delayedSavedConfig) ShowText(ctx context.Context, command string) ([]string, error) {
	if r.saved && command == "more startup-config" {
		r.reads++
		if r.reads == 1 {
			if r.fail {
				return nil, errors.New("startup snapshot is temporarily unavailable")
			}
			return r.beforeSave, nil
		}
	}
	return r.fakeRouter.ShowText(ctx, command)
}

func TestR19AcknowledgedSaveFollowedByDelayedReadback(t *testing.T) {
	for _, readError := range []bool{false, true} {
		name := "stale"
		if readError {
			name = "read-error"
		}
		t.Run(name, func(t *testing.T) {
			h, guard, record, receipt := reserveRecoveryFixture(t)
			router := &delayedSavedConfig{fakeRouter: h.r, beforeSave: append([]string(nil), h.r.startup...), fail: readError}
			h.d.App.T = router
			err := RestoreReserveInterface(compat.WithFence(context.Background()), h.d, guard, record, receipt)
			if err != nil {
				t.Fatal("acknowledged rollback save with eventually visible startup config did not converge", err)
			}
			if !router.saved || router.reads < 2 {
				t.Fatal("the test must execute and observe delayed read-back")
			}
			onlyDescriptionCommands(t, h, record.Intent.InterfaceName)
		})
	}
}
