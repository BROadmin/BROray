package servers

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"strings"

	"github.com/BROadmin/broray/internal/compat"
	"github.com/BROadmin/broray/internal/platform"
	"github.com/BROadmin/broray/internal/strictjson"
	"github.com/BROadmin/broray/modules/reserve"
)

type sourceRearmReceipt struct {
	SchemaVersion int               `json:"schemaVersion"`
	Publication   string            `json:"publication"`
	Pending       bool              `json:"pending"`
	Previous      []byte            `json:"previousPreferences"`
	DisabledSHA   string            `json:"disabledSha256"`
	EnabledSHA    string            `json:"enabledSha256"`
	ActiveSHA     string            `json:"activeSha256"`
	ConfigSHA     string            `json:"configSha256"`
	Records       map[string]string `json:"records"`
}

type sourceRearmOffGrants struct {
	publication string
	revision    string
	requests    map[string]bool
}

func (s *svc) consumeSourceRearmOff(t *compat.Task, revision string) bool {
	grants := &s.sourceOffGrants
	if t.Source != "USER" || grants.revision != revision || !grants.requests[t.RequestID] {
		return false
	}
	delete(grants.requests, t.RequestID)
	current, _, err := readSourceRearm(s.d)
	if err != nil || current.Pending || current.Publication != grants.publication {
		return false
	}
	active, applied, err := current.rearmInputs(s.d)
	return err == nil && active != "" && applied
}

func sourceRearmPath(d *compat.Deps) string {
	return d.Path("config", "system", "subscription-reserve-rearm.json")
}

func sourceRearmSHA(value string) bool {
	_, err := hex.DecodeString(value)
	return len(value) == 64 && err == nil
}

func readSourceRearm(d *compat.Deps) (sourceRearmReceipt, []byte, error) {
	var receipt sourceRearmReceipt
	raw, err := reserveRuntimeFile(sourceRearmPath(d), 8192)
	if err != nil {
		return receipt, nil, err
	}
	value, err := strictjson.Decode(raw)
	fields, isObject := value.(map[string]any)
	_, pendingField := fields["pending"].(bool)
	if err != nil || !isObject || !pendingField || len(fields) != 9 || json.Unmarshal(raw, &receipt) != nil ||
		receipt.SchemaVersion != 1 || !sourceRearmSHA(receipt.Publication) ||
		!sourceRearmSHA(receipt.DisabledSHA) || !sourceRearmSHA(receipt.EnabledSHA) ||
		!sourceRearmSHA(receipt.ActiveSHA) || !sourceRearmSHA(receipt.ConfigSHA) ||
		len(receipt.Previous) > 4096 || len(receipt.Records) < 2 || len(receipt.Records) > 3 {
		return receipt, nil, errReserveRuntime
	}
	previous, err := decodeReservePreferences(receipt.Previous)
	if err != nil || !previous.Enabled || previous.Emergency != nil {
		return receipt, nil, errReserveRuntime
	}
	for id, digest := range receipt.Records {
		if !BackupIDValid(id) || !sourceRearmSHA(digest) {
			return receipt, nil, errReserveRuntime
		}
	}
	return receipt, raw, nil
}

// rearmInputs proves the persistent selection without starting a child or
// testing the WAN. The returned revision names only unchanged known inputs.
func (r sourceRearmReceipt) rearmInputs(d *compat.Deps) (string, bool, error) {
	prefs, err := readReservePreferencesBytes(reservePreferencesFile(d))
	if err != nil {
		return "", false, err
	}
	digest := compat.SHA256Hex(prefs)
	if digest != r.DisabledSHA && digest != r.EnabledSHA {
		return "", false, nil
	}
	active, err := reserveRuntimeFile(ActiveFile(d), 4096)
	if err != nil || compat.SHA256Hex(active) != r.ActiveSHA {
		return "", false, err
	}
	cfg, err := reserveRuntimeFile(d.Root.XrayConfig(), 2<<20)
	if err != nil || compat.SHA256Hex(cfg) != r.ConfigSHA {
		return "", false, err
	}
	for id, want := range r.Records {
		raw, err := reserveRuntimeFile(RecordPath(d, id), 1<<20)
		if err != nil || compat.SHA256Hex(raw) != want {
			return "", false, err
		}
	}
	return strings.TrimSpace(string(active)), digest == r.EnabledSHA, nil
}

// StageSourceReserveRearm is called while the source owner and its completed
// catalogue publication are still verified. It records work for the ordinary
// server worker and does not change preferences, selection, interface or Xray.
func StageSourceReserveRearm(d *compat.Deps, publication string, before []byte) (bool, error) {
	return prepareSourceReserveRearm(d, publication, before, true)
}

// CheckSourceReserveRearm runs the same validation without saving a receipt.
func CheckSourceReserveRearm(d *compat.Deps, publication string, before []byte) error {
	_, err := prepareSourceReserveRearm(d, publication, before, false)
	return err
}

func prepareSourceReserveRearm(d *compat.Deps, publication string, before []byte, write bool) (bool, error) {
	previous, err := decodeReservePreferences(before)
	if err != nil || !previous.Enabled || !sourceRearmSHA(publication) {
		return false, errReserveRuntime
	}
	currentBytes, err := readReservePreferencesBytes(reservePreferencesFile(d))
	if err != nil {
		return false, err
	}
	current, err := decodeReservePreferences(currentBytes)
	if err != nil {
		return false, err
	}
	if current.Enabled || previous.Emergency != nil {
		return false, nil
	}
	if !relatedSourceReserveRoster(previous, current) {
		return false, errReserveRuntime
	}
	active, err := reserveRuntimeFile(ActiveFile(d), 4096)
	if err != nil {
		return false, err
	}
	activeID := strings.TrimSpace(string(active))
	if !BackupIDValid(activeID) {
		return false, errReserveRuntime
	}
	next := refreshedReserveRoster(reservePreferencesSnapshot{reservePreferences: current}, activeID)
	if next.PrimaryServerID == "" || len(next.BackupServerIDs) == 0 {
		return false, nil
	}
	if err := newSvc(d).validateReserveRoster(next.PrimaryServerID, next.BackupServerIDs, true); err != nil {
		return false, err
	}
	next.Enabled = true
	nextBytes, err := json.Marshal(next)
	if err != nil {
		return false, err
	}
	cfg, err := reserveRuntimeFile(d.Root.XrayConfig(), 2<<20)
	if err != nil {
		return false, err
	}
	if _, ok := reserve.DiagnosticEndpoint(cfg); !ok {
		return false, nil // Re-arm must preserve the main process.
	}
	receipt := sourceRearmReceipt{SchemaVersion: 1, Publication: publication, Pending: true,
		Previous: before, DisabledSHA: compat.SHA256Hex(currentBytes), EnabledSHA: compat.SHA256Hex(nextBytes),
		ActiveSHA: compat.SHA256Hex(active), ConfigSHA: compat.SHA256Hex(cfg), Records: map[string]string{}}
	for _, id := range append([]string{next.PrimaryServerID}, next.BackupServerIDs...) {
		raw, err := reserveRuntimeFile(RecordPath(d, id), 1<<20)
		if err != nil {
			return false, err
		}
		receipt.Records[id] = compat.SHA256Hex(raw)
	}
	raw, err := json.Marshal(receipt)
	if err != nil {
		return false, err
	}
	old, existing, err := readSourceRearm(d)
	if err == nil {
		if bytes.Equal(raw, existing) {
			return true, nil
		}
		if old.Pending {
			if active, applied, err := old.rearmInputs(d); err != nil || active != "" && !applied {
				return false, errors.Join(errReserveRuntime, err)
			}
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	if write {
		return true, platform.WriteFileAtomicNoFollow(sourceRearmPath(d), raw, 0600)
	}
	return true, nil
}

func (s *svc) finishSourceRearm(receipt sourceRearmReceipt, original []byte) error {
	current, err := reserveRuntimeFile(sourceRearmPath(s.d), 8192)
	if err != nil || !bytes.Equal(current, original) {
		return errReserveRuntime
	}
	receipt.Pending = false
	raw, err := json.Marshal(receipt)
	if err != nil {
		return err
	}
	return platform.WriteFileAtomicNoFollow(sourceRearmPath(s.d), raw, 0600)
}

func (s *svc) cancelSourceRearm() error {
	r, raw, err := readSourceRearm(s.d)
	if errors.Is(err, os.ErrNotExist) || err == nil && !r.Pending {
		return nil
	}
	if err != nil {
		return err
	}
	return s.finishSourceRearm(r, raw)
}

func (s *svc) resumeSourceReserve(t *compat.Task) error {
	r, raw, err := readSourceRearm(s.d)
	if errors.Is(err, os.ErrNotExist) || err == nil && (!r.Pending || compat.SHA256Hex(raw) != t.Context) {
		return nil
	}
	if err != nil {
		return s.reserveQueueError(t, err)
	}
	active, applied, err := r.rearmInputs(s.d)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return s.finishSourceRearm(r, raw)
		}
		return s.reserveQueueError(t, err)
	}
	if active == "" || applied {
		return s.finishSourceRearm(r, raw)
	}
	previous, err := decodeReservePreferences(r.Previous)
	if err != nil {
		return s.reserveQueueError(t, err)
	}
	prefs, err := readReservePreferences(s.d)
	if err != nil {
		return s.reserveQueueError(t, err)
	}
	waiting, err := s.restoreSourceRefreshReserve(t.Ctx, reservePreferencesSnapshot{reservePreferences: previous}, active)
	if err != nil {
		return s.reserveQueueError(t, err)
	}
	if waiting {
		t.Result("Восстановление резервирования ожидает подтверждённое подключение.", "")
		return nil
	}
	if err := s.finishSourceRearm(r, raw); err != nil {
		return errors.Join(compat.ErrReserveTransactionPending, err)
	}
	s.sourceOffGrants = sourceRearmOffGrants{
		publication: r.Publication, revision: prefs.Revision, requests: t.PendingReserveOffRequests(prefs.Revision),
	}
	t.Result("Резервирование восстановлено после обновления подписки.", "")
	return nil
}

// RecoverSourceRearmOwner recognises a process loss without a native journal.
// No writes took place, or the exact enabled image was already committed by
// the native journal. In either case the normal worker can consume the receipt.
func RecoverSourceRearmOwner(ctx context.Context, d *compat.Deps, guard *platform.Lock, authority compat.ReserveRecoveryAuthority) error {
	if authority.Action != compat.SourceReserveRearmAction || authority.Check == nil {
		return errReserveRuntime
	}
	return reserve.RecoverSourceProfileTransaction(ctx, d.Root, guard, nil,
		func(native *reserve.TransactionRecord, check, _ func() error) error {
			r, raw, err := readSourceRearm(d)
			if err != nil || native != nil {
				return errReserveRuntime
			}
			if r.Pending {
				active, _, err := r.rearmInputs(d)
				if err != nil || active == "" {
					return errReserveRuntime
				}
			}
			current, err := reserveRuntimeFile(sourceRearmPath(d), 8192)
			if err != nil || !bytes.Equal(current, raw) || check() != nil || authority.Check() != nil {
				return errReserveRuntime
			}
			return nil
		})
}

func ValidateSourceRearmJournal(d *compat.Deps, r reserve.TransactionRecord) error {
	receipt, _, err := readSourceRearm(d)
	if err != nil || !receipt.Pending || r.Intent.Action != "enable" ||
		r.Previous.Active.SHA256 != receipt.ActiveSHA || r.Next.Active.SHA256 != receipt.ActiveSHA ||
		r.Previous.Config.SHA256 != receipt.ConfigSHA || r.Next.Config.SHA256 != receipt.ConfigSHA ||
		r.Previous.Preferences.SHA256 != receipt.DisabledSHA || r.Next.Preferences.SHA256 != receipt.EnabledSHA {
		return errReserveRuntime
	}
	return nil
}
