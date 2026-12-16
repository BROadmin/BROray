package subscriptions

import "testing"

func xhttpPlainHTTP1Proxy(mode string, separate bool) map[string]any {
	proxy := xhttpTLSFixtureProxy(mode, []any{"http/1.1"}, separate)
	proxy["tls"] = false
	delete(proxy, "servername")
	delete(proxy, "fingerprint")
	return proxy
}

func TestXHTTPPlainFamilyHTTP1(t *testing.T) {
	for _, family := range []string{"v4", "v6"} {
		for _, shape := range []struct{ mode, topology string }{
			{"auto", "single"}, {"auto", "split"}, {"auto", "split-explicit"},
			{"packet-up", "single"}, {"packet-up", "split"}, {"packet-up", "split-explicit"},
		} {
			name := "family-xhttp-plain-" + shape.mode + "-" + shape.topology + "-" + family
			t.Run(name, func(t *testing.T) {
				proxy := xhttpPlainHTTP1Proxy(shape.mode, shape.topology != "single")
				proxy["ip-version"] = map[string]string{"v4": "ipv4-prefer", "v6": "ipv6-prefer"}[family]
				proxy["server"] = xhttpTLSFixtureName
				want := map[string]any{"mux.enabled": true, "mux.xudpProxyUDP443": "allow", "streamSettings.security": "none",
					"streamSettings.xhttpSettings.mode":     shape.mode,
					"streamSettings.sockopt.domainStrategy": "ForceIP", "streamSettings.sockopt.happyEyeballs.prioritizeIPv6": family == "v6"}
				absent := []string{"streamSettings.tlsSettings"}
				if shape.topology != "single" {
					const download = "streamSettings.xhttpSettings.extra.downloadSettings."
					proxy["server"] = "up.fixture.test"
					options := proxy["xhttp-opts"].(map[string]any)["download-settings"].(map[string]any)
					options["server"] = "down.fixture.test"
					if shape.topology == "split-explicit" {
						options["tls"], options["alpn"] = false, []any{"http/1.1"}
					}
					want[download+"security"] = "none"
					want[download+"xhttpSettings.mode"] = shape.mode
					want[download+"sockopt.domainStrategy"] = "ForceIP"
					want[download+"sockopt.happyEyeballs.prioritizeIPv6"] = family == "v6"
					absent = append(absent, download+"tlsSettings")
				}
				testMihomoCompatibleConfig(t, name, proxy, want, absent...)
			})
		}
	}
}

func TestXHTTPPlainFamilyRejectsUnprovedOptions(t *testing.T) {
	for _, mode := range []string{"stream-up", "stream-one"} {
		proxy := xhttpPlainHTTP1Proxy(mode, false)
		proxy["ip-version"] = "ipv4-prefer"
		clashEquivalent357Unavailable(t, proxy)
	}
	for _, alpn := range [][]any{nil, {"h2"}, {"h2", "http/1.1"}} {
		proxy := xhttpPlainHTTP1Proxy("packet-up", false)
		if alpn == nil {
			delete(proxy, "alpn")
		} else {
			proxy["alpn"] = alpn
		}
		proxy["ip-version"] = "ipv4-prefer"
		clashEquivalent357Unavailable(t, proxy)
	}
	proxy := xhttpPlainHTTP1Proxy("packet-up", true)
	proxy["ip-version"] = "ipv4-prefer"
	proxy["xhttp-opts"].(map[string]any)["download-settings"].(map[string]any)["alpn"] = []any{"h2"}
	clashEquivalent357Unavailable(t, proxy)
	for _, down := range []map[string]any{{"alpn": []any{"h2"}}, {"tls": true}} {
		proxy = xhttpPlainHTTP1Proxy("auto", true)
		proxy["ip-version"] = "ipv4-prefer"
		options := proxy["xhttp-opts"].(map[string]any)["download-settings"].(map[string]any)
		for key, value := range down {
			options[key] = value
		}
		clashEquivalent357Unavailable(t, proxy)
	}
}
