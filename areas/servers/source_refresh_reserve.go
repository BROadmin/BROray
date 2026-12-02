package servers

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/BROadmin/broray/internal/compat"
	"github.com/BROadmin/broray/modules/reserve"
)

type sourceRearmRevisionKey struct{}

func sourceRearmBase(ctx context.Context, prefs reservePreferencesSnapshot) bool {
	revision, ok := ctx.Value(sourceRearmRevisionKey{}).(string)
	return ok && prefs.Exists && !prefs.Enabled && prefs.Revision == revision
}

func relatedSourceReserveRoster(before, current reservePreferences) bool {
	if current.Emergency != nil || (current.PrimaryServerID != "" && current.PrimaryServerID != before.PrimaryServerID) {
		return false
	}
	i := 0
	for _, id := range current.BackupServerIDs {
		index := slices.Index(before.BackupServerIDs[i:], id)
		if index < 0 {
			return false
		}
		i += index + 1
	}
	return true
}

func (s *svc) captureSourceRefreshReserve(ctx context.Context) (compat.SourceRefreshReserveRestore, error) {
	if !s.reserveRuntimeFence(ctx) {
		return nil, errReserveRuntime
	}
	before, err := readReservePreferences(s.d)
	if err != nil || !before.Enabled {
		return nil, err
	}
	return func(ctx context.Context, active string) (bool, error) {
		return s.restoreSourceRefreshReserve(ctx, before, active)
	}, nil
}

func (s *svc) restoreSourceRefreshReserve(ctx context.Context, before reservePreferencesSnapshot, active string) (bool, error) {
	if !s.reserveRuntimeFence(ctx) || s.d.App == nil || s.d.App.Xray == nil || !BackupIDValid(active) {
		return true, nil
	}
	if pending, err := reserve.TransactionPending(ctx, s.d.Root); pending || err != nil {
		return true, errors.Join(errReserveTransactionPending, err)
	}
	current, err := readReservePreferences(s.d)
	if err != nil || current.Enabled {
		return false, err
	}
	// Retain the former order. A refresh can prune these IDs but cannot give
	// authority to an unrelated roster, an emergency selection or a user edit.
	if !current.Exists || !relatedSourceReserveRoster(before.reservePreferences, current.reservePreferences) {
		return true, errReserveRuntime
	}
	process := s.d.App.Xray
	running := process.RuntimeSnapshot()
	if !running.Running || !running.Wanted || before.Emergency != nil {
		return true, nil
	}
	next := refreshedReserveRoster(current, active)
	if len(next.BackupServerIDs) == 0 || s.validateReserveRoster(next.PrimaryServerID, next.BackupServerIDs, true) != nil {
		return true, nil
	}
	activeContext := s.runtimeContext(active)
	if activeContext == "" {
		return true, nil
	}
	stable := func(want reservePreferencesSnapshot) bool {
		actual, err := readReservePreferences(s.d)
		return err == nil && actual.Revision == want.Revision && s.reserveRuntimeFence(ctx) &&
			s.d.App.Xray == process && process.RuntimeSnapshot() == running && s.runtimeContext(active) == activeContext
	}
	rearmCtx := context.WithValue(ctx, sourceRearmRevisionKey{}, current.Revision)
	probeCtx, cancel := context.WithTimeout(rearmCtx, 22*time.Second)
	defer cancel()
	if health, _, _ := s.activeMeasure(probeCtx, active); health != "true" || !stable(current) {
		return true, nil
	}
	// Each spare is probed under the current disabled revision. Only the
	// native enable journal can publish the prospective roster.
	healthySpare := false
	for _, id := range append([]string{next.PrimaryServerID}, next.BackupServerIDs...) {
		if id == active {
			continue
		}
		sample, err := s.reserveReadinessProbe(probeCtx, id)
		if errors.Is(err, errReserveProbeCleanup) || errors.Is(err, reserve.ErrProbeWorkspaceUnconfirmed) {
			return true, err
		}
		if err != nil || sample.ServerID != id || !sample.Verified || probeCtx.Err() != nil || !stable(current) {
			return true, nil
		}
		switch sample.Verdict {
		case "healthy":
			healthySpare = true
		case "unhealthy":
			// Keep the configured member. The monitor must verify it
			// again before it can carry traffic.
		default:
			return true, nil
		}
	}
	if !healthySpare || probeCtx.Err() != nil || !stable(current) {
		return true, nil
	}
	if err := s.applyReserveSelection(rearmCtx, current.Revision, reserveSelection{keepProcess: true, sourceRearm: true}); err != nil {
		if errors.Is(err, errReserveTransactionPending) {
			return true, err
		}
		return true, nil
	}
	s.resetReserveMonitor()
	return false, nil
}

func refreshedReserveRoster(current reservePreferencesSnapshot, active string) reservePreferences {
	next := current.reservePreferences
	if next.PrimaryServerID == "" {
		next.PrimaryServerID = active
	}
	next.BackupServerIDs = make([]string, 0, 2)
	for _, id := range current.BackupServerIDs {
		if id != next.PrimaryServerID {
			next.BackupServerIDs = append(next.BackupServerIDs, id)
		}
	}
	if active != next.PrimaryServerID && !slices.Contains(next.BackupServerIDs, active) {
		if len(next.BackupServerIDs) == 2 {
			return reservePreferences{}
		}
		next.BackupServerIDs = append(next.BackupServerIDs, active)
	}
	return next
}
