package subscriptions

import (
	"strings"
	"testing"

	"github.com/BROadmin/broray/areas/servers"
	"github.com/BROadmin/broray/internal/clashimport"
)

func mihomoCarrierXUDPSource(carrier, security string) map[string]any {
	p := clashMapped357Base("vless")
	p["server"], p["udp"], p["packet-encoding"] = "192.0.2.1", true, "xudp"
	if carrier == "grpc" {
		p["network"] = "grpc"
		p["grpc-opts"] = map[string]any{"grpc-service-name": "CarrierCompat", "max-connections": 1,
			"min-streams": 0, "max-streams": 0, "ping-interval": 0}
	} else {
		p["network"] = "ws"
		p["ws-opts"] = map[string]any{"path": "/carrier-compat", "v2ray-http-upgrade": true}
	}
	if security != "none" {
		p["tls"], p["servername"] = true, "edge.fixture.test"
	}
	if security == "reality" {
		p["client-fingerprint"] = "chrome"
		p["reality-opts"] = map[string]any{"public-key": "AQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQE",
			"short-id": "0102030405060708", "support-x25519mlkem768": true}
	}
	return p
}

func TestMihomoCarrierXUDPAndFamily(t *testing.T) {
	for _, scope := range []struct{ carrier, security, alpn string }{
		{"grpc", "none", ""}, {"grpc", "tls", "h2"}, {"grpc", "tls", ""}, {"grpc", "reality", ""},
		{"httpupgrade", "none", ""}, {"httpupgrade", "tls", "http/1.1"}, {"httpupgrade", "tls", ""},
	} {
		for _, version := range []string{"", "ipv6", "dual-ipv4", "dual-ipv6", "ipv4-prefer", "ipv6-prefer"} {
			t.Run(scope.carrier+"/"+scope.security+"/"+scope.alpn+"/"+version, func(t *testing.T) {
				p := mihomoCarrierXUDPSource(scope.carrier, scope.security)
				if scope.alpn != "" {
					p["alpn"] = []any{scope.alpn}
				}
				want := map[string]any{"streamSettings.network": scope.carrier, "streamSettings.security": scope.security,
					"mux.enabled": true, "mux.concurrency": -1, "mux.xudpConcurrency": 16, "mux.xudpProxyUDP443": "allow"}
				switch version {
				case "ipv6":
					p["server"], p["ip-version"] = "2001:db8::1", version
					want["streamSettings.sockopt.domainStrategy"] = "ForceIPv6"
				case "dual-ipv4", "dual-ipv6":
					p["ip-version"] = "dual"
					if version == "dual-ipv6" {
						p["server"] = "2001:db8::1"
					}
					want["streamSettings.sockopt.domainStrategy"] = "ForceIP"
				case "ipv4-prefer", "ipv6-prefer":
					p["server"], p["ip-version"] = "edge.fixture.test", version
					want["streamSettings.sockopt.domainStrategy"] = "ForceIP"
					want["streamSettings.sockopt.happyEyeballs.prioritizeIPv6"] = version == "ipv6-prefer"
				}
				clashMapped357Roundtrip(t, p, want)
			})
		}
	}
}

func TestMihomoCarrierXUDPBoundaries(t *testing.T) {
	for _, carrier := range []string{"grpc", "httpupgrade"} {
		for _, test := range []struct{ name, host, version string }{
			{"named-default-family", "edge.fixture.test", ""},
			{"named-dual", "edge.fixture.test", "dual"},
			{"literal-wrong-family", "192.0.2.1", "ipv6"},
			{"bracketed-ipv6", "[2001:db8::1]", "ipv6-prefer"},
		} {
			t.Run(carrier+"/"+test.name, func(t *testing.T) {
				p := mihomoCarrierXUDPSource(carrier, "tls")
				p["server"] = test.host
				if test.version != "" {
					p["ip-version"] = test.version
				}
				clashEquivalent357Unavailable(t, p)
			})
		}
	}
	grpc := mihomoCarrierXUDPSource("grpc", "tls")
	grpc["grpc-opts"].(map[string]any)["max-connections"] = 2
	clashEquivalent357Unavailable(t, grpc)
	for _, service := range []string{"escaped service", "/custom", "/custom//Tun", "/custom/../Tun",
		"/custom/Tun|Other", "/custom/Tun%20", "/custom/Tun%2B", "custom/"} {
		p := mihomoCarrierXUDPSource("grpc", "tls")
		p["grpc-opts"].(map[string]any)["grpc-service-name"] = service
		clashEquivalent357Unavailable(t, p)
	}
	upgrade := mihomoCarrierXUDPSource("httpupgrade", "tls")
	upgrade["ws-opts"].(map[string]any)["v2ray-http-upgrade-fast-open"] = true
	clashEquivalent357Unavailable(t, upgrade)
	reality := mihomoCarrierXUDPSource("httpupgrade", "reality")
	result, err := clashimport.ConvertNode(reality, importChecks())
	if result.Link != "" || result.NativeOutbound != nil || err == nil && result.Unavailable == nil {
		t.Fatal("HTTPUpgrade REALITY unexpectedly became runnable")
	}
}

func TestMihomoCarrierGRPCTLSProfiles(t *testing.T) {
	for _, profile := range []string{"chrome", "firefox", "safari", "edge", "ios"} {
		t.Run(profile, func(t *testing.T) {
			p := mihomoCarrierXUDPSource("grpc", "tls")
			p["server"], p["ip-version"], p["alpn"] = "edge.fixture.test", "ipv4", []any{"h2"}
			p["client-fingerprint"] = profile
			want := profile
			if profile == "chrome" {
				want = "hellochrome_133"
			}
			fields := map[string]any{
				"streamSettings.tlsSettings.fingerprint": want,
				"streamSettings.sockopt.domainStrategy":  "ForceIPv4",
				"mux.concurrency":                        -1,
				"mux.xudpProxyUDP443":                    "allow",
			}
			explicit := clashMapped357Roundtrip(t, p, fields)
			delete(p, "packet-encoding")
			implicit := clashMapped357Roundtrip(t, p, fields)
			explicitOutbound, explicitErr := servers.Outbound(explicit)
			implicitOutbound, implicitErr := servers.Outbound(implicit)
			if explicitErr != nil || implicitErr != nil || !jsonEqual(explicitOutbound, implicitOutbound) {
				t.Fatal("omitted packet encoding changed the verified gRPC TLS profile")
			}
		})
	}
	for _, test := range []struct {
		field string
		value any
	}{
		{"client-fingerprint", "random"},
		{"alpn", []any{"h2", "h3"}},
		{"name-cert-verify", "edge.fixture.test"},
	} {
		t.Run(test.field, func(t *testing.T) {
			p := mihomoCarrierXUDPSource("grpc", "tls")
			p["client-fingerprint"] = "chrome"
			p[test.field] = test.value
			clashEquivalent357Unavailable(t, p)
		})
	}
	p := mihomoCarrierXUDPSource("grpc", "tls")
	p["server"], p["ip-version"], p["client-fingerprint"] = "edge.fixture.test", "ipv6-prefer", "firefox"
	clashEquivalent357Unavailable(t, p)
	t.Run("mutual-tls", func(t *testing.T) {
		p := mihomoCarrierXUDPSource("grpc", "tls")
		cert, key, _, _ := clashMapped357Certificate(t)
		p["client-fingerprint"], p["certificate"], p["private-key"] = "chrome", cert, key
		clashEquivalent357Unavailable(t, p)
	})
	t.Run("tls-disabled-with-fingerprint", func(t *testing.T) {
		p := mihomoCarrierXUDPSource("grpc", "none")
		p["tls"], p["client-fingerprint"] = false, "chrome"
		result, err := clashimport.ConvertNode(p, importChecks())
		if err == nil || result.Link != "" || result.NativeOutbound != nil {
			t.Fatal("gRPC accepted a TLS fingerprint without TLS")
		}
	})
}

func TestMihomoGRPCExplicitALPNProfiles(t *testing.T) {
	for _, trial := range []struct {
		name, fingerprint, mapped string
		alpn                      []any
	}{
		{"reverse", "firefox", "firefox", []any{"http/1.1", "h2"}},
		{"http3", "chrome", "hellochrome_133", []any{"h3"}},
	} {
		t.Run(trial.name, func(t *testing.T) {
			p := mihomoCarrierXUDPSource("grpc", "tls")
			p["alpn"], p["client-fingerprint"] = trial.alpn, trial.fingerprint
			fields := map[string]any{
				"streamSettings.tlsSettings.alpn":        []any{"h2"},
				"streamSettings.tlsSettings.fingerprint": trial.mapped,
				"mux.xudpProxyUDP443":                    "allow",
			}
			explicit := clashMapped357Roundtrip(t, p, fields)
			delete(p, "packet-encoding")
			implicit := clashMapped357Roundtrip(t, p, fields)
			left, leftErr := servers.Outbound(explicit)
			right, rightErr := servers.Outbound(implicit)
			if leftErr != nil || rightErr != nil || !jsonEqual(left, right) {
				t.Fatal("omitted packet encoding changed the verified gRPC ALPN")
			}
		})
	}
	standard := mihomoCarrierXUDPSource("grpc", "tls")
	standard["alpn"] = []any{"http/1.1", "h2"}
	clashEquivalent357Unavailable(t, standard)
}

func TestMihomoGRPCExplicitALPNLiveRefresh(t *testing.T) {
	const oldURI = "vless://00000000-0000-4000-8000-000000000357@192.0.2.1:39180?encryption=none&security=tls&sni=edge.fixture.test&fp=firefox&type=grpc&serviceName=CarrierCompat&mode=gun&alpn=http%2F1.1%2Ch2#Carrier"
	const body = `proxies:
  - name: Carrier
    type: vless
    server: 192.0.2.1
    port: 39180
    uuid: 00000000-0000-4000-8000-000000000357
    network: grpc
    tls: true
    servername: edge.fixture.test
    client-fingerprint: firefox
    alpn: [http/1.1, h2]
    udp: true
    grpc-opts: {grpc-service-name: CarrierCompat}
`
	testMihomoEncoderLiveRefresh(t, oldURI, body, func(r servers.Record) bool {
		out, err := servers.Outbound(r)
		alpn, _ := clashMapped357At(out, "streamSettings.tlsSettings.alpn")
		return err == nil && jsonEqual(alpn, []any{"http/1.1", "h2"}) && out["mux"] == nil
	}, func(r servers.Record) bool {
		out, err := servers.Outbound(r)
		alpn, _ := clashMapped357At(out, "streamSettings.tlsSettings.alpn")
		service, _ := clashMapped357At(out, "streamSettings.grpcSettings.serviceName")
		udp443, _ := clashMapped357At(out, "mux.xudpProxyUDP443")
		return err == nil && jsonEqual(alpn, []any{"h2"}) && service == "CarrierCompat" && udp443 == "allow"
	})
}

func TestMihomoCarrierHTTPUpgradeTLSProfiles(t *testing.T) {
	for _, profile := range []string{"chrome", "firefox", "safari", "edge", "ios"} {
		t.Run(profile, func(t *testing.T) {
			p := mihomoCarrierXUDPSource("httpupgrade", "tls")
			p["server"], p["ip-version"], p["alpn"] = "2001:db8::1", "dual", []any{"h2", "http/1.1"}
			p["client-fingerprint"] = profile
			want := profile
			if profile == "chrome" {
				want = "hellochrome_133"
			}
			fields := map[string]any{
				"streamSettings.tlsSettings.fingerprint":  want,
				"streamSettings.tlsSettings.serverName":   "edge.fixture.test",
				"streamSettings.tlsSettings.alpn":         []any{"http/1.1"},
				"streamSettings.httpupgradeSettings.host": "2001:db8::1",
				"mux.concurrency":                         -1,
				"mux.xudpProxyUDP443":                     "allow",
			}
			explicit := clashMapped357Roundtrip(t, p, fields)
			delete(p, "packet-encoding")
			implicit := clashMapped357Roundtrip(t, p, fields)
			explicitOutbound, explicitErr := servers.Outbound(explicit)
			implicitOutbound, implicitErr := servers.Outbound(implicit)
			if explicitErr != nil || implicitErr != nil || !jsonEqual(explicitOutbound, implicitOutbound) {
				t.Fatal("omitted packet encoding changed the verified HTTPUpgrade TLS profile")
			}
		})
	}
	for _, test := range []struct {
		field string
		value any
	}{
		{"client-fingerprint", "random"},
		{"alpn", []any{"h2", "h3"}},
		{"name-cert-verify", "edge.fixture.test"},
	} {
		t.Run(test.field, func(t *testing.T) {
			p := mihomoCarrierXUDPSource("httpupgrade", "tls")
			p["client-fingerprint"] = "firefox"
			p[test.field] = test.value
			clashEquivalent357Unavailable(t, p)
		})
	}
	p := mihomoCarrierXUDPSource("httpupgrade", "tls")
	p["server"], p["ip-version"], p["client-fingerprint"] = "edge.fixture.test", "ipv6-prefer", "firefox"
	clashEquivalent357Unavailable(t, p)
}

func TestMihomoHTTPUpgradeExtraALPNProfiles(t *testing.T) {
	for _, trial := range []struct {
		name        string
		alpn        []any
		fingerprint string
		mapped      string
	}{
		{"http3", []any{"h3"}, "chrome", "hellochrome_133"},
		{"reverse", []any{"http/1.1", "h2"}, "firefox", "firefox"},
	} {
		t.Run(trial.name, func(t *testing.T) {
			p := mihomoCarrierXUDPSource("httpupgrade", "tls")
			p["server"], p["ip-version"], p["alpn"], p["client-fingerprint"] = "2001:db8::1", "dual", trial.alpn, trial.fingerprint
			fields := map[string]any{
				"streamSettings.httpupgradeSettings.host": "2001:db8::1",
				"streamSettings.tlsSettings.alpn":         []any{"http/1.1"},
				"streamSettings.tlsSettings.fingerprint":  trial.mapped,
				"streamSettings.tlsSettings.serverName":   "edge.fixture.test",
				"mux.xudpProxyUDP443":                     "allow",
			}
			explicit := clashMapped357Roundtrip(t, p, fields)
			delete(p, "packet-encoding")
			implicit := clashMapped357Roundtrip(t, p, fields)
			left, leftErr := servers.Outbound(explicit)
			right, rightErr := servers.Outbound(implicit)
			if leftErr != nil || rightErr != nil || !jsonEqual(left, right) {
				t.Fatal("omitted packet encoding changed the verified HTTPUpgrade configuration")
			}
		})
	}
}

func TestMihomoHTTPUpgradeExtraALPNLiveRefresh(t *testing.T) {
	const oldURI = "vless://00000000-0000-4000-8000-000000000357@192.0.2.1:39180?encryption=none&security=tls&sni=edge.fixture.test&type=httpupgrade&path=%2Fcarrier-compat&fp=firefox&alpn=h3#Carrier"
	const body = `proxies:
  - name: Carrier
    type: vless
    server: 192.0.2.1
    port: 39180
    uuid: 00000000-0000-4000-8000-000000000357
    network: ws
    tls: true
    servername: edge.fixture.test
    client-fingerprint: firefox
    alpn: [h3]
    udp: true
    ws-opts: {v2ray-http-upgrade: true, path: /carrier-compat}
`
	testMihomoEncoderLiveRefresh(t, oldURI, body, func(r servers.Record) bool {
		out, err := servers.Outbound(r)
		alpn, _ := clashMapped357At(out, "streamSettings.tlsSettings.alpn")
		_, hasHost := clashMapped357At(out, "streamSettings.httpupgradeSettings.host")
		return err == nil && !hasHost && jsonEqual(alpn, []any{"h3"}) && out["mux"] == nil
	}, func(r servers.Record) bool {
		out, err := servers.Outbound(r)
		alpn, _ := clashMapped357At(out, "streamSettings.tlsSettings.alpn")
		host, _ := clashMapped357At(out, "streamSettings.httpupgradeSettings.host")
		sni, _ := clashMapped357At(out, "streamSettings.tlsSettings.serverName")
		udp443, _ := clashMapped357At(out, "mux.xudpProxyUDP443")
		return err == nil && host == "192.0.2.1" && sni == "edge.fixture.test" &&
			jsonEqual(alpn, []any{"http/1.1"}) && udp443 == "allow"
	})
}

func TestMihomoHTTPUpgradeTLSProfilesLiveRefresh(t *testing.T) {
	const oldURI = "vless://00000000-0000-4000-8000-000000000357@192.0.2.1:39180?encryption=none&security=tls&sni=edge.fixture.test&type=httpupgrade&path=%2Fcarrier-compat&fp=chrome#Carrier"
	const body = `proxies:
  - name: Carrier
    type: vless
    server: 192.0.2.1
    port: 39180
    uuid: 00000000-0000-4000-8000-000000000357
    network: ws
    tls: true
    servername: edge.fixture.test
    client-fingerprint: chrome
    alpn: [h2, http/1.1]
    udp: true
    ws-opts: {v2ray-http-upgrade: true, path: /carrier-compat}
`
	original, parseErr := servers.ParseLink(oldURI, "httpupgrade-identity", nil)
	if parseErr != nil {
		t.Fatal(parseErr)
	}
	nativeKey, err := servers.ContinuityKey(original)
	if err != nil {
		t.Fatal(err)
	}
	original["sourceFormat"] = "clash-yaml"
	legacyKey, err := servers.ContinuityKey(original)
	if err != nil || legacyKey == nativeKey {
		t.Fatal("Mihomo HTTP authority migration leaked to native profiles", err)
	}
	customURI := strings.Replace(oldURI, "&fp=", "&host=another.fixture.test&fp=", 1)
	custom, parseErr := servers.ParseLink(customURI, "httpupgrade-identity", nil)
	if parseErr != nil {
		t.Fatal(parseErr)
	}
	custom["sourceFormat"] = "clash-yaml"
	customKey, err := servers.ContinuityKey(custom)
	if err != nil || customKey == legacyKey {
		t.Fatal("Mihomo HTTP authority migration matched a different explicit host", err)
	}
	testMihomoEncoderLiveRefresh(t, oldURI, body, func(r servers.Record) bool {
		out, err := servers.Outbound(r)
		_, hasMux := out["mux"]
		return err == nil && !hasMux
	}, func(r servers.Record) bool {
		out, err := servers.Outbound(r)
		host, _ := clashMapped357At(out, "streamSettings.httpupgradeSettings.host")
		profile, _ := clashMapped357At(out, "streamSettings.tlsSettings.fingerprint")
		alpn, _ := clashMapped357At(out, "streamSettings.tlsSettings.alpn")
		udp443, _ := clashMapped357At(out, "mux.xudpProxyUDP443")
		return err == nil && host == "192.0.2.1" && profile == "hellochrome_133" &&
			jsonEqual(alpn, []any{"http/1.1"}) && udp443 == "allow"
	})
}

func TestMihomoCarrierGRPCService(t *testing.T) {
	for _, security := range []string{"none", "tls", "reality"} {
		t.Run(security, func(t *testing.T) {
			keys := map[string]string{}
			for _, test := range []struct {
				name string
				opts map[string]any
				want string
			}{
				{"omitted-options", nil, "GunService"},
				{"omitted-name", map[string]any{}, "GunService"},
				{"empty", map[string]any{"grpc-service-name": ""}, "GunService"},
				{"explicit-default", map[string]any{"grpc-service-name": "GunService"}, "GunService"},
				{"nested-relative", map[string]any{"grpc-service-name": "compat.v1/Gun"}, "/compat.v1/Gun/Tun"},
				{"nested-absolute", map[string]any{"grpc-service-name": "/compat.v1/Gun/Tun"}, "/compat.v1/Gun/Tun"},
				{"custom-method", map[string]any{"grpc-service-name": "/compat.v1/Gun/Tunnel"}, "/compat.v1/Gun/Tunnel"},
				{"plus-relative", map[string]any{"grpc-service-name": "compat/Service+Tag"}, "/compat/Service+Tag/Tun"},
				{"plus-absolute", map[string]any{"grpc-service-name": "/compat/Service+Tag/Tun"}, "/compat/Service+Tag/Tun"},
				{"plus-method", map[string]any{"grpc-service-name": "/compat/Method+Name"}, "/compat/Method+Name"},
				{"plus-suffix", map[string]any{"grpc-service-name": "/custom/Tun+"}, "/custom/Tun+"},
			} {
				t.Run(test.name, func(t *testing.T) {
					p := mihomoCarrierXUDPSource("grpc", security)
					if test.opts == nil {
						delete(p, "grpc-opts")
					} else {
						p["grpc-opts"] = test.opts
					}
					record := clashMapped357Roundtrip(t, p, map[string]any{
						"streamSettings.grpcSettings.serviceName": test.want,
						"mux.concurrency":                         -1, "mux.xudpProxyUDP443": "allow",
					})
					key, err := servers.CanonicalKey(record)
					if err != nil {
						t.Fatal(err)
					}
					if previous := keys[test.want]; previous != "" && key != previous {
						t.Fatal("alternate spelling changed connection identity")
					}
					keys[test.want] = key
				})
			}
			if keys["/compat.v1/Gun/Tun"] == keys["/compat.v1/Gun/Tunnel"] {
				t.Fatal("distinct method paths acquired the same connection identity")
			}
			if keys["/compat/Service+Tag/Tun"] == keys["/compat/Method+Name"] {
				t.Fatal("distinct methods containing plus signs acquired the same connection identity")
			}
		})
	}
}

func TestMihomoCarrierEffectiveEncoder(t *testing.T) {
	for _, carrier := range []string{"grpc", "httpupgrade"} {
		for _, test := range []struct {
			name, encoding string
			flags          map[string]any
			wantXUDP       bool
		}{
			{"omitted", "omitted", nil, true},
			{"empty", "", nil, true},
			{"explicit", "xudp", nil, true},
			{"flag-false", "omitted", map[string]any{"xudp": false}, true},
			{"packet-false", "", map[string]any{"packet-addr": false}, true},
			{"packet-override", "omitted", map[string]any{"xudp": true, "packet-addr": true}, true},
			{"packet-not-overridden", "xudp", map[string]any{"xudp": false, "packet-addr": true}, false},
			{"packet-default", "omitted", map[string]any{"packet-addr": true}, false},
			{"packet-wins", "packet", map[string]any{"xudp": true}, false},
			{"packetaddr-wins", "packetaddr", map[string]any{"xudp": true}, false},
		} {
			t.Run(carrier+"/"+test.name, func(t *testing.T) {
				p := mihomoCarrierXUDPSource(carrier, "tls")
				if test.encoding == "omitted" {
					delete(p, "packet-encoding")
				} else {
					p["packet-encoding"] = test.encoding
				}
				for key, value := range test.flags {
					p[key] = value
				}
				if !test.wantXUDP {
					clashEquivalent357Unavailable(t, p)
					return
				}
				clashMapped357Roundtrip(t, p, map[string]any{
					"streamSettings.network": carrier, "mux.enabled": true,
					"mux.concurrency": -1, "mux.xudpProxyUDP443": "allow",
				})
			})
		}
	}
}

func TestMihomoCarrierDefaultEncoderLiveRefresh(t *testing.T) {
	const oldURI = "vless://00000000-0000-4000-8000-000000000357@192.0.2.1:39180?encryption=none&security=tls&sni=edge.fixture.test&type=grpc&mode=gun"
	const body = `proxies:
  - name: Carrier
    type: vless
    server: 192.0.2.1
    port: 39180
    uuid: 00000000-0000-4000-8000-000000000357
    network: grpc
    tls: true
    servername: edge.fixture.test
    udp: true
`
	checkOld := func(r servers.Record) bool {
		out, err := servers.Outbound(r)
		_, hasMux := out["mux"]
		return err == nil && !hasMux
	}
	for _, trial := range []struct{ name, legacyQuery, options, effectiveService string }{
		{"explicit", "&serviceName=CarrierCompat", "    grpc-opts: {grpc-service-name: CarrierCompat}\n", "CarrierCompat"},
		{"omitted", "", "", "GunService"},
		{"relative", "&serviceName=compat.v1%2FGun", "    grpc-opts: {grpc-service-name: compat.v1/Gun}\n", "/compat.v1/Gun/Tun"},
		{"chrome-profile", "&serviceName=CarrierCompat&fp=chrome", "    grpc-opts: {grpc-service-name: CarrierCompat}\n    client-fingerprint: chrome\n", "CarrierCompat"},
	} {
		t.Run(trial.name, func(t *testing.T) {
			testMihomoEncoderLiveRefresh(t, oldURI+trial.legacyQuery+"#Carrier", body+trial.options, checkOld, func(r servers.Record) bool {
				out, err := servers.Outbound(r)
				tcp, _ := clashMapped357At(out, "mux.concurrency")
				udp443, _ := clashMapped357At(out, "mux.xudpProxyUDP443")
				service, _ := clashMapped357At(out, "streamSettings.grpcSettings.serviceName")
				profile, _ := clashMapped357At(out, "streamSettings.tlsSettings.fingerprint")
				return err == nil && jsonEqual(tcp, -1) && udp443 == "allow" && service == trial.effectiveService &&
					(trial.name != "chrome-profile" || profile == "hellochrome_133")
			})
		})
	}
}

func TestMihomoPlainVLESSDefaultEncoderLiveRefresh(t *testing.T) {
	const oldURI = "vless://00000000-0000-4000-8000-000000000357@192.0.2.1:39180?encryption=none&security=tls&sni=edge.fixture.test"
	const body = `proxies:
  - name: Carrier
    type: vless
    server: 192.0.2.1
    port: 39180
    uuid: 00000000-0000-4000-8000-000000000357
    tls: true
    servername: edge.fixture.test
    udp: true
`
	for _, trial := range []struct{ name, query, yaml string }{
		{"raw", "&type=tcp", "    network: tcp\n"},
		{"ws", "&type=ws&path=%2Fcarrier-compat", "    network: ws\n    ws-opts: {path: /carrier-compat}\n"},
	} {
		t.Run(trial.name, func(t *testing.T) {
			testMihomoEncoderLiveRefresh(t, oldURI+trial.query+"#Carrier", body+trial.yaml,
				func(r servers.Record) bool {
					out, err := servers.Outbound(r)
					_, hasMux := out["mux"]
					return err == nil && !hasMux
				}, func(r servers.Record) bool {
					out, err := servers.Outbound(r)
					tcp, _ := clashMapped357At(out, "mux.concurrency")
					udp443, _ := clashMapped357At(out, "mux.xudpProxyUDP443")
					return err == nil && jsonEqual(tcp, -1) && udp443 == "allow"
				})
		})
	}
}

func TestMihomoPlainVLESSNamedTLSProfiles(t *testing.T) {
	for _, trial := range []struct {
		network  string
		alpn     []any
		wantALPN []any
	}{
		{"tcp", []any{"http/1.1"}, nil},
		{"ws", []any{"h2", "http/1.1"}, []any{"http/1.1"}},
	} {
		t.Run(trial.network, func(t *testing.T) {
			p := clashMapped357Base("vless")
			p["server"], p["ip-version"], p["network"] = "edge.fixture.test", "ipv6", trial.network
			p["tls"], p["udp"], p["alpn"], p["client-fingerprint"] = true, true, trial.alpn, "chrome"
			fields := map[string]any{
				"streamSettings.tlsSettings.fingerprint": "hellochrome_133",
				"streamSettings.sockopt.domainStrategy":  "ForceIPv6",
				"mux.concurrency":                        -1,
				"mux.xudpProxyUDP443":                    "allow",
			}
			if trial.network == "ws" {
				p["ws-opts"] = map[string]any{"path": "/carrier-compat", "headers": map[string]any{"Host": "ws.fixture.test"}}
				fields["streamSettings.wsSettings.host"] = "ws.fixture.test"
				fields["streamSettings.tlsSettings.alpn"] = trial.wantALPN
			}
			implicit := clashMapped357Roundtrip(t, p, fields)
			p["packet-encoding"] = "xudp"
			explicit := clashMapped357Roundtrip(t, p, fields)
			implicitOutbound, implicitErr := servers.Outbound(implicit)
			explicitOutbound, explicitErr := servers.Outbound(explicit)
			if implicitErr != nil || explicitErr != nil || !jsonEqual(implicitOutbound, explicitOutbound) {
				t.Fatal("omitted packet encoding changed the verified TLS profile")
			}
			alpn, exists := clashMapped357At(implicitOutbound, "streamSettings.tlsSettings.alpn")
			if trial.wantALPN == nil && exists {
				t.Fatalf("RAW should use the browser's ALPN list, got %v", alpn)
			}
		})
	}
}

func TestMihomoPlainVLESSNamedTLSLiveRefresh(t *testing.T) {
	const oldURI = "vless://00000000-0000-4000-8000-000000000357@192.0.2.1:39180?encryption=none&security=tls&sni=edge.fixture.test&fp=chrome&type=ws&path=%2Fcarrier-compat&host=ws.fixture.test#Carrier"
	const body = `proxies:
  - name: Carrier
    type: vless
    server: 192.0.2.1
    port: 39180
    uuid: 00000000-0000-4000-8000-000000000357
    network: ws
    tls: true
    servername: edge.fixture.test
    client-fingerprint: chrome
    alpn: [h2, http/1.1]
    udp: true
    ws-opts: {path: /carrier-compat, headers: {Host: ws.fixture.test}}
`
	testMihomoEncoderLiveRefresh(t, oldURI, body, func(r servers.Record) bool {
		out, err := servers.Outbound(r)
		_, hasMux := out["mux"]
		return err == nil && !hasMux
	}, func(r servers.Record) bool {
		out, err := servers.Outbound(r)
		profile, _ := clashMapped357At(out, "streamSettings.tlsSettings.fingerprint")
		alpn, _ := clashMapped357At(out, "streamSettings.tlsSettings.alpn")
		udp443, _ := clashMapped357At(out, "mux.xudpProxyUDP443")
		return err == nil && profile == "hellochrome_133" && jsonEqual(alpn, []any{"http/1.1"}) && udp443 == "allow"
	})
}

func TestMihomoPlainVLESSExtraALPNProfiles(t *testing.T) {
	for _, trial := range []struct {
		network              string
		sourceALPN, xrayALPN []any
	}{
		{"tcp", []any{"http/1.1", "h2"}, []any{"http/1.1", "h2"}},
		{"ws", []any{"h2"}, []any{"http/1.1"}},
	} {
		t.Run(trial.network, func(t *testing.T) {
			p := clashMapped357Base("vless")
			p["server"], p["ip-version"], p["network"] = "edge.fixture.test", "ipv6", trial.network
			p["tls"], p["udp"], p["client-fingerprint"], p["alpn"] = true, true, "chrome", trial.sourceALPN
			fields := map[string]any{
				"streamSettings.tlsSettings.fingerprint": "hellochrome_133",
				"streamSettings.tlsSettings.alpn":        trial.xrayALPN,
				"streamSettings.sockopt.domainStrategy":  "ForceIPv6",
				"mux.xudpProxyUDP443":                    "allow",
			}
			if trial.network == "ws" {
				fields["streamSettings.wsSettings.host"] = "edge.fixture.test"
			}
			implicit := clashMapped357Roundtrip(t, p, fields)
			p["packet-encoding"] = "xudp"
			explicit := clashMapped357Roundtrip(t, p, fields)
			left, leftErr := servers.Outbound(implicit)
			right, rightErr := servers.Outbound(explicit)
			if leftErr != nil || rightErr != nil || !jsonEqual(left, right) {
				t.Fatal("omitted packet encoding changed the verified ALPN mapping")
			}
		})
	}
}

func TestMihomoPlainVLESSExtraALPNLiveRefresh(t *testing.T) {
	const oldURI = "vless://00000000-0000-4000-8000-000000000357@192.0.2.1:39180?encryption=none&security=tls&sni=edge.fixture.test&fp=firefox&type=ws&path=%2Fcarrier-compat&alpn=h3#Carrier"
	const body = `proxies:
  - name: Carrier
    type: vless
    server: 192.0.2.1
    port: 39180
    uuid: 00000000-0000-4000-8000-000000000357
    network: ws
    tls: true
    servername: edge.fixture.test
    client-fingerprint: firefox
    alpn: [h3]
    udp: true
    ws-opts: {path: /carrier-compat}
`
	testMihomoEncoderLiveRefresh(t, oldURI, body, func(r servers.Record) bool {
		out, err := servers.Outbound(r)
		alpn, _ := clashMapped357At(out, "streamSettings.tlsSettings.alpn")
		_, hasHost := clashMapped357At(out, "streamSettings.wsSettings.host")
		return err == nil && !hasHost && jsonEqual(alpn, []any{"h3"}) && out["mux"] == nil
	}, func(r servers.Record) bool {
		out, err := servers.Outbound(r)
		alpn, _ := clashMapped357At(out, "streamSettings.tlsSettings.alpn")
		host, _ := clashMapped357At(out, "streamSettings.wsSettings.host")
		udp443, _ := clashMapped357At(out, "mux.xudpProxyUDP443")
		return err == nil && host == "192.0.2.1" && jsonEqual(alpn, []any{"http/1.1"}) && udp443 == "allow"
	})
}
