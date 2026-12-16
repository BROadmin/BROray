package subscriptions

import "testing"

func TestXHTTPHTTP3MixedSeparate(t *testing.T) {
	endpoints := map[byte]string{'4': "127.0.0.1", '6': "::1"}
	for _, mode := range []string{"auto", "stream-up", "packet-up"} {
		for _, pair := range []struct{ up, down string }{{"h2", "h3"}, {"h3", "h2"}} {
			for _, families := range []string{"44", "46", "64", "66"} {
				for _, fingerprint := range []string{"default", "chrome"} {
					name := "family-xhttp-h3-mixed-" + mode + "-" + pair.up + "-" + pair.down + "-" + families + "-" + fingerprint
					t.Run(name, func(t *testing.T) {
						proxy := xhttpTLSFixtureProxy(mode, []any{pair.up}, true)
						proxy["server"] = endpoints[families[0]]
						options := proxy["xhttp-opts"].(map[string]any)["download-settings"].(map[string]any)
						options["server"], options["alpn"] = endpoints[families[1]], []any{pair.down}
						const up = "streamSettings."
						const down = "streamSettings.xhttpSettings.extra.downloadSettings."
						want := map[string]any{
							up + "security":                           "tls",
							up + "tlsSettings.alpn":                   []any{pair.up},
							up + "xhttpSettings.mode":                 mode,
							down + "security":                         "tls",
							down + "tlsSettings.alpn":                 []any{pair.down},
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
}

func TestXHTTPHTTP3MixedRejectsUnprovedOptions(t *testing.T) {
	for _, test := range []struct {
		name        string
		root, down  []any
		rootVersion string
		download    map[string]any
	}{
		{"h3-h1", []any{"h3"}, []any{"http/1.1"}, "", nil},
		{"h1-h3", []any{"http/1.1"}, []any{"h3"}, "", nil},
		{"h3-h2-http1", []any{"h3"}, []any{"h2", "http/1.1"}, "", nil},
		{"default-h3", nil, []any{"h3"}, "", nil},
		{"h3-default", []any{"h3"}, []any{}, "", nil},
		{"hostname", []any{"h2"}, []any{"h3"}, "", map[string]any{"server": "down.fixture.test"}},
		{"fingerprint", []any{"h3"}, []any{"h2"}, "", map[string]any{"client-fingerprint": "chrome"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			proxy := xhttpTLSFixtureProxy("packet-up", test.root, true)
			proxy["server"] = "127.0.0.1"
			if test.rootVersion != "" {
				proxy["ip-version"] = test.rootVersion
			}
			down := proxy["xhttp-opts"].(map[string]any)["download-settings"].(map[string]any)
			down["server"], down["alpn"] = "::1", test.down
			for key, value := range test.download {
				down[key] = value
			}
			clashEquivalent357Unavailable(t, proxy)
		})
	}
}
