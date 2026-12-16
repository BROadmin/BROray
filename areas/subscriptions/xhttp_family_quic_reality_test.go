package subscriptions

import (
	"crypto/ecdh"
	"encoding/base64"
	"testing"
)

func TestXHTTPTLSXUDPSingleHTTP3(t *testing.T) {
	for _, mode := range []string{"auto", "stream-one", "stream-up", "packet-up"} {
		for _, endpoint := range []struct{ name, host, fingerprint string }{
			{"v4", "127.0.0.1", ""}, {"v6", "::1", ""}, {"hostname", "localhost", ""},
			{"hostname-chrome", "localhost", "chrome"},
		} {
			name := "family-xhttp-h3-" + mode + "-" + endpoint.name
			t.Run(name, func(t *testing.T) {
				p := xhttpTLSFixtureProxy(mode, []any{"h3"}, false)
				p["server"] = endpoint.host
				want := map[string]any{
					"streamSettings.security":                         "tls",
					"streamSettings.tlsSettings.alpn":                 []any{"h3"},
					"streamSettings.tlsSettings.pinnedPeerCertSha256": xhttpTLSFixturePin,
					"streamSettings.xhttpSettings.mode":               mode,
					"mux.enabled":                                     true,
					"mux.xudpProxyUDP443":                             "allow",
				}
				if endpoint.fingerprint != "" {
					p["client-fingerprint"] = endpoint.fingerprint
					want["streamSettings.tlsSettings.fingerprint"] = endpoint.fingerprint
				}
				testMihomoCompatibleConfig(t, name, p, want, "streamSettings.sockopt")
			})
		}
	}
}

func TestXHTTPTLSFamilyRealityHybrid(t *testing.T) {
	// This fixed key belongs only to the loopback replay fixture.
	private, err := ecdh.X25519().NewPrivateKey(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	public := base64.RawURLEncoding.EncodeToString(private.PublicKey().Bytes())
	for _, mode := range []string{"auto", "stream-one", "stream-up", "packet-up"} {
		for _, pref := range []struct{ name, family string }{{"ipv4-prefer", "v4"}, {"ipv6-prefer", "v6"}} {
			name := "family-xhttp-reality-" + mode + "-" + pref.family
			t.Run(name, func(t *testing.T) {
				p := xhttpTLSFixtureProxy(mode, []any{"h2"}, false)
				delete(p, "fingerprint")
				p["server"], p["ip-version"], p["client-fingerprint"] = xhttpTLSFixtureName, pref.name, "chrome"
				p["reality-opts"] = map[string]any{"public-key": public, "short-id": "0102030405060708",
					"support-x25519mlkem768": true}
				want := map[string]any{
					"streamSettings.security":                             "reality",
					"streamSettings.realitySettings.publicKey":            public,
					"streamSettings.realitySettings.shortId":              "0102030405060708",
					"streamSettings.realitySettings.fingerprint":          "chrome",
					"streamSettings.sockopt.domainStrategy":               "ForceIP",
					"streamSettings.sockopt.happyEyeballs.prioritizeIPv6": pref.family == "v6",
					"mux.enabled":         true,
					"mux.xudpProxyUDP443": "allow",
				}
				testMihomoCompatibleConfig(t, name, p, want, "streamSettings.tlsSettings")
			})
		}
	}
}
