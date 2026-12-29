package keenetic

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/BROadmin/broray/areas/servers"
)

type wanCase struct{ id, kind, device string }

// The inventory is synthetic. All rows except the selected one can change
// priority or disappear without changing an explicit binding.
func wanRows(w wanCase, count int) map[string]any {
	rows := map[string]any{
		"Proxy0": map[string]any{"id": "Proxy0", "type": "Proxy", "remote-endpoint-address": "192.168.1.1", "via": w.id},
		w.id:     map[string]any{"id": w.id, "type": w.kind, "global": true, "security-level": "public", "connected": "yes", "state": "up", "link": "up", "defaultgw": count == 1, "priority": 1},
	}
	for i := 1; i < count; i++ {
		id := fmt.Sprintf("GigabitEthernet8/Vlan%d", i)
		rows[id] = map[string]any{"id": id, "type": "Vlan", "global": true, "security-level": "public", "connected": true, "link": "up", "state": "up", "priority": 65535 - i, "defaultgw": i == 1}
	}
	return rows
}

func setWAN(t *testing.T, h *harness, w wanCase, rows map[string]any) {
	t.Helper()
	buf, err := json.Marshal(rows)
	if err != nil {
		t.Fatal(err)
	}
	h.r.rci["show/interface"] = string(buf)
	h.r.text["show interface "+w.id+" system-name"] = []string{"system-name: " + w.device}
	h.r.ifaces["Proxy0"].extra = []string{"    proxy connect via " + w.id}
	h.r.startup = h.r.render()
}

func TestWANExplicitISP(t *testing.T) {
	h, rec := egressHarness(t)
	w := wanCase{"L2TP0", "L2TP", "ppp9"}
	rows := wanRows(w, 3)
	rows[w.id].(map[string]any)["via"] = "GigabitEthernet8/Vlan1"
	setWAN(t, h, w, rows)
	cfg, err := servers.GenerateConfig(context.Background(), h.d, rec)
	if err != nil || len(cfg) == 0 {
		t.Fatal("selected ISP tunnel rejected", err)
	}
}

func TestWANIndirectLoop(t *testing.T) {
	h, rec := egressHarness(t)
	w := wanCase{"Gre0", "Gre", "gre0"}
	rows := wanRows(w, 2)
	rows[w.id].(map[string]any)["via"] = "GigabitEthernet8/Vlan1"
	rows["GigabitEthernet8/Vlan1"].(map[string]any)["via"] = "Proxy0"
	setWAN(t, h, w, rows)
	if cfg, e := servers.GenerateConfig(context.Background(), h.d, rec); e == nil || len(cfg) > 0 {
		t.Fatal("nested path back into the managed proxy accepted")
	}
}
