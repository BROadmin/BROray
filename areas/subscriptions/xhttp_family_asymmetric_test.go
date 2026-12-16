package subscriptions

import "testing"

func TestXHTTPTLSFamilySeparateALPN(t *testing.T) {
	alpns := []struct {
		name string
		list []any
	}{
		{"default", []any{}},
		{"h2", []any{"h2"}},
		{"mixed", []any{"h2", "http/1.1"}},
	}
	for _, mode := range []string{"auto", "stream-up", "packet-up"} {
		for _, up := range alpns {
			for _, down := range alpns {
				if up.name == down.name {
					continue
				}
				for _, preference := range []struct{ mihomo, family string }{
					{"ipv4-prefer", "v4"}, {"ipv6-prefer", "v6"},
				} {
					name := "family-xhttp-asym-" + mode + "-" + up.name + "-" + down.name + "-" + preference.family
					t.Run(name, func(t *testing.T) {
						p := xhttpTLSFixtureProxy(mode, up.list, true)
						p["server"], p["ip-version"] = "up.fixture.test", preference.mihomo
						options := p["xhttp-opts"].(map[string]any)["download-settings"].(map[string]any)
						options["server"], options["alpn"] = "down.fixture.test", down.list
						want := map[string]any{"mux.enabled": true, "mux.xudpProxyUDP443": "allow"}
						var absent []string
						for _, leg := range []struct {
							prefix string
							alpn   []any
						}{
							{"streamSettings.", up.list},
							{"streamSettings.xhttpSettings.extra.downloadSettings.", down.list},
						} {
							want[leg.prefix+"tlsSettings.pinnedPeerCertSha256"] = xhttpTLSFixturePin
							want[leg.prefix+"sockopt.happyEyeballs.prioritizeIPv6"] = preference.family == "v6"
							if len(leg.alpn) == 0 && leg.prefix == "streamSettings." {
								absent = append(absent, leg.prefix+"tlsSettings.alpn")
							} else {
								want[leg.prefix+"tlsSettings.alpn"] = leg.alpn
							}
						}
						testMihomoCompatibleConfig(t, name, p, want, absent...)
					})
				}
			}
		}
	}
}

func TestXHTTPTLSFamilyRejectsMixedHTTP1Leg(t *testing.T) {
	for _, pair := range [][2]string{{"h2", "http/1.1"}, {"http/1.1", "h2"}} {
		p := xhttpTLSFixtureProxy("auto", []any{pair[0]}, true)
		p["ip-version"] = "ipv4-prefer"
		p["xhttp-opts"].(map[string]any)["download-settings"].(map[string]any)["alpn"] = []any{pair[1]}
		clashEquivalent357Unavailable(t, p)
	}
}
