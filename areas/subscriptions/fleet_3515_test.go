package subscriptions

import (
	"testing"
	"time"
)

func TestFleetBusy(t *testing.T) {
	e := newEnv(t)
	e.create(t, "https://a.example/s", `,"updateIntervalMinutes":5`)
	old := now
	now = func() time.Time { return time.Now().Add(6 * time.Minute) }
	defer func() { now = old }()
	release, ok := e.d.Lock.TryAcquire("operations", "servers:reserve-switch", "reserve")
	if !ok {
		t.Fatal("lock")
	}
	defer release()
	if n := e.s.enqueueDue(); n != 0 {
		t.Fatal(n)
	}
}

func TestFleetGuidance(t *testing.T) {
	e := newEnv(t)
	id := e.create(t, "https://a.example/s", "")
	for _, code := range []string{"HTTP_ERROR", "DOWNLOAD_TIMEOUT", "NO_VALID_NODES", "PARSE_ERROR", "CONTENT_TOO_LARGE", "ACTIVE_SERVER_CONFLICT", "ALTERNATE_EXPORT_ERROR", "SERVER_SYNC_AMBIGUOUS_IDENTITY"} {
		e.s.saveFailed(id, code, "upstream", "SUBSCRIPTION_AUTO", now(), &prepared{})
		rec, _, err := e.s.readRecord(id)
		if err != nil {
			t.Fatal(err)
		}
		r, _ := rec["lastUpdateResult"].(map[string]any)
		w, _ := r["warnings"].([]any)
		if r["errorCode"] != code || rec["lastError"] != "upstream" || len(w) != 1 {
			t.Errorf("missing guidance or error lost %s", code)
		}
	}
}
