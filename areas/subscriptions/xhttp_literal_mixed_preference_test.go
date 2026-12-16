package subscriptions

import (
	"errors"
	"testing"

	"github.com/BROadmin/broray/internal/clashimport"
)

func TestXHTTPNamedHTTP2LiteralHTTP3Preference(t *testing.T) {
	const root = "streamSettings."
	const fetch = root + "xhttpSettings.extra.downloadSettings."
	ip := map[string]string{"4": "127.0.0.1", "6": "::1"}
	for _, mode := range []string{"auto", "stream-up", "packet-up"} {
		for _, pair := range [][2]string{{"h2", "h3"}, {"h3", "h2"}} {
			for _, preferred := range []string{"4", "6"} {
				for _, literal := range []string{"4", "6"} {
					for _, fingerprint := range []string{"default", "chrome"} {
						name := "literal-mixed-pref-" + mode + "-" + pair[0] + "-" + pair[1] + "-" + preferred + "-" + literal + "-" + fingerprint
						t.Run(name, func(t *testing.T) {
							p := xhttpTLSFixtureProxy(mode, []any{pair[0]}, true)
							down := p["xhttp-opts"].(map[string]any)["download-settings"].(map[string]any)
							p["server"], down["server"] = "up.fixture.test", ip[literal]
							if pair[0] == "h3" {
								p["server"], down["server"] = ip[literal], "down.fixture.test"
							}
							down["alpn"] = []any{pair[1]}
							p["ip-version"] = "ipv" + preferred + "-prefer"
							socket := map[string]any{"domainStrategy": "ForceIP", "happyEyeballs": map[string]any{
								"tryDelayMs": 300, "prioritizeIPv6": preferred == "6", "interleave": 1, "maxConcurrentTry": 2,
							}}
							want := map[string]any{
								root + "sockopt":                 socket,
								fetch + "sockopt":                socket,
								root + "tlsSettings.alpn":        []any{pair[0]},
								fetch + "tlsSettings.alpn":       []any{pair[1]},
								root + "xhttpSettings.mode":      mode,
								root + "tlsSettings.serverName":  xhttpTLSFixtureName,
								fetch + "tlsSettings.serverName": xhttpTLSFixtureName,
								"mux.enabled":                    true,
								"mux.xudpProxyUDP443":            "allow",
							}
							if fingerprint == "chrome" {
								p["client-fingerprint"] = fingerprint
								want[root+"tlsSettings.fingerprint"] = fingerprint
								want[fetch+"tlsSettings.fingerprint"] = fingerprint
							}
							testMihomoCompatibleConfig(t, name, p, want)
							delete(p, "packet-encoding")
							implicit := "mixed-quic-preferred-" + mode + "-" + pair[0] + "-" + pair[1] + "-" + preferred + "-" + literal + "-" + fingerprint
							testMihomoCompatibleConfig(t, implicit, p, want)
						})
					}
				}
			}
		}
	}
}

func TestXHTTPNamedHTTP2LiteralHTTP3PreferenceGuards(t *testing.T) {
	for _, pair := range [][2]string{{"h2", "h3"}, {"h3", "h2"}} {
		for _, scenario := range []string{"named-h3", "strict-conflict", "strict-named-h3", "dual", "implicit", "fingerprint", "http1", "stream-one"} {
			t.Run(pair[0]+"-"+pair[1]+"-"+scenario, func(t *testing.T) {
				up, down := pair[0], pair[1]
				mode := "packet-up"
				if scenario == "stream-one" {
					mode = "stream-one"
				}
				if scenario == "http1" {
					if up == "h2" {
						up = "http/1.1"
					} else {
						down = "http/1.1"
					}
				}
				proxy := xhttpTLSFixtureProxy(mode, []any{up}, true)
				options := proxy["xhttp-opts"].(map[string]any)["download-settings"].(map[string]any)
				proxy["server"], options["server"] = "up.fixture.test", "127.0.0.1"
				if up == "h3" {
					proxy["server"], options["server"] = "127.0.0.1", "down.fixture.test"
				}
				options["alpn"], proxy["ip-version"] = []any{down}, "ipv4-prefer"
				switch scenario {
				case "named-h3":
					proxy["server"], options["server"] = "up.fixture.test", "down.fixture.test"
				case "strict-conflict", "strict-named-h3":
					proxy["ip-version"] = "ipv4"
					address := "::1"
					if scenario == "strict-named-h3" {
						address = "quic.fixture.test"
					}
					if up == "h3" {
						proxy["server"] = address
					} else {
						options["server"] = address
					}
				case "dual":
					proxy["ip-version"] = "dual"
				case "implicit":
					delete(proxy, "ip-version")
				case "fingerprint":
					options["client-fingerprint"] = "chrome"
				}
				if scenario == "stream-one" {
					input, err := clashimport.ConvertNode(proxy, importChecks())
					var invalid *clashimport.FieldError
					if !errors.As(err, &invalid) || input.Link != "" || len(input.ClientFields) != 0 {
						t.Fatalf("stream-one with separate download must fail validation: %v", err)
					}
					return
				}
				clashEquivalent357Unavailable(t, proxy)
				if scenario == "strict-conflict" {
					delete(proxy, "packet-encoding")
					clashEquivalent357Unavailable(t, proxy)
				}
				if scenario == "named-h3" || scenario == "fingerprint" {
					delete(proxy, "packet-encoding")
					clashEquivalent357Unavailable(t, proxy)
				}
			})
		}
	}
}

func TestXHTTPNamedHTTP2LiteralHTTP3Strict(t *testing.T) {
	const root = "streamSettings."
	const fetch = root + "xhttpSettings.extra.downloadSettings."
	ip := map[string]string{"4": "127.0.0.1", "6": "::1"}
	for _, mode := range []string{"auto", "stream-up", "packet-up"} {
		for _, pair := range [][2]string{{"h2", "h3"}, {"h3", "h2"}} {
			for _, family := range []string{"4", "6"} {
				p := xhttpTLSFixtureProxy(mode, []any{pair[0]}, true)
				down := p["xhttp-opts"].(map[string]any)["download-settings"].(map[string]any)
				p["server"], down["server"] = "up.fixture.test", ip[family]
				if pair[0] == "h3" {
					p["server"], down["server"] = ip[family], "down.fixture.test"
				}
				p["ip-version"], down["alpn"] = "ipv"+family, []any{pair[1]}
				socket := map[string]any{"domainStrategy": "ForceIPv" + family, "happyEyeballs": map[string]any{
					"tryDelayMs": 1, "interleave": 1, "maxConcurrentTry": 1,
				}}
				want := map[string]any{
					root + "sockopt":                 socket,
					fetch + "sockopt":                socket,
					root + "tlsSettings.alpn":        []any{pair[0]},
					fetch + "tlsSettings.alpn":       []any{pair[1]},
					root + "xhttpSettings.mode":      mode,
					root + "tlsSettings.serverName":  xhttpTLSFixtureName,
					fetch + "tlsSettings.serverName": xhttpTLSFixtureName,
					"mux.enabled":                    true,
					"mux.xudpProxyUDP443":            "allow",
				}
				name := "mixed-quic-strict-" + mode + "-" + pair[0] + "-" + pair[1] + "-" + family
				t.Run(name, func(t *testing.T) {
					testMihomoCompatibleConfig(t, name+"-explicit", p, want)
					delete(p, "packet-encoding")
					testMihomoCompatibleConfig(t, name+"-implicit", p, want)
				})
			}
		}
	}
}
