package subscriptions

import "testing"

func TestXHTTPTLSFamilyPreferences(t *testing.T) {
	for _, mode := range []string{"auto", "stream-up", "packet-up", "stream-one"} {
		for _, preference := range []struct{ mihomo, family string }{
			{"ipv4-prefer", "v4"}, {"ipv6-prefer", "v6"},
		} {
			name := "family-xhttp-" + mode + "-h2-" + preference.family
			t.Run(name, func(t *testing.T) {
				p := xhttpTLSFixtureProxy(mode, []any{"h2"}, false)
				p["server"], p["ip-version"], p["tfo"] = xhttpTLSFixtureName, preference.mihomo, false
				want := map[string]any{
					"streamSettings.security":                               "tls",
					"streamSettings.tlsSettings.serverName":                 xhttpTLSFixtureName,
					"streamSettings.tlsSettings.pinnedPeerCertSha256":       xhttpTLSFixturePin,
					"streamSettings.tlsSettings.alpn":                       []any{"h2"},
					"streamSettings.xhttpSettings.mode":                     mode,
					"streamSettings.sockopt.domainStrategy":                 "ForceIP",
					"streamSettings.sockopt.tcpFastOpen":                    false,
					"streamSettings.sockopt.happyEyeballs.tryDelayMs":       300,
					"streamSettings.sockopt.happyEyeballs.prioritizeIPv6":   preference.family == "v6",
					"streamSettings.sockopt.happyEyeballs.interleave":       1,
					"streamSettings.sockopt.happyEyeballs.maxConcurrentTry": 2,
					"mux.enabled":         true,
					"mux.concurrency":     -1,
					"mux.xudpProxyUDP443": "allow",
				}
				testMihomoCompatibleConfig(t, name, p, want)
				delete(p, "packet-encoding")
				delete(want, "mux.enabled")
				delete(want, "mux.concurrency")
				delete(want, "mux.xudpProxyUDP443")
				testMihomoCompatibleConfig(t, "plain-"+name, p, want, "mux")
			})
		}
	}
}

func TestXHTTPTLSFamilySplit(t *testing.T) {
	for _, mode := range []string{"auto", "stream-up", "packet-up"} {
		for _, preference := range []struct{ mihomo, family string }{
			{"ipv4-prefer", "v4"}, {"ipv6-prefer", "v6"},
		} {
			name := "family-xhttp-split-" + mode + "-h2-" + preference.family
			t.Run(name, func(t *testing.T) {
				p := xhttpTLSFixtureProxy(mode, []any{"h2"}, true)
				p["server"], p["ip-version"], p["tfo"] = "up.fixture.test", preference.mihomo, false
				p["xhttp-opts"].(map[string]any)["download-settings"].(map[string]any)["server"] = "down.fixture.test"
				const download = "streamSettings.xhttpSettings.extra.downloadSettings."
				want := map[string]any{
					"streamSettings.security":                         "tls",
					"streamSettings.tlsSettings.alpn":                 []any{"h2"},
					"streamSettings.tlsSettings.pinnedPeerCertSha256": xhttpTLSFixturePin,
					"streamSettings.xhttpSettings.mode":               mode,
					download + "address":                              "down.fixture.test",
					download + "security":                             "tls",
					download + "tlsSettings.alpn":                     []any{"h2"},
					download + "tlsSettings.pinnedPeerCertSha256":     xhttpTLSFixturePin,
					"mux.enabled":                                     true,
					"mux.concurrency":                                 -1,
					"mux.xudpProxyUDP443":                             "allow",
				}
				for _, prefix := range []string{"streamSettings.", download} {
					want[prefix+"sockopt.domainStrategy"] = "ForceIP"
					want[prefix+"sockopt.tcpFastOpen"] = false
					want[prefix+"sockopt.happyEyeballs.tryDelayMs"] = 300
					want[prefix+"sockopt.happyEyeballs.prioritizeIPv6"] = preference.family == "v6"
				}
				testMihomoCompatibleConfig(t, name, p, want)
			})
		}
	}
}

func TestXHTTPTLSFamilyUnsupported(t *testing.T) {
	for _, c := range []struct {
		name     string
		mode     string
		alpn     []any
		separate bool
		tls      bool
	}{
		{"split-http1", "stream-up", []any{"http/1.1"}, true, true},
		{"h3", "auto", []any{"h3"}, false, true},
		{"http1", "stream-one", []any{"http/1.1"}, false, true},
		{"without-tls", "auto", nil, false, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := xhttpTLSFixtureProxy(c.mode, c.alpn, c.separate)
			delete(p, "packet-encoding")
			if !c.tls {
				delete(p, "tls")
				delete(p, "fingerprint")
				delete(p, "servername")
			}
			p["server"], p["ip-version"] = xhttpTLSFixtureName, "ipv6-prefer"
			clashEquivalent357Unavailable(t, p)
		})
	}
}
