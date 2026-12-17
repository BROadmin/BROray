package compat

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"

	"github.com/BROadmin/broray/internal/platform"
	"golang.org/x/sys/unix"
)

// Only the operation record is versioned here. The configuration, native state
// and transaction journals retain their own commit/rollback protocols.
const ownerFile = "global-operation.json"
const ownerPin = "global-operation.pin"
const ownerCopy = "global-operation.checkpoint"

var ErrOwnerCheckpoint = errors.New("operation checkpoint unconfirmed")

// A hard link pins the original inode even after a later atomic replacement.
// The independent copy is bound to this inode, installation and exact phase.
// This is a corruption check, not an authentication scheme for hostile root.
func ownerSeal(dir string, st os.FileInfo, data []byte) ([]byte, error) {
	stat := st.Sys().(*syscall.Stat_t)
	sum := sha256.New()
	fmt.Fprintf(sum, "broray-owner-v1\x00%s\x00%d\x00", dir, stat.Ino)
	// Refuse to apply a checkpoint to a changed installation. The files are
	// only hashed, never copied into diagnostics or overwritten on recovery.
	root := platform.Root{Dir: filepath.Dir(dir)}
	for _, name := range []string{root.ConfigFile(), filepath.Join(root.Data(), "config", "active-server")} {
		_, b, err := readGlobalLockRecord(name)
		if errors.Is(err, os.ErrNotExist) {
			sum.Write([]byte{0})
			continue
		}
		if err != nil {
			return nil, err
		}
		digest := sha256.Sum256(b)
		sum.Write([]byte{1})
		sum.Write(digest[:])
	}
	sum.Write(data)
	return append(sum.Sum(nil), data...), nil
}

func (g *GlobalLock) checkpointOwner(data []byte) error {
	dir := filepath.Dir(g.file)
	parent, err := platform.OpenDirNoFollow(dir)
	if err != nil {
		return err
	}
	defer parent.Close()
	fd := int(parent.Fd())
	if filepath.Base(g.file) != ownerFile || len(data) > maxGlobalLockRecord-sha256.Size {
		return ErrOwnerCheckpoint
	}
	// Never leave an old pin associated with an unconfirmed new generation.
	var nonce [16]byte
	if _, err = rand.Read(nonce[:]); err != nil {
		return err
	}
	tmp := ".owner-" + hex.EncodeToString(nonce[:])
	if err = unix.Linkat(fd, ownerFile, fd, tmp, 0); err != nil {
		return err
	}
	defer unix.Unlinkat(fd, tmp, 0)
	if g.ownerMatchesLocked() != nil {
		return ErrOwnerCheckpoint
	}
	sealed, err := ownerSeal(dir, g.ownerInfo, data)
	if err != nil {
		return err
	}
	if err = platform.WriteFileAtomicNoFollow(filepath.Join(dir, ownerCopy), sealed, 0600); err != nil {
		return err
	}
	var old unix.Stat_t
	err = unix.Fstatat(fd, ownerPin, &old, unix.AT_SYMLINK_NOFOLLOW)
	if err == nil && old.Mode&unix.S_IFMT != unix.S_IFREG || err != nil && !errors.Is(err, unix.ENOENT) {
		return ErrOwnerCheckpoint
	}
	if err = unix.Renameat(fd, tmp, fd, ownerPin); err != nil {
		return err
	}
	return parent.Sync()
}

func ownerImage(dir string, st os.FileInfo, damaged []byte) ([]byte, *Holder, error) {
	pin, err := os.Lstat(filepath.Join(dir, ownerPin))
	if err != nil || !pin.Mode().IsRegular() || !os.SameFile(st, pin) {
		return nil, nil, ErrOwnerCheckpoint
	}
	meta, record, err := readGlobalLockRecord(filepath.Join(dir, ownerCopy))
	if err != nil || meta.Mode().Perm()&0077 != 0 || len(record) <= sha256.Size {
		return nil, nil, ErrOwnerCheckpoint
	}
	data := record[sha256.Size:]
	sealed, err := ownerSeal(dir, st, data)
	if err != nil || !bytes.Equal(record, sealed) || !bytes.HasPrefix(data, damaged) || len(damaged) >= len(data) {
		return nil, nil, ErrOwnerCheckpoint
	}
	var h Holder
	if json.Unmarshal(data, &h) != nil || h.StartedAt.IsZero() || h.UpdatedAt.IsZero() || h.Scope == "" || h.Action == "" || (h.Resumable && !h.Pending) {
		return nil, nil, ErrOwnerCheckpoint
	}
	canonical, err := Marshal(&h)
	if err != nil || !bytes.Equal(canonical, data) {
		return nil, nil, ErrOwnerCheckpoint
	}
	// Never promote an untyped active owner into a releasable operation.
	if !h.Pending && !(h.DaemonOwnedReserve && daemonReserveHolder(&h) || h.DaemonOwnedXray && daemonXrayHolder(&h) || h.DaemonOwnedPolicy && daemonPolicyHolder(&h)) {
		return nil, nil, ErrOwnerCheckpoint
	}
	return data, &h, nil
}

// RestoreOwnerCheckpoint runs before area startup under the daemon lease.
// It reconstitutes a truncated record, never authorizes or releases it.
// The original typed reconciliation still has to prove the transaction.
func (g *GlobalLock) RestoreOwnerCheckpoint(root platform.Root, guard *platform.Lock) (bool, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.ambiguous || g.cur != nil {
		return false, nil
	}
	dir := root.Run()
	if g.file != filepath.Join(dir, ownerFile) || !guard.Owns(root.DaemonLock()) {
		return false, ErrOwnerCheckpoint
	}
	parent, err := platform.OpenDirNoFollow(dir)
	if err != nil {
		return false, ErrOwnerCheckpoint
	}
	defer parent.Close()
	st, raw, err := readGlobalLockRecord(g.file)
	if err != nil {
		return false, ErrOwnerCheckpoint
	}
	if json.Valid(raw) {
		return false, nil
	}
	locks := map[string]*platform.Lock{}
	for _, name := range []string{root.LauncherLock(), root.InstallerLock(), filepath.Join(dir, "operator-recovery.lock"), filepath.Join(dir, "xray-child.lock")} {
		l, e := platform.TryLockNoFollow(name)
		if e != nil {
			return false, errors.Join(ErrOwnerCheckpoint, e)
		}
		defer l.Release()
		locks[name] = l
	}
	data, h, err := ownerImage(dir, st, raw)
	if err != nil {
		return false, err
	}
	// Leave the damaged bytes available even when both normal sidecars rotate.
	// A retry after interruption accepts only this exact archived inode.
	archive := fmt.Sprintf("owner-damaged-%x-%x", st.Sys().(*syscall.Stat_t).Ino, sha256.Sum256(raw))
	fd := int(parent.Fd())
	if err = unix.Linkat(fd, ownerFile, fd, archive, 0); err != nil && !errors.Is(err, unix.EEXIST) {
		return false, ErrOwnerCheckpoint
	}
	if parent.Sync() != nil {
		return false, ErrOwnerCheckpoint
	}
	for path, l := range locks {
		if !l.Owns(path) {
			return false, ErrOwnerCheckpoint
		}
	}
	for _, name := range []string{archive, ownerFile} {
		current, b, e := readGlobalLockRecord(filepath.Join(dir, name))
		if e != nil || !os.SameFile(st, current) || !bytes.Equal(raw, b) {
			return false, ErrOwnerCheckpoint
		}
	}
	again, _, err := ownerImage(dir, st, raw)
	if err != nil || !bytes.Equal(again, data) || !guard.Owns(root.DaemonLock()) {
		return false, ErrOwnerCheckpoint
	}
	if err = platform.WriteFileAtomicNoFollow(g.file, data, 0600); err != nil {
		return false, errors.Join(ErrOwnerCheckpoint, err)
	}
	current, got, err := readGlobalLockRecord(g.file)
	if err != nil || !bytes.Equal(got, data) {
		return false, ErrOwnerCheckpoint
	}
	g.ownerInfo, g.ownerHash = current, sha256.Sum256(data)
	// Bind the replacement before returning to the typed handler. A second
	// interruption must not redirect a later retry to the archived inode.
	if g.checkpointOwner(data) != nil && g.ownerMatchesLocked() != nil {
		return false, ErrOwnerCheckpoint
	}
	if h.Pending {
		g.cur = h
		g.ambiguous = false
	}
	return true, nil
}
