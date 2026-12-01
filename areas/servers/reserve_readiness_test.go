package servers

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/BROadmin/broray/internal/compat"
	"github.com/BROadmin/broray/modules/reserve"
)

func TestReserveReadinessReportsSavedRosterWithoutChangingRunningCore(t *testing.T) {
	f, _ := reserveModeQueueFixture(t)
	const missing = "missing"
	if err := compat.WriteJSON(reservePreferencesFile(f.e.d), reservePreferences{1, false, f.plan.node.ID, []string{f.backup, missing}, nil}); err != nil {
		t.Fatal(err)
	}
	prefs, err := readReservePreferences(f.e.d)
	if err != nil {
		t.Fatal(err)
	}
	f.e.s.xrayProcess = func() (int, string, bool) {
		pid := f.process.RuntimeSnapshot().PID
		start, ok := procStart(pid)
		return pid, start, ok
	}
	f.e.d.Svc.XrayRunning = func() bool {
		_, _, ok := f.e.s.xrayProcess()
		return ok
	}
	f.e.s.reserveReadinessProbe = func(ctx context.Context, id string) (reserve.Sample, error) {
		return f.e.s.probeReserveBackupWith(ctx, id, func(ctx context.Context, target reserve.ProbeTarget) reserve.ProbeOutcome {
			outcome := reserveVerifiedOutcome(ctx, target)
			if outcome.Verdict == "healthy" {
				outcome.Verdict = "unhealthy"
			}
			return outcome
		})
	}
	request := func(revision, nonce string) resp {
		t.Helper()
		body, _ := json.Marshal(map[string]string{"expectedRevision": revision, "nonce": nonce})
		return call(t, "POST", "http://example.com/api/servers/reserve-readiness.cgi", string(body), map[string]string{
			"X-BROray-Request": "operations", "Origin": "http://example.com", "Content-Type": "application/json",
		})
	}
	before := f.process.RuntimeSnapshot()
	if r := request(strings.Repeat("0", 64), strings.Repeat("1", 32)); r.Code != 409 || errCode(r) != "SETTINGS_CHANGED" {
		t.Fatalf("stale revision admitted: %d %s", r.Code, r.Raw)
	}
	nonce := strings.Repeat("a1", 16)
	first := request(prefs.Revision, nonce)
	second := request(prefs.Revision, strings.Repeat("a2", 16))
	if first.Code != 202 || second.Code != 202 || second.Body["coalesced"] != true || first.Body["requestId"] != second.Body["requestId"] {
		t.Fatalf("concurrent requests: %s, %s", first.Raw, second.Raw)
	}
	runReserveQueue(t, f.e)
	id := "q-" + nonce
	waitReq(t, f.e, id, "completed")
	status := func() map[string]any {
		t.Helper()
		data, err := f.e.s.reserveStatus()
		if err != nil {
			t.Fatal(err)
		}
		return data.(map[string]any)
	}
	report, _ := status()["readiness"].(*reserveReadinessResult)
	if report == nil || report.RequestID != id || report.Revision != prefs.Revision || len(report.Nodes) != 3 {
		t.Fatalf("unexpected result: %+v", report)
	}
	for i, want := range []readinessNode{
		{ServerID: f.plan.node.ID, Status: "available"},
		{ServerID: f.backup, Status: "unavailable"},
		{ServerID: missing, Status: "skipped", Reason: "profile-missing"},
	} {
		got := report.Nodes[i]
		if got.CheckedAt == "" {
			t.Fatalf("missing timestamp: %+v", got)
		}
		got.CheckedAt = ""
		if got != want {
			t.Fatalf("node %d: got %+v, want %+v", i, got, want)
		}
	}
	after, err := readReservePreferences(f.e.d)
	if err != nil || after.Revision != prefs.Revision || ActiveID(f.e.d) != f.plan.node.ID || f.process.RuntimeSnapshot() != before {
		t.Fatal("readiness changed the saved roster, active profile or running core")
	}
	if err := reserve.CheckProbeWorkspaces(f.e.d.Root); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(RecordPath(f.e.d, f.backup)); err != nil {
		t.Fatal(err)
	}
	if status()["readiness"] != nil {
		t.Fatal("status exposed a report after its underlying profile changed")
	}
	if replay := request(prefs.Revision, nonce); replay.Body["requestId"] != id || replay.Body["state"] != "completed" {
		t.Fatalf("nonce replay did not use the original receipt: %s", replay.Raw)
	}
}

func TestReserveReadinessDiscardsResultsWhenLastProfileChangesDuringProbe(t *testing.T) {
	e, primary, backup := reserveAutomaticEnv(t)
	writeReserveAutomatic(t, e, primary, backup, false)
	prefs, err := readReservePreferences(e.d)
	if err != nil {
		t.Fatal(err)
	}
	var edited bool
	e.s.reserveReadinessProbe = func(ctx context.Context, id string) (reserve.Sample, error) {
		// Model a subscription replacing a saved profile at the last observation.
		path := RecordPath(e.d, id)
		record, err := ReadRecord(e.d, id)
		if err != nil {
			return reserve.Sample{}, err
		}
		record["name"] = "Changed during check"
		if err := compat.WriteJSON(path, record); err != nil {
			return reserve.Sample{}, err
		}
		edited = true
		return reserve.Sample{ServerID: id, Verified: true, Verdict: "healthy"}, nil
	}
	r, err := e.d.Queue.Enqueue(compat.ReserveReadinessAction, compat.ReserveOperationTarget, "USER", prefs.Revision)
	if err != nil {
		t.Fatal(err)
	}
	runReserveQueue(t, e)
	waitReq(t, e, r.RequestID, "failed")
	finished, _ := e.d.Queue.Request(r.RequestID)
	if !edited || finished.ErrorCode != "SETTINGS_CHANGED" || e.s.reserveReadiness.Load() != nil {
		t.Fatalf("changed profile published a readiness report: edited=%v receipt=%+v", edited, finished)
	}
}
