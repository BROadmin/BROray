package servers

import (
	"context"
	"github.com/BROadmin/broray/internal/compat"
	"github.com/BROadmin/broray/modules/reserve"
)

func (s *svc) runReserveRollback(ctx context.Context, j *reserve.TransactionJournal, owner compat.Holder, run func(context.Context) error, cold ...*reserve.StoppedProfileLease) error {
	if len(cold) > 1 {
		return errReserveRuntime
	}
	action := func(check func() error) error { return j.WithOwnerCheck(check, func() error { return run(ctx) }) }
	if len(cold) == 1 && cold[0] != nil {
		return s.d.Lock.RunWithStoppedProfile(s.d.Root, owner, cold[0], action)
	}
	return s.d.Lock.RunWithOwner(owner, action)
}
