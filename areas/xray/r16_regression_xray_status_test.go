package xray

import (
	"context"
	"testing"
)

func TestAuditCanceledStatusDoesNotPoisonHealthyCaller(t *testing.T) {
	h := newHarness(t, true)
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	h.s.statusCached(cancelled)
	current := h.s.statusCached(context.Background())
	if current["version"] != "26.10.31" || current["configValid"] != true {
		t.Fatalf("valid synthetic Xray is misreported to the next healthy request: version=%v configValid=%v lastError=%v",
			current["version"], current["configValid"], current["lastError"])
	}
}
