package reserve

import (
	"context"
	"github.com/BROadmin/broray/internal/platform"
	"golang.org/x/sys/unix"
	"os"
	"path/filepath"
)

// RestoreTransactionInterface proves and restores only the router description.
// Local receipt persistence belongs to RecoverTransaction's retained parents.
type RestoreTransactionInterface func(context.Context, TransactionRecord, []byte) error

func RecoverTransaction(ctx context.Context, root platform.Root, guard *platform.Lock, restore RestoreTransactionInterface) error {
	return recoverTransaction(ctx, root, guard, restore, nil, false)
}

// SourceCatalogRecovery runs while the daemon and native recovery guards are
// held. The callback must preflight its own authority before invoking recover.
type SourceCatalogRecovery func(record *TransactionRecord, check, recover func() error) error

func RecoverSourceProfileTransaction(ctx context.Context, root platform.Root, guard *platform.Lock,
	restore RestoreTransactionInterface, catalog SourceCatalogRecovery) error {
	if catalog == nil {
		return ErrTransactionUnconfirmed
	}
	return recoverTransaction(ctx, root, guard, restore, catalog, false)
}

// RecoverRequiredTransaction is the daemon's retained selection-owner path.
// A disappeared journal cannot turn that owner into a successful no-op.
func RecoverRequiredTransaction(ctx context.Context, root platform.Root, guard *platform.Lock, restore RestoreTransactionInterface) error {
	return recoverTransaction(ctx, root, guard, restore, nil, true)
}

type RecoveryAuthority struct {
	Check          func() error
	ValidateIntent func(TransactionRecord) error
	Restore        func(context.Context, TransactionRecord, []byte, func() error) error
}

func RecoverRequiredTransactionChecked(ctx context.Context, root platform.Root, guard *platform.Lock, authority RecoveryAuthority) error {
	if authority.Check == nil || authority.ValidateIntent == nil || authority.Restore == nil {
		return ErrTransactionUnconfirmed
	}
	return recoverTransaction(ctx, root, guard, nil, nil, true, authority)
}

func recoverTransaction(ctx context.Context, root platform.Root, guard *platform.Lock, restore RestoreTransactionInterface, catalog SourceCatalogRecovery, required bool, authority ...RecoveryAuthority) error {
	if len(authority) > 1 {
		return ErrTransactionUnconfirmed
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if !guard.Owns(root.DaemonLock()) {
		return ErrTransactionUnconfirmed
	}
	run, err := platform.OpenDirNoFollow(root.Run())
	if err != nil {
		return err
	}
	defer run.Close()
	exclusions := map[string]*os.File{}
	for _, name := range []string{"xray-child.lock", filepath.Base(root.InstallerLock()), filepath.Base(root.LauncherLock())} {
		f, err := reserveRecoveryGuard(run, name)
		if err != nil {
			return err
		}
		defer f.Close()
		exclusions[name] = f
	}
	check := func() error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if !guard.Owns(root.DaemonLock()) {
			return ErrTransactionUnconfirmed
		}
		if len(authority) == 1 {
			if err := authority[0].Check(); err != nil {
				return err
			}
		}
		visible, err := platform.OpenDirNoFollow(root.Run())
		if err != nil {
			return err
		}
		a, ea := run.Stat()
		b, eb := visible.Stat()
		visible.Close()
		if ea != nil || eb != nil || !os.SameFile(a, b) {
			return ErrTransactionUnconfirmed
		}
		for name, f := range exclusions {
			if err := sameTransactionEntry(run, name, f); err != nil {
				return err
			}
		}
		return nil
	}
	if err := check(); err != nil {
		return err
	}
	pending, err := TransactionPending(ctx, root)
	if err != nil {
		return err
	}
	if !pending {
		if required {
			return ErrTransactionUnconfirmed
		}
		if catalog != nil {
			return catalog(nil, check, check)
		}
		return check()
	}
	j, err := OpenTransactionJournal(root)
	if err != nil {
		return err
	}
	defer j.Close()
	j.recoveryCheck = check
	r, err := j.Read(ctx)
	if err != nil {
		return err
	}
	if len(authority) == 1 {
		if err := authority[0].ValidateIntent(cloneTransactionRecord(r)); err != nil {
			return err
		}
		if err := j.CaptureColdRecovery(ctx, r); err != nil {
			return err
		}
	}
	if r.Phase == "prepared" && restore == nil && (len(authority) == 0 || authority[0].Restore == nil) {
		return ErrTransactionUnconfirmed
	}
	restoreNative := func(ctx context.Context, r TransactionRecord) error {
		if err := j.checkRoots(); err != nil {
			return err
		}
		parent := j.dirs[root.Config()]
		current, err := readTransactionImage(parent, "config.json", maxTransactionConfigBytes)
		if err != nil {
			return err
		}
		if !current.equal(r.Previous.Config) && !current.equal(r.Next.Config) {
			return ErrTransactionUnconfirmed
		}
		if err := replaceTransactionImage(parent, "config.json", r.Previous.Config, current, maxTransactionConfigBytes); err != nil {
			return err
		}
		if err := j.current(r.Previous); err != nil {
			return err
		}
		receiptParent := j.dirs[transactionMetadataDir(root)]
		receipt, err := readTransactionImage(receiptParent, "interface.json", maxTransactionReceiptBytes)
		if err != nil {
			return err
		}
		if !receipt.Exists {
			return ErrTransactionUnconfirmed
		}
		var restoreErr error
		if len(authority) == 1 {
			restoreErr = authority[0].Restore(ctx, cloneTransactionRecord(r), append([]byte(nil), receipt.Data...), j.checkRoots)
		} else {
			restoreErr = restore(ctx, cloneTransactionRecord(r), append([]byte(nil), receipt.Data...))
		}
		if restoreErr != nil {
			return restoreErr
		}
		if err := j.checkRoots(); err != nil {
			return err
		}
		if err := replaceTransactionImage(receiptParent, "interface.json", r.Receipt, receipt, maxTransactionReceiptBytes); err != nil {
			return err
		}
		after, err := readTransactionImage(receiptParent, "interface.json", maxTransactionReceiptBytes)
		if err != nil {
			return err
		}
		if !after.equal(r.Receipt) {
			return ErrTransactionUnconfirmed
		}
		return j.checkRoots()
	}
	recover := func() error { return j.Rollback(ctx, r.ID, restoreNative) }
	if catalog != nil {
		return catalog(&r, check, recover)
	}
	return recover()
}

func reserveRecoveryGuard(parent *os.File, name string) (*os.File, error) {
	fd, err := unix.Openat(int(parent.Fd()), name, unix.O_CREAT|unix.O_RDWR|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0600)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), name)
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		f.Close()
		return nil, ErrTransactionUnconfirmed
	}
	if err := unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB); err != nil {
		f.Close()
		return nil, err
	}
	if err := sameTransactionEntry(parent, name, f); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}
