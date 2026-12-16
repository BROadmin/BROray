package subscriptions

import (
	"slices"
	"strings"
	"testing"

	"github.com/BROadmin/broray/internal/clashimport"
)

const (
	literalECHKeyA = "AGj+DQBkAQAgACCN51gsS4PT331EM8CuKOow0XlWAUnN1cks+XYT4rAiGAAkAAEAAQABAAIAAQADAAIAAQACAAIAAgADAAMAAQADAAIAAwADABV1cC1jb3Zlci5maXh0dXJlLnRlc3QAAA=="
	literalECHKeyB = "AGr+DQBmAgAgACDpX6peDB3AnYeky+TPt+KeUZFGxcN2j++BYFhFUHzPRAAkAAEAAQABAAIAAQADAAIAAQACAAIAAgADAAMAAQADAAIAAwADABdkb3duLWNvdmVyLmZpeHR1cmUudGVzdAAA"
	literalECHKeyC = "AGv+DQBnAwAgACDEJnZNXesCoeE1vwS0IA5ULvX3Mx9opra5dCYeUtW/AwAkAAEAAQABAAIAAQADAAIAAQACAAIAAgADAAMAAQADAAIAAwADABh3cm9uZy1jb3Zlci5maXh0dXJlLnRlc3QAAA=="
	literalECHPin  = "c189b0afae965cb1f60cc2fd102037887fe040db6b69a2b9c472cb5bc37c5d3f"
)

func TestXHTTPStaticECHLiteralPolicies(t *testing.T) {
	splitModes := []string{"auto", "stream-up", "packet-up"}
	splitPairs := []string{"44", "46", "64", "66"}
	policies := []string{"dual", "ipv4-prefer", "ipv6-prefer"}
	profiles := []string{"default", "chrome"}
	group := 0
	for _, transport := range []struct {
		up, down string
		modes    []string
		pairs    []string
	}{
		{"h3", "", []string{"auto", "stream-up", "packet-up", "stream-one"}, []string{"4", "6"}},
		{"h3", "h3", splitModes, splitPairs},
		{"h2", "h3", splitModes, splitPairs},
		{"h3", "h2", splitModes, splitPairs},
	} {
		for _, mode := range transport.modes {
			check := func(prefix, pair, policy, profile, shape string) {
				t.Helper()
				suffix := transport.down
				if suffix == "" {
					suffix = "single"
				}
				name := strings.Join([]string{prefix, mode, transport.up, suffix, pair, policy, profile, shape}, "-")
				t.Run(name, func(t *testing.T) {
					staticECHLiteralProfile(t, name, mode, transport.up, transport.down, pair, policy, profile, shape)
				})
			}
			for index, pair := range transport.pairs {
				for policyIndex, policy := range policies {
					check("ech-literal", pair, policy, profiles[(group+index+policyIndex)%2], "inherit")
				}
			}
			shapes := []string{"override", "disable-down", "down-only", "wrong-up", "wrong-down"}
			if transport.down == "" {
				shapes = []string{"wrong-up"}
			}
			for index, shape := range shapes {
				check("ech-literal", transport.pairs[(group+index)%len(transport.pairs)], policies[(group+index)%len(policies)],
					profiles[(group+index+1)%2], shape)
			}
			addressPolicies := []string{"omitted", "ipv4", "ipv6"}
			for _, policy := range addressPolicies {
				for _, pair := range transport.pairs {
					if policy != "omitted" && pair != strings.Repeat(strings.TrimPrefix(policy, "ipv"), len(pair)) {
						continue
					}
					for _, profile := range profiles {
						check("ech-literal-address", pair, policy, profile, "inherit")
					}
				}
			}
			for index, shape := range shapes {
				policy := addressPolicies[(group+index)%len(addressPolicies)]
				pair := transport.pairs[(group+index)%len(transport.pairs)]
				if policy != "omitted" {
					pair = strings.Repeat(strings.TrimPrefix(policy, "ipv"), len(pair))
				}
				check("ech-literal-address", pair, policy, profiles[(group+index+1)%2], shape)
			}
			group++
		}
	}
}

func staticECHLiteralProfile(t *testing.T, name, mode, up, down, pair, policy, profile, shape string) {
	t.Helper()
	const root = "streamSettings."
	const fetch = root + "xhttpSettings.extra.downloadSettings."
	host := map[byte]string{'4': "127.0.0.1", '6': "::1"}
	proxy := xhttpTLSFixtureProxy(mode, []any{up}, down != "")
	proxy["server"], proxy["ip-version"], proxy["fingerprint"] = host[pair[0]], policy, literalECHPin
	socket := map[string]any{"domainStrategy": "ForceIP"}
	switch policy {
	case "omitted":
		delete(proxy, "ip-version")
		socket = nil
	case "ipv4", "ipv6":
		socket["domainStrategy"] = "ForceIPv" + strings.TrimPrefix(policy, "ipv")
	case "ipv4-prefer", "ipv6-prefer":
		socket["happyEyeballs"] = map[string]any{
			"tryDelayMs": 300, "interleave": 1, "maxConcurrentTry": 2, "prioritizeIPv6": policy == "ipv6-prefer",
		}
	}
	want := map[string]any{"mux.enabled": true, "mux.xudpProxyUDP443": "allow"}
	var absent []string
	material := map[string][2]string{
		"inherit":      {literalECHKeyA, literalECHKeyA},
		"override":     {literalECHKeyA, literalECHKeyB},
		"disable-down": {literalECHKeyA, ""},
		"down-only":    {"", literalECHKeyB},
		"wrong-up":     {literalECHKeyC, literalECHKeyA},
		"wrong-down":   {literalECHKeyA, literalECHKeyC},
	}[shape]
	check := func(path, protocol, key string) {
		if socket == nil {
			absent = append(absent, path+"sockopt")
		} else {
			want[path+"sockopt"] = socket
		}
		want[path+"tlsSettings.alpn"] = []any{protocol}
		want[path+"tlsSettings.serverName"] = xhttpTLSFixtureName
		want[path+"tlsSettings.pinnedPeerCertSha256"] = literalECHPin
		if profile == "chrome" {
			want[path+"tlsSettings.fingerprint"] = profile
		}
		if key != "" {
			want[path+"tlsSettings.echConfigList"] = key
		} else {
			absent = append(absent, path+"tlsSettings.echConfigList")
		}
	}
	config := func(key string) map[string]any {
		if key == "" {
			return map[string]any{"enable": false}
		}
		return map[string]any{"enable": true, "config": key}
	}
	proxy["ech-opts"] = config(material[0])
	if profile == "chrome" {
		proxy["client-fingerprint"] = profile
	}
	check(root, up, material[0])
	if down != "" {
		settings := proxy["xhttp-opts"].(map[string]any)["download-settings"].(map[string]any)
		settings["server"], settings["alpn"] = host[pair[1]], []any{down}
		if shape != "inherit" {
			settings["ech-opts"] = config(material[1])
		}
		check(fetch, down, material[1])
	}
	testMihomoCompatibleConfig(t, name, proxy, want, absent...)
	delete(proxy, "packet-encoding")
	testMihomoCompatibleConfig(t, "ech-literal-default-"+strings.TrimPrefix(name, "ech-literal-"), proxy, want, absent...)
}

func TestXHTTPStaticECHLiteralPolicyGuards(t *testing.T) {
	for _, tc := range []struct{ name, host, policy, key string }{
		{"named-quic", "up.fixture.test", "ipv4-prefer", literalECHKeyA},
		{"contradictory-literal", "::1", "ipv4", literalECHKeyA},
		{"dynamic-without-policy", "::1", "ipv6-prefer", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := xhttpTLSFixtureProxy("auto", []any{"h3"}, false)
			p["server"], p["ip-version"] = tc.host, tc.policy
			p["ech-opts"] = map[string]any{"enable": true, "config": tc.key}
			clashEquivalent357Unavailable(t, p)
			if tc.key == "" {
				delete(p, "packet-encoding")
				clashEquivalent357Unavailable(t, p)
			}
		})
	}
	for _, tc := range []struct{ name, mode, up, down, server, download, policy, shape string }{
		{"single-v6", "auto", "h3", "", "::1", "", "ipv4", "inherit"},
		{"single-v4", "packet-up", "h3", "", "127.0.0.1", "", "ipv6", "inherit"},
		{"split-quic-upload", "stream-up", "h3", "h3", "::1", "127.0.0.1", "ipv4", "inherit"},
		{"split-quic-download", "packet-up", "h3", "h3", "::1", "127.0.0.1", "ipv6", "override"},
		{"split-tcp-upload", "auto", "h2", "h3", "127.0.0.1", "::1", "ipv6", "down-only"},
		{"split-mixed-quic-download", "packet-up", "h2", "h3", "127.0.0.1", "::1", "ipv4", "disable-down"},
		{"split-tcp-download", "auto", "h3", "h2", "::1", "127.0.0.1", "ipv6", "override"},
		{"split-mixed-quic-upload", "stream-up", "h3", "h2", "::1", "127.0.0.1", "ipv4", "inherit"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := xhttpTLSFixtureProxy(tc.mode, []any{tc.up}, tc.down != "")
			p["server"], p["ip-version"] = tc.server, tc.policy
			if tc.shape != "down-only" {
				p["ech-opts"] = map[string]any{"enable": true, "config": literalECHKeyA}
			}
			if tc.down != "" {
				down := p["xhttp-opts"].(map[string]any)["download-settings"].(map[string]any)
				down["server"], down["alpn"] = tc.download, []any{tc.down}
				switch tc.shape {
				case "override", "down-only":
					down["ech-opts"] = map[string]any{"enable": true, "config": literalECHKeyB}
				case "disable-down":
					down["ech-opts"] = map[string]any{"enable": false}
				}
			}
			clashEquivalent357Unavailable(t, p)
			delete(p, "packet-encoding")
			clashEquivalent357Unavailable(t, p)
			input, err := clashimport.ConvertNode(p, importChecks())
			if err != nil || input.Capability == nil || !slices.Contains(input.Capability.Fields, "ip-version") {
				t.Fatalf("contradictory literal must report ip-version: %v", err)
			}
		})
	}
}
