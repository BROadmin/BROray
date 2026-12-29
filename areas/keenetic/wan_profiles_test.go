package keenetic

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/BROadmin/broray/areas/servers"
	"github.com/BROadmin/broray/internal/xraywire"
)

func projectedDevice(t *testing.T, data []byte) string {
	t.Helper()
	wire, err := xraywire.Project(data)
	if err != nil {
		t.Fatal(err)
	}
	var result struct {
		Outbounds []struct {
			Protocol       string
			StreamSettings struct{ Sockopt struct{ Interface string } }
		}
	}
	if err = json.Unmarshal(wire, &result); err != nil {
		t.Fatal(err)
	}
	for _, o := range result.Outbounds {
		if o.Protocol == "vless" {
			return o.StreamSettings.Sockopt.Interface
		}
	}
	t.Fatal("missing vless")
	return ""
}

// These cases describe the interface as presented to the router service.
// They do not emulate the ISP protocol or assume a fixed kernel device name.
var wanProfiles = []struct {
	profile string
	w       wanCase
}{
	{"IPoE-DHCP", wanCase{"GigabitEthernet1", "GigabitEthernet", "eth3"}},
	{"IPoE-static", wanCase{"FastEthernet0/Vlan2", "Vlan", "eth0.2"}},
	{"VLAN-OpenWrt", wanCase{"GigabitEthernet1/Vlan107", "Vlan", "eth3.107"}},
	{"SFP-Ethernet", wanCase{"GigabitEthernet5", "GigabitEthernet", "eth5"}},
	{"PPPoE", wanCase{"PPPoE3", "PPPoE", "ppp3"}},
	{"PPPoE-VLAN", wanCase{"PPPoE7", "PPPoE", "ppp7"}},
	{"ADSL-ATM", wanCase{"Adsl0/Pvc0", "Pvc", "nas0"}},
	{"VDSL-PTM", wanCase{"Vdsl0/Ptm0", "Ptm", "ptm0"}},
	{"WISP-2G", wanCase{"WifiMaster0/WifiStation0", "WifiStation", "apcli0"}},
	{"WISP-5G", wanCase{"WifiMaster1/WifiStation0", "WifiStation", "apclii0"}},
	{"USB-RAS", wanCase{"UsbModem0", "UsbModem", "ppp4"}},
	{"USB-CDC", wanCase{"CdcEthernet0", "CdcEthernet", "usb0"}},
	{"USB-NDIS", wanCase{"UsbLte0", "UsbLte", "wwan0"}},
	{"USB-QMI", wanCase{"UsbQmi1", "UsbQmi", "qmi_br1"}},
	{"USB-tether-RNDIS", wanCase{"CdcEthernet2", "CdcEthernet", "rndis0"}},
	{"Mobile-integrated", wanCase{"UsbQmi0", "UsbQmi", "qmi_br0"}},
	{"L2TP", wanCase{"L2TP2", "L2TP", "ppp2"}},
	{"PPTP", wanCase{"PPTP0", "PPTP", "ppp5"}},
	{"L2TP-IPsec", wanCase{"L2TP3", "L2TP", "ppp6"}},
	{"SSTP", wanCase{"SSTP0", "SSTP", "ppp8"}},
	{"OpenConnect", wanCase{"OpenConnect0", "OpenConnect", "tun2"}},
	{"WireGuard", wanCase{"Wireguard1", "Wireguard", "wg1"}},
	{"OpenVPN-tun", wanCase{"OpenVPN0", "OpenVPN", "tun0"}},
	{"OpenVPN-tap-L3", wanCase{"OpenVPN1", "OpenVPN", "tap2"}},
	{"IPsec-VTI", wanCase{"IPsec0", "IPsec", "vti0"}},
	{"IKEv2-VTI", wanCase{"IPsec2", "IPsec", "xfrm2"}},
	{"GRE-L3", wanCase{"Gre1", "Gre", "gre1"}},
	{"IPIP-L3", wanCase{"IpIp1", "IpIp", "ipip1"}},
	{"EoIP-routed", wanCase{"EoIP1", "EoIP", "eoip1"}},
	{"IPv6-HE-tunnel", wanCase{"Ip6Tunnel0", "Ip6Tunnel", "sit1"}},
}

func TestWANProfiles(t *testing.T) {
	ctx := context.Background()
	h, r := egressHarness(t)
	core := os.Getenv("BRORAY_XRAY_BIN")
	sizes := []int{1, 2, 3, 4, 5, 6, 7, 8, 12, 16, 24, 32, 64, 128, 256}
	for _, tc := range wanProfiles {
		t.Run(tc.profile, func(t *testing.T) {
			w := tc.w
			for _, n := range sizes {
				rows := wanRows(w, n)
				selected := rows[w.id].(map[string]any)
				selected["system-name"] = w.device
				if n%2 == 0 {
					selected["connected"] = true
				}
				if n > 1 && tc.profile == "PPPoE-VLAN" {
					selected["via"] = "GigabitEthernet8/Vlan1"
				}
				if n > 2 {
					rows["GigabitEthernet8/Vlan2"].(map[string]any)["defaultgw"] = true
				}
				setWAN(t, h, w, rows)
				cfg, err := servers.GenerateConfig(ctx, h.d, r)
				if err != nil {
					t.Fatalf("links=%d: %v", n, err)
				}
				if got := projectedDevice(t, cfg); got != w.device {
					t.Fatalf("links=%d: got %q", n, got)
				}
				if n == 3 && core != "" {
					p := filepath.Join(t.TempDir(), "wan.json")
					if err = os.WriteFile(p, cfg, 0600); err != nil {
						t.Fatal(err)
					}
					cmd := exec.Command(core, "run", "-test", "-c", p)
					if err = xraywire.Adapt(cmd, p); err != nil {
						t.Fatal(err)
					}
					if out, e := cmd.CombinedOutput(); e != nil {
						t.Fatalf("core rejected %v %.300s", e, out)
					}
					t.Log("verified with Xray")
				}
			}
			t.Logf("verified sizes %v", sizes)
		})
	}
	if len(h.r.commands()) != 0 {
		t.Fatal("native configuration changed")
	}
}

// Apply a single inventory containing every profile. Switch the selected
// interface without changing the configured SOCKS owner or the default WAN.
func TestWANMixedRecovery(t *testing.T) {
	ctx := context.Background()
	h, r := egressHarness(t)
	rows := make(map[string]any)
	for _, tc := range wanProfiles {
		w := tc.w
		rows[w.id] = map[string]any{"id": w.id, "type": w.kind, "global": true, "security-level": "public", "connected": true, "link": "up", "state": "up", "system-name": w.device, "defaultgw": w.kind == "UsbQmi"}
	}
	if len(rows) != len(wanProfiles) {
		t.Fatal("duplicate profile IDs")
	}
	for _, tc := range wanProfiles {
		t.Run(tc.profile, func(t *testing.T) {
			w := tc.w
			row := rows[w.id].(map[string]any)
			rows["Proxy0"] = map[string]any{"id": "Proxy0", "type": "Proxy", "remote-endpoint-address": "192.168.1.1", "via": w.id}
			for _, bad := range []any{nil, "no", false} {
				if bad == nil {
					delete(row, "connected")
				} else {
					row["connected"] = bad
				}
				setWAN(t, h, w, rows)
				if cfg, err := servers.GenerateConfig(ctx, h.d, r); err == nil || len(cfg) != 0 {
					t.Fatal("unconfirmed WAN selected")
				}
			}
			row["connected"] = true
			row["priority"] = 65535
			setWAN(t, h, w, rows)
			cfg, err := servers.GenerateConfig(ctx, h.d, r)
			if err != nil || projectedDevice(t, cfg) != w.device {
				t.Fatal("recovery failed", err)
			}
			row["priority"] = 1
		})
	}
	if len(h.r.commands()) != 0 {
		t.Fatal("unexpected configuration changes")
	}
}
