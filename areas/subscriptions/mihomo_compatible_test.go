package subscriptions

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/BROadmin/broray/areas/servers"
	"github.com/BROadmin/broray/internal/clashschema"
)

func testMihomoCompatibleConfig(t *testing.T, name string, p, want map[string]any, absent ...string) {
	t.Helper()
	r := clashMapped357Roundtrip(t, p, want)
	cfg, err := servers.XrayConfig(r, servers.GenSettings{
		Listen: "127.0.0.1", SocksPort: json.Number("39181"),
	}, "synthetic-mihomo-compatibility")
	if err != nil {
		t.Fatal(err)
	}
	var root map[string]any
	if err := json.Unmarshal(cfg, &root); err != nil {
		t.Fatal(err)
	}
	for path, expected := range want {
		value, ok := clashMapped357At(root, "outbounds.0."+path)
		if !ok || !jsonEqual(value, expected) {
			t.Errorf("generated Xray lost %s", path)
		}
	}
	for _, path := range absent {
		if _, ok := clashMapped357At(root, "outbounds.0."+path); ok {
			t.Errorf("generated Xray unexpectedly emitted %s", path)
		}
	}
	t.Logf("BR_MIHOMO_%s=%s", name, base64.StdEncoding.EncodeToString(cfg))
}

func mihomoCompatibleVLESS(network string) map[string]any {
	p := clashMapped357Base("vless")
	p["server"], p["port"], p["uuid"], p["udp"] = "127.0.0.1", 39180, "00000000-0000-4000-8000-000000000001", true
	p["network"] = network
	if network == "ws" {
		p["ws-opts"] = map[string]any{"path": "/synthetic-vless"}
	}
	return p
}

func TestMihomoCompatibleXUDP(t *testing.T) {
	for _, transport := range []string{"tcp", "ws"} {
		t.Run(transport, func(t *testing.T) {
			p := mihomoCompatibleVLESS(transport)
			p["packet-encoding"] = "xudp"
			want := map[string]any{
				"mux.enabled": true, "mux.concurrency": -1, "mux.xudpConcurrency": 16, "mux.xudpProxyUDP443": "allow",
			}
			clashEquivalent357Run(t, p, want, func(p map[string]any) {
				delete(p, "packet-encoding")
				delete(p, "udp")
			})
			testMihomoCompatibleConfig(t, "xudp-"+transport, p, want)
			delete(p, "packet-encoding")
			testMihomoCompatibleConfig(t, "default-"+transport, p, want)
			delete(p, "udp")
			testMihomoCompatibleConfig(t, "no-udp-"+transport, p, nil, "mux")
			p["udp"] = false
			clashEquivalent357Unavailable(t, p)
			p["udp"], p["server"] = true, "broray-edge.fixture.test"
			testMihomoCompatibleConfig(t, "named-default-family-"+transport, p, nil, "mux")
		})
	}
}

func TestMihomoCompatibleXUDPBoundaries(t *testing.T) {
	for label, mutate := range map[string]func(map[string]any){
		"disabled-udp":      func(p map[string]any) { p["udp"] = false },
		"implicit-udp":      func(p map[string]any) { delete(p, "udp") },
		"packetaddr":        func(p map[string]any) { p["packet-encoding"] = "packetaddr" },
		"competing-encoder": func(p map[string]any) { p["packet-addr"] = true },
		"unknown-encoding":  func(p map[string]any) { p["packet-encoding"] = "synthetic-unsupported" },
		"vision-named-default-family": func(p map[string]any) {
			p["flow"], p["tls"], p["servername"] = "xtls-rprx-vision", true, "edge.example.test"
			p["server"] = "edge.example.test"
		},
		"xhttp-download": func(p map[string]any) {
			p["network"], p["xhttp-opts"] = "xhttp", map[string]any{"path": "/synthetic", "download-settings": map[string]any{"path": "/down"}}
		},
	} {
		t.Run(label, func(t *testing.T) {
			p := mihomoCompatibleVLESS("tcp")
			p["packet-encoding"] = "xudp"
			mutate(p)
			clashEquivalent357Unavailable(t, p)
		})
	}
}

func TestMihomoVMessXUDP(t *testing.T) {
	for _, spec := range []struct {
		name, network string
		fields        map[string]any
	}{
		{"encoding", "raw", map[string]any{"packet-encoding": "xudp"}},
		{"flag", "ws", map[string]any{"xudp": true}},
		{"encoding-overrides-packet", "httpupgrade", map[string]any{"packet-encoding": "xudp", "xudp": false, "packet-addr": true}},
		{"flag-overrides-packet", "raw", map[string]any{"xudp": true, "packet-encoding": "packetaddr"}},
	} {
		t.Run(spec.name, func(t *testing.T) {
			p := clashMapped357Base("vmess")
			p["network"], p["udp"] = "tcp", true
			if spec.network != "raw" {
				p["network"], p["tls"], p["servername"] = "ws", true, "tls.fixture.test"
				p["ws-opts"] = map[string]any{"path": "/codec", "v2ray-http-upgrade": spec.network == "httpupgrade"}
			}
			for key, value := range spec.fields {
				p[key] = value
			}
			testMihomoCompatibleConfig(t, spec.name, p, map[string]any{
				"streamSettings.network": spec.network,
				"mux.enabled":            true,
				"mux.concurrency":        -1,
				"mux.xudpConcurrency":    16,
				"mux.xudpProxyUDP443":    "allow",
			})
		})
	}
}

func TestMihomoVMessXUDPAdditionalTransports(t *testing.T) {
	for _, spec := range []struct {
		name, network, carrier, service, outputService string
		tls, explicitALPN                              bool
	}{
		{name: "raw-tls", network: "tcp", carrier: "raw", tls: true},
		{name: "raw-tls-h2", network: "tcp", carrier: "raw", tls: true, explicitALPN: true},
		{name: "ws-clear", network: "ws", carrier: "ws"},
		{name: "upgrade-clear", network: "ws", carrier: "httpupgrade"},
		{name: "grpc-clear", network: "grpc", carrier: "grpc", outputService: "GunService"},
		{name: "grpc-tls", network: "grpc", carrier: "grpc", outputService: "GunService", tls: true},
		{name: "grpc-nested", network: "grpc", carrier: "grpc", service: "codec/branch",
			outputService: "/codec/branch/Tun", tls: true, explicitALPN: true},
	} {
		t.Run(spec.name, func(t *testing.T) {
			p := clashMapped357Base("vmess")
			p["network"], p["udp"], p["xudp"], p["ip-version"] = spec.network, true, true, "ipv4"
			if spec.tls {
				p["tls"], p["client-fingerprint"], p["servername"] = true, "firefox", "tls.fixture.test"
			}
			if spec.explicitALPN {
				p["alpn"] = []any{"h2"}
			}
			if spec.network == "ws" {
				p["ws-opts"] = map[string]any{"path": "/codec", "v2ray-http-upgrade": spec.carrier == "httpupgrade"}
			}
			if spec.service != "" {
				p["grpc-opts"] = map[string]any{"grpc-service-name": spec.service}
			}
			want := map[string]any{
				"streamSettings.network": spec.carrier,
				"mux.enabled":            true,
				"mux.concurrency":        -1,
				"mux.xudpProxyUDP443":    "allow",
			}
			if spec.outputService != "" {
				want["streamSettings.grpcSettings.serviceName"] = spec.outputService
			}
			if spec.tls && (spec.explicitALPN || spec.network == "grpc") {
				want["streamSettings.tlsSettings.alpn"] = []any{"h2"}
			}
			testMihomoCompatibleConfig(t, spec.name, p, want)
		})
	}
}

func TestMihomoVMessXUDPBrowserTLS(t *testing.T) {
	for _, spec := range []struct {
		name, network, profile, expected string
		alpn                             []any
	}{
		{"raw-chrome-h1", "tcp", "chrome", "hellochrome_133", []any{"http/1.1"}},
		{"grpc-chrome-h3", "grpc", "chrome", "hellochrome_133", []any{"h3"}},
		{"grpc-safari-h1-h2", "grpc", "safari", "safari", []any{"http/1.1", "h2"}},
	} {
		t.Run(spec.name, func(t *testing.T) {
			p := clashMapped357Base("vmess")
			p["network"], p["tls"], p["udp"], p["xudp"] = spec.network, true, true, true
			p["ip-version"], p["servername"], p["client-fingerprint"], p["alpn"] = "ipv4", "tls.fixture.test", spec.profile, spec.alpn
			want := map[string]any{
				"streamSettings.tlsSettings.fingerprint": spec.expected,
				"streamSettings.tlsSettings.serverName":  "tls.fixture.test",
				"mux.concurrency":                        -1,
				"mux.xudpProxyUDP443":                    "allow",
			}
			var absent []string
			if spec.network == "grpc" {
				want["streamSettings.tlsSettings.alpn"] = []any{"h2"}
			} else {
				absent = []string{"streamSettings.tlsSettings.alpn"}
			}
			testMihomoCompatibleConfig(t, spec.name, p, want, absent...)
		})
	}
}

func TestMihomoVMessXUDPBoundaries(t *testing.T) {
	for _, spec := range []struct {
		name   string
		fields map[string]any
	}{
		{"packetaddr", map[string]any{"packet-encoding": "packetaddr"}},
		{"packet-alias", map[string]any{"packet-encoding": "packet"}},
		{"packet-flag", map[string]any{"packet-addr": true}},
		{"udp-disabled", map[string]any{"xudp": true, "udp": false}},
		{"unknown-encoding", map[string]any{"xudp": true, "packet-encoding": "unknown"}},
		{"raw-standard-tls", map[string]any{"xudp": true, "tls": true, "ip-version": "ipv4", "servername": "tls.fixture.test"}},
		{"clear-ws-named-family-unset", map[string]any{"xudp": true, "network": "ws", "ws-opts": map[string]any{"path": "/codec"}}},
		{"grpc-standard-tls", map[string]any{"xudp": true, "network": "grpc", "ip-version": "ipv4", "tls": true,
			"servername": "tls.fixture.test", "grpc-opts": map[string]any{"grpc-service-name": "Codec"}}},
		{"grpc-unverified-service", map[string]any{"xudp": true, "network": "grpc", "ip-version": "ipv4",
			"grpc-opts": map[string]any{"grpc-service-name": "codec//branch"}}},
	} {
		t.Run(spec.name, func(t *testing.T) {
			p := clashMapped357Base("vmess")
			p["network"], p["udp"] = "tcp", true
			for key, value := range spec.fields {
				p[key] = value
			}
			clashEquivalent357Unavailable(t, p)
		})
	}
	p := clashMapped357Base("vmess")
	p["network"], p["udp"] = "tcp", true
	testMihomoCompatibleConfig(t, "vmess-plain", p, map[string]any{"protocol": "vmess"}, "mux")
}

func TestMihomoVMessXUDPLiveRefresh(t *testing.T) {
	const oldURI = "vmess://00000000-0000-4000-8000-000000000357@127.0.0.1:39180?encryption=auto&security=none&type=tcp#Carrier"
	const body = `proxies:
  - name: Carrier
    type: vmess
    server: 127.0.0.1
    port: 39180
    uuid: 00000000-0000-4000-8000-000000000357
    alterId: 0
    cipher: auto
    network: tcp
    udp: true
    packet-encoding: xudp
`
	testMihomoEncoderLiveRefresh(t, oldURI, body, func(r servers.Record) bool {
		out, err := servers.Outbound(r)
		return err == nil && out["mux"] == nil
	}, func(r servers.Record) bool {
		out, err := servers.Outbound(r)
		udp443, _ := clashMapped357At(out, "mux.xudpProxyUDP443")
		tcpMux, _ := clashMapped357At(out, "mux.concurrency")
		return err == nil && udp443 == "allow" && jsonEqual(tcpMux, -1)
	})
}

func TestMihomoVMessGRPCXUDPLiveRefresh(t *testing.T) {
	const oldURI = "vmess://00000000-0000-4000-8000-000000000357@127.0.0.1:39180?encryption=auto&security=none&type=grpc#Carrier"
	const body = `proxies:
  - name: Carrier
    type: vmess
    server: 127.0.0.1
    port: 39180
    uuid: 00000000-0000-4000-8000-000000000357
    alterId: 0
    cipher: auto
    network: grpc
    udp: true
    packet-encoding: xudp
`
	testMihomoEncoderLiveRefresh(t, oldURI, body, func(r servers.Record) bool {
		out, err := servers.Outbound(r)
		service, _ := clashMapped357At(out, "streamSettings.grpcSettings.serviceName")
		return err == nil && out["mux"] == nil && (service == nil || service == "")
	}, func(r servers.Record) bool {
		out, err := servers.Outbound(r)
		service, _ := clashMapped357At(out, "streamSettings.grpcSettings.serviceName")
		udp443, _ := clashMapped357At(out, "mux.xudpProxyUDP443")
		return err == nil && service == "GunService" && udp443 == "allow"
	})
}

func TestMihomoVMessRealityXUDP(t *testing.T) {
	const public = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
	for _, spec := range []struct{ network, carrier, service, outputService string }{
		{network: "tcp", carrier: "raw"},
		{network: "grpc", carrier: "grpc", service: "codec/branch", outputService: "/codec/branch/Tun"},
	} {
		t.Run(spec.carrier, func(t *testing.T) {
			p := clashMapped357Base("vmess")
			p["network"], p["tls"], p["udp"], p["xudp"] = spec.network, true, true, true
			p["ip-version"], p["servername"], p["client-fingerprint"] = "ipv4", "tls.fixture.test", "chrome"
			p["reality-opts"] = map[string]any{"public-key": public, "short-id": "0102030405060708", "support-x25519mlkem768": true}
			want := map[string]any{
				"streamSettings.network":                     spec.carrier,
				"streamSettings.security":                    "reality",
				"streamSettings.realitySettings.fingerprint": "hellochrome_133",
				"streamSettings.realitySettings.publicKey":   public,
				"streamSettings.realitySettings.shortId":     "0102030405060708",
				"mux.concurrency":                            -1,
				"mux.xudpProxyUDP443":                        "allow",
			}
			if spec.service != "" {
				p["grpc-opts"] = map[string]any{"grpc-service-name": spec.service}
				want["streamSettings.grpcSettings.serviceName"] = spec.outputService
			}
			testMihomoCompatibleConfig(t, spec.carrier, p, want, "streamSettings.tlsSettings")
		})
	}
}

func TestMihomoVMessRealityXUDPBoundaries(t *testing.T) {
	const public = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
	for _, network := range []string{"tcp", "grpc"} {
		for _, spec := range []struct {
			name   string
			hybrid any
		}{
			{"classical", false},
			{"unspecified", nil},
		} {
			t.Run(network+"/"+spec.name, func(t *testing.T) {
				p := clashMapped357Base("vmess")
				p["network"], p["tls"], p["udp"], p["xudp"] = network, true, true, true
				p["ip-version"], p["servername"], p["client-fingerprint"] = "ipv4", "tls.fixture.test", "chrome"
				reality := map[string]any{"public-key": public}
				if spec.hybrid != nil {
					reality["support-x25519mlkem768"] = spec.hybrid
				}
				p["reality-opts"] = reality
				clashEquivalent357Unavailable(t, p)
			})
		}
	}
}

func TestMihomoVMessRealityAddressFamily(t *testing.T) {
	for _, network := range []string{"tcp", "grpc"} {
		for _, spec := range []struct {
			name, server, family string
			available            bool
		}{
			{"ipv4-prefer-ipv4", "192.0.2.1", "ipv4-prefer", true},
			{"ipv6-prefer-ipv4", "192.0.2.1", "ipv6-prefer", true},
			{"ipv4-prefer-ipv6", "2001:db8::1", "ipv4-prefer", true},
			{"ipv6-prefer-ipv6", "2001:db8::1", "ipv6-prefer", true},
			{"strict-ipv6-on-ipv4", "192.0.2.1", "ipv6", false},
			{"strict-ipv4-on-ipv6", "2001:db8::1", "ipv4", false},
			{"ipv4-prefer-on-name", "tls.fixture.test", "ipv4-prefer", true},
			{"ipv6-prefer-on-name", "tls.fixture.test", "ipv6-prefer", true},
			{"dual-on-name", "tls.fixture.test", "dual", false},
		} {
			t.Run(network+"/"+spec.name, func(t *testing.T) {
				p := clashMapped357Base("vmess")
				p["server"], p["network"], p["ip-version"] = spec.server, network, spec.family
				p["tls"], p["udp"], p["xudp"] = true, true, true
				p["servername"], p["client-fingerprint"] = "tls.fixture.test", "chrome"
				p["reality-opts"] = map[string]any{
					"public-key": "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA", "support-x25519mlkem768": true,
				}
				if !spec.available {
					clashEquivalent357Unavailable(t, p)
					return
				}
				testMihomoCompatibleConfig(t, spec.name, p, map[string]any{
					"streamSettings.sockopt.domainStrategy":               "ForceIP",
					"streamSettings.sockopt.happyEyeballs.prioritizeIPv6": spec.family == "ipv6-prefer",
					"streamSettings.realitySettings.fingerprint":          "hellochrome_133",
					"mux.xudpProxyUDP443":                                 "allow",
				})
			})
		}
	}
}

func TestXHTTPSplitNamedPreferenceWarning(t *testing.T) {
	const warning = "XHTTP с предпочтением IPv4 или IPv6."
	for _, spec := range []struct {
		name, upload, download, policy string
		warn                           bool
	}{
		{"named IPv4 preference", "up.fixture.test", "down.fixture.test", "ipv4-prefer", true},
		{"named IPv6 preference", "up.fixture.test", "down.fixture.test", "ipv6-prefer", true},
		{"numeric download", "up.fixture.test", "192.0.2.1", "ipv4-prefer", false},
		{"strict IPv4", "up.fixture.test", "down.fixture.test", "ipv4", false},
		{"single endpoint", "up.fixture.test", "", "ipv4-prefer", false},
	} {
		t.Run(spec.name, func(t *testing.T) {
			node := clashMapped357Base("vless")
			node["server"], node["network"], node["ip-version"] = spec.upload, "xhttp", spec.policy
			node["tls"], node["udp"], node["packet-encoding"] = true, true, "xudp"
			node["servername"], node["alpn"] = "tls.fixture.test", []any{"h2"}
			options := map[string]any{"path": "/owned", "mode": "packet-up", "host": "tls.fixture.test"}
			if spec.download != "" {
				options["download-settings"] = map[string]any{"server": spec.download, "port": 8443}
			}
			node["xhttp-opts"] = options
			record, stage := clashFull357Record(t, node)
			expected := 0
			if spec.warn {
				expected = 1
			}
			if observed := strings.Count(strings.Join(stage.Warnings, "\n"), warning); observed != expected {
				t.Fatalf("preference warning count: got %d, want %d", observed, expected)
			}
			if !spec.warn {
				return
			}
			outbound, err := servers.Outbound(record)
			if err != nil {
				t.Fatal(err)
			}
			const upload = "streamSettings"
			const download = upload + ".xhttpSettings.extra.downloadSettings"
			for path, want := range map[string]any{
				upload + ".sockopt.domainStrategy":                 "ForceIP",
				upload + ".sockopt.happyEyeballs.prioritizeIPv6":   spec.policy == "ipv6-prefer",
				download + ".address":                              spec.download,
				download + ".sockopt.domainStrategy":               "ForceIP",
				download + ".sockopt.happyEyeballs.prioritizeIPv6": spec.policy == "ipv6-prefer",
				"mux.xudpProxyUDP443":                              "allow",
			} {
				if got, _ := clashMapped357At(outbound, path); !jsonEqual(got, want) {
					t.Errorf("generated outbound lost %s", path)
				}
			}
			key, err := servers.CanonicalKey(record)
			if err != nil {
				t.Fatal(err)
			}
			record["importWarnings"] = []any{warning}
			withWarning, err := servers.Outbound(record)
			if err != nil || !jsonEqual(withWarning, outbound) {
				t.Fatal("stored warning affected the connection settings")
			}
			newKey, err := servers.CanonicalKey(record)
			if err != nil || newKey != key {
				t.Fatal("stored warning affected the connection identity")
			}
		})
	}
}

func TestVMessNamedPreferenceWarning(t *testing.T) {
	const warning = "Доменный VMess REALITY с предпочтением IPv4 или IPv6."
	for _, spec := range []struct {
		name, host, network, policy string
		warn                        bool
	}{
		{"named IPv4 preference RAW", "edge.example.test", "tcp", "ipv4-prefer", true},
		{"named IPv6 preference gRPC", "edge.example.test", "grpc", "ipv6-prefer", true},
		{"numeric IPv6 gRPC", "2001:db8::1", "grpc", "ipv6-prefer", false},
		{"named strict IPv4 RAW", "edge.example.test", "tcp", "ipv4", false},
	} {
		t.Run(spec.name, func(t *testing.T) {
			node := clashMapped357Base("vmess")
			node["server"], node["network"], node["ip-version"] = spec.host, spec.network, spec.policy
			node["tls"], node["udp"], node["packet-encoding"] = true, true, "xudp"
			node["servername"], node["client-fingerprint"] = "edge.example.test", "chrome"
			node["reality-opts"] = map[string]any{
				"public-key": "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA", "support-x25519mlkem768": true,
			}
			record, stage := clashFull357Record(t, node)
			expected := 0
			if spec.warn {
				expected = 1
			}
			if observed := strings.Count(strings.Join(stage.Warnings, "\n"), warning); observed != expected {
				t.Fatalf("preference warning count: got %d, want %d", observed, expected)
			}
			if !spec.warn {
				return
			}
			outbound, err := servers.Outbound(record)
			if err != nil {
				t.Fatal(err)
			}
			for path, want := range map[string]any{
				"streamSettings.sockopt.domainStrategy":               "ForceIP",
				"streamSettings.sockopt.happyEyeballs.prioritizeIPv6": spec.policy == "ipv6-prefer",
				"streamSettings.realitySettings.fingerprint":          "hellochrome_133",
				"mux.xudpProxyUDP443":                                 "allow",
			} {
				if got, _ := clashMapped357At(outbound, path); !jsonEqual(got, want) {
					t.Errorf("generated outbound lost %s", path)
				}
			}
			key, err := servers.CanonicalKey(record)
			if err != nil {
				t.Fatal(err)
			}
			record["importWarnings"] = []any{warning}
			withWarning, err := servers.Outbound(record)
			if err != nil || !jsonEqual(withWarning, outbound) {
				t.Fatal("stored warning affected the connection settings")
			}
			newKey, err := servers.CanonicalKey(record)
			if err != nil || newKey != key {
				t.Fatal("stored warning affected the connection identity")
			}
		})
	}
}

func TestMihomoVMessRealityXUDPLiveRefresh(t *testing.T) {
	const oldURI = "vmess://00000000-0000-4000-8000-000000000357@edge.fixture.test:39180?encryption=auto&security=reality&type=grpc&sni=tls.fixture.test&fp=chrome&pbk=AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA&sid=0102#Carrier"
	const body = `proxies:
  - name: Carrier
    type: vmess
    server: edge.fixture.test
    port: 39180
    uuid: 00000000-0000-4000-8000-000000000357
    alterId: 0
    cipher: auto
    network: grpc
    tls: true
    udp: true
    ip-version: ipv6-prefer
    servername: tls.fixture.test
    client-fingerprint: chrome
    xudp: true
    reality-opts:
      public-key: AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
      short-id: "0102"
      support-x25519mlkem768: true
`
	testMihomoEncoderLiveRefresh(t, oldURI, body, func(r servers.Record) bool {
		out, err := servers.Outbound(r)
		fp, _ := clashMapped357At(out, "streamSettings.realitySettings.fingerprint")
		return err == nil && fp == "chrome" && out["mux"] == nil
	}, func(r servers.Record) bool {
		out, err := servers.Outbound(r)
		fp, _ := clashMapped357At(out, "streamSettings.realitySettings.fingerprint")
		service, _ := clashMapped357At(out, "streamSettings.grpcSettings.serviceName")
		udp443, _ := clashMapped357At(out, "mux.xudpProxyUDP443")
		prefV6, _ := clashMapped357At(out, "streamSettings.sockopt.happyEyeballs.prioritizeIPv6")
		return err == nil && fp == "hellochrome_133" && service == "GunService" && udp443 == "allow" && prefV6 == true
	})
}

func TestMihomoConflictingLiteralFamilyKeepsActiveSubscriptionServer(t *testing.T) {
	const body = `proxies:
  - name: Current
    type: vless
    server: 192.0.2.1
    port: 39180
    uuid: 00000000-0000-4000-8000-000000000357
    network: ws
    udp: true
    ip-version: ipv4
    ws-opts: {path: /compat}
`
	testMihomoConflictingLiteralFamilyRefresh(t, body, 1, 1)
}

func TestMihomoHY2ConflictingLiteralFamilyKeepsActiveSubscriptionServer(t *testing.T) {
	const body = `proxies:
  - name: Current
    type: hysteria2
    server: 192.0.2.1
    port: 39180
    password: test-only
    sni: peer.example.test
    udp: true
    ip-version: ipv4
`
	for _, host := range []string{"192.0.2.1", "::ffff:192.0.2.1"} {
		t.Run(host, func(t *testing.T) {
			testMihomoConflictingLiteralFamilyRefresh(t, strings.Replace(body, "192.0.2.1", host, 1), 0, 2)
		})
	}
}

func TestMihomoTrojanConflictingLiteralFamilyKeepsActiveSubscriptionServer(t *testing.T) {
	const body = `proxies:
  - name: Current
    type: trojan
    server: 192.0.2.1
    port: 39180
    password: test-only
    sni: peer.example.test
    udp: true
    ip-version: ipv4
`
	for _, host := range []string{"192.0.2.1", "::ffff:192.0.2.1"} {
		t.Run(host, func(t *testing.T) {
			testMihomoConflictingLiteralFamilyRefresh(t, strings.Replace(body, "192.0.2.1", host, 1), 0, 2)
		})
	}
}

func TestMihomoTrojanLiteralIPPreference(t *testing.T) {
	for _, host := range []string{"192.0.2.1", "2001:db8::1", "::ffff:192.0.2.1"} {
		t.Run(host, func(t *testing.T) {
			p := clashMapped357Base("trojan")
			p["server"], p["sni"], p["udp"], p["tfo"] = host, "peer.example.test", true, false
			original, _ := clashFull357Record(t, p)
			expected, err := servers.Outbound(original)
			if err != nil {
				t.Fatal(err)
			}
			for _, policy := range []string{"ipv4-prefer", "ipv6-prefer"} {
				p["ip-version"] = policy
				current := clashMapped357Roundtrip(t, p, nil)
				got, err := servers.Outbound(current)
				if err != nil || !jsonEqual(got, expected) {
					t.Fatalf("%s changed the fixed Trojan outbound: %v", policy, err)
				}
				old := servers.Record{
					"schemaVersion": 2, "id": "manual-legacy-trojan-preference", "name": p["name"],
					"protocol": "trojan", "network": "unavailable", "security": "none",
					"address": host, "port": p["port"], "source": map[string]any{"type": "manual"},
					"importProfile": map[string]any{"format": "clash", "sourceCommit": clashschema.SourceCommit, "node": p},
				}
				raw, err := servers.Marshal(old)
				if err != nil {
					t.Fatal(err)
				}
				restored, err := servers.DecodeBackupRecord(raw, old["id"].(string))
				if err != nil || !jsonEqual(restored, old) {
					t.Fatalf("%s changed an unavailable Trojan backup: %v", policy, err)
				}
				if out, err := servers.Outbound(restored); out != nil || err == nil {
					t.Fatal("restoring an unavailable Trojan profile activated it")
				}
			}
		})
	}
	p := clashMapped357Base("trojan")
	p["udp"], p["ip-version"] = true, "ipv6-prefer"
	clashEquivalent357Unavailable(t, p)
}

func TestMihomoTrojanDomainDualWarning(t *testing.T) {
	const prefix = "Trojan с доменом и ip-version=dual."
	for _, spec := range []struct {
		name, host, policy, strategy string
		warn                         bool
	}{
		{"named dual", "edge.example.test", "dual", "ForceIP", true},
		{"named omitted", "edge.example.test", "", "", false},
		{"named strict", "edge.example.test", "ipv6", "ForceIPv6", false},
		{"IPv4 dual", "192.0.2.1", "dual", "ForceIP", false},
		{"IPv6 dual", "2001:db8::1", "dual", "ForceIP", false},
		{"mapped dual", "::ffff:192.0.2.1", "dual", "ForceIP", false},
	} {
		t.Run(spec.name, func(t *testing.T) {
			p := clashMapped357Base("trojan")
			p["server"], p["sni"], p["udp"] = spec.host, "peer.example.test", true
			if spec.policy != "" {
				p["ip-version"] = spec.policy
			}
			record, staged := clashFull357Record(t, p)
			outbound, err := servers.Outbound(record)
			if err != nil {
				t.Fatal(err)
			}
			actual, exists := clashMapped357At(outbound, "streamSettings.sockopt.domainStrategy")
			if exists != (spec.strategy != "") || exists && actual != spec.strategy {
				t.Fatalf("unexpected Xray address strategy: %v", actual)
			}
			text := strings.Join(staged.Warnings, "\n")
			if strings.Contains(text, prefix) != spec.warn {
				t.Fatalf("unexpected subscription diagnostic: %s", text)
			}
			raw, err := servers.Marshal(record)
			if err != nil {
				t.Fatal(err)
			}
			restored, err := servers.DecodeBackupRecord(raw, record["id"].(string))
			if err != nil {
				t.Fatal(err)
			}
			if !jsonEqual(restored["importWarnings"], record["importWarnings"]) {
				t.Fatal("backup changed the Trojan import diagnostics")
			}
			restoredOutbound, err := servers.Outbound(restored)
			if err != nil || !jsonEqual(restoredOutbound, outbound) {
				t.Fatalf("backup changed the Trojan runtime configuration: %v", err)
			}
		})
	}
}

func TestMihomoTrojanStrictDomainOrder(t *testing.T) {
	for _, spec := range []struct {
		name, host, policy, strategy string
		options                      map[string]any
		ordered                      bool
	}{
		{"raw IPv4", "edge.example.test", "ipv4", "ForceIPv4", nil, true},
		{"raw IPv6", "edge.example.test", "ipv6", "ForceIPv6", map[string]any{"udp": true}, true},
		{"WebSocket", "edge.example.test", "ipv4", "ForceIPv4", map[string]any{"network": "ws"}, true},
		{"HTTPUpgrade", "edge.example.test", "ipv6", "ForceIPv6", map[string]any{
			"network": "ws", "ws-opts": map[string]any{"path": "/ready", "v2ray-http-upgrade": true},
		}, true},
		{"gRPC", "edge.example.test", "ipv6", "ForceIPv6", map[string]any{
			"network": "grpc", "grpc-opts": map[string]any{"grpc-service-name": "Ready"},
		}, true},
		{"numeric IPv4", "192.0.2.1", "ipv4", "ForceIPv4", nil, false},
		{"numeric IPv6", "2001:db8::1", "ipv6", "ForceIPv6", nil, false},
		{"mapped IPv4", "::ffff:192.0.2.1", "ipv4", "ForceIPv4", nil, false},
		{"socket flags off", "edge.example.test", "ipv4", "ForceIPv4", map[string]any{"tfo": false, "mptcp": false}, true},
		{"MPTCP", "edge.example.test", "ipv6", "ForceIPv6", map[string]any{"mptcp": true}, true},
		{"MPTCP with Fast Open off", "edge.example.test", "ipv4", "ForceIPv4", map[string]any{"mptcp": true, "tfo": false}, true},
		{"Fast Open", "edge.example.test", "ipv4", "ForceIPv4", map[string]any{"tfo": true}, false},
		{"Fast Open with MPTCP", "edge.example.test", "ipv6", "ForceIPv6", map[string]any{"tfo": true, "mptcp": true}, false},
		{"explicit dual", "edge.example.test", "dual", "ForceIP", nil, false},
	} {
		t.Run(spec.name, func(t *testing.T) {
			p := clashMapped357Base("trojan")
			p["server"], p["sni"], p["ip-version"] = spec.host, "peer.example.test", spec.policy
			for key, value := range spec.options {
				p[key] = value
			}
			want := map[string]any{"streamSettings.sockopt.domainStrategy": spec.strategy}
			if fastOpen, hasFastOpen := p["tfo"]; hasFastOpen {
				want["streamSettings.sockopt.tcpFastOpen"] = fastOpen
			}
			if mptcp, hasMPTCP := p["mptcp"]; hasMPTCP {
				want["streamSettings.sockopt.tcpMptcp"] = mptcp
			}
			if spec.ordered {
				want["streamSettings.sockopt.happyEyeballs"] = map[string]any{
					"tryDelayMs": 1, "interleave": 1, "maxConcurrentTry": 1,
				}
			}
			record := clashMapped357Roundtrip(t, p, want)
			outbound, err := servers.Outbound(record)
			if err != nil {
				t.Fatal(err)
			}
			if _, present := clashMapped357At(outbound, "streamSettings.sockopt.happyEyeballs"); present != spec.ordered {
				t.Fatalf("unexpected sequential address policy: %t", present)
			}
		})
	}
}

func TestMihomoTrojanRealityStrictDomainOrder(t *testing.T) {
	for _, spec := range []struct {
		name, network, host, policy string
		hybrid, tfo, mptcp, ordered bool
	}{
		{name: "RAW IPv4", host: "edge.example.test", policy: "ipv4", hybrid: true, ordered: true},
		{name: "gRPC IPv6", network: "grpc", host: "edge.example.test", policy: "ipv6", hybrid: true, ordered: true},
		{name: "legacy profile", host: "edge.example.test", policy: "ipv4"},
		{name: "Fast Open", host: "edge.example.test", policy: "ipv4", hybrid: true, tfo: true},
		{name: "MPTCP IPv4 RAW", host: "edge.example.test", policy: "ipv4", hybrid: true, mptcp: true, ordered: true},
		{name: "MPTCP IPv6 gRPC", network: "grpc", host: "edge.example.test", policy: "ipv6", hybrid: true, mptcp: true, ordered: true},
		{name: "MPTCP with Fast Open", network: "grpc", host: "edge.example.test", policy: "ipv6", hybrid: true, mptcp: true, tfo: true},
		{name: "numeric address", host: "192.0.2.1", policy: "ipv4", hybrid: true},
	} {
		t.Run(spec.name, func(t *testing.T) {
			p := clashMapped357Base("trojan")
			p["server"], p["sni"], p["ip-version"] = spec.host, "peer.example.test", spec.policy
			p["udp"], p["client-fingerprint"] = true, "chrome"
			p["tfo"], p["mptcp"] = spec.tfo, spec.mptcp
			p["reality-opts"] = map[string]any{
				"public-key": "AQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQE", "short-id": "0102030405060708",
				"support-x25519mlkem768": spec.hybrid,
			}
			if spec.network == "grpc" {
				p["network"], p["grpc-opts"] = "grpc", map[string]any{"grpc-service-name": "Ready"}
			}
			want := map[string]any{
				"streamSettings.security":                    "reality",
				"streamSettings.realitySettings.fingerprint": "chrome",
				"streamSettings.sockopt.domainStrategy":      "ForceIPv" + strings.TrimPrefix(spec.policy, "ipv"),
				"streamSettings.sockopt.tcpFastOpen":         spec.tfo,
				"streamSettings.sockopt.tcpMptcp":            spec.mptcp,
			}
			if spec.ordered {
				want["streamSettings.realitySettings.fingerprint"] = "hellochrome_133"
				want["streamSettings.sockopt.happyEyeballs"] = map[string]any{
					"tryDelayMs": 1, "interleave": 1, "maxConcurrentTry": 1,
				}
			}
			record := clashMapped357Roundtrip(t, p, want)
			outbound, err := servers.Outbound(record)
			if err != nil {
				t.Fatal(err)
			}
			if _, present := clashMapped357At(outbound, "streamSettings.sockopt.happyEyeballs"); present != spec.ordered {
				t.Fatalf("unexpected sequential address policy: %t", present)
			}
		})
	}
}

func testMihomoConflictingLiteralFamilyRefresh(t *testing.T, body string, rejected, added float64) {
	t.Helper()
	e := newEnv(t)
	p := newProvider(t, body)
	id := e.create(t, p.URL+"/s", "")
	refresh := func(nonce, status string) {
		t.Helper()
		resp := call(t, "POST", "/api/subscriptions/refresh.cgi", `{"id":"`+id+`","nonce":"`+nonce+`"}`, queueHeaders())
		if resp.Status != 202 {
			t.Fatal(resp.Raw)
		}
		stop := e.startWorker()
		defer stop()
		waitFor(t, "subscription update", func() bool {
			request, _ := e.d.Queue.Request("q-" + nonce)
			return request.State == "completed" || request.State == "failed"
		})
		waitFor(t, "subscription fence", func() bool { return !e.d.Lock.Busy() })
		request, _ := e.d.Queue.Request("q-" + nonce)
		if rec := e.record(t, id); request.State != "completed" || rec["lastUpdateStatus"] != status {
			t.Fatalf("expected subscription status %s, got %v: %v", status, rec["lastUpdateStatus"], rec["lastUpdateResult"])
		}
	}
	refresh(strings.Repeat("aa", 16), "success")
	ids := liveIDs(t, e)
	if len(ids) != 1 {
		t.Fatalf("expected one active candidate, got %v", ids)
	}
	activeID := ids[0]
	if err := e.s.writeActive(activeID); err != nil {
		t.Fatal(err)
	}
	path := servers.RecordPath(e.d, activeID)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	p.set(strings.Replace(body, "ip-version: ipv4", "ip-version: ipv6", 1) + `  - name: Other
    type: vless
    server: 192.0.2.2
    port: 39180
    uuid: 00000000-0000-4000-8000-000000000358
    udp: true
`)
	refresh(strings.Repeat("bb", 16), "partial")
	result := e.record(t, id)["lastUpdateResult"].(map[string]any)
	if result["deletionPolicy"] != "retain-unmatched" || !numIs(result["rejected"], rejected) || !numIs(result["retained"], 1) ||
		!numIs(result["added"], added) || !strings.Contains(jqRaw(result["warnings"]), "ip-version") {
		t.Fatalf("conflicting family was not reported as a partial update: %v", result)
	}
	after, err := os.ReadFile(path)
	if err != nil || servers.ActiveID(e.d) != activeID || !bytes.Equal(before, after) {
		t.Fatalf("conflicting family changed the active server: %v", err)
	}
}

func TestMihomoCompatibleIPPreference(t *testing.T) {
	for _, transport := range []string{"tcp", "ws"} {
		for _, preference := range []string{"ipv4-prefer", "ipv6-prefer"} {
			t.Run(transport+"/"+preference, func(t *testing.T) {
				p := mihomoCompatibleVLESS(transport)
				p["server"] = "broray-edge.fixture.test"
				p["ip-version"], p["tfo"] = preference, false
				want := map[string]any{
					"streamSettings.sockopt.domainStrategy":                 "ForceIP",
					"streamSettings.sockopt.tcpFastOpen":                    false,
					"streamSettings.sockopt.happyEyeballs.tryDelayMs":       300,
					"streamSettings.sockopt.happyEyeballs.prioritizeIPv6":   preference == "ipv6-prefer",
					"streamSettings.sockopt.happyEyeballs.interleave":       1,
					"streamSettings.sockopt.happyEyeballs.maxConcurrentTry": 2,
				}
				clashEquivalent357Run(t, p, want, func(p map[string]any) { p["ip-version"] = "dual" })
				testMihomoCompatibleConfig(t, "family-"+preference+"-"+transport, p, want, "mux")
				p["packet-encoding"] = "xudp"
				want["mux.concurrency"] = -1
				testMihomoCompatibleConfig(t, "combined-"+preference+"-"+transport, p, want)
			})
		}
	}
}

func TestVLESSNamedPreferenceWarning(t *testing.T) {
	const warning = "При нескольких IP-адресах в DNS Xray может выбрать другое семейство, чем Mihomo."
	for _, spec := range []struct {
		name, host, policy string
		warn               bool
	}{
		{"named IPv4 preference", "edge.example.test", "ipv4-prefer", true},
		{"named IPv6 preference", "edge.example.test", "ipv6-prefer", true},
		{"numeric IPv4", "192.0.2.1", "ipv4-prefer", false},
		{"numeric IPv6", "2001:db8::1", "ipv6-prefer", false},
		{"strict IPv6", "edge.example.test", "ipv6", false},
		{"named dual", "edge.example.test", "dual", false},
	} {
		t.Run(spec.name, func(t *testing.T) {
			node := mihomoCompatibleVLESS("tcp")
			node["server"], node["ip-version"] = spec.host, spec.policy
			record, stage := clashFull357Record(t, node)
			expected := 0
			if spec.warn {
				expected = 1
			}
			if observed := strings.Count(strings.Join(stage.Warnings, "\n"), warning); observed != expected {
				t.Fatalf("preference warning count: got %d, want %d", observed, expected)
			}
			if !spec.warn {
				return
			}
			legacy, err := servers.Outbound(record)
			if err != nil {
				t.Fatal(err)
			}
			strategy, _ := clashMapped357At(legacy, "streamSettings.sockopt.domainStrategy")
			preferIPv6, _ := clashMapped357At(legacy, "streamSettings.sockopt.happyEyeballs.prioritizeIPv6")
			if strategy != "ForceIP" || preferIPv6 != (spec.policy == "ipv6-prefer") {
				t.Fatal("generated outbound lost the preferred DNS family")
			}
			legacyKey, err := servers.CanonicalKey(record)
			if err != nil {
				t.Fatal(err)
			}
			record["importWarnings"] = []any{warning}
			withWarning, err := servers.Outbound(record)
			if err != nil || !jsonEqual(withWarning, legacy) {
				t.Fatal("stored warning affected the connection settings")
			}
			newKey, err := servers.CanonicalKey(record)
			if err != nil || newKey != legacyKey {
				t.Fatal("stored warning affected the connection identity")
			}
		})
	}
}

func TestMihomoCompatibleXHTTPXUDP(t *testing.T) {
	for _, mode := range []string{"auto", "stream-one", "stream-up", "packet-up"} {
		t.Run(mode, func(t *testing.T) {
			p := mihomoCompatibleVLESS("xhttp")
			p["xhttp-opts"] = map[string]any{"path": "/synthetic-xhttp", "mode": mode}
			p["packet-encoding"] = "xudp"
			want := map[string]any{
				"mux.enabled": true, "mux.concurrency": -1, "mux.xudpConcurrency": 16, "mux.xudpProxyUDP443": "allow",
				"streamSettings.xhttpSettings.mode": mode,
			}
			clashEquivalent357Run(t, p, want, func(p map[string]any) {
				delete(p, "packet-encoding")
				delete(p, "udp")
			})
			testMihomoCompatibleConfig(t, "xudp-xhttp-"+mode, p, want)
			delete(p, "packet-encoding")
			testMihomoCompatibleConfig(t, "default-xudp-xhttp-"+mode, p, want)
			p["server"] = "named.fixture.test"
			testMihomoCompatibleConfig(t, "named-xhttp-default-"+mode, p, nil, "mux")
		})
	}
}

func TestMihomoXHTTPNamedStrictXUDP(t *testing.T) {
	for family, strategy := range map[string]string{"ipv4": "ForceIPv4", "ipv6": "ForceIPv6"} {
		t.Run(family, func(t *testing.T) {
			p := mihomoCompatibleVLESS("xhttp")
			p["server"], p["ip-version"], p["tls"] = "upload.fixture.test", family, true
			p["alpn"] = []any{"h2", "http/1.1"}
			p["xhttp-opts"] = map[string]any{"path": "/xhttp/", "mode": "packet-up", "download-settings": map[string]any{
				"server": "download.fixture.test", "port": 39182,
			}}
			socket := map[string]any{"domainStrategy": strategy, "happyEyeballs": map[string]any{
				"tryDelayMs": 1, "interleave": 1, "maxConcurrentTry": 1,
			}}
			want := map[string]any{
				"mux.xudpProxyUDP443":    "allow",
				"streamSettings.sockopt": socket,
				"streamSettings.xhttpSettings.extra.downloadSettings.sockopt": socket,
			}
			testMihomoCompatibleConfig(t, "strict-xhttp-default-"+family, p, want)
			p["packet-encoding"] = "xudp"
			testMihomoCompatibleConfig(t, "strict-xhttp-explicit-"+family, p, want)
			delete(p, "packet-encoding")
			p["alpn"] = []any{"h3"}
			testMihomoCompatibleConfig(t, "strict-xhttp-h3-"+family, p,
				map[string]any{"streamSettings.sockopt.domainStrategy": strategy}, "mux", "streamSettings.sockopt.happyEyeballs")
		})
	}
}

func TestMihomoXHTTPMixedStrictXUDP(t *testing.T) {
	const download = "streamSettings.xhttpSettings.extra.downloadSettings."
	for family, literal := range map[string]string{"ipv4": "127.0.0.1", "ipv6": "::1"} {
		t.Run(family, func(t *testing.T) {
			p := mihomoCompatibleVLESS("xhttp")
			p["server"], p["ip-version"], p["tls"] = "edge.fixture.test", family, true
			p["alpn"] = []any{"h2"}
			down := map[string]any{"server": literal, "port": 39182, "alpn": []any{"h2", "http/1.1"}}
			p["xhttp-opts"] = map[string]any{"mode": "packet-up", "path": "/xhttp/", "download-settings": down}
			want := map[string]any{
				"mux.xudpProxyUDP443": "allow",
				"streamSettings.sockopt.happyEyeballs.maxConcurrentTry": 1,
				download + "sockopt.happyEyeballs.maxConcurrentTry":     1,
				download + "tlsSettings.alpn":                           []any{"h2", "http/1.1"},
			}
			testMihomoCompatibleConfig(t, "mixed-xhttp-name-up-"+family, p, want)
			p["server"], down["server"] = literal, "edge.fixture.test"
			testMihomoCompatibleConfig(t, "mixed-xhttp-name-down-"+family, p, want)
			delete(p, "ip-version")
			testMihomoCompatibleConfig(t, "mixed-xhttp-unset-family-"+family, p, nil, "mux", download+"sockopt")
		})
	}
}

func TestXHTTPBrowserNamedPreferenceRetainsActive(t *testing.T) {
	e := newEnv(t)
	preferred := map[string]any{
		"name": "current", "type": "vless", "server": "up.fixture.test", "port": 443,
		"uuid": "00000000-0000-4000-8000-000000000357", "network": "xhttp",
		"udp": true, "tls": true, "servername": "tls.fixture.test", "alpn": []any{"h2"},
		"client-fingerprint": "chrome", "ip-version": "ipv4", "packet-encoding": "xudp",
		"xhttp-opts": map[string]any{"path": "/owned", "mode": "packet-up", "host": "tls.fixture.test",
			"download-settings": map[string]any{"server": "down.fixture.test", "port": 443, "client-fingerprint": "firefox"}},
	}
	doc := func(proxies ...map[string]any) string {
		t.Helper()
		data, err := json.Marshal(map[string]any{"proxies": proxies})
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	provider := newProvider(t, doc(preferred))
	id := e.create(t, provider.URL+"/s", "")
	refresh := func(nonce string) map[string]any {
		t.Helper()
		resp := call(t, "POST", "/api/subscriptions/refresh.cgi", `{"id":"`+id+`","nonce":"`+nonce+`"}`, queueHeaders())
		if resp.Status != 202 {
			t.Fatal(resp.Raw)
		}
		stop := e.startWorker()
		defer stop()
		waitFor(t, "subscription update", func() bool {
			request, _ := e.d.Queue.Request("q-" + nonce)
			return request.State == "completed" || request.State == "failed"
		})
		waitFor(t, "subscription fence", func() bool { return !e.d.Lock.Busy() })
		request, _ := e.d.Queue.Request("q-" + nonce)
		if request.State != "completed" {
			t.Fatalf("subscription refresh ended in %s", request.State)
		}
		return e.record(t, id)
	}
	initial := refresh(strings.Repeat("a3", 16))
	if initial["lastUpdateStatus"] != "success" {
		t.Fatalf("strict initial import: %v", initial["lastUpdateResult"])
	}
	ids := liveIDs(t, e)
	if len(ids) != 1 {
		t.Fatalf("strict initial import added %d records", len(ids))
	}
	activeID := ids[0]
	if err := e.s.writeActive(activeID); err != nil {
		t.Fatal(err)
	}
	path := servers.RecordPath(e.d, activeID)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	preferred["ip-version"] = "ipv4-prefer"
	other := map[string]any{"name": "other", "type": "vless", "server": "192.0.2.2", "port": 443,
		"uuid": "00000000-0000-4000-8000-000000000358"}
	provider.set(doc(preferred, other))
	updated := refresh(strings.Repeat("b4", 16))
	result := updated["lastUpdateResult"].(map[string]any)
	after, err := os.ReadFile(path)
	preserved := err == nil && bytes.Equal(before, after)
	sameActive := servers.ActiveID(e.d) == activeID
	status := updated["lastUpdateStatus"]
	t.Logf("BROWSER_PREFERRED_REFRESH status=%v policy=%v added=%v retained=%v removed=%v originalBytes=%t activeID=%t",
		status, result["deletionPolicy"], result["added"], result["retained"], result["removed"], preserved, sameActive)
	if status != "partial" || result["deletionPolicy"] != "retain-unmatched" ||
		!numIs(result["retained"], 1) || !numIs(result["removed"], 0) || !preserved || !sameActive {
		t.Fatal("unsupported preferred XHTTP must preserve the previous usable active source in a partial refresh")
	}
	if !numIs(result["added"], 2) || !strings.Contains(jqRaw(result["warnings"]), "по-разному выбирают адрес") {
		t.Fatal("partial refresh must keep the new records and explain the address preference")
	}
	var available, unavailable int
	for _, currentID := range liveIDs(t, e) {
		if currentID == activeID {
			continue
		}
		raw, err := os.ReadFile(servers.RecordPath(e.d, currentID))
		if err != nil {
			t.Fatal(err)
		}
		var record servers.Record
		if err := json.Unmarshal(raw, &record); err != nil {
			t.Fatal(err)
		}
		if record["network"] == "unavailable" {
			unavailable++
		} else if _, err := servers.Outbound(record); err == nil {
			available++
		}
	}
	if available != 1 || unavailable != 1 {
		t.Fatalf("new update records: %d usable and %d unavailable", available, unavailable)
	}
}

func TestSSDefaultPluginMuxRetainsActive(t *testing.T) {
	t.Run("websocket default Mux", func(t *testing.T) { checkSSPluginMuxRetainsActive(t, false) })
	t.Run("HTTPUpgrade explicit Mux", func(t *testing.T) { checkSSPluginMuxRetainsActive(t, true) })
}

func checkSSPluginMuxRetainsActive(t *testing.T, explicit bool) {
	t.Helper()
	e := newEnv(t)
	plugin := map[string]any{"mode": "websocket", "host": "ss.fixture.test", "path": "/owned", "mux": false}
	if explicit {
		plugin["v2ray-http-upgrade"] = true
	}
	preferred := map[string]any{
		"name": "current", "type": "ss", "server": "ss.fixture.test", "port": 443,
		"cipher": "aes-128-gcm", "password": "owned-ss-fixture", "udp": true,
		"udp-over-tcp": false, "udp-over-tcp-version": 2, "plugin": "v2ray-plugin", "plugin-opts": plugin,
	}
	doc := func(proxies ...map[string]any) string {
		t.Helper()
		data, err := json.Marshal(map[string]any{"proxies": proxies})
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	provider := newProvider(t, doc(preferred))
	id := e.create(t, provider.URL+"/s", "")
	refresh := func(nonce string) map[string]any {
		t.Helper()
		resp := call(t, "POST", "/api/subscriptions/refresh.cgi", `{"id":"`+id+`","nonce":"`+nonce+`"}`, queueHeaders())
		if resp.Status != 202 {
			t.Fatal(resp.Raw)
		}
		stop := e.startWorker()
		defer stop()
		waitFor(t, "subscription update", func() bool {
			request, _ := e.d.Queue.Request("q-" + nonce)
			return request.State == "completed" || request.State == "failed"
		})
		waitFor(t, "subscription fence", func() bool { return !e.d.Lock.Busy() })
		request, _ := e.d.Queue.Request("q-" + nonce)
		if request.State != "completed" {
			t.Fatalf("subscription refresh ended in %s", request.State)
		}
		return e.record(t, id)
	}
	initial := refresh(strings.Repeat("a3", 16))
	if initial["lastUpdateStatus"] != "success" {
		t.Fatalf("initial mux-disabled import: %v", initial["lastUpdateResult"])
	}
	ids := liveIDs(t, e)
	if len(ids) != 1 {
		t.Fatalf("initial mux-disabled import added %d records", len(ids))
	}
	activeID := ids[0]
	if err := e.s.writeActive(activeID); err != nil {
		t.Fatal(err)
	}
	path := servers.RecordPath(e.d, activeID)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if explicit {
		plugin["mux"] = true
	} else {
		delete(plugin, "mux")
	}
	other := map[string]any{"name": "other", "type": "vless", "server": "192.0.2.2", "port": 443,
		"uuid": "00000000-0000-4000-8000-000000000358"}
	provider.set(doc(preferred, other))
	updated := refresh(strings.Repeat("b4", 16))
	result := updated["lastUpdateResult"].(map[string]any)
	after, err := os.ReadFile(path)
	preserved := err == nil && bytes.Equal(before, after)
	sameActive := servers.ActiveID(e.d) == activeID
	status := updated["lastUpdateStatus"]
	t.Logf("SS_DEFAULT_MUX_REFRESH status=%v policy=%v added=%v retained=%v removed=%v originalBytes=%t activeID=%t",
		status, result["deletionPolicy"], result["added"], result["retained"], result["removed"], preserved, sameActive)
	if status != "partial" || result["deletionPolicy"] != "retain-unmatched" ||
		!numIs(result["retained"], 1) || !numIs(result["removed"], 0) || !preserved || !sameActive {
		t.Fatal("unsupported default Shadowsocks plugin Mux must preserve the previous usable active source in a partial refresh")
	}
	if !numIs(result["added"], 2) || !strings.Contains(jqRaw(result["warnings"]), "внешний Mux Shadowsocks включён") {
		t.Fatal("partial refresh must keep the new records and explain the unsupported plugin Mux")
	}
	var available, unavailable int
	for _, currentID := range liveIDs(t, e) {
		if currentID == activeID {
			continue
		}
		raw, err := os.ReadFile(servers.RecordPath(e.d, currentID))
		if err != nil {
			t.Fatal(err)
		}
		var record servers.Record
		if err := json.Unmarshal(raw, &record); err != nil {
			t.Fatal(err)
		}
		if record["network"] == "unavailable" {
			unavailable++
		} else if _, err := servers.Outbound(record); err == nil {
			available++
		}
	}
	if available != 1 || unavailable != 1 {
		t.Fatalf("new update records: %d usable and %d unavailable", available, unavailable)
	}
}

func TestMihomoTrojanGRPCPathIdentity(t *testing.T) {
	const field = "streamSettings.grpcSettings.serviceName"
	keys := map[string]string{}
	for _, spec := range []struct {
		name, source, target string
		present              bool
	}{
		{"omitted", "", "GunService", false},
		{"empty", "", "GunService", true},
		{"default", "GunService", "GunService", true},
		{"relative", "fixture/Rpc+Tag", "/fixture/Rpc+Tag/Tun", true},
		{"absolute", "/fixture/Rpc+Tag/Tun", "/fixture/Rpc+Tag/Tun", true},
		{"different-method", "/fixture/Rpc+Tag/Other", "/fixture/Rpc+Tag/Other", true},
	} {
		t.Run(spec.name, func(t *testing.T) {
			node := mihomoGRPCInertProbe("trojan")
			delete(node, "grpc-opts")
			if spec.present {
				node["grpc-opts"] = map[string]any{"grpc-service-name": spec.source}
			}
			testMihomoCompatibleConfig(t, spec.name, node, map[string]any{field: spec.target})
			record, _ := clashFull357Record(t, node)
			key, err := servers.CanonicalKey(record)
			if err != nil {
				t.Fatal(err)
			}
			if existing, seen := keys[spec.target]; seen && key != existing {
				t.Fatal("equivalent gRPC service paths produced different keys")
			}
			keys[spec.target] = key
		})
	}
	if keys["/fixture/Rpc+Tag/Tun"] == keys["/fixture/Rpc+Tag/Other"] {
		t.Fatal("distinct gRPC methods reused a connection key")
	}
}

func TestMihomoTrojanGRPCPathRefreshRetainsActive(t *testing.T) {
	const escapedPath = "/fixture/Rpc%2BTag/Tun"
	node := mihomoGRPCInertProbe("trojan")
	options := node["grpc-opts"].(map[string]any)
	options["grpc-service-name"] = "/fixture/Rpc+Tag/Tun"
	e := newEnv(t)
	provider := newProvider(t, clashBody(node))
	id := e.create(t, provider.URL+"/s", "")
	refresh := func(nonce, status string) map[string]any {
		t.Helper()
		response := call(t, "POST", "/api/subscriptions/refresh.cgi", `{"id":"`+id+`","nonce":"`+nonce+`"}`, queueHeaders())
		if response.Status != 202 {
			t.Fatal(response.Raw)
		}
		stop := e.startWorker()
		defer stop()
		waitFor(t, "subscription update", func() bool {
			request, _ := e.d.Queue.Request("q-" + nonce)
			return request.State == "completed" || request.State == "failed"
		})
		waitFor(t, "subscription fence", func() bool { return !e.d.Lock.Busy() })
		request, _ := e.d.Queue.Request("q-" + nonce)
		source := e.record(t, id)
		if request.State != "completed" || source["lastUpdateStatus"] != status {
			t.Fatalf("expected %s, got %v: %v", status, source["lastUpdateStatus"], source["lastUpdateResult"])
		}
		return source["lastUpdateResult"].(map[string]any)
	}
	refresh(strings.Repeat("cb", 16), "success")
	ids := liveIDs(t, e)
	if len(ids) != 1 {
		t.Fatalf("initial subscription: %v", ids)
	}
	activeID := ids[0]
	if err := e.s.writeActive(activeID); err != nil {
		t.Fatal(err)
	}
	filename := servers.RecordPath(e.d, activeID)
	before, err := os.ReadFile(filename)
	if err != nil {
		t.Fatal(err)
	}
	options["grpc-service-name"] = escapedPath
	clashEquivalent357Unavailable(t, node)
	unrelated := clashProxy("vless")
	unrelated["server"] = "192.0.2.2"
	provider.set(clashBody(node, unrelated))
	result := refresh(strings.Repeat("dc", 16), "partial")
	if result["deletionPolicy"] != "retain-unmatched" || !numIs(result["retained"], 1) || !numIs(result["added"], 2) {
		t.Fatalf("unexpected partial refresh result: %v", result)
	}
	warnings := jqRaw(result["warnings"])
	if !strings.Contains(warnings, "путь сервиса gRPC") || strings.Contains(warnings, escapedPath) {
		t.Fatal("expected a gRPC incompatibility warning without the import value")
	}
	after, err := os.ReadFile(filename)
	if err != nil || !bytes.Equal(before, after) || servers.ActiveID(e.d) != activeID {
		t.Fatalf("the incompatible method changed the active connection: %v", err)
	}
}

func TestMihomoVMessAEADOptionsImport(t *testing.T) {
	const experiment = "settings.vnext.0.users.0.experiments"
	node := mihomoGRPCInertProbe("vmess")
	baseline, _ := clashFull357Record(t, node)
	ordinary, err := servers.CanonicalKey(baseline)
	if err != nil {
		t.Fatal(err)
	}
	node["global-padding"] = true
	for _, present := range []bool{false, true} {
		if present {
			node["authenticated-length"] = false
		}
		testMihomoCompatibleConfig(t, "vmess-aead-padding", node, nil, experiment)
		current, _ := clashFull357Record(t, node)
		key, err := servers.CanonicalKey(current)
		if err != nil || key != ordinary {
			t.Fatalf("explicit AEAD defaults changed the connection key: %v", err)
		}
	}
	node["authenticated-length"] = true
	testMihomoCompatibleConfig(t, "vmess-aead-authenticated-length", node, map[string]any{experiment: "AuthenticatedLength"})
	authenticated, _ := clashFull357Record(t, node)
	key, err := servers.CanonicalKey(authenticated)
	if err != nil || key == ordinary {
		t.Fatalf("authenticated length did not change the connection key: %v", err)
	}
	node["global-padding"] = false
	clashEquivalent357Unavailable(t, node)
	delete(node, "global-padding")
	clashEquivalent357Unavailable(t, node)
}

func TestMihomoVMessAEADOptionsLegacyBackup(t *testing.T) {
	node := mihomoGRPCInertProbe("vmess")
	node["global-padding"], node["authenticated-length"] = true, true
	const id = "manual-legacy-vmess-aead-options"
	record := servers.Record{
		"schemaVersion": 2, "id": id, "name": node["name"],
		"protocol": "vmess", "network": "unavailable", "security": "none",
		"address": node["server"], "port": node["port"], "source": map[string]any{"type": "manual"},
		"importProfile": map[string]any{"format": "clash", "sourceCommit": clashschema.SourceCommit, "node": node},
	}
	raw, err := servers.Marshal(record)
	if err != nil {
		t.Fatalf("unavailable envelope: %v", err)
	}
	restored, err := servers.DecodeBackupRecord(raw, id)
	if err != nil || !jsonEqual(restored, record) {
		t.Fatalf("unavailable VMess AEAD profile failed to restore: %v", err)
	}
	if out, err := servers.Outbound(restored); out != nil || err == nil {
		t.Fatal("restoring an unavailable VMess AEAD profile activated its outbound")
	}
}
