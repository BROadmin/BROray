package keenetic

import (
	"context"
	"testing"

	"github.com/BROadmin/broray/areas/servers"
)

func TestWANCarrierOnly(t *testing.T) {
	h, r := egressHarness(t)
	w := wanCase{"PPPoE15", "PPPoE", "ppp15"}
	rows := wanRows(w, 4)
	const carrier = "GigabitEthernet8/Vlan1"
	rows[w.id].(map[string]any)["via"] = carrier
	// A layer-two carrier has link and admin state but no IP session of its own.
	rows[carrier] = map[string]any{"id": carrier, "type": "Vlan", "global": false, "state": "up", "link": "up"}
	setWAN(t, h, w, rows)
	cfg, err := servers.GenerateConfig(context.Background(), h.d, r)
	if err != nil || projectedDevice(t, cfg) != w.device {
		t.Fatal("unnumbered carrier blocked a verified PPPoE session", err)
	}
	rows[carrier].(map[string]any)["link"] = "down"
	setWAN(t, h, w, rows)
	if cfg, e := servers.GenerateConfig(context.Background(), h.d, r); e == nil || len(cfg) != 0 {
		t.Fatal("broken carrier accepted")
	}
}
func TestWANBridgeAlias(t *testing.T) {
	h, r := egressHarness(t)
	w := wanCase{"IPsec7", "IPsec", "br0"}
	setWAN(t, h, w, wanRows(w, 2))
	if cfg, e := servers.GenerateConfig(context.Background(), h.d, r); e == nil || len(cfg) != 0 {
		t.Fatal("LAN bridge name accepted as the public device")
	}
}
