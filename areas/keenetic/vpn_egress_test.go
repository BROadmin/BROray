package keenetic

import (
	"bytes"
	"context"
	"encoding/json"
	"github.com/BROadmin/broray/areas/servers"
	"os"
	"strings"
	"testing"
)

const vlanID = "GigabitEthernet0/Vlan5"
const selectedVia = "    proxy connect via " + vlanID
const upstreamShow = "show interface " + vlanID + " system-name"
const egressInventory = `{"Proxy0":{"id":"Proxy0","type":"Proxy","via":"GigabitEthernet0/Vlan5","remote-endpoint-address":"192.168.1.1"},"GigabitEthernet0/Vlan5":{"id":"GigabitEthernet0/Vlan5","global":true,"defaultgw":false,"type":"Vlan","security-level":"public","link":"up","state":"up","connected":"yes"},"UsbQmi0":{"id":"UsbQmi0","global":true,"defaultgw":true,"link":"up","state":"up","connected":"yes"}}`

func egressHarness(t *testing.T) (*harness, servers.Record) {
	t.Helper()
	h := newHarness(t)
	if err := h.s.EnsureInterface(context.Background()); err != nil {
		t.Fatal(err)
	}
	h.d.Maintenance = true
	if err := setup(h.d); err != nil {
		t.Fatal(err)
	}
	h.r.ifaces["Proxy0"].extra = []string{selectedVia}
	h.r.startup = h.r.render()
	h.r.text = map[string][]string{upstreamShow: {"system-name: eth2.5"}}
	h.r.rci = map[string]string{"show/interface": egressInventory}
	h.r.resetCommands()
	rec, err := servers.ParseLink("vless://11111111-2222-4333-8444-555555555555@node.example:443?security=tls&type=xhttp&path=%2Fa#A", "test", nil)
	if err != nil {
		t.Fatal(err)
	}
	return h, rec
}
func TestVPNEgressOpenWrt(t *testing.T) {
	h, rec := egressHarness(t)
	cfg, err := servers.GenerateConfig(context.Background(), h.d, rec)
	if err != nil {
		t.Fatal(err)
	}
	var result struct {
		Outbounds []struct {
			StreamSettings struct{ Sockopt struct{ Interface string } }
		}
	}
	if err = json.Unmarshal(cfg, &result); err != nil || len(result.Outbounds) != 1 {
		t.Fatal("outbounds", err)
	}
	if got := result.Outbounds[0].StreamSettings.Sockopt.Interface; got != "eth2.5" {
		t.Fatalf("VPN interface=%q, want eth2.5 for selected OpenWrt, QMI default", got)
	}
	if len(h.r.commands()) != 0 {
		t.Fatal("unexpected native writes")
	}
}

func TestVPNEgressGuards(t *testing.T) {
	ctx := context.Background()
	h, r := egressHarness(t)
	run := func() ([]byte, error) { return servers.GenerateConfig(ctx, h.d, r) }
	for _, test := range []struct{ name, old, next string }{
		{"offline", `"connected":"yes"`, `"connected":"no"`},
		{"private", `"public"`, `"private"`},
		{"notWan", `"global":true`, `"global":false`},
		{"wrongOwner", `"192.168.1.1"`, `"192.168.1.2"`},
		{"viaMismatch", `"via":"GigabitEthernet0/Vlan5"`, `"via":"UsbQmi0"`},
		{"loop", `"type":"Vlan"`, `"type":"Proxy"`},
	} {
		t.Run(test.name, func(t *testing.T) {
			h.r.rci["show/interface"] = strings.Replace(egressInventory, test.old, test.next, 1)
			if cfg, e := run(); e == nil || len(cfg) != 0 {
				t.Fatal("unverified egress accepted")
			}
		})
	}
	h.r.rci["show/interface"] = egressInventory
	for _, answer := range [][]string{{"system-name: lo"}, {"system-name: t2s0"}, {"system-name: eth2.5", "system-name: qmi_br0"}, {"system-name: ../../x"}, {"system-name: "}} {
		h.r.text[upstreamShow] = answer
		if cfg, e := run(); e == nil || len(cfg) != 0 {
			t.Fatal("invalid device accepted")
		}
	}
	if len(h.r.commands()) != 0 {
		t.Fatal("unexpected write")
	}
}

func TestVPNEgressAutomatic(t *testing.T) {
	ctx := context.Background()
	h, r := egressHarness(t)
	h.r.ifaces["Proxy0"].extra = nil
	h.r.startup = h.r.render()
	h.r.rci["show/interface"] = strings.Replace(egressInventory, `"via":"GigabitEthernet0/Vlan5"`, `"via":"Bridge0"`, 1)
	auto, err := servers.GenerateConfig(ctx, h.d, r)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(auto, []byte(`"interface"`)) {
		t.Fatal("implicit local route pinned")
	}
	h.r.ifaces["Proxy0"].extra = []string{selectedVia}
	h.r.rci["show/interface"] = egressInventory
	explicit, err := servers.GenerateConfig(ctx, h.d, r)
	if err != nil || !bytes.Contains(explicit, []byte("eth2.5")) {
		t.Fatal("live selection ignored", err)
	}
	h.r.ifaces["Proxy0"].extra = nil
	h.r.rci["show/interface"] = strings.Replace(egressInventory, `"via":"GigabitEthernet0/Vlan5"`, `"via":"Bridge0"`, 1)
	back, err := servers.GenerateConfig(ctx, h.d, r)
	if err != nil || !bytes.Equal(auto, back) {
		t.Fatal("automatic not restored", err)
	}
}

func TestVPNEgressAmbiguity(t *testing.T) {
	h, r := egressHarness(t)
	for _, extra := range [][]string{{selectedVia, selectedVia}, {"    proxy connect via ../../unsafe"}, {"    proxy connect via Proxy0"}, {"    proxy connect via Bridge0"}} {
		h.r.ifaces["Proxy0"].extra = extra
		if cfg, err := servers.GenerateConfig(context.Background(), h.d, r); err == nil || len(cfg) != 0 {
			t.Fatal("invalid selection accepted")
		}
	}
}

func TestVPNEgressStatus(t *testing.T) {
	h, rec := egressHarness(t)
	ctx := context.Background()
	cfg, err := servers.GenerateConfig(ctx, h.d, rec)
	if err != nil {
		t.Fatal(err)
	}
	var live map[string]any
	if err = json.Unmarshal(cfg, &live); err != nil {
		t.Fatal(err)
	}
	vpn := live["outbounds"].([]any)[0].(map[string]any)
	sock := vpn["streamSettings"].(map[string]any)["sockopt"].(map[string]any)
	live["outbounds"] = append(live["outbounds"].([]any), map[string]any{"protocol": "freedom", "streamSettings": map[string]any{"sockopt": map[string]any{"interface": "qmi_br0"}}})
	check := func(expected string) {
		t.Helper()
		data, _ := json.Marshal(live)
		if err := os.WriteFile(h.d.Root.XrayConfig(), data, 0600); err != nil {
			t.Fatal(err)
		}
		st := map[string]any{"ownershipConfirmed": true, "upstreamReachable": true, "health": map[string]any{"severity": "ok"}}
		h.s.reportVPNBinding(ctx, st, h.s.capture(ctx))
		if st["vpnEgressConfig"] != expected {
			t.Fatalf("got %v, want %s", st["vpnEgressConfig"], expected)
		}
		if (st["health"].(map[string]any)["severity"] == "warning") != (expected != "matched") {
			t.Fatal("wrong severity")
		}
		raw, _ := json.Marshal(st)
		if bytes.Contains(raw, []byte("node.example")) || bytes.Contains(raw, []byte("eth2.5")) {
			t.Fatal("endpoint leaked")
		}
		after, _ := os.ReadFile(h.d.Root.XrayConfig())
		if !bytes.Equal(data, after) || len(h.r.commands()) != 0 {
			t.Fatal("status made changes")
		}
	}
	delete(sock, "interface")
	check("pending")
	sock["interface"] = "eth2.5"
	check("matched")
	h.r.rci["show/interface"] = strings.Replace(egressInventory, `"connected":"yes"`, `"connected":"no"`, 1)
	check("unavailable")
}
