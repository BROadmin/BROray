package reserve

import (
	"context"
	"errors"
	"github.com/BROadmin/broray/internal/platform"
	"os"
	"path/filepath"
	"testing"
)

func TestR17PreparedRecoveryPinsExactEntry(t *testing.T) {
	for _, kind := range []string{"rollback", "same-bytes-new-inode", "symlink", "changed-record", "commit"} {
		t.Run(kind, func(t *testing.T) {
			f := newTransactionFixture(t)
			f.begin(t)
			ctx := context.Background()
			r, err := f.j.Read(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if err = f.j.CapturePreparedRecovery(ctx, r); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(f.root.Config(), TransactionJournalFile)
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			switch kind {
			case "same-bytes-new-inode", "symlink":
				if err = os.Rename(path, path+".original"); err != nil {
					t.Fatal(err)
				}
				if kind == "symlink" {
					err = os.Symlink(path+".original", path)
				} else {
					err = os.WriteFile(path, raw, 0600)
				}
				if err != nil {
					t.Fatal(err)
				}
			case "changed-record":
				transactionWrite(t, path, append(raw, ' '))
			case "commit":
				if err = f.j.InstallConfig(ctx, f.id); err != nil {
					t.Fatal(err)
				}
				if err = f.j.InstallSelection(ctx, f.id); err != nil {
					t.Fatal(err)
				}
				if err = f.j.Confirm(ctx, f.id, func(context.Context, TransactionRecord) error { return nil }); err != nil {
					t.Fatal("ordinary commit blocked by inactive recovery pin", err)
				}
			}
			err = f.j.RequirePreparedRecovery(ctx)
			if kind != "rollback" {
				if err == nil {
					t.Fatal("changed or committed entry authorized recovery")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if err = f.j.RollbackPrepared(ctx, r, func(context.Context, TransactionRecord) error { return nil }); err != nil {
				t.Fatal(err)
			}
			f.assertFiles(t, f.before)
			if _, err = os.Lstat(path); !os.IsNotExist(err) {
				t.Fatal("rollback did not clear exact journal", err)
			}
		})
	}
}

func TestR17RequiredRecoveryCannotTreatMissingJournalAsSuccess(t *testing.T) {
	for _, existed := range []bool{false, true} {
		t.Run(map[bool]string{false: "absent", true: "disappeared-after-observation"}[existed], func(t *testing.T) {
			f := newTransactionFixture(t)
			if existed {
				f.begin(t)
				pending, err := TransactionPending(context.Background(), f.root)
				if err != nil || !pending {
					t.Fatal("fixture did not observe journal", err)
				}
				path := filepath.Join(f.root.Config(), TransactionJournalFile)
				if err = os.Rename(path, path+".original"); err != nil {
					t.Fatal(err)
				}
			}
			guard, err := platform.TryLock(f.root.DaemonLock())
			if err != nil {
				t.Fatal(err)
			}
			defer guard.Release()
			called := false
			err = RecoverRequiredTransaction(context.Background(), f.root, guard, func(context.Context, TransactionRecord, []byte) error { called = true; return nil })
			if !errors.Is(err, ErrTransactionUnconfirmed) || called {
				t.Fatal("missing journal reported a completed transaction", err, called)
			}
			f.assertFiles(t, f.before)
			if _, err = os.Lstat(filepath.Join(f.root.Config(), TransactionJournalFile)); !os.IsNotExist(err) {
				t.Fatal("journal recreated", err)
			}
		})
	}
}
