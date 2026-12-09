package servers

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/BROadmin/broray/internal/compat"
)

func TestSwitchLabOrdinaryCadence(t *testing.T) {
	e := newEnv(t)
	a := e.addServer(t, "trojan://test@active.example:443#Active")
	if _, err := e.s.activate(a); err != nil {
		t.Fatal(err)
	}
	writeSwitchLabSettings(t, e, 10, "best-quality", "", false)
	start := time.Unix(1_790_000_000, 0)
	var epoch atomic.Int64
	epoch.Store(start.Unix())
	e.s.now = func() time.Time { return time.Unix(epoch.Load(), 0) }
	activeProbe := e.s.activeProbe
	e.s.activeProbe = func(ctx context.Context, path, id string) map[string]any {
		epoch.Add(2) // One health check takes two seconds on the fixture clock.
		return activeProbe(ctx, path, id)
	}
	e.health.Store("unhealthy")
	if err := e.s.enqueueDue(); err != nil {
		t.Fatal(err)
	}
	first, ok := e.d.Queue.FindLive(actionHealth, a)
	if !ok {
		t.Fatal("first tick did not enqueue a check")
	}
	runReserveQueue(t, e)
	waitReq(t, e, first.RequestID, "completed")
	state, ok := e.s.readState()
	if !ok || !jsonEq(get(state, "activeHealth", "checkedEpoch"), start.Add(2*time.Second).Unix()) || !jsonEq(state["consecutiveFailures"], 1) {
		t.Fatalf("initial active-health sample not witnessed: %v", state)
	}
	epoch.Store(start.Add(15 * time.Second).Unix())
	if err := e.s.enqueueDue(); err != nil {
		t.Fatal(err)
	}
	if _, ok := e.d.Queue.FindLive(actionHealth, a); !ok {
		epoch.Store(start.Add(30 * time.Second).Unix())
		if err := e.s.enqueueDue(); err != nil {
			t.Fatal(err)
		}
		_, next := e.d.Queue.FindLive(actionHealth, a)
		t.Fatalf("TIMING cadence: first completed=2s, tick15 queued=false, tick30 queued=%t", next)
	}
	t.Log("TIMING cadence: first completed=2s, tick15 queued=true")
}

func TestSwitchLabUrgentOrdinaryHealthDuringQuality(t *testing.T) {
	for _, origin := range []string{"SERVER_CHECK_AUTO", "USER"} {
		t.Run(origin, func(t *testing.T) {
			e := newEnv(t)
			const size = 8
			servers := make([]string, size)
			for i := range servers {
				servers[i] = e.addServer(t, fmt.Sprintf("trojan://test@s%d.example:443#Server-%d", i, i))
				e.probeOK[servers[i]] = true
			}
			if _, err := e.s.activate(servers[0]); err != nil {
				t.Fatal(err)
			}
			writeSwitchLabSettings(t, e, 1, "preferred", servers[1], origin == "SERVER_CHECK_AUTO")
			e.health.Store("unhealthy")
			entered, release := make(chan struct{}), make(chan struct{})
			ctx, cancel := context.WithCancel(e.d.Ctx)
			defer cancel()
			var measurements, firstHealthAt atomic.Int32
			var firstHealthAfter atomic.Int64
			firstHealthAt.Store(-1)
			measure := e.s.measure
			e.s.measure = func(probeCtx context.Context, rec Record, config []byte) probeResult {
				if measurements.Add(1) == 1 {
					close(entered)
					select {
					case <-release:
					case <-probeCtx.Done():
						return probeResult{}
					}
				}
				timer := time.NewTimer(65 * time.Millisecond)
				defer timer.Stop()
				select {
				case <-timer.C:
					return measure(probeCtx, rec, config)
				case <-probeCtx.Done():
					return probeResult{}
				}
			}
			var enqueuedAt time.Time
			activeProbe := e.s.activeProbe
			e.s.activeProbe = func(probeCtx context.Context, path, id string) map[string]any {
				if firstHealthAt.CompareAndSwap(-1, measurements.Load()) {
					firstHealthAfter.Store(time.Since(enqueuedAt).Milliseconds())
				}
				if id == servers[1] {
					e.health.Store("healthy")
				}
				return activeProbe(probeCtx, path, id)
			}
			key, err := e.s.qualityContext("all", origin)
			if err != nil {
				t.Fatal(err)
			}
			scan, err := e.d.Queue.Enqueue(actionQuality, "all", origin, key)
			if err != nil {
				t.Fatal(err)
			}
			done := make(chan struct{})
			go func() { defer close(done); e.d.Queue.Run(ctx) }()
			defer func() { cancel(); <-done }()
			select {
			case <-entered:
			case <-time.After(5 * time.Second):
				t.Fatal("quality did not reach its first candidate")
			}
			enqueuedAt = time.Now()
			probe, err := e.d.Queue.Enqueue(actionHealth, servers[0], "AUTO_SWITCH", e.s.runtimeContext(servers[0]))
			close(release)
			if err != nil {
				t.Fatal(err)
			}
			waitReq(t, e, scan.RequestID, "completed")
			waitReq(t, e, probe.RequestID, "completed")
			deadline := time.Now().Add(5 * time.Second)
			for ActiveID(e.d) != servers[1] && time.Now().Before(deadline) {
				time.Sleep(10 * time.Millisecond)
			}
			if ActiveID(e.d) != servers[1] {
				state, _ := e.s.readState()
				t.Fatalf("fallback server did not become active: %v", state)
			}
			t.Logf("TIMING queue: origin=%s servers=%d startedHealthAfterQualityProbes=%d queueWaitMs=%d", origin, size, firstHealthAt.Load(), firstHealthAfter.Load())
			if firstHealthAt.Load() != 1 {
				t.Fatal("urgent active health could not run at the first safe quality boundary")
			}
		})
	}
}

func TestSwitchLabLongFailoverRefreshesActiveHealth(t *testing.T) {
	for _, recoverActive := range []bool{false, true} {
		t.Run(map[bool]string{false: "remains-unhealthy", true: "recovers-during-scan"}[recoverActive], func(t *testing.T) {
			e := newEnv(t)
			a := e.addServer(t, "trojan://test@active.example:443#Active")
			b := e.addServer(t, "trojan://test@backup1.example:443#Backup1")
			c := e.addServer(t, "trojan://test@backup2.example:443#Backup2")
			e.probeOK[b], e.probeOK[c] = true, true
			if _, err := e.s.activate(a); err != nil {
				t.Fatal(err)
			}
			writeSwitchLabSettings(t, e, 1, "best-quality", "", false)
			var epoch atomic.Int64
			epoch.Store(1_790_000_000)
			e.s.now = func() time.Time { return time.Unix(epoch.Load(), 0) }
			e.health.Store("unhealthy")
			var checks, candidates atomic.Int32
			probe := e.s.activeProbe
			e.s.activeProbe = func(ctx context.Context, path, id string) map[string]any {
				checks.Add(1)
				return probe(ctx, path, id)
			}
			request := make(chan string, 1)
			measure := e.s.measure
			e.s.measure = func(ctx context.Context, record Record, config []byte) probeResult {
				if candidates.Add(1) == 1 {
					id := ""
					if live, ok := e.d.Queue.FindLive(actionFailover, a); ok {
						id = live.RequestID
					}
					request <- id
					epoch.Add(121) // The first candidate outlives the original active sample.
					if recoverActive {
						e.health.Store("healthy")
					}
				}
				return measure(ctx, record, config)
			}
			if err := e.s.enqueueDue(); err != nil {
				t.Fatal(err)
			}
			runReserveQueue(t, e)
			var id string
			select {
			case id = <-request:
			case <-time.After(5 * time.Second):
				t.Fatal("failover did not start candidate checking")
			}
			if id == "" {
				t.Fatal("candidate did not run under a live failover")
			}
			deadline := time.Now().Add(5 * time.Second)
			for time.Now().Before(deadline) {
				row, ok := e.d.Queue.Request(id)
				if ok && row.State != "queued" && row.State != "running" {
					t.Logf("TIMING evidence: age=121s request=%s code=%s activeChecks=%d candidateChecks=%d", row.State, row.ErrorCode, checks.Load(), candidates.Load())
					if row.State != "completed" {
						t.Fatalf("failover rejected unchanged catalogue after its sample aged: %s", row.ErrorCode)
					}
					state, _ := e.s.readState()
					want := "switched"
					if recoverActive {
						want = "recovered"
					}
					if get(state, "failover", "status") != want || (ActiveID(e.d) == a) != recoverActive || checks.Load() < 3 {
						t.Fatalf("unwitnessed refresh or wrong final state: %v", state["failover"])
					}
					return
				}
				time.Sleep(10 * time.Millisecond)
			}
			t.Fatal("failover request did not reach a terminal state")
		})
	}
}

func writeSwitchLabSettings(t *testing.T, e *fakeEnv, threshold int, rule, preferred string, scheduled bool) {
	t.Helper()
	if err := compat.WriteJSON(autoSwitchFile(e.d), map[string]any{"schemaVersion": 3, "enabled": true,
		"failureThreshold": threshold, "cooldownMinutes": 10, "minimumRating": "acceptable", "selectionRule": rule,
		"preferredServerId": preferred, "qualityRefreshEnabled": scheduled, "qualityRefreshIntervalMinutes": 60}); err != nil {
		t.Fatal(err)
	}
}
