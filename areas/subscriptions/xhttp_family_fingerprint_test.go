package subscriptions

import "testing"

func TestXHTTPTLSFamilySeparateFingerprint(t *testing.T) {
	alpns := []struct {
		name string
		list []any
	}{
		{"default", []any{}}, {"h2", []any{"h2"}}, {"mixed", []any{"h2", "http/1.1"}}, {"h1", []any{"http/1.1"}},
	}
	for _, mode := range []string{"auto", "stream-up", "packet-up"} {
		for _, up := range alpns {
			for _, down := range alpns {
				if (up.name == "h1" || down.name == "h1") && (up.name != down.name || mode == "stream-up") {
					continue
				}
				for _, fp := range []struct{ name, up, down string }{{"up-chrome", "chrome", ""}, {"down-chrome", "", "chrome"}} {
					for _, pref := range []struct{ value, family string }{{"ipv4-prefer", "v4"}, {"ipv6-prefer", "v6"}} {
						name := "family-xhttp-fp-" + mode + "-" + up.name + "-" + down.name + "-" + fp.name + "-" + pref.family
						t.Run(name, func(t *testing.T) {
							p := xhttpTLSFixtureProxy(mode, up.list, true)
							p["server"], p["ip-version"] = "up.fixture.test", pref.value
							if fp.up != "" {
								p["client-fingerprint"] = fp.up
							}
							download := p["xhttp-opts"].(map[string]any)["download-settings"].(map[string]any)
							download["server"], download["alpn"], download["client-fingerprint"] = "down.fixture.test", down.list, fp.down
							const primary = "streamSettings."
							const secondary = "streamSettings.xhttpSettings.extra.downloadSettings."
							want := map[string]any{
								primary + "tlsSettings.pinnedPeerCertSha256":       xhttpTLSFixturePin,
								secondary + "tlsSettings.pinnedPeerCertSha256":     xhttpTLSFixturePin,
								secondary + "tlsSettings.fingerprint":              fp.down,
								primary + "sockopt.happyEyeballs.prioritizeIPv6":   pref.family == "v6",
								secondary + "sockopt.happyEyeballs.prioritizeIPv6": pref.family == "v6",
								"mux.enabled": true, "mux.xudpProxyUDP443": "allow",
							}
							want[primary+"tlsSettings.fingerprint"] = "chrome"
							testMihomoCompatibleConfig(t, name, p, want)
						})
					}
				}
			}
		}
	}
}
