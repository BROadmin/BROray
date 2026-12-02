package subscriptions

import (
	"path/filepath"

	"github.com/BROadmin/broray/areas/servers"
	"github.com/BROadmin/broray/internal/compat"
)

type sourcePruneProof struct {
	ID         string `json:"id"`
	Disabled   bool   `json:"disabled"`
	RecordSHA  string `json:"recordSha256"`
	QualitySHA string `json:"qualitySha256,omitempty"`
}

func sourcePruneProofs(s *svc, obsolete []deletionMember, expected map[string]deletionImage, keep map[string]bool) ([]sourcePruneProof, error) {
	if len(obsolete) > 2*maxNodes {
		return nil, compat.ErrSourceSyncRecoveryPending
	}
	var result []sourcePruneProof
	for _, m := range obsolete {
		image := expected[m.record.path]
		if image.info == nil || !image.unchanged() || !m.quality.unchanged() {
			return nil, compat.ErrSourceSyncRecoveryPending
		}
		entry := sourcePruneProof{ID: m.id, Disabled: filepath.Dir(m.record.path) != servers.ServersDir(s.d),
			RecordSHA: sourceRefreshImageDigest(image)}
		if !keep[m.id] {
			entry.QualitySHA = sourceRefreshImageDigest(m.quality)
		}
		result = append(result, entry)
	}
	return result, nil
}

// reviewSourcePrune establishes the complete would-be catalogue before any
// unlink. The recovery file contains only IDs and fingerprints. Disk paths
// come from the normal catalogue helpers after the IDs have been validated.
func (s *svc) reviewSourcePrune(p sourceRefreshPublication, active deletionImage, members []deletionMember) ([]deletionImage, error) {
	fail := compat.ErrSourceSyncRecoveryPending
	var pending []deletionImage
	obsolete := map[string]bool{}
	qualities := map[string]bool{}
	ids := map[string]bool{}
	for _, proof := range p.Prune {
		if !servers.ValidID(proof.ID) || ids[proof.ID] || !exactApplyHex(proof.RecordSHA, 64) ||
			(proof.QualitySHA != "" && !exactApplyHex(proof.QualitySHA, 64)) {
			return nil, fail
		}
		ids[proof.ID] = true
		recordPath := servers.RecordPath(s.d, proof.ID)
		if proof.Disabled {
			recordPath = filepath.Join(s.disabledDir(p.SourceID), proof.ID+".json")
		}
		obsolete[recordPath] = true
		record, err := readDeletionImage(recordPath, true)
		if err != nil {
			return nil, fail
		}
		if record.info != nil {
			doc, ok := decodeObject(record.raw)
			if !ok || doc["id"] != proof.ID || !belongsTo(doc, p.SourceID) ||
				sourceRefreshImageDigest(record) != proof.RecordSHA {
				return nil, fail
			}
			pending = append(pending, record)
		}
		if proof.QualitySHA != "" {
			if proof.Disabled {
				live, err := readDeletionImage(servers.RecordPath(s.d, proof.ID), true)
				if err != nil || live.info != nil {
					return nil, fail
				}
			}
			qualities[proof.ID] = true
			image, err := readDeletionImage(servers.QualityPath(s.d, proof.ID), true)
			if err != nil || image.info != nil && sourceRefreshImageDigest(image) != proof.QualitySHA {
				return nil, fail
			}
			if image.info != nil {
				pending = append(pending, image)
			}
		}
	}
	final := make([]deletionMember, 0, len(members))
	for _, m := range members {
		if obsolete[m.record.path] {
			continue
		}
		if qualities[m.id] {
			return nil, fail // A retained node still owns this quality record.
		}
		final = append(final, m)
	}
	projected, err := s.sourceRefreshSnapshot(p.SourceID, active, final)
	if err != nil || projected != p.Snapshot {
		return nil, fail
	}
	return pending, nil
}

func (s *svc) finishPublishedSourcePrune(p sourceRefreshPublication, markerPending bool, check func() error) error {
	fail := compat.ErrSourceSyncRecoveryPending
	active, err := readDeletionImageLimit(servers.ActiveFile(s.d), true, 4096)
	if err != nil {
		return fail
	}
	members, err := s.deletionMembers(p.SourceID)
	if err != nil {
		return fail
	}
	pending, err := s.reviewSourcePrune(p, active, members)
	if err != nil || len(pending) != 0 && !markerPending {
		return fail
	}
	for _, image := range pending {
		if check() != nil || !active.unchanged() {
			return fail
		}
		if err := discardPendingProfile(image); err != nil {
			return err
		}
	}
	if len(pending) != 0 && !s.sourceRefreshProofMatches(p.sourceRefreshPrepared) {
		return fail
	}
	return check()
}
