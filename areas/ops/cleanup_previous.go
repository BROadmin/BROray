package ops

import (
	"encoding/json"
	"os"
	"path/filepath"

	"github.com/BROadmin/broray/internal/compat"
	"github.com/BROadmin/broray/internal/installer"
	"github.com/BROadmin/broray/internal/platform"
	"github.com/BROadmin/broray/internal/strictjson"
	"golang.org/x/sys/unix"
)

// Previous-version cleanup shares the same locks as direct and WebUI updates.
// Callers already hold the cleanup mutex and execution also owns the global fence.
func (a *area) tryPreviousVersionLocks() (func(), bool) {
	if a.d.Queue.HasLiveWork() {
		return nil, false
	}
	launcher, err := platform.TryLockNoFollow(a.d.Root.LauncherLock())
	if err != nil {
		return nil, false
	}
	install, err := platform.TryLockNoFollow(a.d.Root.InstallerLock())
	if err != nil {
		_ = launcher.Release()
		return nil, false
	}
	return func() {
		_ = install.Release()
		_ = launcher.Release()
	}, true
}

func (a *area) separateVersionVolume() string {
	var root, versions unix.Stat_t
	location := a.d.Root.Versions()
	if unix.Stat(a.d.Root.Dir, &root) == nil && unix.Stat(location, &versions) == nil && root.Dev != versions.Dev {
		return location
	}
	return ""
}

func (a *area) addPreviousVersion(lines *[]cleanupLine) string {
	root := a.d.Root
	raw, err := platform.ReadRegularNoFollow(root.UpdateJournal())
	if err != nil {
		return ""
	}
	var journal installer.Journal
	if _, err := strictjson.Decode(raw); err != nil || json.Unmarshal(raw, &journal) != nil ||
		journal.SchemaVersion != 1 || journal.State != installer.JCommitted || journal.Mode != "switch" ||
		journal.Operation != "update" || journal.OperationID == "" || journal.From == journal.To ||
		!cleanupVersionPattern.MatchString(journal.From) || !cleanupVersionPattern.MatchString(journal.To) {
		return ""
	}
	previous := filepath.Join("versions", journal.From)
	current := filepath.Join("versions", journal.To)
	active, err := os.Readlink(root.Current())
	if err != nil || active != current || current != journal.NewTarget || previous != journal.PreviousTarget {
		return ""
	}
	count := 0
	for _, record := range journal.OwnedVersions {
		if record.Version == journal.From {
			if record.SHA256 != journal.PreviousSHA256 {
				return ""
			}
			count++
		}
	}
	if count != 1 {
		return ""
	}
	var pinned []cleanupLine
	path := filepath.Join(root.Dir, previous)
	a.candidate(&pinned, "previousVersion", path)
	if len(pinned) != 1 || !cleanupUnmounted(path) || !a.verifiedObsoleteVersion(previous, journal.PreviousSHA256) {
		return ""
	}
	currentBinary, err := platform.ReadRegularNoFollow(filepath.Join(root.Dir, current, "broray"))
	if err != nil || compat.SHA256Hex(currentBinary) != journal.StagedSHA256 {
		return ""
	}
	before := len(*lines)
	a.addPinnedCleanup(lines, pinned[0])
	if len(*lines) != before+1 {
		return ""
	}
	return compat.SHA256Hex(raw)
}
