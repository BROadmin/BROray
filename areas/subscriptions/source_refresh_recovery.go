package subscriptions

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"time"

	"github.com/BROadmin/broray/areas/servers"
	"github.com/BROadmin/broray/internal/compat"
	"github.com/BROadmin/broray/internal/platform"
	"github.com/BROadmin/broray/internal/strictjson"
	"github.com/BROadmin/broray/modules/reserve"
)

const sourceRefreshPreparedFile = "refresh-prepared.json"

type sourceRefreshPrepared struct {
	SchemaVersion int       `json:"schemaVersion"`
	SourceID      string    `json:"sourceId"`
	OwnerStart    time.Time `json:"ownerStart"`
	Snapshot      string    `json:"snapshot"`
}

func sourceRefreshImageDigest(image deletionImage) string {
	if image.info == nil {
		return ""
	}
	return compat.SHA256Hex(image.raw)
}

// sourceRefreshSnapshot covers the catalogue and persistent runtime inputs
// modified by ordinary source refresh. Its field labels are fixed or derived
// from locally verified catalogue members, never by reading snapshot paths.
func (s *svc) sourceRefreshSnapshot(subID string, active deletionImage, members []deletionMember) (string, error) {
	source, err := readDeletionImage(s.recPath(subID), false)
	if err != nil {
		return "", err
	}
	authority, err := pendingSourceAuthority(source, subID)
	if err != nil {
		return "", err
	}
	pending, err := s.pendingProfileImage(subID)
	if err != nil {
		return "", err
	}
	fields := map[string]string{
		"source": authority, "active": sourceRefreshImageDigest(active),
		"staged-active-profile": sourceRefreshImageDigest(pending),
	}
	for _, file := range []struct {
		name, path string
		limit      int64
	}{
		{"xray-config", s.d.Root.XrayConfig(), 2 << 20},
		{"reserve-preferences", profileRecoveryPreferences(s.d), 4096},
		{"interface", s.d.Path("config", "interface.json"), 1 << 20},
		{"autoswitch-preferences", s.d.Path("config", "system", "server-auto-switch.json"), 1 << 20},
	} {
		image, err := readDeletionImageLimit(file.path, true, file.limit)
		if err != nil {
			return "", err
		}
		fields[file.name] = sourceRefreshImageDigest(image)
	}
	for _, member := range members {
		location := "live/"
		if filepath.Dir(member.record.path) != servers.ServersDir(s.d) {
			location = "disabled/"
		}
		key := location + member.id
		if _, exists := fields[key]; exists {
			return "", compat.ErrSourceSyncRecoveryPending
		}
		fields[key] = sourceRefreshImageDigest(member.record)
		fields["quality/"+key] = sourceRefreshImageDigest(member.quality)
	}
	raw, err := json.Marshal(fields)
	if err != nil {
		return "", err
	}
	return compat.SHA256Hex(raw), nil
}

func (s *svc) prepareSourceRefreshReceipt(subID string, p *refreshCatalogPlan) ([]byte, error) {
	if s.d.Lock == nil {
		return nil, nil
	}
	if holder, held := s.d.Lock.Current(); !held || holder.Action != compat.SourceRefreshAction {
		return nil, nil
	}
	start, err := s.d.Lock.SourceRefreshOwnerStart()
	if err != nil || start.IsZero() {
		return nil, compat.ErrSourceSyncRecoveryPending
	}
	snapshot, err := s.sourceRefreshSnapshot(subID, p.active, p.members)
	if err != nil {
		return nil, err
	}
	return json.Marshal(sourceRefreshPrepared{SchemaVersion: 1, SourceID: subID, OwnerStart: start, Snapshot: snapshot})
}

// RecoverPreparedSourceRefresh clears a pristine operation under the same
// retained owner as its initial catalogue snapshot. The existing journal
// guards prevent child/installer activity throughout the verification.
func RecoverPreparedSourceRefresh(ctx context.Context, d *compat.Deps, guard *platform.Lock, authority compat.ReserveRecoveryAuthority) error {
	fail := compat.ErrSourceSyncRecoveryPending
	if authority.Action != compat.SourceRefreshAction || authority.Check == nil || authority.StartedAt.IsZero() {
		return fail
	}
	return reserve.RecoverSourceProfileTransaction(ctx, d.Root, guard, nil,
		func(native *reserve.TransactionRecord, check, _ func() error) error {
			if native != nil {
				return fail
			}
			return newSvc(d).recoverPreparedSourceRefresh(authority, check)
		})
}

func (s *svc) recoverPreparedSourceRefresh(authority compat.ReserveRecoveryAuthority, check func() error) error {
	fail := compat.ErrSourceSyncRecoveryPending
	marker, err := sourceCatalogRecoveryMarker(s.d.Root)
	if err != nil {
		return err
	}
	recipe, err := readDeletionImageLimit(filepath.Join(filepath.Dir(marker.path), sourceRefreshPreparedFile), false, 1024)
	if err != nil || recipe.info.Mode().Perm() != 0600 || !os.SameFile(marker.parent, recipe.parent) {
		return fail
	}
	value, err := strictjson.Decode(recipe.raw)
	fields, ok := value.(map[string]any)
	if err != nil || !ok || len(fields) != 4 || fields["schemaVersion"] == nil ||
		fields["sourceId"] == nil || fields["ownerStart"] == nil || fields["snapshot"] == nil {
		return fail
	}
	var r sourceRefreshPrepared
	if json.Unmarshal(recipe.raw, &r) != nil || r.SchemaVersion != 1 || !validSourceRemovalID(r.SourceID) ||
		!r.OwnerStart.Equal(authority.StartedAt) || !exactApplyHex(r.Snapshot, 64) || string(marker.raw) != r.SourceID+"\n" {
		return fail
	}
	active, err := readDeletionImageLimit(servers.ActiveFile(s.d), true, 4096)
	if err != nil {
		return fail
	}
	members, err := s.deletionMembers(r.SourceID)
	if err != nil {
		return fail
	}
	actual, err := s.sourceRefreshSnapshot(r.SourceID, active, members)
	if err != nil || actual != r.Snapshot || check() != nil || authority.Check() != nil ||
		!recipe.unchanged() || !marker.unchanged() {
		return fail
	}
	// No persisted runtime or catalogue input needs to be rewritten. Keep the
	// backup available even after retiring the one exact marker.
	return discardPendingProfile(marker)
}
