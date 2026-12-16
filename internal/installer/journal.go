package installer

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"time"

	"github.com/BROadmin/broray/internal/installstats"
	"github.com/BROadmin/broray/internal/platform"
)

// Journal is the durable record of one update/reinstall
// (state/update-journal.json, written with fsync + rename + dir fsync).
// States: prepared → stopping → switching → started → committed, or
// rolling-back → rolled-back after a failure past the switch, or failed
// when the operation stopped before anything was switched. After a power
// loss `broray ctl recover` (run by S24broray before start) reads it and
// leaves exactly one version current.
type Journal struct {
	SchemaVersion      int                  `json:"schemaVersion"`
	OperationID        string               `json:"operationId"`
	Operation          string               `json:"operation"` // update | reinstall
	Mode               string               `json:"mode"`      // switch (current → versions/<to>) | replace (same version, binary swap)
	From               string               `json:"from"`
	To                 string               `json:"to"`
	Channel            string               `json:"channel"`
	PreviousTarget     string               `json:"previousTarget"` // readlink(current) before the operation
	NewTarget          string               `json:"newTarget"`
	CreatedDir         bool                 `json:"createdVersionDir"`
	PreviousSHA256     string               `json:"previousSha256,omitempty"`
	StagedSHA256       string               `json:"stagedSha256,omitempty"`
	OwnedVersions      []OwnedVersion       `json:"ownedVersions,omitempty"`
	PreviousRelease    *OwnedVersion        `json:"previousRelease,omitempty"`
	InitBackup         string               `json:"initBackup,omitempty"`
	DaemonWasRunning   bool                 `json:"daemonWasRunning"`
	State              string               `json:"state"`
	Error              string               `json:"error,omitempty"`
	History            []JournalStep        `json:"history"`
	UpdatedAt          string               `json:"updatedAt"`
	Statistics         *installstats.Event  `json:"statistics,omitempty"`
	StatisticsReady    bool                 `json:"statisticsReady,omitempty"`
	DeferredStatistics []committedStatistic `json:"deferredStatistics,omitempty"`
	Maintenance        *MaintenanceBinding  `json:"maintenance,omitempty"`
}

// OwnedVersion records a version that was current during an installer
// operation. The exact binary digest is checked again before any deletion.
// Carrying this proof in each journal preserves it across reinstalls and
// interrupted updates, which replace the previous journal file.
type OwnedVersion struct {
	Version string `json:"version"`
	SHA256  string `json:"sha256"`
}

// previousReleaseForActive follows the last successful release switch across
// same-version reinstalls and failed attempts. PreviousTarget remains the
// rollback target of the individual operation.
func (j *Journal) previousReleaseForActive(active string) *OwnedVersion {
	if j == nil || j.SchemaVersion != 1 || !priorJournalMatchesCurrent(j, active) {
		return nil
	}
	previous := j.PreviousRelease
	legacySwitch := false
	if j.State == JCommitted && j.Mode == "switch" {
		if j.Operation != "update" {
			return nil
		}
		previous = &OwnedVersion{Version: j.From, SHA256: j.PreviousSHA256}
		legacySwitch = true // Older successful switches did not store OwnedVersions.
	}
	if j.OperationID == "" && !legacySwitch {
		return nil
	}
	// An older direct switch may lack an operation ID. In that case the
	// committed switch and a unique matching ownership record must both agree.
	if previous == nil || previous.Version == active || !validOwnedVersion(*previous) ||
		!j.matchesOwnedRelease(*previous, legacySwitch && j.OperationID != "") {
		return nil
	}
	return previous
}

// PreviousReleaseForCleanup returns the previous release only for a
// committed journal that records its exact owned version.
func (j *Journal) PreviousReleaseForCleanup() *OwnedVersion {
	if j == nil || j.State != JCommitted {
		return nil
	}
	previous := j.previousReleaseForActive(j.To)
	if previous == nil || !j.matchesOwnedRelease(*previous, false) {
		return nil
	}
	return previous
}

func (j *Journal) matchesOwnedRelease(previous OwnedVersion, allowMissing bool) bool {
	matched := false
	for _, record := range j.OwnedVersions {
		if record.Version != previous.Version {
			continue
		}
		if matched || record != previous {
			return false
		}
		matched = true
	}
	return matched || allowMissing
}

type JournalStep struct {
	State string `json:"state"`
	At    string `json:"at"`
}

const (
	JPrepared         = "prepared"
	JStopping         = "stopping"
	JSwitching        = "switching"
	JStarted          = "started"
	JCommitted        = "committed"
	JRollingBack      = "rolling-back"
	JRolledBack       = "rolled-back"
	JFailed           = "failed"
	JMaintenanceReady = "maintenance-ready"
)

// Terminal reports a finished operation (nothing for recover to do).
func (j *Journal) Terminal() bool {
	return j.State == JCommitted || j.State == JRolledBack || j.State == JFailed
}

// LoadJournal returns nil, nil when no journal exists.
func LoadJournal(root platform.Root) (*Journal, error) {
	dir, err := platform.OpenDirNoFollow(root.State())
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	var j Journal
	var raw bytes.Buffer
	_, err = readMaintenanceAt(dir, "update-journal.json", 2<<20, false, &raw)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(raw.Bytes(), &j); err != nil {
		return nil, err
	}
	return &j, nil
}

// CrashAfter, when set (host-test build only, -tags brorayfake), makes the
// process exit right after the journal reaches that state — the fault
// injection of design §9. Router builds never set it.
var CrashAfter string

func (j *Journal) set(root platform.Root, state string) error {
	now := time.Now().UTC().Format(time.RFC3339)
	j.SchemaVersion = 1
	j.State = state
	j.UpdatedAt = now
	j.History = append(j.History, JournalStep{State: state, At: now})
	if err := os.MkdirAll(root.State(), 0o700); err != nil {
		return err
	}
	if j.Maintenance != nil {
		data, err := json.MarshalIndent(j, "", "  ")
		if err != nil {
			return err
		}
		if err := platform.WriteFileAtomicNoFollow(root.UpdateJournal(), append(data, '\n'), 0o600); err != nil {
			return err
		}
	} else if err := platform.WriteJSONAtomic(root.UpdateJournal(), j, 0o600); err != nil {
		return err
	}
	if CrashAfter != "" && CrashAfter == state {
		os.Exit(97)
	}
	return nil
}
