package servers

import (
	"context"
	"errors"
	"os"
	"slices"
	"time"

	"github.com/BROadmin/broray/internal/cgi"
	"github.com/BROadmin/broray/internal/compat"
	"github.com/BROadmin/broray/internal/strictjson"
	"github.com/BROadmin/broray/modules/reserve"
)

type readinessProfile struct{ id, digest string }

type readinessBinding struct {
	revision string
	active   string
	runtime  string
	profiles []readinessProfile
}

type readinessNode struct {
	ServerID  string `json:"serverId"`
	Status    string `json:"status"`
	Reason    string `json:"reason,omitempty"`
	CheckedAt string `json:"checkedAt"`
}

type reserveReadinessResult struct {
	RequestID string          `json:"requestId"`
	Revision  string          `json:"revision"`
	Nodes     []readinessNode `json:"nodes"`
	input     readinessBinding
}

func (s *svc) readinessBinding(prefs reservePreferencesSnapshot) readinessBinding {
	b := readinessBinding{revision: prefs.Revision, active: ActiveID(s.d)}
	if b.active != "" {
		b.runtime = s.runtimeContext(b.active)
	}
	if !prefs.Configured {
		return b
	}
	for _, id := range append([]string{prefs.PrimaryServerID}, prefs.BackupServerIDs...) {
		b.profiles = append(b.profiles, readinessProfile{id, s.readinessDigest(id)})
	}
	return b
}

func (s *svc) readinessDigest(id string) string {
	if ValidID(id) {
		raw, err := reserveRuntimeFile(RecordPath(s.d, id), 1<<20)
		switch {
		case errors.Is(err, os.ErrNotExist):
			return "missing"
		case err == nil:
			return compat.SHA256Hex(raw)
		}
	}
	return ""
}

func (s *svc) readinessCurrent(b readinessBinding) bool {
	prefs, err := readReservePreferences(s.d)
	if err != nil || prefs.Revision != b.revision {
		return false
	}
	current := s.readinessBinding(prefs)
	return current.active == b.active && current.runtime == b.runtime && slices.Equal(current.profiles, b.profiles)
}

func (s *svc) handleReserveReadiness(c *cgi.Req) {
	_, ok := compat.OpsBody(c)
	if !ok {
		return
	}
	raw, err := strictjson.Decode(c.Body())
	m, ok := raw.(map[string]any)
	rev, _ := m["expectedRevision"].(string)
	nonce, _ := m["nonce"].(string)
	if err != nil || !ok || len(m) != 2 || len(rev) != 64 || len(nonce) != 32 {
		cgi.WriteErr(c.W, cgi.E(400, "INVALID_REQUEST", "Не удалось подтвердить параметры проверки резерва."))
		return
	}
	if _, known := s.d.Queue.Lookup(nonce); !known {
		prefs, err := readReservePreferences(s.d)
		if err != nil || !prefs.Configured || prefs.Revision != rev {
			cgi.WriteErr(c.W, cgi.E(409, "SETTINGS_CHANGED", "Сохранённый состав изменился. Обновите состояние."))
			return
		}
	}
	r, coalesced, err := s.d.Queue.Submit(compat.ReserveReadinessAction, compat.ReserveOperationTarget, "USER", rev, nonce)
	if err != nil {
		compat.WriteOpsError(c.W, err)
		return
	}
	cgi.WriteJSON(c.W, 202, r.Receipt(coalesced))
}

func (s *svc) reserveReadinessStep(t *compat.Task) error {
	prefs, err := readReservePreferences(s.d)
	changed := func() error {
		return stepError(t, "SETTINGS_CHANGED", "Состав или активное соединение изменились. Проверьте резерв заново.")
	}
	if err != nil || !prefs.Configured || prefs.Revision != t.Context {
		return changed()
	}
	b := s.readinessBinding(prefs)
	result := &reserveReadinessResult{RequestID: t.RequestID, Revision: b.revision, input: b}
	for _, profile := range b.profiles {
		if _, err := t.RunPendingReserveMonitor(); err != nil {
			return err
		}
		if err := t.Ctx.Err(); err != nil {
			return err
		}
		if !s.readinessCurrent(b) {
			return changed()
		}
		node, err := s.checkReadinessProfile(t.Ctx, profile, b.active)
		if err != nil {
			return stepError(t, "RESERVE_PROBE_CLEANUP_UNCONFIRMED", "Не удалось подтвердить завершение пробного соединения.")
		}
		result.Nodes = append(result.Nodes, node)
	}
	if err := t.Ctx.Err(); err != nil {
		return err
	}
	if !s.readinessCurrent(b) {
		return changed()
	}
	s.reserveReadiness.Store(result)
	t.Result("Проверка сохранённого резерва завершена.", "")
	return nil
}

func (s *svc) checkReadinessProfile(ctx context.Context, profile readinessProfile, active string) (node readinessNode, resultErr error) {
	node = readinessNode{ServerID: profile.id, Status: "skipped"}
	defer func() { node.CheckedAt = compat.StampUTC(s.now()) }()
	switch profile.digest {
	case "missing":
		node.Reason = "profile-missing"
		return node, nil
	case "":
		node.Reason = "profile-unconfirmed"
		return node, nil
	}
	release, ok := s.d.Lock.TryAcquire("operations", compat.ReserveReadinessAction, compat.ReserveOperationTarget)
	if !ok {
		node.Reason = "busy"
		return node, nil
	}
	defer release()
	ctx, cancel := context.WithTimeout(compat.WithFence(ctx), 10*time.Second)
	defer cancel()
	if !s.reserveRuntimeFence(ctx) {
		node.Reason = "busy"
		return node, nil
	}
	if pending, err := reserve.TransactionPending(ctx, s.d.Root); pending || err != nil {
		node.Reason = "busy"
		return node, nil
	}
	if err := reserve.CheckProbeWorkspaces(s.d.Root); err != nil {
		return node, errors.Join(errReserveProbeCleanup, err)
	}
	if !s.xrayRunning() {
		node.Reason = "vpn-not-running"
		return node, nil
	}
	verdict := "unknown"
	node.Reason = "unconfirmed"
	if profile.id == active {
		_, evidence, binding := s.activeMeasure(ctx, active)
		if binding != "" {
			verdict, _ = evidence["status"].(string)
			if evidence["errorCode"] == wanUnavailable {
				node.Reason = "wan-unavailable"
			}
		}
	} else {
		probe, err := s.reserveReadinessProbe(ctx, profile.id)
		if errors.Is(err, errReserveProbeCleanup) {
			return node, err
		}
		if err == nil && probe.Verified && probe.ServerID == profile.id {
			verdict = probe.Verdict
		}
	}
	if ctx.Err() == nil && s.readinessDigest(profile.id) == profile.digest && ActiveID(s.d) == active {
		switch verdict {
		case "healthy":
			node.Status, node.Reason = "available", ""
		case "unhealthy":
			node.Status, node.Reason = "unavailable", ""
		}
	}
	return node, nil
}
