package subscriptions

import (
	"strings"
	"testing"
)

func TestXHTTPLiteralAddressPolicies(t *testing.T) {
	modes := []string{"auto", "stream-up", "packet-up"}
	for _, transport := range []struct {
		up, down string
		modes    []string
		pairs    []string
	}{
		{"h3", "", append(append([]string{}, modes...), "stream-one"), []string{"4", "6"}},
		{"h3", "h3", modes, []string{"44", "46", "64", "66"}},
		{"h2", "h3", modes, []string{"44", "46", "64", "66"}},
		{"h3", "h2", modes, []string{"44", "46", "64", "66"}},
	} {
		for _, mode := range transport.modes {
			for _, pair := range transport.pairs {
				policies := []string{"omitted", "dual", "ipv4-prefer", "ipv6-prefer"}
				if pair[0] == pair[len(pair)-1] {
					policies = append(policies, "ipv"+pair[:1])
				}
				for _, policy := range policies {
					for _, profile := range []string{"default", "chrome"} {
						down := transport.down
						if down == "" {
							down = "single"
						}
						name := strings.Join([]string{"literal-policy", mode, transport.up, down, pair, policy, profile}, "-")
						t.Run(name, func(t *testing.T) {
							literalPolicyFixture(t, name, mode, transport.up, transport.down, pair, policy, profile)
						})
					}
				}
			}
		}
	}
}

func literalPolicyFixture(t *testing.T, name, mode, up, down, pair, policy, profile string) {
	t.Helper()
	const root = "streamSettings."
	const fetch = root + "xhttpSettings.extra.downloadSettings."
	addresses := map[byte]string{'4': "127.0.0.1", '6': "::1"}
	proxy := xhttpTLSFixtureProxy(mode, []any{up}, down != "")
	proxy["server"] = addresses[pair[0]]
	var options map[string]any
	switch policy {
	case "omitted":
	case "ipv4", "ipv6":
		options = map[string]any{"domainStrategy": "ForceIPv" + policy[3:]}
	case "dual":
		options = map[string]any{"domainStrategy": "ForceIP"}
	default:
		options = map[string]any{"domainStrategy": "ForceIP", "happyEyeballs": map[string]any{
			"tryDelayMs": 300, "interleave": 1, "maxConcurrentTry": 2, "prioritizeIPv6": policy == "ipv6-prefer",
		}}
	}
	want := map[string]any{
		root + "tlsSettings.alpn":       []any{up},
		root + "tlsSettings.serverName": xhttpTLSFixtureName,
		"mux.enabled":                   true,
		"mux.xudpProxyUDP443":           "allow",
	}
	var absent []string
	if options != nil {
		proxy["ip-version"] = policy
		want[root+"sockopt"] = options
	} else {
		absent = append(absent, root+"sockopt")
	}
	if profile == "chrome" {
		proxy["client-fingerprint"] = profile
		want[root+"tlsSettings.fingerprint"] = profile
	}
	if down != "" {
		settings := proxy["xhttp-opts"].(map[string]any)["download-settings"].(map[string]any)
		settings["server"], settings["alpn"] = addresses[pair[1]], []any{down}
		if options != nil {
			want[fetch+"sockopt"] = options
		} else {
			absent = append(absent, fetch+"sockopt")
		}
		want[fetch+"tlsSettings.alpn"] = []any{down}
		want[fetch+"tlsSettings.serverName"] = xhttpTLSFixtureName
		if profile == "chrome" {
			want[fetch+"tlsSettings.fingerprint"] = profile
		}
	}
	testMihomoCompatibleConfig(t, name, proxy, want, absent...)
	delete(proxy, "packet-encoding")
	implicit := "literal-quic-default-" + strings.TrimPrefix(name, "literal-policy-")
	testMihomoCompatibleConfig(t, implicit, proxy, want, absent...)
}

func TestXHTTPLiteralAddressPolicyGuards(t *testing.T) {
	for _, test := range []struct {
		name, up, down, address, fetch, policy string
	}{
		{"single-named-dual", "h3", "", "up.fixture.test", "", "dual"},
		{"single-named-prefer", "h3", "", "up.fixture.test", "", "ipv4-prefer"},
		{"split-named-up", "h3", "h2", "up.fixture.test", "::1", "ipv6-prefer"},
		{"split-named-down", "h2", "h3", "127.0.0.1", "down.fixture.test", "ipv4-prefer"},
		{"split-two-names", "h3", "h3", "up.fixture.test", "down.fixture.test", "dual"},
		{"strict-single-conflict", "h3", "", "::1", "", "ipv4"},
		{"strict-split-conflict", "h3", "h3", "127.0.0.1", "::1", "ipv6"},
		{"strict-h2-h3-conflict", "h2", "h3", "127.0.0.1", "::1", "ipv4"},
		{"strict-h3-h2-conflict", "h3", "h2", "127.0.0.1", "::1", "ipv6"},
	} {
		t.Run(test.name, func(t *testing.T) {
			proxy := xhttpTLSFixtureProxy("packet-up", []any{test.up}, test.down != "")
			proxy["server"], proxy["ip-version"] = test.address, test.policy
			if test.down != "" {
				settings := proxy["xhttp-opts"].(map[string]any)["download-settings"].(map[string]any)
				settings["server"], settings["alpn"] = test.fetch, []any{test.down}
			}
			clashEquivalent357Unavailable(t, proxy)
			if strings.HasPrefix(test.name, "strict-") {
				delete(proxy, "packet-encoding")
				clashEquivalent357Unavailable(t, proxy)
			}
		})
	}
}
