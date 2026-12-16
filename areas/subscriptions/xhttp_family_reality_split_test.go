package subscriptions

import (
	"crypto/ecdh"
	"encoding/base64"
	"testing"

	"github.com/BROadmin/broray/internal/clashimport"
)

func TestXHTTPRealitySeparateDownload(t *testing.T) {
	// This fixed key belongs only to the loopback replay fixture.
	private, err := ecdh.X25519().NewPrivateKey(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	public := base64.RawURLEncoding.EncodeToString(private.PublicKey().Bytes())
	for _, profile := range []struct {
		topology, alpn string
		modes          []string
	}{
		{"split", "h2", []string{"auto", "stream-up", "packet-up"}},
		{"split", "default", []string{"auto", "stream-up", "packet-up"}},
		{"single", "default", []string{"auto", "stream-up", "packet-up", "stream-one"}},
	} {
		separate := profile.topology == "split"
		for _, mode := range profile.modes {
			for _, pref := range []string{"4", "6"} {
				name := "family-xhttp-reality-" + profile.topology + "-" + mode + "-" + profile.alpn + "-" + pref
				t.Run(name, func(t *testing.T) {
					proxy := xhttpRealitySplitFixture(mode, profile.alpn, public, separate)
					proxy["ip-version"] = "ipv" + pref + "-prefer"
					const up = "streamSettings."
					const down = "streamSettings.xhttpSettings.extra.downloadSettings."
					want := map[string]any{
						up + "security":                             "reality",
						up + "realitySettings.publicKey":            public,
						up + "realitySettings.fingerprint":          "chrome",
						up + "sockopt.domainStrategy":               "ForceIP",
						up + "sockopt.happyEyeballs.prioritizeIPv6": pref == "6",
						"mux.enabled":                               true,
						"mux.xudpProxyUDP443":                       "allow",
					}
					absent := []string{up + "tlsSettings"}
					if separate {
						want[down+"security"] = "reality"
						want[down+"realitySettings.publicKey"] = public
						want[down+"realitySettings.fingerprint"] = "chrome"
						want[down+"sockopt.domainStrategy"] = "ForceIP"
						want[down+"sockopt.happyEyeballs.prioritizeIPv6"] = pref == "6"
						absent = append(absent, down+"tlsSettings")
					}
					testMihomoCompatibleConfig(t, name, proxy, want, absent...)
				})
			}
		}
	}
}

func TestXHTTPRealitySeparateRejectsUnprovedOptions(t *testing.T) {
	private, err := ecdh.X25519().NewPrivateKey(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	public := base64.RawURLEncoding.EncodeToString(private.PublicKey().Bytes())
	for _, test := range []struct {
		field string
		value any
	}{
		{"tls", false},
		{"alpn", []any{"h3"}},
		{"client-fingerprint", "firefox"},
		{"servername", "different.fixture.test"},
		{"reality-opts", map[string]any{"public-key": public, "short-id": "01", "support-x25519mlkem768": true}},
	} {
		t.Run(test.field, func(t *testing.T) {
			proxy := xhttpRealitySplitFixture("packet-up", "h2", public, true)
			download := proxy["xhttp-opts"].(map[string]any)["download-settings"].(map[string]any)
			download[test.field] = test.value
			imported, err := clashimport.ConvertNode(proxy, importChecks())
			if err == nil && imported.Unavailable == nil {
				t.Fatal("unverified download settings produced a connectable profile")
			}
		})
	}
}

func xhttpRealitySplitFixture(mode, alpn, public string, separate bool) map[string]any {
	var protocols []any
	if alpn != "default" {
		protocols = []any{alpn}
	}
	proxy := xhttpTLSFixtureProxy(mode, protocols, separate)
	delete(proxy, "fingerprint")
	proxy["client-fingerprint"] = "chrome"
	proxy["reality-opts"] = map[string]any{"public-key": public, "short-id": "0102030405060708",
		"support-x25519mlkem768": true}
	proxy["server"] = xhttpTLSFixtureName
	if separate {
		proxy["server"] = "up.fixture.test"
		options := proxy["xhttp-opts"].(map[string]any)["download-settings"].(map[string]any)
		options["server"] = "down.fixture.test"
	}
	return proxy
}
