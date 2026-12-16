package subscriptions

import (
	"bytes"
	"context"
	"net"
	"os"
	"strings"
	"testing"

	"github.com/BROadmin/broray/areas/servers"
	"github.com/BROadmin/broray/internal/app"
	"github.com/BROadmin/broray/internal/platform"
	"github.com/BROadmin/broray/modules/reserve"
)

func mihomoVisionFamilySource(security, preference string, explicitXUDP bool) map[string]any {
	p := clashMapped357Base("vless")
	p["network"], p["flow"], p["udp"], p["tls"] = "tcp", "xtls-rprx-vision-udp443", true, true
	p["servername"] = "front.fixture.test"
	if preference != "" {
		p["ip-version"] = preference
	}
	if security == "reality" {
		p["client-fingerprint"] = "chrome"
		p["reality-opts"] = map[string]any{"public-key": "AQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQE",
			"short-id": "0102030405060708", "support-x25519mlkem768": true}
	}
	if explicitXUDP {
		p["packet-encoding"] = "xudp"
	}
	return p
}

func TestMihomoVisionUDP443Family(t *testing.T) {
	for _, security := range []string{"tls", "reality"} {
		for _, preference := range []string{"ipv4-prefer", "ipv6-prefer"} {
			for _, variant := range []struct {
				name     string
				explicit bool
			}{{"implicit-xudp", false}, {"explicit-xudp", true}} {
				t.Run(security+"/"+preference+"/"+variant.name, func(t *testing.T) {
					proxy := mihomoVisionFamilySource(security, preference, variant.explicit)
					record := clashMapped357Roundtrip(t, proxy, map[string]any{
						"settings.vnext.0.users.0.flow":                       "xtls-rprx-vision-udp443",
						"streamSettings.security":                             security,
						"streamSettings.sockopt.domainStrategy":               "ForceIP",
						"streamSettings.sockopt.happyEyeballs.prioritizeIPv6": preference == "ipv6-prefer",
					})
					out, err := servers.Outbound(record)
					if err != nil || out["mux"] != nil {
						t.Fatalf("Vision must use core UDP handling without an outer Mux: %v", err)
					}
				})
			}
		}
	}
}

func TestMihomoVisionUDP443DefaultAndStrictFamily(t *testing.T) {
	for _, security := range []string{"tls", "reality"} {
		for _, policy := range []struct{ name, version, host, strategy string }{
			{"omitted", "", "edge.fixture.test", ""},
			{"strict-ipv4-dns", "ipv4", "edge.fixture.test", "ForceIPv4"},
			{"strict-ipv6-dns", "ipv6", "edge.fixture.test", "ForceIPv6"},
			{"strict-ipv4-literal", "ipv4", "192.0.2.1", "ForceIPv4"},
			{"strict-ipv6-literal", "ipv6", "2001:db8::1", "ForceIPv6"},
			{"dual-ipv4-literal", "dual", "192.0.2.1", "ForceIP"},
			{"dual-ipv6-literal", "dual", "2001:db8::1", "ForceIP"},
		} {
			t.Run(security+"/"+policy.name, func(t *testing.T) {
				proxy := mihomoVisionFamilySource(security, policy.version, true)
				proxy["server"] = policy.host
				address := policy.host
				if strings.Contains(address, ":") {
					address = "[" + address + "]"
				}
				want := map[string]any{
					"settings.vnext.0.address":      address,
					"settings.vnext.0.users.0.flow": "xtls-rprx-vision-udp443",
					"streamSettings.security":       security,
				}
				if policy.strategy != "" {
					want["streamSettings.sockopt.domainStrategy"] = policy.strategy
				}
				record := clashMapped357Roundtrip(t, proxy, want)
				out, err := servers.Outbound(record)
				if err != nil || out["mux"] != nil {
					t.Fatalf("Vision must use core UDP handling without an outer Mux: %v", err)
				}
				_, hasStrategy := clashMapped357At(out, "streamSettings.sockopt.domainStrategy")
				if policy.strategy == "" && hasStrategy {
					t.Fatal("omitted family acquired a DNS strategy")
				}
			})
		}
		for _, policy := range []struct{ version, host string }{
			{"ipv4", "2001:db8::1"}, {"ipv6", "192.0.2.1"}, {"dual", "edge.fixture.test"},
			{"ipv4", "[2001:db8::1]"}, {"ipv6", "[2001:db8::1]"},
		} {
			proxy := mihomoVisionFamilySource(security, policy.version, true)
			proxy["server"] = policy.host
			clashEquivalent357Unavailable(t, proxy)
		}
	}
}

func TestMihomoVisionUDP443FamilyPreservesUnsupportedContexts(t *testing.T) {
	for _, spec := range []struct {
		name, security, field string
		value                 any
	}{
		{"packet-address", "tls", "packet-encoding", "packetaddr"},
		{"tls-fingerprint-override", "tls", "client-fingerprint", "chrome"},
		{"reality-without-verified-hybrid", "reality", "reality-opts",
			map[string]any{"public-key": "AQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQE", "short-id": "0102030405060708"}},
	} {
		t.Run(spec.name, func(t *testing.T) {
			proxy := mihomoVisionFamilySource(spec.security, "ipv4-prefer", true)
			proxy[spec.field] = spec.value
			clashEquivalent357Unavailable(t, proxy)
		})
	}
}

func TestMihomoBareVisionWithExplicitXUDP(t *testing.T) {
	for _, security := range []string{"tls", "reality"} {
		for _, test := range []struct{ name, version, host string }{
			{"preferred", "ipv6-prefer", "edge.fixture.test"},
			{"strict", "ipv4", "edge.fixture.test"},
			{"dual-literal", "dual", "192.0.2.1"},
			{"implicit-family-literal", "", "2001:db8::1"},
		} {
			t.Run(security+"/"+test.name, func(t *testing.T) {
				proxy := mihomoVisionFamilySource(security, test.version, true)
				proxy["flow"], proxy["server"] = "xtls-rprx-vision", test.host
				record := clashMapped357Roundtrip(t, proxy, map[string]any{
					"settings.vnext.0.users.0.flow": "xtls-rprx-vision-udp443",
					"streamSettings.security":       security,
				})
				out, err := servers.Outbound(record)
				if err != nil || out["mux"] != nil || proxy["flow"] != "xtls-rprx-vision" {
					t.Fatalf("translation changed the source or used an outer Mux: %v", err)
				}
			})
		}
	}
	for _, test := range []struct {
		name, version, host, packet string
		udp                         bool
	}{
		{"named-default-family", "", "edge.fixture.test", "xudp", true},
		{"named-dual", "dual", "edge.fixture.test", "xudp", true},
		{"strict-wrong-family", "ipv4", "2001:db8::1", "xudp", true},
		{"preferred-bracketed-address", "ipv6-prefer", "[2001:db8::1]", "xudp", true},
		{"udp-disabled", "ipv4", "192.0.2.1", "xudp", false},
		{"packet-address", "ipv4", "192.0.2.1", "packetaddr", true},
	} {
		t.Run(test.name, func(t *testing.T) {
			proxy := mihomoVisionFamilySource("tls", test.version, true)
			proxy["flow"], proxy["server"], proxy["packet-encoding"], proxy["udp"] = "xtls-rprx-vision", test.host, test.packet, test.udp
			clashEquivalent357Unavailable(t, proxy)
		})
	}
	implicit := mihomoVisionFamilySource("tls", "", false)
	implicit["flow"], implicit["server"] = "xtls-rprx-vision", "192.0.2.1"
	clashMapped357Roundtrip(t, implicit, map[string]any{"settings.vnext.0.users.0.flow": "xtls-rprx-vision-udp443"})
}

func TestMihomoVisionEncoderAliases(t *testing.T) {
	for _, spec := range []struct {
		name   string
		fields map[string]any
		xudp   bool
	}{
		{"explicit-false-default", map[string]any{"xudp": false}, true},
		{"empty-selector", map[string]any{"packet-encoding": ""}, true},
		{"xudp-overrides-packet-address", map[string]any{"packet-addr": true, "xudp": true}, true},
		{"packet-address-dominates-selector", map[string]any{"packet-addr": true, "xudp": false, "packet-encoding": "xudp"}, false},
		{"packet-selector-dominates-booleans", map[string]any{"packet-addr": false, "xudp": true, "packet-encoding": "packet"}, false},
		{"packetaddr-selector-dominates-booleans", map[string]any{"packet-addr": false, "xudp": true, "packet-encoding": "packetaddr"}, false},
		{"unknown-selector", map[string]any{"packet-encoding": "synthetic-unknown"}, false},
	} {
		for _, flow := range []string{"xtls-rprx-vision", "xtls-rprx-vision-udp443"} {
			t.Run(spec.name+"/"+flow, func(t *testing.T) {
				proxy := mihomoVisionFamilySource("tls", "", false)
				proxy["flow"], proxy["server"] = flow, "192.0.2.1"
				for field, value := range spec.fields {
					proxy[field] = value
				}
				if !spec.xudp {
					clashEquivalent357Unavailable(t, proxy)
					return
				}
				record := clashMapped357Roundtrip(t, proxy, map[string]any{"settings.vnext.0.users.0.flow": "xtls-rprx-vision-udp443"})
				out, err := servers.Outbound(record)
				if err != nil || out["mux"] != nil || proxy["flow"] != flow {
					t.Fatalf("encoder normalization changed the source or used an outer Mux: %v", err)
				}
			})
		}
	}
}

func TestMihomoVisionDefaultEncoderLiveRefresh(t *testing.T) {
	const oldURI = "vless://00000000-0000-4000-8000-000000000357@192.0.2.1:39180?encryption=none&flow=xtls-rprx-vision&security=tls&sni=edge.fixture.test&type=tcp#Vision"
	const body = `proxies:
  - name: Vision
    type: vless
    server: 192.0.2.1
    port: 39180
    uuid: 00000000-0000-4000-8000-000000000357
    network: tcp
    tls: true
    servername: edge.fixture.test
    flow: xtls-rprx-vision
    udp: true
`
	testMihomoEncoderLiveRefresh(t, oldURI, body,
		func(r servers.Record) bool { return r["flow"] == "xtls-rprx-vision" },
		func(r servers.Record) bool { return r["flow"] == "xtls-rprx-vision-udp443" })
}

func testMihomoEncoderLiveRefresh(t *testing.T, oldURI, body string, checkOld, checkPending func(servers.Record) bool) {
	t.Helper()
	e := newEnv(t)
	if _, err := e.sync(t, "replace", oldURI); err != nil {
		t.Fatal(err)
	}
	ids := liveIDs(t, e)
	if len(ids) != 1 {
		t.Fatal("previous profile was not loaded")
	}
	id := ids[0]
	if err := e.s.writeActive(id); err != nil {
		t.Fatal(err)
	}
	source := e.record(t, e.create(t, "https://pending.example/source", ""))
	source["id"] = subX
	if err := e.s.writeRecord(source); err != nil {
		t.Fatal(err)
	}
	oldPath := servers.RecordPath(e.d, id)
	oldRecord, err := os.ReadFile(oldPath)
	if err != nil {
		t.Fatal(err)
	}
	restored, err := servers.DecodeBackupRecord(oldRecord, id)
	if err != nil || !checkOld(restored) {
		t.Fatalf("previous native backup changed: %v", err)
	}
	restored["sourceFormat"] = "clash-yaml"
	oldRecord, err = servers.Marshal(restored)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(oldPath, oldRecord, 0600); err != nil {
		t.Fatal(err)
	}
	core, err := os.ReadFile(os.Getenv("BRORAY_XRAY_BIN"))
	if err != nil {
		t.Fatal("pinned Xray fixture:", err)
	}
	if err := os.WriteFile(e.d.Root.XrayBinary(), core, 0700); err != nil {
		t.Fatal(err)
	}
	listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	endpoint := listener.Addr().(*net.TCPAddr).AddrPort()
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	e.d.App = app.New(e.d.Root, platform.DefaultConfig(), e.d.Log)
	config, err := servers.XrayConfig(restored, servers.GenSettings{Listen: "127.0.0.1", SocksPort: int(endpoint.Port()), LogLevel: "none"}, "fixture")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(e.d.Root.XrayConfig(), config, 0600); err != nil {
		t.Fatal(err)
	}
	process := e.d.App.Xray
	if err := process.Start(e.d.Ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := process.Stop(context.Background()); err != nil {
			t.Error(err)
		}
	})
	before := process.RuntimeSnapshot()
	waitFor(t, "previous SOCKS listener", func() bool {
		owned, err := reserve.CaptureProcess(before.PID, e.d.Root.XrayBinary())
		if err != nil {
			return false
		}
		_, err = reserve.VerifyListener(owned, endpoint)
		return err == nil
	})
	reapplies := 0
	e.d.Svc.ServersReapplySourceRefresh = func(context.Context, string, string, string) (string, error) {
		reapplies++
		return id, nil
	}
	payload, parseErr := extractNodes([]byte(body), newMetadata())
	if parseErr != nil {
		t.Fatal(parseErr)
	}
	stage, stageErr := stageNodes(subX, payload, true, nil)
	if stageErr != nil {
		t.Fatal(stageErr)
	}
	result, err := e.s.syncCatalog(sourceRefreshContext(), subX, stage.Records, true, "encoder-refresh", "replace")
	if err != nil || result.Impact != "configuration-pending" {
		t.Fatalf("refresh failed to stage the corrected encoder: %+v %v", result, err)
	}
	workingRecord, err := os.ReadFile(oldPath)
	if err != nil || !bytes.Equal(workingRecord, oldRecord) || reapplies != 0 || process.RuntimeSnapshot() != before || servers.ActiveID(e.d) != id {
		t.Fatal("background refresh modified the old active record or process", err)
	}
	workingConfig, err := os.ReadFile(e.d.Root.XrayConfig())
	if err != nil || !bytes.Equal(workingConfig, config) {
		t.Fatal("background refresh modified the working Xray config", err)
	}
	_, pending, err := e.s.readPendingActiveProfile(subX)
	if pending == nil || pending.ServerID != id || err != nil {
		t.Fatal("corrected encoder was not bound to the active profile", err)
	}
	candidate, ok := decodeObject(pending.Candidate)
	if !ok || !checkPending(servers.Record(candidate)) {
		t.Fatal("pending profile did not preserve the source UDP/443 policy")
	}
}
