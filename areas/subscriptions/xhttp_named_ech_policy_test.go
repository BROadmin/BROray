package subscriptions

import (
	"slices"
	"strings"
	"testing"

	"github.com/BROadmin/broray/internal/clashimport"
)

func TestXHTTPStaticECHNamedHTTP2Policies(t *testing.T) {
	policies := []string{"ipv4-prefer", "ipv6-prefer"}
	profiles := []string{"default", "chrome"}
	addresses := []string{"4", "6"}
	group := 0
	for _, mode := range []string{"auto", "stream-up", "packet-up"} {
		for _, direction := range [][2]string{{"h2", "h3"}, {"h3", "h2"}} {
			check := func(prefix, policy, literal, profile, shape string) {
				t.Helper()
				name := strings.Join([]string{prefix, mode, direction[0], direction[1], policy, literal, profile, shape}, "-")
				t.Run(name, func(t *testing.T) {
					staticECHNamedHTTP2Profile(t, name, mode, direction[0], direction[1], policy, literal, profile, shape)
				})
			}
			for _, policy := range policies {
				for _, literal := range addresses {
					for _, profile := range profiles {
						check("ech-named", policy, literal, profile, "inherit")
					}
				}
			}
			shapes := []string{"override", "disable-down", "down-only", "wrong-up", "wrong-down"}
			for index, shape := range shapes {
				purpose := group + index
				check("ech-named", policies[purpose%2], addresses[purpose/2%2], profiles[index%2], shape)
			}
			for _, literal := range addresses {
				for _, profile := range profiles {
					check("ech-named-address", "ipv"+literal, literal, profile, "inherit")
				}
			}
			for index, shape := range shapes {
				literal, profile := addresses[(group+index+1)%2], profiles[index%2]
				if strings.HasPrefix(shape, "wrong-") {
					profile = "chrome"
				}
				if mode == "auto" && shape == "override" {
					literal, profile = "4", "chrome"
				}
				check("ech-named-address", "ipv"+literal, literal, profile, shape)
			}
			group++
		}
	}
}

func staticECHNamedHTTP2Profile(t *testing.T, name, mode, up, down, policy, literal, profile, shape string) {
	t.Helper()
	const root = "streamSettings."
	const fetch = root + "xhttpSettings.extra.downloadSettings."
	addresses := map[string]string{"4": "127.0.0.1", "6": "::1"}
	proxy := xhttpTLSFixtureProxy(mode, []any{up}, true)
	options := proxy["xhttp-opts"].(map[string]any)["download-settings"].(map[string]any)
	proxy["server"], options["server"] = "up.fixture.test", addresses[literal]
	if up == "h3" {
		proxy["server"], options["server"] = addresses[literal], "down.fixture.test"
	}
	options["alpn"], proxy["ip-version"], proxy["fingerprint"] = []any{down}, policy, literalECHPin
	socket := map[string]any{"domainStrategy": "ForceIP", "happyEyeballs": map[string]any{
		"tryDelayMs": 300, "interleave": 1, "maxConcurrentTry": 2, "prioritizeIPv6": policy == "ipv6-prefer",
	}}
	if policy == "ipv4" || policy == "ipv6" {
		socket = map[string]any{"domainStrategy": "ForceIPv" + literal, "happyEyeballs": map[string]any{
			"tryDelayMs": 1, "interleave": 1, "maxConcurrentTry": 1,
		}}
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
		want[path+"sockopt"] = socket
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
	if shape != "inherit" {
		options["ech-opts"] = config(material[1])
	}
	check(root, up, material[0])
	check(fetch, down, material[1])
	testMihomoCompatibleConfig(t, name, proxy, want, absent...)
	delete(proxy, "packet-encoding")
	testMihomoCompatibleConfig(t, "ech-named-default-"+strings.TrimPrefix(name, "ech-named-"), proxy, want, absent...)
}

func TestXHTTPStaticECHNamedHTTP2PolicyGuards(t *testing.T) {
	for _, direction := range [][2]string{{"h2", "h3"}, {"h3", "h2"}} {
		for _, scenario := range []string{"named-quic", "strict-conflict", "omitted", "dual", "dynamic-ech"} {
			t.Run(direction[0]+"-"+scenario, func(t *testing.T) {
				p := xhttpTLSFixtureProxy("auto", []any{direction[0]}, true)
				down := p["xhttp-opts"].(map[string]any)["download-settings"].(map[string]any)
				p["server"], down["server"] = "up.fixture.test", "127.0.0.1"
				if direction[0] == "h3" {
					p["server"], down["server"] = "127.0.0.1", "down.fixture.test"
				}
				down["alpn"], p["ip-version"] = []any{direction[1]}, "ipv4-prefer"
				p["ech-opts"] = map[string]any{"enable": true, "config": literalECHKeyA}
				switch scenario {
				case "named-quic":
					p["server"], down["server"] = "up.fixture.test", "down.fixture.test"
				case "strict-conflict":
					p["ip-version"], p["client-fingerprint"] = "ipv6", "chrome"
				case "omitted":
					delete(p, "ip-version")
				case "dual":
					p["ip-version"] = "dual"
				case "dynamic-ech":
					down["ech-opts"] = map[string]any{"enable": true, "query-server-name": "ech.fixture.test"}
				}
				clashEquivalent357Unavailable(t, p)
				if scenario != "named-quic" {
					delete(p, "packet-encoding")
					clashEquivalent357Unavailable(t, p)
				}
				if scenario == "strict-conflict" || scenario == "omitted" || scenario == "dual" {
					input, err := clashimport.ConvertNode(p, importChecks())
					if err != nil || input.Capability == nil || !slices.Contains(input.Capability.Fields, "ip-version") {
						t.Fatalf("unavailable address policy must report ip-version: %v", err)
					}
				}
			})
		}
	}
}
