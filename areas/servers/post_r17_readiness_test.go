package servers

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/BROadmin/broray/internal/compat"
	"github.com/BROadmin/broray/modules/reserve"
)

func submitReadinessCheck(t *testing.T, rev, nonce string) string {
	t.Helper()
	body, _ := json.Marshal(map[string]string{"expectedRevision": rev, "nonce": nonce})
	req := call(t, "POST", "http://example.com/api/servers/reserve-readiness.cgi", string(body), map[string]string{
		"X-BROray-Request": "operations", "Origin": "http://example.com", "Content-Type": "application/json",
	})
	if req.Code != 202 {
		t.Fatalf("readiness not accepted: %d %s", req.Code, req.Raw)
	}
	return "q-" + nonce
}

func TestPostR17AllBusyReadinessReportsDeferred(t *testing.T) {
	f, _ := reserveModeQueueFixture(t)
	if err := compat.WriteJSON(reservePreferencesFile(f.e.d), reservePreferences{1, false, f.plan.node.ID, []string{f.backup}, nil}); err != nil {
		t.Fatal(err)
	}
	prefs, err := readReservePreferences(f.e.d)
	if err != nil {
		t.Fatal(err)
	}
	release, ok := f.e.d.Lock.TryAcquire("operations", "fixture", "busy")
	if !ok {
		t.Fatal("cannot hold fixture fence")
	}
	defer release()
	id := submitReadinessCheck(t, prefs.Revision, strings.Repeat("b5", 16))
	runReserveQueue(t, f.e)
	waitReq(t, f.e, id, "completed")
	report := f.e.s.reserveReadiness.Load()
	if report == nil || len(report.Nodes) != 2 || report.Nodes[0].Reason != "busy" || report.Nodes[1].Reason != "busy" {
		t.Fatalf("test did not reach both-node contention: %+v", report)
	}
	data, _ := json.Marshal(report)
	var view map[string]any
	if err := json.Unmarshal(data, &view); err != nil {
		t.Fatal(err)
	}
	if view["status"] != "deferred" || view["retryPending"] != true {
		t.Fatalf("RESERVE_BUSY_FALSE_COMPLETION: status=%v retryPending=%v", view["status"], view["retryPending"])
	}
	f.e.s.enqueueReserveReadinessRetry()
	if f.e.d.Queue.HasLiveWork() {
		t.Fatal("retry queued before the fence was released")
	}
	release()
	f.e.s.enqueueReserveReadinessRetry()
	retryID := f.e.s.reserveReadiness.Load().retryID
	if retryID == "" {
		t.Fatal("release did not admit retry")
	}
	waitReq(t, f.e, retryID, "completed")
	receipt, ok := f.e.d.Queue.Request(retryID)
	got := f.e.s.reserveReadiness.Load()
	if got.RequestID != id || got.RetryPending || got.Status == "deferred" {
		t.Fatalf("retry did not replace deferred result for original request: %+v", got)
	}
	if !ok || receipt.Priority != 3 || receipt.Source != "SCHEDULER" {
		t.Fatalf("incorrect retry admission: %+v", receipt)
	}
	f.e.s.enqueueReserveReadinessRetry()
	if f.e.d.Queue.HasLiveWork() || f.e.s.reserveReadiness.Load() != got {
		t.Fatal("retry ran more than once")
	}
}

func partialReadiness(t *testing.T, f reserveRuntimeFixture) *reserveReadinessResult {
	t.Helper()
	prefs, err := readReservePreferences(f.e.d)
	if err != nil {
		t.Fatal(err)
	}
	input := f.e.s.readinessBinding(prefs)
	report := &reserveReadinessResult{RequestID: "q-" + strings.Repeat("d1", 16), Revision: prefs.Revision,
		Status: "partial", RetryPending: true, retryUntil: f.e.s.now().Add(reserveReadinessRetryWindow), input: input,
		Nodes: []readinessNode{
			{ServerID: f.plan.node.ID, Status: "available", CheckedAt: "original"},
			{ServerID: f.backup, Status: "skipped", Reason: "busy"},
		},
	}
	f.e.s.reserveReadiness.Store(report)
	return report
}

func TestPostR17PartialReadinessRetriesOnlyBusyNode(t *testing.T) {
	f, _ := reserveModeQueueFixture(t)
	f.e.s.xrayProcess = func() (int, string, bool) {
		pid := f.process.RuntimeSnapshot().PID
		start, ok := procStart(pid)
		return pid, start, ok
	}
	f.e.d.Svc.XrayRunning = func() bool {
		_, _, ok := f.e.s.xrayProcess()
		return ok
	}
	original := partialReadiness(t, f)
	probes := []string{}
	f.e.s.reserveReadinessProbe = func(ctx context.Context, id string) (reserve.Sample, error) {
		probes = append(probes, id)
		return reserve.Sample{Verified: true, ServerID: id, Verdict: "healthy"}, nil
	}
	f.e.s.enqueueReserveReadinessRetry()
	queued := f.e.s.reserveReadiness.Load()
	f.e.s.enqueueReserveReadinessRetry()
	if queued.retryID == "" || queued != f.e.s.reserveReadiness.Load() {
		t.Fatal("retry admission changed on the second tick")
	}
	runReserveQueue(t, f.e)
	waitReq(t, f.e, queued.retryID, "completed")
	result := f.e.s.reserveReadiness.Load()
	if len(probes) != 1 || probes[0] != f.backup || result.Nodes[0] != original.Nodes[0] ||
		result.Nodes[1].Status != "available" || result.Status != "completed" || result.RetryPending {
		t.Fatalf("unexpected retried result: probes=%v, report=%+v", probes, result)
	}
}

func TestPostR17PendingReadinessStopsWithoutReprobe(t *testing.T) {
	for _, mode := range []string{"pause", "expire", "cancel", "roster", "busy-again", "newer-report"} {
		t.Run(mode, func(t *testing.T) {
			f, _ := reserveModeQueueFixture(t)
			partialReadiness(t, f)
			f.e.s.reserveReadinessProbe = func(context.Context, string) (reserve.Sample, error) {
				t.Error("ended or still blocked readiness ran a probe")
				return reserve.Sample{}, nil
			}
			f.e.s.enqueueReserveReadinessRetry()
			id := f.e.s.reserveReadiness.Load().retryID
			if id == "" {
				t.Fatal("expected queued retry")
			}
			switch mode {
			case "pause":
				if err := f.e.d.Queue.SetPaused(true); err != nil {
					t.Fatal(err)
				}
				f.e.s.enqueueReserveReadinessRetry()
				waitReq(t, f.e, id, "cancelled")
			case "expire":
				until := f.e.s.reserveReadiness.Load().retryUntil
				f.e.s.now = func() time.Time { return until }
				f.e.s.enqueueReserveReadinessRetry()
				waitReq(t, f.e, id, "cancelled")
			case "cancel":
				if _, err := f.e.d.Queue.CancelRequest(id); err != nil {
					t.Fatal(err)
				}
				f.e.s.enqueueReserveReadinessRetry()
			case "roster":
				if err := compat.WriteJSON(reservePreferencesFile(f.e.d), reservePreferences{1, false, f.plan.node.ID, nil, nil}); err != nil {
					t.Fatal(err)
				}
				runReserveQueue(t, f.e)
				waitReq(t, f.e, id, "completed")
			case "busy-again":
				release, ok := f.e.d.Lock.TryAcquire("operations", "fixture", "busy")
				if !ok {
					t.Fatal("cannot simulate second conflict")
				}
				defer release()
				runReserveQueue(t, f.e)
				waitReq(t, f.e, id, "completed")
				release()
			case "newer-report":
				newer := &reserveReadinessResult{RequestID: "q-" + strings.Repeat("e1", 16), Status: "completed"}
				f.e.s.reserveReadiness.Store(newer)
				runReserveQueue(t, f.e)
				waitReq(t, f.e, id, "completed")
				if f.e.s.reserveReadiness.Load() != newer {
					t.Fatal("stale retry overwrote newer result")
				}
			}
			f.e.s.enqueueReserveReadinessRetry()
			if report := f.e.s.reserveReadiness.Load(); report.RetryPending || f.e.d.Queue.HasLiveWork() {
				t.Fatalf("retry remains pending: %+v", report)
			}
		})
	}
}

func TestPostR17ReadinessWaitsForQueueCapacity(t *testing.T) {
	f, _ := reserveModeQueueFixture(t)
	original := partialReadiness(t, f)
	const action = "fixture:fill"
	f.e.d.Queue.Define(compat.ActionSpec{Name: action, Type: "server_operation"})
	var first string
	for i := 1; i <= 64; i++ {
		req, _, err := f.e.d.Queue.Submit(action, fmt.Sprint(i), "USER", "", fmt.Sprintf("%032x", i))
		if err != nil {
			t.Fatal("could not fill queue", err)
		}
		if i == 1 {
			first = req.RequestID
		}
	}
	f.e.s.enqueueReserveReadinessRetry()
	if f.e.s.reserveReadiness.Load() != original {
		t.Fatal("full queue consumed the retry")
	}
	if _, err := f.e.d.Queue.CancelRequest(first); err != nil {
		t.Fatal(err)
	}
	f.e.s.enqueueReserveReadinessRetry()
	final := f.e.s.reserveReadiness.Load()
	if final.retryID == "" || !final.RetryPending {
		t.Fatal("freed queue slot did not admit retry")
	}
	f.e.s.enqueueReserveReadinessRetry()
	if f.e.s.reserveReadiness.Load() != final {
		t.Fatal("queued retry was replaced")
	}
}
