package servers

import (
	"context"

	"github.com/BROadmin/broray/internal/compat"
	"github.com/BROadmin/broray/modules/reserve"
)

type reserveSelectionRecovery struct {
	owner      compat.Holder
	journal    *reserve.TransactionJournal
	id         string
	retry      func(context.Context) error
	mayRestart func() bool
}

func (s *svc) retainReserveSelection(j *reserve.TransactionJournal, state *reserveEnableRollback) bool {
	owner, ok := s.d.Lock.Current()
	if !ok || !owner.DaemonOwnedReserve || (owner.Action != compat.ReserveModeAction && owner.Action != compat.ReserveSelectAction) ||
		!state.authorized || state.record.ID == "" {
		return false
	}
	return s.retainReserveRecovery(j, state.record.ID, func(ctx context.Context) error { return s.rollbackReserveEnable(ctx, j, state) }, func() bool { return state.replaced && !state.restored })
}

func (s *svc) retainReserveMetadata(j *reserve.TransactionJournal, id string, retry func(context.Context) error) bool {
	return s.retainReserveRecovery(j, id, retry, func() bool { return false })
}

func (s *svc) retainReserveRecovery(j *reserve.TransactionJournal, id string, retry func(context.Context) error, mayRestart func() bool) bool {
	owner, ok := s.d.Lock.Current()
	if !ok || !owner.DaemonOwnedReserve || (owner.Action != compat.ReserveModeAction && owner.Action != compat.ReserveSelectAction) || id == "" {
		return false
	}
	m := s.reserveMon
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.selectionRecovery != nil {
		return false
	}
	m.selectionRecovery = &reserveSelectionRecovery{owner: owner, journal: j, id: id, retry: retry, mayRestart: mayRestart}
	return true
}

// Only this operation's captured prepared journal and guarded replacement
// authorize an online selection rollback. Switch finalization is never used.
func (s *svc) finishReserveSelectionRecovery(ctx context.Context, owner compat.Holder, proof *reserveSelectionRecovery, automatic bool, confirmedID string) error {
	if ctx.Err() != nil || proof == nil || proof.retry == nil || owner.Action != proof.owner.Action ||
		proof.owner.StartedAt != owner.StartedAt || !s.reserveRuntimeFence(ctx) {
		return errReserveRuntime
	}
	r, err := proof.journal.Read(ctx)
	if err != nil || r.ID != proof.id || (r.Intent.Action != "enable" && r.Intent.Action != "exit-switch" && r.Intent.Action != "disable") {
		return errReserveRuntime
	}
	if err := proof.journal.RequirePreparedRecovery(ctx); err != nil {
		return err
	}
	if proof.mayRestart() {
		if automatic {
			return errReserveRuntime
		}
		if confirmedID == "" {
			return &reserveRestartConfirmation{id: proof.id}
		}
		if confirmedID != proof.id {
			return errReserveRuntime
		}
	} else if confirmedID != "" && confirmedID != proof.id {
		return errReserveRuntime
	}
	return s.d.Lock.FinishReserveSelection(s.d.Root, s.d.DaemonGuard, proof.owner, func(check func() error) error {
		return proof.journal.WithOwnerCheck(check, func() error { return proof.retry(ctx) })
	})
}
