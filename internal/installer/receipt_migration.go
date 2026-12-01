package installer

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/BROadmin/broray/internal/platform"
	"github.com/BROadmin/broray/internal/queuereceipts"
	"github.com/BROadmin/broray/internal/strictjson"
	"golang.org/x/sys/unix"
)

type receiptMigration struct {
	proof  *queuereceipts.Snapshot
	legacy bool
}

func CheckRecoveryReceipts(root platform.Root, oldPath, oldSHA string) error {
	migration, err := planReceiptMigration(root, oldPath, oldSHA)
	if err != nil {
		return err
	}
	return migration.proof.Unchanged()
}

func RecoveryReceiptABI(oldPath, oldSHA string) (int, error) { return readReceiptABI(oldPath, oldSHA) }

// InitializeRecoveryReceipts applies the same genuine-legacy bootstrap as an
// update, after the old daemon has stopped. A modern binary with lost proof
// is refused. All three kernel guards must stay held across initialization.
func InitializeRecoveryReceipts(root platform.Root, oldPath, oldSHA string, daemon, installer, launcher *platform.Lock) error {
	check := func() bool {
		return daemon != nil && installer != nil && launcher != nil && daemon.Owns(root.DaemonLock()) && installer.Owns(root.InstallerLock()) && launcher.Owns(root.LauncherLock())
	}
	if !check() {
		return queuereceipts.ErrProof
	}
	migration, err := planReceiptMigration(root, oldPath, oldSHA)
	if err != nil {
		return err
	}
	if !check() {
		return queuereceipts.ErrProof
	}
	if err = migration.initialize(); err != nil {
		return err
	}
	if !check() {
		return queuereceipts.ErrProof
	}
	return nil
}

func planReceiptMigration(root platform.Root, oldPath, oldSHA string) (*receiptMigration, error) {
	proof, err := queuereceipts.Inspect(root)
	if err != nil {
		return nil, err
	}
	if proof.Exists {
		return &receiptMigration{proof: proof}, nil
	}
	abi, err := readReceiptABI(oldPath, oldSHA)
	if err != nil || abi != 0 {
		return nil, queuereceipts.ErrProof
	}
	return &receiptMigration{proof: proof, legacy: true}, nil
}
func (m *receiptMigration) initialize() error {
	if err := m.proof.Unchanged(); err != nil {
		return err
	}
	if m.proof.Exists {
		return nil
	}
	if !m.legacy {
		return queuereceipts.ErrProof
	}
	return m.proof.Initialize()
}

type capabilityOutput struct {
	bytes.Buffer
	overflow bool
}

func (b *capabilityOutput) Write(p []byte) (int, error) {
	n := len(p)
	remaining := 1024 - b.Len()
	if len(p) > remaining {
		p = p[:remaining]
		b.overflow = true
	}
	_, _ = b.Buffer.Write(p)
	return n, nil
}

// Execute only the exact attested ELF, through a child FD. Legacy official
// binaries answer unknown commands with exit2/usage, without reading state.
func readReceiptABI(path, expectedSHA string) (int, error) {
	parent, err := platform.OpenDirNoFollow(filepath.Dir(path))
	if err != nil {
		return 0, err
	}
	defer parent.Close()
	parentInfo, err := parent.Stat()
	if err != nil {
		return 0, err
	}
	fd, err := unix.Openat(int(parent.Fd()), filepath.Base(path), unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if err != nil {
		return 0, err
	}
	f := os.NewFile(uintptr(fd), path)
	defer f.Close()
	before, err := f.Stat()
	if err != nil || !before.Mode().IsRegular() || before.Size() > 128<<20 || before.Mode().Perm()&0111 == 0 {
		return 0, queuereceipts.ErrProof
	}
	check := func() bool {
		current, e := os.Lstat(path)
		p, e2 := os.Lstat(filepath.Dir(path))
		if e != nil || e2 != nil || !os.SameFile(before, current) || !os.SameFile(parentInfo, p) || !current.ModTime().Equal(before.ModTime()) {
			return false
		}
		if _, e = f.Seek(0, 0); e != nil {
			return false
		}
		h := sha256.New()
		if _, e = io.Copy(h, f); e != nil {
			return false
		}
		return hex.EncodeToString(h.Sum(nil)) == expectedSHA
	}
	if !check() {
		return 0, queuereceipts.ErrProof
	}
	if _, err = f.Seek(0, 0); err != nil {
		return 0, err
	}
	magic := make([]byte, 4)
	if _, err = io.ReadFull(f, magic); err != nil || !bytes.Equal(magic, []byte{0x7f, 'E', 'L', 'F'}) {
		return 0, queuereceipts.ErrProof
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/proc/self/fd/3", "capabilities")
	cmd.ExtraFiles = []*os.File{f}
	stdout, stderr := &capabilityOutput{}, &capabilityOutput{}
	cmd.Stdout, cmd.Stderr = stdout, stderr
	runErr := cmd.Run()
	if ctx.Err() != nil || stdout.overflow || stderr.overflow || !check() {
		return 0, queuereceipts.ErrProof
	}
	if runErr != nil {
		var exit *exec.ExitError
		if errors.As(runErr, &exit) && exit.ExitCode() == 2 && stdout.Len() == 0 && bytes.HasPrefix(stderr.Bytes(), []byte("usage: broray")) {
			return 0, nil
		}
		return 0, queuereceipts.ErrProof
	}
	value, err := strictjson.Decode(stdout.Bytes())
	fields, ok := value.(map[string]any)
	var result struct {
		ABI int `json:"operationReceiptsABI"`
	}
	if err != nil || !ok || fields["operationReceiptsABI"] == nil || json.Unmarshal(stdout.Bytes(), &result) != nil || result.ABI < 0 || result.ABI > queuereceipts.ABI {
		return 0, queuereceipts.ErrProof
	}
	return result.ABI, nil
}
