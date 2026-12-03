package subscriptions

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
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
const sourceRefreshPublicationFile = "subscription-refresh-publication.json"
const sourceRefreshPublicationLimit = 512 << 10

type sourceRefreshPrepared struct {
	SchemaVersion int       `json:"schemaVersion"`
	SourceID      string    `json:"sourceId"`
	OwnerStart    time.Time `json:"ownerStart"`
	Snapshot      string    `json:"snapshot"`
}

type sourceRefreshPublication struct {
	sourceRefreshPrepared
	ReservePending bool               `json:"reservePending"`
	ReserveBefore  []byte             `json:"reserveBefore,omitempty"`
	Prune          []sourcePruneProof `json:"prune,omitempty"`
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

func (s *svc) sourceRefreshPublicationPath() string {
	return s.d.RunPath(sourceRefreshPublicationFile)
}

func (s *svc) writeSourceRefreshPublication(p sourceRefreshPublication) error {
	data, err := json.Marshal(p)
	if err != nil {
		return err
	}
	if len(data) > sourceRefreshPublicationLimit {
		return compat.ErrSourceSyncRecoveryPending
	}
	return platform.WriteFileAtomicNoFollow(s.sourceRefreshPublicationPath(), data, 0600)
}

func (s *svc) stageSourceRefreshRearm(p sourceRefreshPublication) (bool, error) {
	image, err := readDeletionImageLimit(s.sourceRefreshPublicationPath(), false, sourceRefreshPublicationLimit)
	want, marshalErr := json.Marshal(p)
	if err != nil || marshalErr != nil || !bytes.Equal(image.raw, want) {
		return false, errors.Join(err, marshalErr, compat.ErrSourceSyncRecoveryPending)
	}
	return servers.StageSourceReserveRearm(s.d, compat.SHA256Hex(image.raw), p.ReserveBefore)
}

// The old catalog has been restored. Before retiring its marker, save a proof
// of that exact settled state so the existing reserve worker can resume safely.
func (s *svc) stageRolledBackSourceReserve(prepared []byte, subID string, active deletionImage, before []byte) error {
	var p sourceRefreshPublication
	if err := json.Unmarshal(prepared, &p.sourceRefreshPrepared); err != nil || p.SourceID != subID {
		return errors.Join(err, compat.ErrSourceSyncRecoveryPending)
	}
	members, err := s.deletionMembers(subID)
	if err != nil {
		return err
	}
	p.Snapshot, err = s.sourceRefreshSnapshot(subID, active, members)
	if err != nil {
		return err
	}
	p.ReservePending, p.ReserveBefore = true, before
	if err := s.writeSourceRefreshPublication(p); err != nil {
		return err
	}
	_, err = s.stageSourceRefreshRearm(p)
	return err
}

func (s *svc) planSourceRefreshPublication(prepared []byte, target string, active deletionImage, final []servers.Record,
	expected map[string]deletionImage, reservePending bool) (sourceRefreshPublication, error) {
	var p sourceRefreshPublication
	if err := json.Unmarshal(prepared, &p.sourceRefreshPrepared); err != nil {
		return p, err
	}
	members := make([]deletionMember, 0, len(final))
	for _, entry := range final {
		id := jqRaw(entry["id"])
		record, ok := expected[filepath.Join(target, id+".json")]
		if !ok || record.info == nil || !record.unchanged() {
			return p, compat.ErrSourceSyncRecoveryPending
		}
		quality, err := readDeletionImage(servers.QualityPath(s.d, id), true)
		if err != nil {
			return p, err
		}
		members = append(members, deletionMember{id: id, record: record, quality: quality})
	}
	p.ReservePending = reservePending
	var err error
	p.Snapshot, err = s.sourceRefreshSnapshot(p.SourceID, active, members)
	return p, err
}

// RecoverSourceRefresh uses a fingerprint under the retained source owner.
// The proof can outlive marker retirement so another start can safely finish
// releasing the same owner.
func RecoverSourceRefresh(ctx context.Context, d *compat.Deps, guard *platform.Lock, authority compat.ReserveRecoveryAuthority, markerPending bool) error {
	fail := compat.ErrSourceSyncRecoveryPending
	if authority.Action != compat.SourceRefreshAction || authority.Check == nil || authority.StartedAt.IsZero() {
		return fail
	}
	return reserve.RecoverSourceProfileTransaction(ctx, d.Root, guard, nil,
		func(native *reserve.TransactionRecord, check, _ func() error) error {
			if native != nil {
				return fail
			}
			return newSvc(d).recoverSourceRefresh(authority, check, markerPending)
		})
}

func (s *svc) recoverSourceRefresh(authority compat.ReserveRecoveryAuthority, check func() error, markerPending bool) error {
	fail := compat.ErrSourceSyncRecoveryPending
	var marker deletionImage
	if markerPending {
		var err error
		marker, err = sourceCatalogRecoveryMarker(s.d.Root)
		if err != nil {
			return err
		}
		recipe, err := readDeletionImageLimit(filepath.Join(filepath.Dir(marker.path), sourceRefreshPreparedFile), false, 1024)
		if err == nil && os.SameFile(marker.parent, recipe.parent) {
			prior, ok := readSourceRefreshProof(recipe, authority, false)
			if ok && string(marker.raw) == prior.SourceID+"\n" && s.sourceRefreshProofMatches(prior.sourceRefreshPrepared) {
				if check() != nil || authority.Check() != nil || !recipe.unchanged() || !marker.unchanged() {
					return fail
				}
				if err := s.writeSourceRefreshPublication(prior); err != nil {
					return err
				}
				return discardPendingProfile(marker)
			}
		}
	} else if err := compat.CheckSourceSyncWorkspaces(s.d.Root); err != nil {
		return err
	}
	recipe, err := readDeletionImageLimit(s.sourceRefreshPublicationPath(), false, sourceRefreshPublicationLimit)
	if err != nil {
		return fail
	}
	published, ok := readSourceRefreshProof(recipe, authority, true)
	if !ok || markerPending && string(marker.raw) != published.SourceID+"\n" ||
		check() != nil || authority.Check() != nil || !recipe.unchanged() {
		return fail
	}
	if err := s.finishPublishedSourcePrune(published, markerPending, func() error {
		if err := check(); err != nil {
			return err
		}
		return authority.Check()
	}); err != nil {
		return err
	}
	if !recipe.unchanged() || markerPending && !marker.unchanged() {
		return fail
	}
	if published.ReservePending {
		if len(published.ReserveBefore) == 0 {
			return fail
		}
		if _, err := servers.StageSourceReserveRearm(s.d, compat.SHA256Hex(recipe.raw), published.ReserveBefore); err != nil {
			return err
		}
		if check() != nil || authority.Check() != nil || !recipe.unchanged() {
			return fail
		}
	}
	if markerPending {
		return discardPendingProfile(marker)
	}
	return nil
}

func readSourceRefreshProof(recipe deletionImage, authority compat.ReserveRecoveryAuthority, publication bool) (sourceRefreshPublication, bool) {
	var r sourceRefreshPublication
	if recipe.info == nil || recipe.info.Mode().Perm() != 0600 {
		return r, false
	}
	value, err := strictjson.Decode(recipe.raw)
	fields, ok := value.(map[string]any)
	size := 4
	if publication {
		size++
		if _, ok := fields["reservePending"].(bool); !ok {
			return r, false
		}
		if _, exists := fields["reserveBefore"]; exists {
			size++
			if _, ok := fields["reserveBefore"].(string); !ok {
				return r, false
			}
		}
		if value, exists := fields["prune"]; exists {
			size++
			items, ok := value.([]any)
			if !ok || len(items) == 0 || len(items) > 2*maxNodes {
				return r, false
			}
			for _, value := range items {
				item, ok := value.(map[string]any)
				_, location := item["disabled"].(bool)
				_, id := item["id"].(string)
				_, record := item["recordSha256"].(string)
				_, quality := item["qualitySha256"].(string)
				if !ok || !location || !id || !record || (len(item) != 3 && (len(item) != 4 || !quality)) {
					return r, false
				}
			}
		}
	}
	if err != nil || !ok || len(fields) != size || fields["schemaVersion"] == nil ||
		fields["sourceId"] == nil || fields["ownerStart"] == nil || fields["snapshot"] == nil {
		return r, false
	}
	if json.Unmarshal(recipe.raw, &r) != nil || r.SchemaVersion != 1 || !validSourceRemovalID(r.SourceID) ||
		!r.OwnerStart.Equal(authority.StartedAt) || !exactApplyHex(r.Snapshot, 64) ||
		len(r.ReserveBefore) > 4096 || len(r.ReserveBefore) != 0 && !r.ReservePending {
		return r, false
	}
	return r, true
}

func (s *svc) sourceRefreshProofMatches(r sourceRefreshPrepared) bool {
	active, err := readDeletionImageLimit(servers.ActiveFile(s.d), true, 4096)
	if err != nil {
		return false
	}
	members, err := s.deletionMembers(r.SourceID)
	if err != nil {
		return false
	}
	actual, err := s.sourceRefreshSnapshot(r.SourceID, active, members)
	return err == nil && actual == r.Snapshot
}
