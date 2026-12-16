package subscriptions

import "testing"

func TestXHTTPHTTP3StrictLiteralFamily(t *testing.T) {
	for _, transport := range []struct {
		name, upload, download string
		modes                  []string
	}{
		{"single", "h3", "", []string{"auto", "stream-one", "stream-up", "packet-up"}},
		{"mixed", "h2", "h3", []string{"auto", "stream-up", "packet-up"}},
		{"mixed", "h3", "h2", []string{"auto", "stream-up", "packet-up"}},
	} {
		for _, address := range []struct{ preference, host, strategy string }{
			{"ipv4", "127.0.0.1", "ForceIPv4"}, {"ipv6", "::1", "ForceIPv6"},
		} {
			for _, mode := range transport.modes {
				for _, profile := range []string{"default", "chrome"} {
					name := "family-xhttp-h3-strict-" + transport.name + "-" + address.preference + "-" + mode + "-" + transport.upload
					if transport.download != "" {
						name += "-" + transport.download
					}
					t.Run(name+"-"+profile, func(t *testing.T) {
						proxy := xhttpTLSFixtureProxy(mode, []any{transport.upload}, transport.download != "")
						proxy["server"], proxy["ip-version"] = address.host, address.preference
						const up = "streamSettings."
						const down = "streamSettings.xhttpSettings.extra.downloadSettings."
						want := map[string]any{
							up + "security":               "tls",
							up + "xhttpSettings.mode":     mode,
							up + "tlsSettings.alpn":       []any{transport.upload},
							up + "sockopt.domainStrategy": address.strategy,
							"mux.enabled":                 true,
							"mux.xudpProxyUDP443":         "allow",
						}
						absent := []string{up + "sockopt.happyEyeballs"}
						if profile == "chrome" {
							proxy["client-fingerprint"] = profile
							want[up+"tlsSettings.fingerprint"] = profile
						}
						if transport.download != "" {
							download := proxy["xhttp-opts"].(map[string]any)["download-settings"].(map[string]any)
							download["server"], download["alpn"] = address.host, []any{transport.download}
							want[down+"security"] = "tls"
							want[down+"tlsSettings.alpn"] = []any{transport.download}
							want[down+"tlsSettings.pinnedPeerCertSha256"] = xhttpTLSFixturePin
							want[down+"sockopt.domainStrategy"] = address.strategy
							if profile == "chrome" {
								want[down+"tlsSettings.fingerprint"] = profile
							}
							absent = append(absent, down+"sockopt.happyEyeballs")
						}
						testMihomoCompatibleConfig(t, name+"-"+profile, proxy, want, absent...)
					})
				}
			}
		}
	}
}

func TestXHTTPHTTP3StrictLiteralFamilyRejectsUnsupported(t *testing.T) {
	for _, test := range []struct {
		name, version, host, downloadHost, uploadALPN, downloadALPN string
		download                                                    map[string]any
	}{
		{"single-name", "ipv4", "up.fixture.test", "", "h3", "", nil},
		{"single-contradiction", "ipv6", "127.0.0.1", "", "h3", "", nil},
		{"mixed-name", "ipv4", "127.0.0.1", "down.fixture.test", "h2", "h3", nil},
		{"mixed-contradiction", "ipv6", "::1", "127.0.0.1", "h3", "h2", nil},
		{"mixed-fingerprint", "ipv4", "127.0.0.1", "127.0.0.1", "h3", "h2", map[string]any{"client-fingerprint": "chrome"}},
		{"mixed-cleartext", "ipv4", "127.0.0.1", "127.0.0.1", "h2", "h3", map[string]any{"tls": false}},
	} {
		t.Run(test.name, func(t *testing.T) {
			proxy := xhttpTLSFixtureProxy("packet-up", []any{test.uploadALPN}, test.downloadHost != "")
			proxy["server"], proxy["ip-version"] = test.host, test.version
			if test.downloadHost != "" {
				down := proxy["xhttp-opts"].(map[string]any)["download-settings"].(map[string]any)
				down["server"], down["alpn"] = test.downloadHost, []any{test.downloadALPN}
				for key, value := range test.download {
					down[key] = value
				}
			}
			clashEquivalent357Unavailable(t, proxy)
		})
	}
}
