package keenetic

import (
	"context"
	"slices"
	"testing"
)

func TestProxyWatchKeepVia(t *testing.T) {
	h, _ := egressHarness(t)
	op := h.d.Queue.StartOperation("", "router_operation", "keenetic:reconcile", "SYSTEM_RECOVERY", "cooperative", "")
	state, _, err := h.s.reconcileOnce(context.Background(), op)
	if slices.Contains(h.r.commands(), "interface Proxy0 proxy connect") {
		t.Fatal("unqualified connect would clear selected VLAN on startup")
	}
	if err != nil || state != "success" {
		t.Fatal(state, err)
	}
	if !slices.Contains(h.r.commands(), "interface Proxy0 up") {
		t.Fatal("missing admin-up")
	}
}

func TestProxyWatchReconnectMode(t *testing.T) {
	h, _ := egressHarness(t)
	ctx := context.Background()
	for _, stage := range []string{"connect", "rollback-connect"} {
		for _, explicit := range []bool{true, false} {
			x := h.r.ifaces["Proxy0"]
			x.extra = nil
			if explicit {
				x.extra = []string{selectedVia}
			}
			h.r.startup = h.r.render()
			sn := h.s.capture(ctx)
			h.r.resetCommands()
			c := stageCmd{stage, "interface Proxy0 proxy connect"}
			if err := h.s.runExisting(ctx, sn, "Proxy0", c); err != nil {
				t.Fatal(err)
			}
			if slices.Contains(h.r.commands(), c.cmd) == explicit {
				t.Fatal(stage, explicit)
			}
		}
	}
}
