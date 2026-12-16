package subscriptions

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/BROadmin/broray/areas/servers"
	"github.com/BROadmin/broray/internal/clashimport"
)

func ssUOTProbe() map[string]any {
	p := clashMapped357Base("ss")
	p["server"], p["port"], p["udp"] = "127.0.0.1", 39180, true
	p["password"] = "fixture-only-transport-ss"
	return p
}

func TestMihomoSSUOTDisabled(t *testing.T) {
	baseline, _ := clashFull357Record(t, ssUOTProbe())
	wantKey, err := servers.CanonicalKey(baseline)
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"absent", "off"} {
		for _, version := range []int{-1, 0, 1, 2} {
			label := fmt.Sprintf("%s-%d", mode, version)
			t.Run(label, func(t *testing.T) {
				p := ssUOTProbe()
				if mode == "off" {
					p["udp-over-tcp"] = false
				}
				if version >= 0 {
					p["udp-over-tcp-version"] = version
				}
				testMihomoCompatibleConfig(t, "ss-uot-"+label, p, map[string]any{"protocol": "shadowsocks"}, "settings.udpOverTcp", "settings.udpOverTcpVersion", "mux")
				r, _ := clashFull357Record(t, p)
				if key, err := servers.CanonicalKey(r); err != nil || key != wantKey {
					t.Fatal("disabled UoT changed connection identity")
				}
			})
		}
	}
}

func TestMihomoSSUOTUnavailable(t *testing.T) {
	for _, version := range []int{0, 1, 2} {
		t.Run(fmt.Sprint(version), func(t *testing.T) {
			p := ssUOTProbe()
			p["udp-over-tcp"], p["udp-over-tcp-version"] = true, version
			clashEquivalent357Unavailable(t, p)
		})
	}
	t.Run("kcptun-forces-UoT", func(t *testing.T) {
		p := ssUOTProbe()
		p["plugin"], p["plugin-opts"] = "kcptun", map[string]any{}
		p["udp-over-tcp"], p["udp-over-tcp-version"] = false, 1
		clashEquivalent357Unavailable(t, p)
	})
	t.Run("disabled-udp-policy", func(t *testing.T) {
		p := ssUOTProbe()
		p["udp"], p["udp-over-tcp"], p["udp-over-tcp-version"] = false, false, 2
		clashEquivalent357Unavailable(t, p)
	})
}

func TestMihomoSSUOTInvalidVersion(t *testing.T) {
	for _, version := range []any{-1, 3, 1.5, "invalid"} {
		p := ssUOTProbe()
		p["udp-over-tcp"], p["udp-over-tcp-version"] = false, version
		if in, err := clashimport.ConvertNode(p, importChecks()); err == nil || in.Link != "" {
			t.Fatalf("invalid source version %v accepted", version)
		}
	}
}

func TestMihomoSSHTTPUpgradePlugin(t *testing.T) {
	for _, spec := range []struct {
		name, cipher, path, host string
		headers                  map[string]any
	}{
		{"default", "aes-128-gcm", "/", "bing.com", nil},
		{"override", "aes-256-gcm", "/ss-upgrade", "override.fixture.test", map[string]any{"host": "override.fixture.test"}},
		{"chacha", "chacha20-ietf-poly1305", "/ss-upgrade", "override.fixture.test", map[string]any{"Host": "override.fixture.test"}},
	} {
		t.Run(spec.name, func(t *testing.T) {
			p := ssUOTProbe()
			p["cipher"], p["plugin"] = spec.cipher, "v2ray-plugin"
			options := map[string]any{"mode": "websocket", "mux": false, "v2ray-http-upgrade": true}
			if spec.headers != nil {
				options["host"], options["path"], options["headers"] = "unused.fixture.test", spec.path, spec.headers
			}
			p["plugin-opts"] = options
			testMihomoCompatibleConfig(t, spec.name, p, map[string]any{
				"protocol":                                "shadowsocks",
				"settings.servers.0.method":               spec.cipher,
				"streamSettings.network":                  "httpupgrade",
				"streamSettings.httpupgradeSettings.path": spec.path,
				"streamSettings.httpupgradeSettings.host": spec.host,
			}, "streamSettings.wsSettings", "streamSettings.tlsSettings", "mux")
		})
	}
}

func TestMihomoSSHTTPUpgradePluginUnavailable(t *testing.T) {
	for _, spec := range []struct {
		name string
		set  func(map[string]any, map[string]any)
	}{
		{"tls", func(_, o map[string]any) { o["tls"] = true }},
		{"tls-client-fingerprint", func(p, o map[string]any) {
			o["tls"] = true
			o["fingerprint"] = strings.Repeat("a", 64)
			p["client-fingerprint"] = "chrome"
		}},
		{"fast-open", func(_, o map[string]any) { o["v2ray-http-upgrade-fast-open"] = true }},
		{"default-mux", func(_, o map[string]any) { delete(o, "mux") }},
		{"enabled-mux", func(_, o map[string]any) { o["mux"] = true }},
		{"query", func(_, o map[string]any) { o["path"] = "/ss-upgrade?route=static" }},
		{"early-data", func(_, o map[string]any) { o["path"] = "/ss-upgrade?ed=64" }},
		{"reserved-header", func(_, o map[string]any) { o["headers"] = map[string]any{"Connection": "close"} }},
		{"uot", func(p, _ map[string]any) { p["udp-over-tcp"] = true }},
		{"udp-omitted", func(p, _ map[string]any) { delete(p, "udp") }},
		{"aes-ccm", func(p, _ map[string]any) {
			p["cipher"] = "2022-blake3-aes-128-ccm"
			p["password"] = base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{1}, 16))
		}},
	} {
		t.Run(spec.name, func(t *testing.T) {
			p := ssUOTProbe()
			options := map[string]any{"mode": "websocket", "mux": false, "v2ray-http-upgrade": true}
			p["plugin"], p["plugin-opts"] = "v2ray-plugin", options
			spec.set(p, options)
			clashEquivalent357Unavailable(t, p)
		})
	}
}

func TestMihomoSSHTTPUpgradeStaticHeaders(t *testing.T) {
	p := ssUOTProbe()
	p["plugin"] = "v2ray-plugin"
	p["plugin-opts"] = map[string]any{
		"mode": "websocket", "mux": false, "v2ray-http-upgrade": true, "path": "/header-test",
		"host": "unused.fixture.test", "headers": map[string]any{
			"hOsT": "front.fixture.test", "authorization": "Bearer synthetic-auth-value",
			"COOKIE": "owned=synthetic-cookie-value", "user-agent": "fixture-agent",
			"x-fixture-route": "synthetic-route-value",
		},
	}
	testMihomoCompatibleConfig(t, "ss-upgrade-static-headers", p, map[string]any{
		"streamSettings.network":                  "httpupgrade",
		"streamSettings.httpupgradeSettings.path": "/header-test",
		"streamSettings.httpupgradeSettings.host": "front.fixture.test",
		"streamSettings.httpupgradeSettings.headers": map[string]any{
			"Authorization": "Bearer synthetic-auth-value", "Cookie": "owned=synthetic-cookie-value",
			"User-Agent": "fixture-agent", "X-Fixture-Route": "synthetic-route-value",
		},
	}, "streamSettings.wsSettings")
	record, _ := clashFull357Record(t, p)
	public, err := json.Marshal(servers.MaskRecord(record))
	if err != nil {
		t.Fatal(err)
	}
	for _, private := range []string{"synthetic-auth-value", "synthetic-cookie-value", "synthetic-route-value"} {
		if strings.Contains(string(public), private) {
			t.Fatal("public record exposes a private header")
		}
	}
}

func TestMihomoSSHTTPUpgradeUnsupportedHeaders(t *testing.T) {
	for _, headers := range []map[string]any{
		{"Host": "a.fixture.test", "host": "b.fixture.test"},
		{"X-Fixture-Route": "one", "x-fixture-route": "two"},
		{"Sec-WebSocket-Protocol": "custom"},
		{"Content-Length": "10"},
		{"Proxy-Authorization": "synthetic-proxy-auth"},
		{"X-One": strings.Repeat("a", 3000), "X-Two": strings.Repeat("b", 3000), "X-Three": strings.Repeat("c", 3000)},
	} {
		p := ssUOTProbe()
		p["plugin"] = "v2ray-plugin"
		p["plugin-opts"] = map[string]any{
			"mode": "websocket", "mux": false, "v2ray-http-upgrade": true, "headers": headers,
		}
		clashEquivalent357Unavailable(t, p)
	}
}

func TestMihomoSSHTTPUpgradeNormalizedPaths(t *testing.T) {
	for _, spec := range []struct{ name, source, target string }{
		{"relative", "folder/node", "/folder/node"},
		{"ed-zero", "/ed-zero?ed=0", "/ed-zero"},
		{"ed-negative", "ed-negative?ed=-17", "/ed-negative"},
		{"unicode", "/%D1%82%D0%B5%D1%81%D1%82%20node", "/тест node"},
		{"slash", "/one%2ftwo", "/one/two"},
		{"percent", "/percent%252F", "/percent%2F"},
		{"delimiters", "/literal%3Fq%3Done%23fragment", "/literal?q=one#fragment"},
		{"bare-question", "/force?", "/force"},
		{"fragment", "/fragment#ignored", "/fragment"},
	} {
		t.Run(spec.name, func(t *testing.T) {
			p := ssUOTProbe()
			p["plugin"] = "v2ray-plugin"
			p["plugin-opts"] = map[string]any{
				"mode": "websocket", "mux": false, "v2ray-http-upgrade": true, "path": spec.source,
			}
			testMihomoCompatibleConfig(t, spec.name, p, map[string]any{
				"streamSettings.network":                  "httpupgrade",
				"streamSettings.httpupgradeSettings.path": spec.target,
			}, "streamSettings.wsSettings")
		})
	}

	p := ssUOTProbe()
	p["plugin"] = "v2ray-plugin"
	options := map[string]any{"mode": "websocket", "mux": false, "v2ray-http-upgrade": true, "path": "/folder/node"}
	p["plugin-opts"] = options
	plain, _ := clashFull357Record(t, p)
	options["path"] = "folder/node?ed=0"
	withED, _ := clashFull357Record(t, p)
	plainKey, plainErr := servers.CanonicalKey(plain)
	withEDKey, withEDErr := servers.CanonicalKey(withED)
	if plainErr != nil || withEDErr != nil || plainKey != withEDKey {
		t.Fatal("equivalent HTTPUpgrade paths changed the server identity")
	}
}

func TestMihomoSSHTTPUpgradeUnsupportedPaths(t *testing.T) {
	for _, spec := range []struct{ name, path string }{
		{"query", "/route?access=static"},
		{"ed-and-query", "/route?ed=0&access=static"},
		{"positive-ed", "/route?ed=64"},
		{"duplicate-ed", "/route?ed=0&ed=-1"},
		{"invalid-ed", "/route?ed=no"},
		{"empty-ed", "/route?ed="},
		{"decoded-ed", "/route%3Fed%3D64"},
		{"encoded-control", "/route%00"},
		{"authority", "//example.test/route"},
		{"absolute-uri", "https://example.test/route"},
	} {
		t.Run(spec.name, func(t *testing.T) {
			p := ssUOTProbe()
			p["plugin"] = "v2ray-plugin"
			p["plugin-opts"] = map[string]any{
				"mode": "websocket", "mux": false, "v2ray-http-upgrade": true, "path": spec.path,
			}
			clashEquivalent357Unavailable(t, p)
		})
	}
}

func TestMihomoSSHTTPUpgradeExtendedCiphers(t *testing.T) {
	for _, spec := range []struct {
		cipher   string
		keyBytes int
		keyChain bool
	}{
		{"2022-blake3-aes-128-gcm", 16, false},
		{"2022-blake3-aes-128-gcm", 16, true},
		{"2022-blake3-aes-256-gcm", 32, false},
		{"2022-blake3-aes-256-gcm", 32, true},
		{"2022-blake3-chacha20-poly1305", 32, false},
		{"xchacha20-ietf-poly1305", 0, false},
	} {
		label := spec.cipher
		if spec.keyChain {
			label += "-chain"
		}
		t.Run(label, func(t *testing.T) {
			p := ssUOTProbe()
			p["cipher"], p["plugin"] = spec.cipher, "v2ray-plugin"
			p["plugin-opts"] = map[string]any{"mode": "websocket", "mux": false, "v2ray-http-upgrade": true}
			if spec.keyBytes > 0 {
				password := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{1}, spec.keyBytes))
				if spec.keyChain {
					password += ":" + base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{2}, spec.keyBytes))
				}
				p["password"] = password
			}
			method := spec.cipher
			if method == "xchacha20-ietf-poly1305" {
				method = "xchacha20-poly1305"
			}
			testMihomoCompatibleConfig(t, label, p, map[string]any{
				"protocol":                    "shadowsocks",
				"settings.servers.0.method":   method,
				"settings.servers.0.password": p["password"],
				"streamSettings.network":      "httpupgrade",
			}, "streamSettings.wsSettings", "streamSettings.tlsSettings", "mux")
		})
	}
}
