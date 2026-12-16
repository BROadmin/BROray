package subscriptions

import "testing"

func TestXHTTPTLSFamilyAdditionalALPN(t *testing.T) {
	for _, profile := range []struct {
		name  string
		alpn  []any
		modes []string
	}{
		{"default", nil, []string{"auto", "stream-one", "stream-up", "packet-up"}},
		{"mixed", []any{"h2", "http/1.1"}, []string{"auto", "stream-one", "stream-up", "packet-up"}},
		{"h1", []any{"http/1.1"}, []string{"auto", "packet-up"}},
	} {
		for _, mode := range profile.modes {
			for _, separate := range []bool{false, true} {
				if separate && mode == "stream-one" {
					continue
				}
				for _, preference := range []struct{ mihomo, family string }{
					{"ipv4-prefer", "v4"}, {"ipv6-prefer", "v6"},
				} {
					p := xhttpTLSFixtureProxy(mode, profile.alpn, separate)
					p["server"], p["ip-version"] = xhttpTLSFixtureName, preference.mihomo
					topology := "single"
					prefixes := []string{"streamSettings."}
					if separate {
						topology = "split"
						p["server"] = "up.fixture.test"
						p["xhttp-opts"].(map[string]any)["download-settings"].(map[string]any)["server"] = "down.fixture.test"
						prefixes = append(prefixes, "streamSettings.xhttpSettings.extra.downloadSettings.")
					}
					name := "family-xhttp-" + topology + "-" + mode + "-" + profile.name + "-" + preference.family
					t.Run(name, func(t *testing.T) {
						want := map[string]any{"mux.enabled": true, "mux.concurrency": -1, "mux.xudpProxyUDP443": "allow"}
						var absent []string
						for _, prefix := range prefixes {
							want[prefix+"security"] = "tls"
							want[prefix+"tlsSettings.pinnedPeerCertSha256"] = xhttpTLSFixturePin
							want[prefix+"sockopt.domainStrategy"] = "ForceIP"
							want[prefix+"sockopt.happyEyeballs.prioritizeIPv6"] = preference.family == "v6"
							if len(profile.alpn) == 0 {
								absent = append(absent, prefix+"tlsSettings.alpn")
							} else {
								want[prefix+"tlsSettings.alpn"] = profile.alpn
							}
						}
						testMihomoCompatibleConfig(t, name, p, want, absent...)
					})
				}
			}
		}
	}
}
