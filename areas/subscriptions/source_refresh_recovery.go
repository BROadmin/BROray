package subscriptions

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"syscall"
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
func (s *svc) sourceRefreshSnapshot(subID string, active deletionImage, members []deletionMember, prior ...reserve.TransactionRecord) (string, error) {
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
	// Rebuild the pre-disable digest only from a separately bound journal.
	if len(prior) == 1 {
		r := prior[0]
		fields["xray-config"] = r.Previous.Config.SHA256
		fields["reserve-preferences"] = r.Previous.Preferences.SHA256
		fields["interface"] = r.Receipt.SHA256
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

// SourceRefreshRecoveryError contains diagnostic codes only. Proofs may hold
// private catalogue and reserve data and must never be embedded in reports.
type SourceRefreshRecoveryError struct {
	Code         string `json:"reasonCode"`
	PreparedCode string `json:"preparedCode,omitempty"`
}

func (e *SourceRefreshRecoveryError) Error() string { return e.Code }
func (e *SourceRefreshRecoveryError) Unwrap() error { return compat.ErrSourceSyncRecoveryPending }

func newSourceRefreshFailure(code string) *SourceRefreshRecoveryError {
	return &SourceRefreshRecoveryError{Code: code}
}

type sourceRefreshInspection struct {
	method                 string
	marker, recipe, active deletionImage
	proof                  sourceRefreshPublication
	pending                []deletionImage
}

type SourceRefreshRecoveryProof struct {
	Method        string `json:"method"`
	Fingerprint   string `json:"fingerprint"`
	MarkerPending bool   `json:"markerPending"`
}

func (r sourceRefreshInspection) operatorProof(d *compat.Deps) (SourceRefreshRecoveryProof, error) {
	type identity struct {
		Device, Inode, ParentDevice, ParentInode uint64
		Modified                                 int64
		Digest                                   string
	}
	inputs := make([]identity, 0, 3+len(r.pending))
	for _, image := range append([]deletionImage{r.marker, r.recipe, r.active}, r.pending...) {
		if image.info == nil {
			continue
		}
		stat, ok := image.info.Sys().(*syscall.Stat_t)
		parent, parentOK := image.parent.Sys().(*syscall.Stat_t)
		if !ok || !parentOK || !image.unchanged() {
			return SourceRefreshRecoveryProof{}, newSourceRefreshFailure("RECOVERY_EVIDENCE_CHANGED")
		}
		inputs = append(inputs, identity{uint64(stat.Dev), uint64(stat.Ino), uint64(parent.Dev), uint64(parent.Ino),
			image.info.ModTime().UnixNano(), sourceRefreshImageDigest(image)})
	}
	if r.proof.ReservePending {
		if err := servers.CheckSourceReserveRearm(d, sourceRefreshImageDigest(r.recipe), r.proof.ReserveBefore); err != nil {
			return SourceRefreshRecoveryProof{}, newSourceRefreshFailure("RESERVE_REARM_UNCONFIRMED")
		}
	}
	raw, err := json.Marshal(inputs)
	if err != nil {
		return SourceRefreshRecoveryProof{}, newSourceRefreshFailure("RECOVERY_EVIDENCE_UNCONFIRMED")
	}
	return SourceRefreshRecoveryProof{Method: r.method, Fingerprint: compat.SHA256Hex(raw), MarkerPending: r.marker.info != nil}, nil
}

// InspectSourceRefreshRecovery reads the same proof used by cold recovery,
// without writing a receipt or changing the catalogue.
func InspectSourceRefreshRecovery(d *compat.Deps, start time.Time) (SourceRefreshRecoveryProof, error) {
	authority := compat.ReserveRecoveryAuthority{Action: compat.SourceRefreshAction, StartedAt: start}
	inspection, err := newSvc(d).inspectSourceRefresh(authority, compat.CheckSourceSyncWorkspaces(d.Root) != nil)
	if err != nil {
		return SourceRefreshRecoveryProof{}, err
	}
	return inspection.operatorProof(d)
}

// RecoverSourceRefresh uses a fingerprint under the retained source owner.
// The proof can outlive marker retirement so another start can safely finish
// releasing the same owner.
func RecoverSourceRefresh(ctx context.Context, d *compat.Deps, guard *platform.Lock, authority compat.ReserveRecoveryAuthority, markerPending bool, approved ...SourceRefreshRecoveryProof) error {
	if authority.Action != compat.SourceRefreshAction || authority.Check == nil || authority.StartedAt.IsZero() {
		return newSourceRefreshFailure("REFRESH_OWNER_UNCONFIRMED")
	}
	err := reserve.RecoverSourceProfileTransaction(ctx, d.Root, guard, nil,
		func(native *reserve.TransactionRecord, check, _ func() error) error {
			if native != nil {
				return newSourceRefreshFailure("NATIVE_TRANSACTION_PRESENT")
			}
			return newSvc(d).recoverSourceRefresh(authority, check, markerPending, approved)
		})
	var failure *SourceRefreshRecoveryError
	if err != nil && !errors.As(err, &failure) {
		return newSourceRefreshFailure("RECOVERY_GUARD_UNCONFIRMED")
	}
	return err
}

func (s *svc) inspectSourceRefresh(authority compat.ReserveRecoveryAuthority, markerPending bool) (sourceRefreshInspection, error) {
	var marker deletionImage
	var preparedCode string
	if markerPending {
		var err error
		marker, err = sourceCatalogRecoveryMarker(s.d.Root)
		if err != nil {
			return sourceRefreshInspection{}, newSourceRefreshFailure("CATALOG_MARKER_UNCONFIRMED")
		}
		recipe, err := readDeletionImageLimit(filepath.Join(filepath.Dir(marker.path), sourceRefreshPreparedFile), false, 1024)
		prior, ok := readSourceRefreshProof(recipe, authority, false)
		switch {
		case errors.Is(err, os.ErrNotExist):
			preparedCode = "PREPARED_PROOF_MISSING"
		case err != nil || !os.SameFile(marker.parent, recipe.parent):
			preparedCode = "PREPARED_PROOF_UNREADABLE"
		case !ok || string(marker.raw) != prior.SourceID+"\n":
			preparedCode = "PREPARED_PROOF_INVALID"
		case !s.sourceRefreshProofMatches(prior.sourceRefreshPrepared):
			preparedCode = "PREPARED_SNAPSHOT_UNCONFIRMED"
		default:
			return sourceRefreshInspection{method: "prepared", marker: marker, recipe: recipe, proof: prior}, nil
		}
	} else if compat.CheckSourceSyncWorkspaces(s.d.Root) != nil {
		return sourceRefreshInspection{}, newSourceRefreshFailure("CATALOG_MARKER_UNCONFIRMED")
	}
	recipe, err := readDeletionImageLimit(s.sourceRefreshPublicationPath(), false, sourceRefreshPublicationLimit)
	published, ok := readSourceRefreshProof(recipe, authority, true)
	refuse := func(code string) (sourceRefreshInspection, error) {
		return sourceRefreshInspection{}, &SourceRefreshRecoveryError{Code: code, PreparedCode: preparedCode}
	}
	switch {
	case errors.Is(err, os.ErrNotExist):
		return refuse("PUBLICATION_MISSING")
	case err != nil:
		return refuse("PUBLICATION_UNREADABLE")
	case !ok || markerPending && string(marker.raw) != published.SourceID+"\n":
		return refuse("PUBLICATION_PROOF_INVALID")
	case published.ReservePending && len(published.ReserveBefore) == 0:
		return refuse("RESERVE_REARM_UNCONFIRMED")
	}
	active, pending, err := s.reviewPublishedSourcePrune(published, markerPending)
	if err != nil {
		var failure *SourceRefreshRecoveryError
		if errors.As(err, &failure) {
			return refuse(failure.Code)
		}
		return refuse("PUBLISHED_CATALOG_UNCONFIRMED")
	}
	return sourceRefreshInspection{method: "published", marker: marker, recipe: recipe, active: active, proof: published, pending: pending}, nil
}

func (s *svc) recoverSourceRefresh(authority compat.ReserveRecoveryAuthority, check func() error, markerPending bool, approved []SourceRefreshRecoveryProof) error {
	r, err := s.inspectSourceRefresh(authority, markerPending)
	if err != nil {
		return err
	}
	if len(approved) != 0 {
		proof, err := r.operatorProof(s.d)
		if err != nil {
			return err
		}
		if len(approved) != 1 || proof != approved[0] {
			return newSourceRefreshFailure("OPERATOR_PLAN_CHANGED")
		}
	}
	checkEvidence := func() error {
		if check() != nil || authority.Check() != nil || !r.recipe.unchanged() || markerPending && !r.marker.unchanged() {
			return newSourceRefreshFailure("RECOVERY_EVIDENCE_CHANGED")
		}
		return nil
	}
	if err := checkEvidence(); err != nil {
		return err
	}
	if r.method == "prepared" {
		if err := s.writeSourceRefreshPublication(r.proof); err != nil {
			return newSourceRefreshFailure("PUBLICATION_WRITE_UNCONFIRMED")
		}
	} else {
		if err := s.finishPublishedSourcePrune(r.proof, r.active, r.pending, checkEvidence); err != nil {
			return err
		}
		if r.proof.ReservePending {
			if _, err := servers.StageSourceReserveRearm(s.d, sourceRefreshImageDigest(r.recipe), r.proof.ReserveBefore); err != nil {
				return newSourceRefreshFailure("RESERVE_REARM_UNCONFIRMED")
			}
		}
	}
	if err := checkEvidence(); err != nil {
		return err
	}
	if markerPending {
		if err := discardPendingProfile(r.marker); err != nil {
			return newSourceRefreshFailure("MARKER_RETIREMENT_UNCONFIRMED")
		}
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

func (s *svc) sourceRefreshProofMatches(r sourceRefreshPrepared, prior ...reserve.TransactionRecord) bool {
	active, err := readDeletionImageLimit(servers.ActiveFile(s.d), true, 4096)
	if err != nil {
		return false
	}
	members, err := s.deletionMembers(r.SourceID)
	if err != nil {
		return false
	}
	actual, err := s.sourceRefreshSnapshot(r.SourceID, active, members, prior...)
	return err == nil && actual == r.Snapshot
}

func refreshBinding(operation string, prepared []byte) string {
	if operation == "" {
		return ""
	}
	return compat.SHA256Hex([]byte(operation + ":" + compat.SHA256Hex(prepared)))
}

// RecoverRefreshDisable runs under the outer queue owner's fence. A prepared
// disable restores the old state. A committed one must already have a durable
// publication for the unchanged catalogue and the disabled reserve.
func RecoverRefreshDisable(ctx context.Context, d *compat.Deps, guard *platform.Lock, a compat.ReserveRecoveryAuthority, restore func(context.Context, reserve.TransactionRecord, []byte, func() error) error) error {
	fail := newSourceRefreshFailure("REFRESH_DISABLE_UNCONFIRMED")
	if a.Action != compat.SourceRefreshAction || a.Check == nil || a.Check() != nil || a.SourceOperation == "" || a.StartedAt.IsZero() {
		return fail
	}
	marker, err := sourceCatalogRecoveryMarker(d.Root)
	if err != nil {
		return fail
	}
	recipe, err := readDeletionImageLimit(filepath.Join(filepath.Dir(marker.path), sourceRefreshPreparedFile), false, 1024)
	if err != nil || !os.SameFile(marker.parent, recipe.parent) {
		return fail
	}
	prior, ok := readSourceRefreshProof(recipe, a, false)
	if !ok || string(marker.raw) != prior.SourceID+"\n" {
		return fail
	}
	s := newSvc(d)
	var publication *deletionImage
	check := func() error {
		if a.Check() != nil || !marker.unchanged() || !recipe.unchanged() || publication != nil && !publication.unchanged() {
			return fail
		}
		return nil
	}
	validate := func(r reserve.TransactionRecord) error {
		if !reserve.MatchesSourceDisable(r, refreshBinding(a.SourceOperation, recipe.raw)) || !s.sourceRefreshProofMatches(prior.sourceRefreshPrepared, r) {
			return fail
		}
		if r.Phase == "committed" {
			i, err := s.inspectSourceRefresh(a, true)
			if err != nil || i.method != "published" || !i.proof.ReservePending || len(i.proof.Prune) != 0 || !bytes.Equal(i.proof.ReserveBefore, r.Previous.Preferences.Data) {
				return fail
			}
			publication = &i.recipe
		}
		return check()
	}
	if err := reserve.RecoverRequiredTransactionChecked(ctx, d.Root, guard, reserve.RecoveryAuthority{Check: check, ValidateIntent: validate, Restore: restore}); err != nil {
		return errors.Join(fail, err)
	}
	return check()
}
