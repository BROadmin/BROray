package subscriptions

import (
	"testing"

	"github.com/BROadmin/broray/areas/servers"
	"github.com/BROadmin/broray/internal/clashimport"
)

func TestMihomoHTTPUpgradeEDPrecedence(t *testing.T) {
	for _, spec := range []struct {
		name, path, expected string
		size                 int
	}{
		{"ordinary", "/upgrade", "/upgrade", 0},
		{"zero-overrides", "/upgrade?ed=0", "/upgrade?ed=0", 2048},
		{"negative-disables", "/upgrade?ed=-1", "/upgrade?ed=0", 0},
	} {
		t.Run(spec.name, func(t *testing.T) {
			p := clashEquivalent357WS()
			p["ws-opts"] = map[string]any{"path": spec.path, "v2ray-http-upgrade": true,
				"max-early-data": spec.size, "early-data-header-name": "X-ED"}
			clashMapped357Roundtrip(t, p, map[string]any{
				"streamSettings.network": "httpupgrade", "streamSettings.httpupgradeSettings.path": spec.expected,
			})
		})
	}
}

func TestMihomoHTTPUpgradeUnverifiedEarlyDataRemainsUnavailable(t *testing.T) {
	const key = "dGhlIHNhbXBsZSBub25jZQ=="
	for _, spec := range []struct {
		name, path string
		fast       bool
		headers    map[string]any
	}{
		{"query", "/upgrade?token=357", false, nil},
		{"query-after-zero", "/upgrade?ed=0&token=357", false, nil},
		{"decoded-ed", "/upgrade%3Fed%3D64", false, nil},
		{"positive-header-data", "/upgrade?ed=2048", false, nil},
		{"keyless-fast-open", "/upgrade", true, nil},
		{"fast-open-with-explicit-headers", "/upgrade", true, map[string]any{"Sec-WebSocket-Key": key, "Sec-WebSocket-Version": "13"}},
	} {
		t.Run(spec.name, func(t *testing.T) {
			p := clashEquivalent357WS()
			options := map[string]any{"path": spec.path, "v2ray-http-upgrade": true, "v2ray-http-upgrade-fast-open": spec.fast}
			if spec.headers != nil {
				options["headers"] = spec.headers
			}
			p["ws-opts"] = options
			result, err := clashimport.ConvertNode(p, importChecks())
			if err != nil || result.Unavailable == nil || result.Capability == nil ||
				result.NativeOutbound != nil || result.Link != "" {
				t.Fatalf("non-equivalent path did not remain unavailable: %v", err)
			}
			if result.Unavailable.Fields["ws-opts"].(map[string]any)["path"] != spec.path {
				t.Fatal("original query was lost")
			}
		})
	}
}

func TestMihomoHTTPUpgradeNormalizedPaths(t *testing.T) {
	for _, spec := range []struct{ name, path, expected string }{
		{"relative-unchanged", "folder/node", "folder/node"},
		{"unicode", "/%D1%82%D0%B5%D1%81%D1%82%20node", "/тест node"},
		{"encoded-slash", "/one%2ftwo", "/one/two"},
		{"encoded-percent", "/percent%252F", "/percent%2F"},
		{"encoded-delimiters", "/literal%3Fq%3Done%23fragment", "/literal?q=one#fragment"},
		{"bare-question", "/force?", "/force"},
		{"fragment", "/fragment#ignored", "/fragment"},
		{"empty-fragment", "/fragment#", "/fragment"},
	} {
		t.Run(spec.name, func(t *testing.T) {
			p := clashEquivalent357WS()
			p["ws-opts"] = map[string]any{"path": spec.path, "v2ray-http-upgrade": true}
			clashMapped357Roundtrip(t, p, map[string]any{
				"streamSettings.network": "httpupgrade", "streamSettings.httpupgradeSettings.path": spec.expected,
			})
		})
	}
}

func TestMihomoHTTPUpgradeRejectsDuplicateHeaderNames(t *testing.T) {
	p := clashEquivalent357WS()
	p["ws-opts"] = map[string]any{"path": "/upgrade", "v2ray-http-upgrade": true, "headers": map[string]any{
		"Sec-WebSocket-Key": "first", "sec-websocket-key": "second",
	}}
	if result, err := clashimport.ConvertNode(p, importChecks()); err == nil ||
		result.NativeOutbound != nil || result.Unavailable != nil || result.Link != "" {
		t.Fatal("duplicate case-insensitive headers passed source validation")
	}
}

func TestMihomoVMessWebSocketAuthority(t *testing.T) {
	const hostname = "vmess.fixture.test"
	for _, carrier := range []struct{ network, path string }{
		{"ws", "/one/two"},
		{"httpupgrade", "/one%2ftwo"},
	} {
		for _, spec := range []struct{ name, host, expected string }{
			{"default-host", "", hostname},
			{"explicit-host", "route.fixture.test", "route.fixture.test"},
		} {
			t.Run(carrier.network+"/"+spec.name, func(t *testing.T) {
				p := clashMapped357Base("vmess")
				p["server"], p["network"], p["tls"], p["udp"] = hostname, "ws", true, true
				p["servername"], p["client-fingerprint"], p["ip-version"] = "tls.fixture.test", "firefox", "ipv4"
				options := map[string]any{"path": carrier.path}
				if carrier.network == "httpupgrade" {
					options["v2ray-http-upgrade"] = true
				}
				if spec.host != "" {
					options["headers"] = map[string]any{"hOsT": spec.host}
				}
				p["ws-opts"] = options
				settings := "streamSettings." + carrier.network + "Settings"
				testMihomoCompatibleConfig(t, spec.name, p, map[string]any{
					"streamSettings.network":                 carrier.network,
					settings + ".host":                       spec.expected,
					settings + ".path":                       "/one/two",
					"streamSettings.tlsSettings.serverName":  "tls.fixture.test",
					"streamSettings.tlsSettings.fingerprint": "firefox",
				})
			})
		}
	}
}

func TestMihomoVMessWebSocketAuthorityLiveRefresh(t *testing.T) {
	const oldURI = "vmess://00000000-0000-4000-8000-000000000357@vmess.fixture.test:39180?encryption=auto&security=tls&sni=tls.fixture.test&path=%2Fauthority&fp=firefox&type="
	const body = `proxies:
  - name: Carrier
    type: vmess
    server: vmess.fixture.test
    port: 39180
    uuid: 00000000-0000-4000-8000-000000000357
    alterId: 0
    cipher: auto
    network: ws
    tls: true
    servername: tls.fixture.test
    client-fingerprint: firefox
    udp: true
    ws-opts: {path: /authority`
	for _, carrier := range []struct{ network, options string }{
		{"ws", ""},
		{"httpupgrade", ", v2ray-http-upgrade: true"},
	} {
		t.Run(carrier.network, func(t *testing.T) {
			uri := oldURI + carrier.network + "#Carrier"
			native, parseErr := servers.ParseLink(uri, "vmess-transport-identity", nil)
			if parseErr != nil {
				t.Fatal(parseErr)
			}
			nativeKey, err := servers.ContinuityKey(native)
			if err != nil {
				t.Fatal(err)
			}
			native["sourceFormat"] = "clash-yaml"
			legacyKey, err := servers.ContinuityKey(native)
			if err != nil || legacyKey == nativeKey {
				t.Fatal("Mihomo HTTP authority migration leaked to native profiles", err)
			}
			hostField := "streamSettings." + carrier.network + "Settings.host"
			testMihomoEncoderLiveRefresh(t, uri, body+carrier.options+"}\n", func(r servers.Record) bool {
				out, err := servers.Outbound(r)
				_, hasHost := clashMapped357At(out, hostField)
				return err == nil && !hasHost
			}, func(r servers.Record) bool {
				out, err := servers.Outbound(r)
				host, _ := clashMapped357At(out, hostField)
				sni, _ := clashMapped357At(out, "streamSettings.tlsSettings.serverName")
				return err == nil && host == "vmess.fixture.test" && sni == "tls.fixture.test"
			})
		})
	}
}
