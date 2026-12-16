package servers

import (
	"bytes"
	"context"
	"net/netip"
	"strings"
	"time"

	"github.com/BROadmin/broray/internal/compat"
	"github.com/BROadmin/broray/modules/reserve"
	"github.com/BROadmin/broray/modules/routepolicy"
)

func managedMultiGroupConfig(raw []byte) bool {
	if !bytes.Contains(raw, []byte(routepolicy.ProfileBalancerPrefix)) {
		return false
	}
	cfg, ok := decodeObject(raw)
	if !ok {
		return false
	}
	return managedMultiGroupRouting(cfg)
}

func managedMultiGroupRouting(cfg map[string]any) bool {
	groups, _ := get(cfg, "routing", "balancers").([]any)
	if len(groups) < 2 {
		return false
	}
	for _, group := range groups {
		if tag, _ := get(group, "tag").(string); strings.HasPrefix(tag, routepolicy.ProfileBalancerPrefix) {
			return true
		}
	}
	return false
}

func unconfirmedProfileHealth() reserve.ProbeOutcome {
	return reserve.ProbeOutcome{Verdict: "unknown", ErrorCode: "PROFILE_HEALTH_UNCONFIRMED"}
}

func (s *svc) activeProfileHealth(ctx context.Context, id, path string, applied []byte) reserve.ProbeOutcome {
	if path != s.d.Root.XrayConfig() || s.d.App == nil || s.d.App.Xray == nil || s.ordinarySelectionAllowed() != nil {
		return unconfirmedProfileHealth()
	}
	process := s.d.App.Xray
	snapshot := process.RuntimeSnapshot()
	if !snapshot.Running || !snapshot.Wanted || snapshot.ExitConfirmed || snapshot.Generation == 0 || snapshot.Intent == 0 {
		return unconfirmedProfileHealth()
	}
	identity, err := reserve.CaptureProcess(snapshot.PID, s.d.Root.XrayBinary())
	if err != nil {
		return unconfirmedProfileHealth()
	}
	base, err := s.savedProfileGraph(ctx, id)
	if err != nil {
		return unconfirmedProfileHealth()
	}
	endpoint, attached := reserve.DiagnosticEndpoint(applied)
	expected := base
	if attached {
		expected, err = reserve.AttachHealthInbound(base, endpoint)
	}
	if err != nil || !bytes.Equal(expected, applied) {
		return unconfirmedProfileHealth()
	}
	valid := func() bool {
		if ctx.Err() != nil || s.d.App.Xray != process || process.RuntimeSnapshot() != snapshot ||
			ActiveID(s.d) != id || s.ordinarySelectionAllowed() != nil || s.coreMaintenanceBlocked() || !s.reserveCoreMatches(identity) {
			return false
		}
		current, err := reserveRuntimeFile(path, 2<<20)
		return err == nil && bytes.Equal(current, applied)
	}
	if !valid() {
		return unconfirmedProfileHealth()
	}
	if !attached {
		return s.probeReadOnlyProfile(ctx, id, base, valid)
	}
	result := reserve.Probe(ctx, reserve.ProbeTarget{Process: identity, ConfigPath: path, ConfigSHA256: compat.SHA256Hex(applied), Endpoint: endpoint})
	if !valid() {
		return unconfirmedProfileHealth()
	}
	return result
}

func (s *svc) savedProfileGraph(ctx context.Context, id string) ([]byte, error) {
	record, err := ReadRecord(s.d, id)
	if err != nil {
		return nil, err
	}
	if record["protocol"] != BalancedProfileProtocol {
		return nil, errReserveRuntime
	}
	graph, err := XrayConfig(record, s.genSettings(ctx), RecordPath(s.d, id))
	if err != nil || !managedMultiGroupConfig(graph) {
		return nil, errReserveRuntime
	}
	return s.d.Svc.ConfigureRouting(ctx, graph)
}

func (s *svc) checkCandidateProfile(ctx context.Context, id string, generated []byte) probeResult {
	path := RecordPath(s.d, id)
	record, err := reserveRuntimeFile(path, 1<<20)
	failed := probeResult{Stage: "proxy-https", Error: "Не удалось подтвердить доступность всех маршрутов профиля."}
	if err != nil {
		return failed
	}
	// The sampled record and settings must still produce the candidate that
	// the quality task already validated, before adding managed rules.
	current, err := ReadRecord(s.d, id)
	if err != nil {
		return failed
	}
	compare, err := XrayConfig(current, s.genSettings(ctx), path)
	if err != nil || !bytes.Equal(compare, generated) {
		return failed
	}
	base, err := s.d.Svc.ConfigureRouting(ctx, generated)
	if err != nil || !managedMultiGroupConfig(base) {
		return failed
	}
	valid := func() bool {
		if ctx.Err() != nil || s.coreMaintenanceBlocked() {
			return false
		}
		current, err := reserveRuntimeFile(path, 1<<20)
		return err == nil && bytes.Equal(current, record)
	}
	if s.probeReadOnlyProfile(ctx, id, base, valid).Verdict != "healthy" {
		return failed
	}
	updated, err := s.savedProfileGraph(ctx, id)
	if err != nil || !bytes.Equal(updated, base) || !valid() {
		return failed
	}
	return probeResult{Stage: "proxy-https", Success: true}
}

// Every caller ties the detached probe to a read-only snapshot. Creating the
// temporary process does not prepare persistent native transport storage.
func (s *svc) probeReadOnlyProfile(ctx context.Context, id string, base []byte, valid func() bool) reserve.ProbeOutcome {
	var measured reserve.ProbeOutcome
	sample, err := s.runIsolatedOwnedProbe(ctx, id, compat.SHA256Hex(base), base, time.Now(), valid, nil, false,
		func(ctx context.Context, target reserve.ProbeTarget, _ netip.AddrPort) reserve.ProbeOutcome {
			measured = reserve.Probe(ctx, target)
			return measured
		})
	if err == nil && valid() && (sample.Verified || measured.ErrorCode == "RESERVE_CONTROL_PARTIAL") {
		return measured
	}
	return unconfirmedProfileHealth()
}
