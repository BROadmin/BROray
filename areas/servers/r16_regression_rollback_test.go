package servers

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/BROadmin/broray/internal/compat"
)

func TestAuditFailoverDoesNotClaimUnsuccessfulRollback(t *testing.T) {
	e := newEnv(t)
	a := e.addServer(t, "trojan://synthetic@a.example:443#A")
	b := e.addServer(t, "trojan://synthetic@b.example:443#B")
	e.probeOK[b] = true
	if _, err := e.s.activate(a); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	e.d.Svc.XrayApplyConfig = func(ctx context.Context, payload []byte) error {
		calls.Add(1)
		e.running.Store(false)
		return errors.New("synthetic core unavailable")
	}
	if err := compat.WriteJSON(autoSwitchFile(e.d), map[string]any{"schemaVersion": 3, "enabled": true,
		"failureThreshold": 1, "cooldownMinutes": 10, "minimumRating": "acceptable",
		"selectionRule": "preferred", "preferredServerId": b, "qualityRefreshEnabled": false,
		"qualityRefreshIntervalMinutes": 60}); err != nil {
		t.Fatal(err)
	}
	go e.d.Queue.Run(e.d.Ctx)
	e.health.Store("unhealthy")
	if err := e.s.enqueueDue(); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		view, _ := readObjectFile(stateFile(e.d))
		if calls.Load() >= 2 && view["lastError"] != nil {
			if e.running.Load() {
				t.Fatal("fixture unexpectedly preserved a running core")
			}
			if view["status"] != "rollback-failed" || view["lastError"] != "FAILOVER_ROLLBACK_UNCONFIRMED" || view["activeServerId"] != nil {
				t.Fatalf("both core applies failed, running=%v, yet WebUI reported status=%q code=%q",
					e.running.Load(), view["status"], view["lastError"])
			}
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("did not reach both ordinary failover applies (attempts=%d)", calls.Load())
}
