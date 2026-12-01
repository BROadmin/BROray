package installer

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"

	"github.com/BROadmin/broray/internal/platform"
	"github.com/BROadmin/broray/internal/strictjson"
	"github.com/BROadmin/broray/internal/update"
	"golang.org/x/sys/unix"
)

// MaintenanceBinding binds a same-version replacement to a confirmed
// operator plan. The update stays nonterminal while domain recovery runs.
type MaintenanceBinding struct {
	PlanHash string `json:"planHash"`
	Nonce    string `json:"nonce"`
	Revision string `json:"revision"`
}

type MaintenanceApplyOptions struct {
	Binding MaintenanceBinding
	Check   func() error
	Admit   func(*platform.Lock) error
}

func maintenanceLauncherHeld(root platform.Root) bool {
	lock, err := platform.TryLockNoFollow(root.LauncherLock())
	if lock != nil {
		_ = lock.Release()
	}
	return errors.Is(err, platform.ErrLocked)
}

func maintenancePending(err error) error {
	return update.Errorf("UPDATE_MAINTENANCE_RECOVERY_REQUIRED", err,
		"Сначала завершите подтверждённое восстановление после переустановки BROray. Журнал и предыдущая копия сохранены.")
}

func maintenanceHex(value string, length int) bool {
	if len(value) != length || strings.ToLower(value) != value {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}

func (b *MaintenanceBinding) valid() bool {
	return b != nil && maintenanceHex(b.PlanHash, 64) && maintenanceHex(b.Nonce, 32) &&
		b.Revision != "" && update.ValidVersion("0.0.0-"+b.Revision)
}

func validMaintenanceJournal(j *Journal) bool {
	target := filepath.Join("versions", j.To)
	return j.SchemaVersion == 1 && j.Maintenance.valid() && j.OperationID == "recovery-"+j.Maintenance.Nonce &&
		j.Operation == "reinstall" && j.Mode == "replace" && j.From == j.To && update.ValidVersion(j.To) &&
		j.PreviousTarget == target && j.NewTarget == target && maintenanceHex(j.PreviousSHA256, 64) &&
		maintenanceHex(j.StagedSHA256, 64) && j.PreviousSHA256 != j.StagedSHA256
}

func readMaintenanceAt(dir *os.File, name string, max int64, executable bool, dest io.Writer) (os.FileInfo, error) {
	fd, err := unix.Openat(int(dir.Fd()), name, unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), name)
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > max || executable && info.Mode().Perm()&0111 == 0 {
		return nil, errors.New("maintenance file is not a bounded regular file")
	}
	size, err := io.Copy(dest, io.LimitReader(f, max+1))
	if err != nil || size != info.Size() {
		return nil, errors.New("maintenance file changed during read")
	}
	return info, checkMaintenanceEntry(dir, name, info)
}

func checkMaintenanceDir(dir *os.File) error {
	current, err := platform.OpenDirNoFollow(dir.Name())
	if err != nil {
		return err
	}
	defer current.Close()
	want, wantErr := dir.Stat()
	got, gotErr := current.Stat()
	if wantErr != nil || gotErr != nil || !os.SameFile(want, got) {
		return errors.New("maintenance directory changed")
	}
	return nil
}

func checkMaintenanceEntry(dir *os.File, name string, info os.FileInfo) error {
	if err := checkMaintenanceDir(dir); err != nil {
		return err
	}
	visible, err := os.Lstat(filepath.Join(dir.Name(), name))
	if err != nil || !os.SameFile(info, visible) || visible.Size() != info.Size() ||
		!visible.ModTime().Equal(info.ModTime()) || visible.Mode() != info.Mode() {
		return errors.New("maintenance file identity changed")
	}
	return nil
}

func maintenanceBinary(dir *os.File, name string) (string, os.FileInfo, error) {
	hash := sha256.New()
	info, err := readMaintenanceAt(dir, name, 128<<20, true, hash)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil, nil
	}
	if err != nil {
		return "", nil, err
	}
	return hex.EncodeToString(hash.Sum(nil)), info, nil
}

func readMaintenanceJournal(dir *os.File, j *Journal) (os.FileInfo, error) {
	var raw bytes.Buffer
	info, err := readMaintenanceAt(dir, "update-journal.json", 2<<20, false, &raw)
	if err != nil {
		return nil, err
	}
	var current Journal
	if _, err = strictjson.Decode(raw.Bytes()); err != nil ||
		json.Unmarshal(raw.Bytes(), &current) != nil || !reflect.DeepEqual(&current, j) || !validMaintenanceJournal(&current) {
		return nil, errors.New("maintenance journal is missing, invalid or changed")
	}
	return info, nil
}

func exchangeMaintenanceBinary(root platform.Root, j *Journal) error {
	dir, err := platform.OpenDirNoFollow(filepath.Join(root.Dir, j.NewTarget))
	if err != nil {
		return err
	}
	defer dir.Close()
	current, oldInfo, err := maintenanceBinary(dir, "broray")
	if err != nil || current != j.PreviousSHA256 {
		return maintenancePending(err)
	}
	staged, newInfo, err := maintenanceBinary(dir, "broray.new")
	if err != nil || staged != j.StagedSHA256 {
		return maintenancePending(err)
	}
	backup, _, err := maintenanceBinary(dir, "broray.old")
	if err != nil || backup != "" {
		return maintenancePending(err)
	}
	target, err := os.Readlink(root.Current())
	if err != nil || target != j.NewTarget {
		return maintenancePending(err)
	}
	if err := checkMaintenanceEntry(dir, "broray", oldInfo); err != nil {
		return err
	}
	if err := checkMaintenanceEntry(dir, "broray.new", newInfo); err != nil {
		return err
	}
	fd := int(dir.Fd())
	if err := unix.Renameat2(fd, "broray", fd, "broray.new", unix.RENAME_EXCHANGE); err != nil {
		return err
	}
	return dir.Sync()
}

func recoverMaintenance(o ApplyOptions, j *Journal, installLock, daemon *platform.Lock) (RecoverOutcome, error) {
	root := o.Root
	state, err := platform.OpenDirNoFollow(root.State())
	if err != nil {
		return "", maintenancePending(err)
	}
	defer state.Close()
	record, err := readMaintenanceJournal(state, j)
	if err != nil || (j.State != JSwitching && j.State != JMaintenanceReady) {
		return "", maintenancePending(err)
	}
	dir, err := platform.OpenDirNoFollow(filepath.Join(root.Dir, j.NewTarget))
	if err != nil {
		return "", maintenancePending(err)
	}
	defer dir.Close()
	check := func() error {
		target, err := os.Readlink(root.Current())
		if err != nil || target != j.NewTarget || !installLock.Owns(root.InstallerLock()) {
			return errors.New("maintenance current target or installer lock changed")
		}
		if err := checkMaintenanceDir(dir); err != nil {
			return err
		}
		return checkMaintenanceEntry(state, "update-journal.json", record)
	}
	if err := check(); err != nil {
		return "", maintenancePending(err)
	}
	current, runningImage, err := maintenanceBinary(dir, "broray")
	if err != nil {
		return "", maintenancePending(err)
	}
	staged, temporaryImage, err := maintenanceBinary(dir, "broray.new")
	if err != nil {
		return "", maintenancePending(err)
	}
	previous, previousImage, err := maintenanceBinary(dir, "broray.old")
	if err != nil {
		return "", maintenancePending(err)
	}
	if j.State == JSwitching && current == j.PreviousSHA256 && staged == j.StagedSHA256 && previous == "" {
		// The exchange never happened. No domain continuation could have run.
		if daemon != nil || check() != nil {
			return "", maintenancePending(errors.New("pre-exchange maintenance state changed"))
		}
		j.Maintenance = nil
		return recoverLocked(o, j, false)
	}
	if current != j.StagedSHA256 {
		return "", maintenancePending(errors.New("maintenance current binary differs from the update journal"))
	}
	if j.State == JMaintenanceReady {
		if previous != j.PreviousSHA256 || staged != "" {
			return "", maintenancePending(errors.New("maintenance backup or temporary path differs from the update journal"))
		}
		return RecoverMaintenanceReady, nil
	}
	if daemon == nil {
		daemon, err = platform.TryLockNoFollow(root.DaemonLock())
		if err != nil {
			return "", maintenancePending(err)
		}
		defer daemon.Release()
	}
	if !daemon.Owns(root.DaemonLock()) {
		return "", maintenancePending(errors.New("maintenance daemon guard changed"))
	}
	if err := check(); err != nil {
		return "", maintenancePending(err)
	}
	if err := checkMaintenanceEntry(dir, "broray", runningImage); err != nil {
		return "", maintenancePending(err)
	}
	if previous == "" && staged == j.PreviousSHA256 {
		if err := checkMaintenanceEntry(dir, "broray.new", temporaryImage); err != nil {
			return "", maintenancePending(err)
		}
		// A crash can leave the verified previous binary in the exchange slot.
		fd := int(dir.Fd())
		if err := unix.Renameat2(fd, "broray.new", fd, "broray.old", unix.RENAME_NOREPLACE); err != nil {
			return "", maintenancePending(err)
		}
		if err := dir.Sync(); err != nil {
			return "", maintenancePending(err)
		}
		previousImage = temporaryImage
	} else if previous != j.PreviousSHA256 || staged != "" {
		return "", maintenancePending(errors.New("maintenance exchange layout is unconfirmed"))
	}
	if err := checkMaintenanceEntry(dir, "broray.old", previousImage); err != nil {
		return "", maintenancePending(err)
	}
	if err := check(); err != nil {
		return "", maintenancePending(err)
	}
	if err := j.set(root, JMaintenanceReady); err != nil {
		return "", maintenancePending(err)
	}
	return RecoverMaintenanceReady, nil
}

// MaintenanceStartup pins the update journal and installed binary while the
// new daemon completes recovery. It holds no installer lock during domain IO.
type MaintenanceStartup struct {
	Journal        *Journal
	PreviousBinary string
	root           platform.Root
	state          *os.File
	record         os.FileInfo
	dir            *os.File
	executable     os.FileInfo
	daemon         *platform.Lock
}

func OpenMaintenanceStartup(root platform.Root, j *Journal, daemon *platform.Lock, revision, runningSHA string) (*MaintenanceStartup, error) {
	if j == nil || !validMaintenanceJournal(j) || j.Maintenance.Revision != revision ||
		j.StagedSHA256 != runningSHA || !daemon.Owns(root.DaemonLock()) {
		return nil, maintenancePending(errors.New("running maintenance build is not confirmed"))
	}
	installer, err := platform.TryLockNoFollow(root.InstallerLock())
	if err != nil {
		return nil, maintenancePending(err)
	}
	defer installer.Release()
	outcome, err := recoverMaintenance(ApplyOptions{Root: root}, j, installer, daemon)
	if err != nil || outcome != RecoverMaintenanceReady {
		return nil, maintenancePending(err)
	}
	m := &MaintenanceStartup{Journal: j, root: root, PreviousBinary: filepath.Join(root.Dir, j.NewTarget, "broray.old"), daemon: daemon}
	var result error
	defer func() {
		if result != nil {
			m.Close()
		}
	}()
	m.state, result = platform.OpenDirNoFollow(root.State())
	if result == nil {
		m.record, result = readMaintenanceJournal(m.state, j)
	}
	if result == nil {
		m.dir, result = platform.OpenDirNoFollow(filepath.Join(root.Dir, j.NewTarget))
	}
	if result == nil {
		var digest string
		digest, m.executable, result = maintenanceBinary(m.dir, "broray")
		if result == nil && digest != runningSHA {
			result = errors.New("installed executable has changed")
		}
	}
	if result != nil {
		return nil, maintenancePending(result)
	}
	return m, nil
}

func (m *MaintenanceStartup) Close() {
	if m.state != nil {
		_ = m.state.Close()
	}
	if m.dir != nil {
		_ = m.dir.Close()
	}
}

func (m *MaintenanceStartup) Check() error {
	if !m.daemon.Owns(m.root.DaemonLock()) {
		return errors.New("maintenance daemon guard changed")
	}
	target, err := os.Readlink(m.root.Current())
	if err != nil || target != m.Journal.NewTarget {
		return errors.New("maintenance current target changed")
	}
	record, err := readMaintenanceJournal(m.state, m.Journal)
	if err != nil || !os.SameFile(record, m.record) {
		return errors.New("maintenance journal changed")
	}
	return checkMaintenanceEntry(m.dir, "broray", m.executable)
}

// Commit requires the caller to confirm both the protected recovery receipt
// and the normal runtime observation. The installer lock excludes any
// competing replacement until the durable commit has been recorded.
func (m *MaintenanceStartup) Commit(confirm func() error) error {
	lock, err := platform.TryLockNoFollow(m.root.InstallerLock())
	if err != nil {
		return err
	}
	defer lock.Release()
	if err := m.Check(); err != nil {
		return err
	}
	if err := confirm(); err != nil {
		return err
	}
	if err := m.Check(); err != nil {
		return err
	}
	if !lock.Owns(m.root.InstallerLock()) {
		return errors.New("maintenance installer guard changed")
	}
	return commit(m.root, m.Journal)
}
