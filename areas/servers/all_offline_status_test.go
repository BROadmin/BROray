package servers

import (
	"context"
	"sync/atomic"
	"testing"
	"time"
)

func TestAllServersOfflineStatusAndRetry(t *testing.T) {
	e := newEnv(t)
	active := e.addServer(t, "trojan://fixture@active.example:443#Active")
	backup := e.addServer(t, "trojan://fixture@backup.example:443#Backup")
	e.addServer(t, "trojan://fixture@other.example:443#Other")
	if _, err := e.s.activate(active); err != nil {
		t.Fatal(err)
	}
	writeSwitchLabSettings(t, e, 1, "best-quality", "", false)
	before, err := fileSHA256(e.d.Root.XrayConfig())
	if err != nil {
		t.Fatal(err)
	}
	e.health.Store("unhealthy")
	const start = 1_790_000_000
	var epoch atomic.Int64
	epoch.Store(start)
	e.s.now = func() time.Time { return time.Unix(epoch.Load(), 0) }
	var recovered atomic.Bool
	var checks atomic.Int32
	measure := e.s.measure
	e.s.measure = func(ctx context.Context, rec Record, config []byte) probeResult {
		checks.Add(1)
		if recovered.Load() && rec["id"] == backup {
			return probeResult{Success: true, Stage: "proxy-https"}
		}
		return measure(ctx, rec, config)
	}
	runReserveQueue(t, e)
	checkAt := func(second int64) map[string]any {
		t.Helper()
		epoch.Store(start + second)
		if err := e.s.enqueueDue(); err != nil {
			t.Fatal(err)
		}
		deadline := time.Now().Add(4 * time.Second)
		for e.d.Queue.HasLiveWork() && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
		}
		if e.d.Queue.HasLiveWork() || e.d.Lock.Busy() {
			t.Fatal("an outage left a live request or held configuration fence")
		}
		state, ok := e.s.publicState().(map[string]any)
		if !ok {
			t.Fatal("public auto-switch status is absent")
		}
		t.Logf("OUTAGE second=%d publicStatus=%v failoverStatus=%v qualityProbes=%d idle=true", second, state["status"], get(state, "failover", "status"), checks.Load())
		return state
	}
	for _, instant := range []int64{0, 15} {
		state := checkAt(instant)
		current, err := fileSHA256(e.d.Root.XrayConfig())
		if err != nil || current != before || ActiveID(e.d) != active || checks.Load() != 2 {
			t.Fatalf("outage changed the existing runtime or re-probed within guard at %ds, probes=%d", instant, checks.Load())
		}
		if get(state, "failover", "status") != "no-candidates" {
			t.Fatalf("no terminal exhausted-candidates result at %ds", instant)
		}
		if state["status"] != "no-candidates" || state["lastReason"] == "Порог отказов достигнут; ожидается проверка резервных серверов" {
			t.Errorf("public status at %ds still claims pending selection after completed exhaustion: %q, %q", instant, state["status"], state["lastReason"])
		}
	}
	e.health.Store("healthy")
	if state := checkAt(30); state["status"] != "healthy" {
		t.Fatalf("old exhausted result hid a recovered active connection: %v", state["status"])
	}
	e.health.Store("unhealthy")
	if state := checkAt(45); state["status"] != "waiting-threshold" || checks.Load() != 2 {
		t.Fatalf("a new failure episode inherited the old result or bypassed the guard: %v, probes=%d", state["status"], checks.Load())
	}
	recovered.Store(true)
	state := checkAt(60)
	if get(state, "failover", "status") != "switched" || ActiveID(e.d) != backup || checks.Load() != 4 {
		t.Fatalf("automatic retry did not select the available server at the next eligible tick, probes=%d", checks.Load())
	}
}
