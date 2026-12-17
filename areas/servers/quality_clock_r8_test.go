package servers

import (
	"context"
	"github.com/BROadmin/broray/internal/compat"
	"os"
	"testing"
	"time"
)

func TestR8QualityClock(t *testing.T) {
	e := newEnv(t)
	a := e.addServer(t, "trojan://demo@a.example:443#A")
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(compat.WriteJSON(autoSwitchFile(e.d), map[string]any{"enabled": false, "schemaVersion": 3, "qualityRefreshEnabled": true, "qualityRefreshIntervalMinutes": 30}))
	current := time.Now().Truncate(time.Second)
	e.s.now = func() time.Time { return current }
	must(writeQuality(e.d, a, map[string]any{"status": "available", "lastCheckedAt": compat.Stamp(current)}))
	must(os.Chtimes(QualityPath(e.d, a), current, current))
	must(e.s.updateState(func(st map[string]any) bool {
		st["qualityRefresh"] = map[string]any{"status": "success", "intervalMinutes": 30, "nextCheckEpoch": current.Unix() + 1800}
		return true
	}))
	current = current.Add(-24 * time.Hour)
	q := e.s.qualityView(a, 2700, 10800)
	must(e.s.enqueueDue())
	_, queued := e.d.Queue.FindLive(actionQuality, "all")
	t.Logf("clock -24h, status=%v age=%v freshness=%v scheduled=%v", q["status"], q["ageSeconds"], q["freshness"], queued)
	if !queued || q["freshness"] != "unknown" || q["stale"] != true {
		t.Fatal("quality schedule or freshness inconsistent")
	}
	current = current.Add(24 * time.Hour)
	must(os.WriteFile(QualityPath(e.d, a), []byte("{"), 0600))
	view, detail := e.s.qualityView(a, 2700, 10800), e.s.detailsQuality(a, 2700, 10800)
	t.Logf("truncated quality JSON: summary freshness=%v stale=%v, details freshness=%v stale=%v", view["freshness"], view["stale"], detail["freshness"], detail["stale"])
	if view["freshness"] != detail["freshness"] || view["stale"] != true || detail["stale"] != true {
		t.Fatal("no difference")
	}
}
func TestR8QualitySingle(t *testing.T) {
	e := newEnv(t)
	a := e.addServer(t, "trojan://demo@a.example:443#A")
	e.addServer(t, "trojan://demo@b.example:443#B")
	e.probeOK[a] = true
	now := time.Now().Truncate(time.Second)
	e.s.now = func() time.Time { return now }
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(compat.WriteJSON(autoSwitchFile(e.d), map[string]any{"enabled": false, "schemaVersion": 3, "qualityRefreshEnabled": true, "qualityRefreshIntervalMinutes": 30}))
	must(e.s.updateState(func(st map[string]any) bool {
		st["qualityRefresh"] = map[string]any{"status": "success", "intervalMinutes": 30, "nextCheckEpoch": now.Unix() + 60, "totalCount": 2, "checkedCount": 2}
		return true
	}))
	action, key, apiErr := e.s.resolveCheck(a)
	if apiErr != nil || action != actionQuality {
		t.Fatal("wrong action", apiErr)
	}
	rq, err := e.d.Queue.Enqueue(action, a, "USER", key)
	must(err)
	ctx, cancel := context.WithCancel(e.d.Ctx)
	done := make(chan struct{})
	go func() { defer close(done); e.d.Queue.Run(ctx) }()
	defer cancel()
	waitReq(t, e, rq.RequestID, "completed")
	cancel()
	<-done
	st, ok := e.s.readState()
	if !ok {
		t.Fatal("state")
	}
	n, _ := num(get(st, "qualityRefresh", "nextCheckEpoch"))
	t.Logf("one of two servers checked manually, global schedule +60s -> +%ds, published total=%v", int64(n)-now.Unix(), get(st, "qualityRefresh", "totalCount"))
	now = now.Add(61 * time.Second)
	must(e.s.enqueueDue())
	_, queued := e.d.Queue.FindLive(actionQuality, "all")
	t.Logf("scheduled all at original due time +1s=%v", queued)
	if !queued || int64(n)-now.Unix() != -1 || !jsonEq(get(st, "qualityRefresh", "totalCount"), 2) {
		t.Fatal("quality schedule or freshness inconsistent")
	}
}
