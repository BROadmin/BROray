package reserve

import (
	"context"
	"reflect"
)

// WithOwnerCheck composes the outer exact-owner check with every retained-root
// and mutation boundary. The caller serializes access to this journal object.
func (j *TransactionJournal) WithOwnerCheck(check func() error, run func() error) error {
	if check == nil || run == nil {
		return ErrTransactionUnconfirmed
	}
	j.mu.Lock()
	previous := j.recoveryCheck
	j.recoveryCheck = func() error {
		if previous != nil {
			if err := previous(); err != nil {
				return err
			}
		}
		return check()
	}
	j.mu.Unlock()
	defer func() { j.mu.Lock(); j.recoveryCheck = previous; j.mu.Unlock() }()
	if err := check(); err != nil {
		return err
	}
	return run()
}

// CapturePreparedRecovery pins the original entry before runtime changes.
// Ordinary commit may replace it. A later rollback must explicitly revalidate
// this entry; an identical record copied to another inode is insufficient.
func (j *TransactionJournal) CapturePreparedRecovery(ctx context.Context, expected TransactionRecord) error {
	return j.captureRecovery(ctx, expected, false)
}

// CaptureColdRecovery pins the validated stopped decision before any rollback
// or committed cleanup. It does not authorize or change a journal decision.
func (j *TransactionJournal) CaptureColdRecovery(ctx context.Context, expected TransactionRecord) error {
	return j.captureRecovery(ctx, expected, true)
}

func (j *TransactionJournal) captureRecovery(ctx context.Context, expected TransactionRecord, cold bool) error {
	return j.locked(ctx, func() error {
		if j.recoveryEntry != nil || expected.Phase != "prepared" && (!cold || expected.Phase != "committed") {
			return ErrTransactionUnconfirmed
		}
		r, owner, err := j.loadID(expected.ID)
		if err != nil {
			return err
		}
		if !reflect.DeepEqual(r, expected) {
			return ErrTransactionUnconfirmed
		}
		image, held, err := openTransactionImage(j.dirs[j.root.Config()], TransactionJournalFile, maxTransactionJournalBytes)
		if err != nil {
			return err
		}
		if held == nil || !image.equal(owner) {
			if held != nil {
				_ = held.Close()
			}
			return ErrTransactionUnconfirmed
		}
		if err := sameTransactionEntry(j.dirs[j.root.Config()], TransactionJournalFile, held); err != nil {
			_ = held.Close()
			return err
		}
		j.recoveryEntry, j.recoveryImage = held, image
		if cold {
			j.recoveryEnforced = true
		}
		return nil
	})
}

func (j *TransactionJournal) RequirePreparedRecovery(ctx context.Context) error {
	return j.locked(ctx, func() error {
		if j.recoveryEntry == nil || j.recoveryCleared {
			return ErrTransactionUnconfirmed
		}
		if err := sameTransactionEntry(j.dirs[j.root.Config()], TransactionJournalFile, j.recoveryEntry); err != nil {
			return err
		}
		image, err := readTransactionImage(j.dirs[j.root.Config()], TransactionJournalFile, maxTransactionJournalBytes)
		if err != nil || !image.equal(j.recoveryImage) {
			return ErrTransactionUnconfirmed
		}
		j.recoveryEnforced = true
		return nil
	})
}
