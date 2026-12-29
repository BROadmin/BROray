package keenetic

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/BROadmin/broray/areas/servers"
	kn "github.com/BROadmin/broray/internal/keenetic"
)

func TestWANTransitions(t *testing.T) {
	h, r := egressHarness(t)
	ctx := context.Background()
	w := wanCase{"Wireguard9", "Wireguard", "wg9"}
	rows := wanRows(w, 4)
	row := rows[w.id].(map[string]any)
	primary := rows["GigabitEthernet8/Vlan1"].(map[string]any)
	row["via"] = "GigabitEthernet8/Vlan1"
	render := func(want string) {
		t.Helper()
		setWAN(t, h, w, rows)
		cfg, e := servers.GenerateConfig(ctx, h.d, r)
		if want == "" {
			if e == nil || len(cfg) != 0 {
				t.Fatal("unconfirmed link was accepted")
			}
			return
		}
		if e != nil {
			t.Fatal(e)
		}
		if got := projectedDevice(t, cfg); got != want {
			t.Fatalf("expected %q, got %q", want, got)
		}
	}
	render("wg9")
	row["defaultgw"] = true
	row["priority"] = 65535
	primary["defaultgw"] = false
	render("wg9")
	primary["link"] = "down"
	render("")
	primary["link"] = "up"
	delete(rows, w.id)
	render("")
	rows[w.id] = row
	row["system-name"] = "wg12"
	render("")
	w.device = "wg12"
	render("wg12")
	row["connected"] = false
	render("")
	row["connected"] = true
	render("wg12")
	if len(h.r.commands()) != 0 {
		t.Fatal("unexpected native update")
	}
}

func TestWANAutomaticPriorities(t *testing.T) {
	h, r := egressHarness(t)
	w := wanCase{"PPPoE9", "PPPoE", "ppp9"}
	rows := wanRows(w, 5)
	rows["Proxy0"].(map[string]any)["via"] = "Bridge0"
	for i := 0; i < 5; i++ {
		main := rows[w.id].(map[string]any)
		main["defaultgw"] = i%2 == 0
		main["connected"] = i != 2
		rows["GigabitEthernet8/Vlan1"].(map[string]any)["defaultgw"] = i != 0
		setWAN(t, h, w, rows)
		h.r.ifaces["Proxy0"].extra = nil
		h.r.startup = h.r.render()
		cfg, err := servers.GenerateConfig(context.Background(), h.d, r)
		if err != nil || projectedDevice(t, cfg) != "" {
			t.Fatal("implicit connection forced a device", i, err)
		}
	}
}

func TestWANColdStart(t *testing.T) {
	for _, w := range []wanCase{{"PPTP0", "PPTP", "ppp3"}, {"Wireguard1", "Wireguard", "wg1"}, {"UsbQmi2", "UsbQmi", "qmi_br2"}, {"WifiMaster1/WifiStation0", "WifiStation", "apclii0"}} {
		t.Run(w.kind, func(t *testing.T) {
			h, r := egressHarness(t)
			setWAN(t, h, w, wanRows(w, 6))
			saved := slices.Clone(h.r.startup)
			// Fresh service and cache using persisted owner and router state.
			if e := setup(h.d); e != nil {
				t.Fatal(e)
			}
			fresh := current.Load()
			ctx := context.Background()
			op := h.d.Queue.StartOperation("", "router_operation", "keenetic:reconcile", "SYSTEM_RECOVERY", "cooperative", "")
			state, _, e := fresh.reconcileOnce(ctx, op)
			if e != nil || state != "success" || slices.Contains(h.r.commands(), "interface Proxy0 proxy connect") || !slices.Equal(saved, h.r.startup) || !slices.Equal(saved, h.r.render()) {
				t.Fatal("selection lost on cold start", state, e)
			}
			cfg, e := servers.GenerateConfig(ctx, h.d, r)
			if e != nil || projectedDevice(t, cfg) != w.device {
				t.Fatal("wrong post-start egress", e)
			}
		})
	}
}

func TestWANIsolation(t *testing.T) {
	h, r := egressHarness(t)
	for _, test := range []string{"same-device", "unknown-parent", "self", "two-node", "bridge", "proxy-parent", "bad-via", "system-conflict", "missing-name", "no-interface", "lost-role", "proxy-alias"} {
		t.Run(test, func(t *testing.T) {
			w := wanCase{"OpenVPN4", "OpenVPN", "tun4"}
			rows := wanRows(w, 4)
			row := rows[w.id].(map[string]any)
			via := "GigabitEthernet8/Vlan1"
			parent := rows[via].(map[string]any)
			row["via"] = via
			switch test {
			case "same-device":
				parent["system-name"] = w.device
			case "unknown-parent":
				row["via"] = "Unknown7"
			case "self":
				row["via"] = w.id
			case "two-node":
				parent["via"] = w.id
			case "bridge":
				row["type"] = "Bridge"
			case "proxy-parent":
				parent["type"] = "Proxy"
			case "bad-via":
				row["via"] = []string{via}
			case "system-conflict":
				row["system-name"] = "tun5"
			case "missing-name":
				w.device = ""
			case "no-interface":
				row["type"] = "IPsec"
				w.device = ""
			case "lost-role":
				row["global"] = false
			case "proxy-alias":
				w.device = "T2S1"
			}
			setWAN(t, h, w, rows)
			if cfg, e := servers.GenerateConfig(context.Background(), h.d, r); e == nil || len(cfg) != 0 {
				t.Fatal("unexpected fallback")
			}
		})
	}
}

func TestWANCardinality(t *testing.T) {
	// Incrementally grow a mixed inventory, checking both the original and
	// newly selected entries. A fixed-size search would miss one of them.
	rows := map[string]any{}
	for n := 1; n <= 1024; n++ {
		id := fmt.Sprintf("Wan%d", n)
		d := fmt.Sprintf("uplink%d", n)
		rows[id] = map[string]any{"id": id, "type": []string{"PPPoE", "Vlan", "UsbQmi", "Wireguard"}[n%4], "security-level": "public", "connected": true, "global": true, "link": "up", "state": "up", "system-name": d}
		if !kn.IsPublicUplink(rows, id) || !uniqueVPNDevice(rows, id, d) || !kn.IsPublicUplink(rows, "Wan1") || !uniqueVPNDevice(rows, "Wan1", "uplink1") {
			t.Fatal(n)
		}
	}
	t.Log("verified inventory sizes 1..1024")
}
