package subscriptions

import "testing"

func TestXHTTPHTTP3SeparateDownload(t *testing.T) {
	endpoints := map[byte]string{'4': "127.0.0.1", '6': "::1"}
	for _, mode := range []string{"auto", "stream-up", "packet-up"} {
		for _, legs := range []string{"44", "46", "64", "66"} {
			for _, fingerprint := range []string{"default", "chrome"} {
				name := "family-xhttp-h3-split-" + mode + "-" + legs + "-" + fingerprint
				t.Run(name, func(t *testing.T) {
					alpn := []any{"h3"}
					proxy := xhttpTLSFixtureProxy(mode, alpn, true)
					proxy["server"] = endpoints[legs[0]]
					download := proxy["xhttp-opts"].(map[string]any)["download-settings"].(map[string]any)
					download["server"] = endpoints[legs[1]]
					if legs[0] != legs[1] {
						download["alpn"] = alpn
					}
					const up = "streamSettings."
					const down = "streamSettings.xhttpSettings.extra.downloadSettings."
					want := map[string]any{
						up + "security":                           "tls",
						up + "tlsSettings.alpn":                   alpn,
						up + "xhttpSettings.mode":                 mode,
						down + "security":                         "tls",
						down + "tlsSettings.alpn":                 alpn,
						down + "tlsSettings.pinnedPeerCertSha256": xhttpTLSFixturePin,
						"mux.enabled":                             true,
						"mux.xudpProxyUDP443":                     "allow",
					}
					if fingerprint == "chrome" {
						proxy["client-fingerprint"] = fingerprint
						want[up+"tlsSettings.fingerprint"] = fingerprint
						want[down+"tlsSettings.fingerprint"] = fingerprint
					}
					testMihomoCompatibleConfig(t, name, proxy, want, up+"sockopt", down+"sockopt")
				})
			}
		}
	}
}

func TestXHTTPHTTP3SeparateLiteralFamily(t *testing.T) {
	for _, family := range []struct{ preference, host, strategy, pair string }{
		{"ipv4", "127.0.0.1", "ForceIPv4", "4-4"}, {"ipv6", "::1", "ForceIPv6", "6-6"},
	} {
		for _, mode := range []string{"auto", "stream-up", "packet-up"} {
			for _, fingerprint := range []string{"default", "chrome"} {
				name := "family-xhttp-h3-ip-family-" + family.preference + "-" + mode + "-" + family.pair + "-" + fingerprint
				t.Run(name, func(t *testing.T) {
					alpn := []any{"h3"}
					proxy := xhttpTLSFixtureProxy(mode, alpn, true)
					proxy["server"], proxy["ip-version"] = family.host, family.preference
					if fingerprint == "chrome" {
						proxy["client-fingerprint"] = fingerprint
					}
					download := proxy["xhttp-opts"].(map[string]any)["download-settings"].(map[string]any)
					download["server"] = family.host
					const up = "streamSettings."
					const down = "streamSettings.xhttpSettings.extra.downloadSettings."
					want := map[string]any{
						up + "security":                 "tls",
						down + "security":               "tls",
						up + "tlsSettings.alpn":         alpn,
						down + "tlsSettings.alpn":       alpn,
						up + "sockopt.domainStrategy":   family.strategy,
						down + "sockopt.domainStrategy": family.strategy,
						up + "xhttpSettings.mode":       mode,
						"mux.xudpProxyUDP443":           "allow",
					}
					if fingerprint == "chrome" {
						want[up+"tlsSettings.fingerprint"] = fingerprint
						want[down+"tlsSettings.fingerprint"] = fingerprint
					}
					testMihomoCompatibleConfig(t, name, proxy, want, up+"sockopt.happyEyeballs", down+"sockopt.happyEyeballs")
				})
			}
		}
	}
}

func TestXHTTPHTTP3SeparateRejectsUnprovedOptions(t *testing.T) {
	for _, c := range []struct {
		name, mode, rootALPN string
		options              map[string]any
	}{
		{"plaintext-down", "packet-up", "h3", map[string]any{"tls": false}},
		{"different-profile", "packet-up", "h3", map[string]any{"client-fingerprint": "chrome"}},
		{"hostname-down", "packet-up", "h3", map[string]any{"server": "down.fixture.test"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			proxy := xhttpTLSFixtureProxy(c.mode, []any{c.rootALPN}, true)
			proxy["server"] = "127.0.0.1"
			download := proxy["xhttp-opts"].(map[string]any)["download-settings"].(map[string]any)
			for field, value := range c.options {
				download[field] = value
			}
			clashEquivalent357Unavailable(t, proxy)
		})
	}
	for _, tc := range []struct{ name, preference, up, down string }{
		{"ipv4-wrong-download", "ipv4", "127.0.0.1", "::1"},
		{"ipv6-wrong-upload", "ipv6", "127.0.0.1", "::1"},
		{"ipv4-with-name", "ipv4", "up.fixture.test", "127.0.0.1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			proxy := xhttpTLSFixtureProxy("auto", []any{"h3"}, true)
			proxy["server"], proxy["ip-version"] = tc.up, tc.preference
			proxy["xhttp-opts"].(map[string]any)["download-settings"].(map[string]any)["server"] = tc.down
			clashEquivalent357Unavailable(t, proxy)
		})
	}
}
