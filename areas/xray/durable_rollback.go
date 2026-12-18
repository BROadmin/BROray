package xray

import (
	"compress/gzip"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"

	"github.com/BROadmin/broray/internal/platform"
	mxray "github.com/BROadmin/broray/modules/xray"
	"golang.org/x/sys/unix"
)

const ramStaging = "ram-staging"

var errBackup = errors.New("Не удалось подтвердить резервную копию Xray на накопителе.")

// A random transaction-specific name is persisted before writing. Never
// accept an arbitrary path from the journal, even for post-commit cleanup.
func rollbackName(bin string) string {
	var id [16]byte
	rand.Read(id[:])
	return bin + ".rollback-" + hex.EncodeToString(id[:]) + ".gz"
}

func validRollback(bin string, m maintenanceState) bool {
	prefix := bin + ".rollback-"
	if m.Mode != ramStaging || len(m.BackupPath) != len(prefix)+35 || m.BackupPath[:len(prefix)] != prefix || filepath.Ext(m.BackupPath) != ".gz" {
		return false
	}
	_, err := hex.DecodeString(m.BackupPath[len(prefix) : len(prefix)+32])
	return err == nil
}

type boundedBackup struct {
	w    io.Writer
	left int64
}

func (b *boundedBackup) Write(p []byte) (int, error) {
	if int64(len(p)) > b.left {
		return 0, jerr("Недостаточно места для копии Xray. Откройте «Безопасную очистку».")
	}
	b.left -= int64(len(p))
	return b.w.Write(p)
}

func openCoreFile(path string) (*os.File, error) {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), path)
	var st unix.Stat_t
	if unix.Fstat(fd, &st) != nil || st.Mode&unix.S_IFMT != unix.S_IFREG || st.Size <= 0 || st.Size > mxray.BinaryLimit || st.Nlink != 1 {
		f.Close()
		return nil, errBackup
	}
	return f, nil
}

// Verify the decompressed bytes, including EOF/CRC, both before switching
// and before freeing the new binary during rollback.
func unpackBackup(bin string, m maintenanceState, dst io.Writer) error {
	if !validRollback(bin, m) || m.BackupSize <= 0 || m.BackupSize > mxray.BinaryLimit {
		return errBackup
	}
	f, err := openCoreFile(m.BackupPath)
	if err != nil {
		return err
	}
	defer f.Close()
	z, err := gzip.NewReader(f)
	if err != nil {
		return err
	}
	defer z.Close()
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(dst, h), io.LimitReader(z, m.BackupSize+1))
	if err != nil || n != m.BackupSize || hex.EncodeToString(h.Sum(nil)) != m.BackupSHA256 {
		return errBackup
	}
	return nil
}

func saveCompressed(bin string, m maintenanceState, budget int64) error {
	if !validRollback(bin, m) || budget <= 0 {
		return errBackup
	}
	src, err := openCoreFile(bin)
	if err != nil {
		return err
	}
	defer src.Close()
	dst, err := os.OpenFile(m.BackupPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer dst.Close()
	z, err := gzip.NewWriterLevel(&boundedBackup{dst, budget}, gzip.BestSpeed)
	if err != nil {
		return err
	}
	n, err := io.Copy(z, io.LimitReader(src, m.BackupSize+1))
	if err != nil {
		return err
	}
	if n != m.BackupSize {
		return errBackup
	}
	if err = z.Close(); err != nil {
		return err
	}
	if err = dst.Sync(); err != nil {
		return err
	}
	if err = dst.Close(); err != nil {
		return err
	}
	if err = platform.SyncDir(filepath.Dir(bin)); err != nil {
		return err
	}
	return unpackBackup(bin, m, io.Discard)
}

func restoreCompressed(bin string, m maintenanceState) error {
	if !m.RecoveryOwned || !m.StagingOwned || m.PreviousVersion == "" || m.BackupSHA256 == "" {
		return errBackup
	}
	if err := unpackBackup(bin, m, io.Discard); err != nil {
		return err
	}
	if _, err := os.Lstat(bin); err == nil {
		if m.CandidateSHA256 == "" || coreSHA256(bin) != m.CandidateSHA256 {
			return errors.New("XRAY_ROLLBACK_CURRENT_CHANGED")
		}
		if err = os.Remove(bin); err != nil {
			return err
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	stage := bin + ".recover"
	if coreSHA256(stage) != m.BackupSHA256 {
		if err := removeOwnedStage(stage, true, ""); err != nil {
			return err
		}
		f, err := os.OpenFile(stage, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0755)
		if err != nil {
			return err
		}
		defer f.Close()
		if err = unpackBackup(bin, m, f); err != nil {
			return err
		}
		if err = f.Sync(); err != nil {
			return err
		}
		if err = f.Close(); err != nil {
			return err
		}
	}
	if coreSHA256(stage) != m.BackupSHA256 {
		return errBackup
	}
	return os.Rename(stage, bin)
}

// A crash between committing and retiring the backup must not undo the
// confirmed install. Only discard a copy bound to this transaction.
func (s *service) retireCompressed(m maintenanceState) error {
	bin := s.d.Root.XrayBinary()
	if !validRollback(bin, m) {
		return errBackup
	}
	if st, err := os.Lstat(m.BackupPath); err == nil {
		if !st.Mode().IsRegular() || st.Mode().Perm() != 0600 {
			return errBackup
		}
		if m.Phase != "staging" && unpackBackup(bin, m, io.Discard) != nil {
			return errBackup
		}
		if err = os.Remove(m.BackupPath); err != nil {
			return err
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	return platform.SyncDir(filepath.Dir(bin))
}

func (s *service) finishMaintenance(m, final maintenanceState) error {
	if m.Mode != ramStaging {
		return s.writeMaintenance(final)
	}
	// Persist the successful decision while retaining the cleanup receipt.
	done := m
	done.Status = final.Status
	done.Phase = "committed"
	if coreSHA256(s.d.Root.XrayBinary()) != m.CandidateSHA256 {
		return errBackup
	}
	if err := s.writeMaintenance(done); err != nil {
		return err
	}
	if s.retireCompressed(done) == nil {
		_ = s.writeMaintenance(final)
	}
	return nil
}
