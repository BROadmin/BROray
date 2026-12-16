package subscriptions

import (
	"encoding/base64"
	"encoding/json"
	"net/netip"
	"strings"
	"testing"

	"github.com/BROadmin/broray/areas/servers"
	"github.com/BROadmin/broray/modules/geodata"
	"github.com/BROadmin/broray/modules/reserve"
	"github.com/BROadmin/broray/modules/routepolicy"
)

const accountPolicyProfile = `{
 "inbounds":[{"tag":"fixture","protocol":"socks","settings":{"udp":true}}],
 "outbounds":[{"tag":"drop","protocol":"blackhole"},
  {"tag":"vpn-a","protocol":"vless","settings":{"vnext":[{"address":"127.0.0.1","port":11081,"users":[{"id":"00000000-0000-4000-8000-000000000001","encryption":"none","level":7}]}]}},
  {"tag":"vpn-b","protocol":"vless","settings":{"vnext":[{"address":"127.0.0.1","port":11082,"users":[{"id":"00000000-0000-4000-8000-000000000001","encryption":"none","level":8}]}]}}],
 "routing":{"rules":[{"type":"field","inboundTag":["fixture"],"domain":["full:first.fixture.test"],"outboundTag":"vpn-a"},
   {"type":"field","inboundTag":["fixture"],"domain":["full:second.fixture.test"],"outboundTag":"vpn-b"},
   {"type":"field","inboundTag":["fixture"],"balancerTag":"rotation"}],
  "balancers":[{"tag":"rotation","selector":["vpn-"],"strategy":{"type":"roundRobin"}}]}}`

func accountPolicySource(policy string) string {
	return strings.Replace(accountPolicyProfile, `"outbounds":`, `"policy":`+policy+`,"outbounds":`, 1)
}

func TestProfileAccountPolicy(t *testing.T) {
	for _, candidate := range []struct{ name, policy string }{
		{"first", `{"levels":{"7":{"connIdle":1}}}`},
		{"second", `{"levels":{"8":{"connIdle":1}}}`},
		{"both", `{"levels":{"7":{"connIdle":1},"8":{"connIdle":10}}}`},
		{"zero", `{"levels":{"7":{"connIdle":0}}}`},
		{"default", ""},
	} {
		t.Run(candidate.name, func(t *testing.T) {
			source := accountPolicyProfile
			if candidate.policy != "" {
				source = accountPolicySource(candidate.policy)
			}
			extracted, extractErr := extractNodes([]byte("["+source+"]"), &metadata{})
			if extractErr != nil {
				t.Fatal(extractErr)
			}
			staged, stageErr := stageNodes("fixture", extracted, true, nil)
			if stageErr != nil || staged.Accepted != 1 || staged.Records[0]["protocol"] != "xray-profile" {
				t.Fatalf("expected one accepted profile: %v", stageErr)
			}
			base, err := servers.XrayConfig(staged.Records[0], servers.GenSettings{Listen: "127.0.0.1", SocksPort: 11080}, "policy fixture")
			if err != nil {
				t.Fatal(err)
			}
			protected := []routepolicy.Rule{{ID: "deny-test", Enabled: true, Action: routepolicy.Deny, Domains: []string{"full:deny.fixture.test"}}}
			config, err := routepolicy.Render(base, protected, geodata.Snapshot{}, geodata.AssetDirectory,
				routepolicy.OutboundTags{VPN: "proxy", Direct: "broray-direct", Deny: "broray-deny"}, []string{"socks"}, "")
			if err != nil {
				t.Fatal(err)
			}
			endpoint := netip.MustParseAddrPort("127.0.0.1:11084")
			probe, err := reserve.AttachHealthInbound(config, endpoint)
			if err != nil {
				t.Fatal(err)
			}
			if got, ok := reserve.DiagnosticEndpoint(probe); !ok || got != endpoint {
				t.Fatal("policy changed diagnostic reconstruction")
			}
			var want any
			if candidate.policy != "" && json.Unmarshal([]byte(candidate.policy), &want) != nil {
				t.Fatal("invalid fixture policy")
			}
			for _, rendered := range [][]byte{base, config, probe} {
				var decoded map[string]any
				if err := json.Unmarshal(rendered, &decoded); err != nil {
					t.Fatal(err)
				}
				if !jsonEqual(decoded["policy"], want) || decoded["dns"] != nil {
					t.Fatalf("policy or resolver changed: %v", decoded["policy"])
				}
				for path, level := range map[string]float64{"outbounds.1.settings.vnext.0.users.0.level": 7, "outbounds.2.settings.vnext.0.users.0.level": 8} {
					if got, _ := clashMapped357At(decoded, path); got != level {
						t.Fatalf("%s = %v, want %v", path, got, level)
					}
				}
			}
			t.Logf("BR_POLICY_%s=%s", candidate.name, base64.StdEncoding.EncodeToString(config))
		})
	}
}

func TestProfileAccountPolicyRejectsUnscopedFields(t *testing.T) {
	for _, candidate := range []struct{ policy, field string }{
		{`{"system":{"statsOutboundUplink":true}}`, "policy.system"},
		{`{"levels":{"0":{"connIdle":1}}}`, "policy.levels.0"},
		{`{"levels":{"07":{"connIdle":1}}}`, "policy.levels.07"},
		{`{"levels":{"9":{"connIdle":1}}}`, "policy.levels.9"},
		{`{"levels":{"7":{"handshake":1}}}`, "policy.levels.7.handshake"},
		{`{"levels":{"7":{"connIdle":-1}}}`, "policy.levels.7.connIdle"},
		{`{"levels":{"7":{"connIdle":4294967296}}}`, "policy.levels.7.connIdle"},
		{`{"levels":{"7":{"connIdle":"1"}}}`, "policy.levels.7.connIdle"},
	} {
		_, err := servers.ParseLink(accountPolicySource(candidate.policy), "manual-policy", nil)
		if err == nil || !strings.Contains(err.Error(), candidate.field) {
			t.Errorf("invalid %s should produce its field path, got %v", candidate.field, err)
		}
	}
}

func TestProfileAccountPolicyRejectsSharedUnverifiedLevel(t *testing.T) {
	source := strings.Replace(accountPolicyProfile, `"tag":"vpn-b","protocol":"vless","settings":{"vnext":[{"address":"127.0.0.1","port":11082,"users":[{"id":"00000000-0000-4000-8000-000000000001","encryption":"none","level":8}]}]}`,
		`"tag":"vpn-b","protocol":"shadowsocks","settings":{"servers":[{"address":"127.0.0.1","port":11082,"method":"2022-blake3-aes-128-gcm","password":"EREREREREREREREREREREQ==","level":7}]}`, 1)
	if _, err := servers.ParseLink(source, "manual-policy-unscoped", nil); err != nil {
		t.Fatalf("control without policy must be accepted: %v", err)
	}
	source = strings.Replace(source, `"outbounds":`, `"policy":{"levels":{"7":{"connIdle":1}}},"outbounds":`, 1)
	if _, err := servers.ParseLink(source, "manual-policy-unscoped", nil); err == nil || !strings.Contains(err.Error(), "policy.levels.7") {
		t.Fatalf("shared level must be rejected at its field: %v", err)
	}
}

func TestProfileAccountDirectionalPolicySubscription(t *testing.T) {
	const policy = `{"levels":{"7":{"uplinkOnly":0,"downlinkOnly":9},"8":{"connIdle":45,"downlinkOnly":0,"uplinkOnly":1}}}`
	checkProfileAccountDirectionalPolicySubscription(t, accountPolicySource(policy), policy)
}

func TestProfileMixedAccountPolicySubscription(t *testing.T) {
	const policy = `{"levels":{"7":{"uplinkOnly":0,"downlinkOnly":9,"connIdle":45}}}`
	source := strings.Replace(accountPolicySource(policy), `"tag":"vpn-b","protocol":"vless","settings":{"vnext":[{"address":"127.0.0.1","port":11082,"users":[{"id":"00000000-0000-4000-8000-000000000001","encryption":"none","level":8}]}]}`,
		`"tag":"vpn-b","protocol":"vmess","settings":{"vnext":[{"address":"127.0.0.1","port":11082,"users":[{"id":"00000000-0000-4000-8000-000000000001","security":"auto","level":7}]}]}`, 1)
	checkProfileAccountDirectionalPolicySubscription(t, source, policy)
}

func vmessCarrierPolicySource(source, stream string) string {
	return strings.Replace(source, `"tag":"vpn-b","protocol":"vless","settings":{"vnext":[{"address":"127.0.0.1","port":11082,"users":[{"id":"00000000-0000-4000-8000-000000000001","encryption":"none","level":8}]}]}`,
		`"tag":"vpn-b","protocol":"vmess","streamSettings":`+stream+`,"settings":{"vnext":[{"address":"127.0.0.1","port":11082,"users":[{"id":"00000000-0000-4000-8000-000000000001","security":"auto","level":7}]}]}`, 1)
}

func trojanCarrierPolicySource(source, stream string) string {
	return strings.Replace(source, `"tag":"vpn-b","protocol":"vless","settings":{"vnext":[{"address":"127.0.0.1","port":11082,"users":[{"id":"00000000-0000-4000-8000-000000000001","encryption":"none","level":8}]}]}`,
		`"tag":"vpn-b","protocol":"trojan","streamSettings":`+stream+`,"settings":{"servers":[{"address":"127.0.0.1","port":11082,"password":"fixture-password","level":7}]}`, 1)
}

func TestProfileTrojanCarrierTimersSubscription(t *testing.T) {
	const policy = `{"levels":{"7":{"connIdle":1,"downlinkOnly":8}}}`
	const tls = `"security":"tls","tlsSettings":{"serverName":"fixture.test","fingerprint":"firefox"}`
	const reality = `"security":"reality","realitySettings":{"serverName":"fixture.test","fingerprint":"hellochrome_133","password":"IiIiIiIiIiIiIiIiIiIiIiIiIiIiIiIiIiIiIiIiIiI","shortId":"e701230123012301"}`
	const grpc = `"network":"grpc","grpcSettings":{"serviceName":"TimerFixture"},`
	const grpcMulti = `"network":"grpc","grpcSettings":{"serviceName":"TimerFixture","multiMode":true},`
	for _, trial := range []struct{ name, stream string }{
		{"raw-reality", `{"network":"raw",` + reality + `}`},
		{"websocket-tls", `{"network":"ws","wsSettings":{"path":"/owned"},` + tls + `}`},
		{"httpupgrade-tls", `{"network":"httpupgrade","httpupgradeSettings":{"path":"/owned"},` + tls + `}`},
		{"grpc-tls", `{` + grpc + tls + `}`},
		{"grpc-reality", `{` + grpc + reality + `}`},
		{"grpc-multi-tls", `{` + grpcMulti + tls + `}`},
		{"grpc-multi-reality", `{` + grpcMulti + reality + `}`},
	} {
		t.Run(trial.name, func(t *testing.T) {
			checkProfileAccountDirectionalPolicySubscription(t, trojanCarrierPolicySource(accountPolicySource(policy), trial.stream), policy)
		})
	}
}

func TestProfileTrojanCarrierTimersRejectsUnverified(t *testing.T) {
	for _, trial := range []struct{ name, stream, policy, field string }{
		{"grpc-shared-uplink", `{"network":"grpc","security":"tls","grpcSettings":{"serviceName":"TimerFixture"},"tlsSettings":{"serverName":"fixture.test"}}`,
			`{"levels":{"7":{"connIdle":1,"uplinkOnly":1}}}`, "policy.levels.7.uplinkOnly"},
		{"xhttp-idle", `{"network":"xhttp","security":"tls","xhttpSettings":{"path":"/owned","mode":"packet-up"},"tlsSettings":{"serverName":"fixture.test"}}`,
			`{"levels":{"7":{"connIdle":1}}}`, "policy.levels.7"},
	} {
		t.Run(trial.name, func(t *testing.T) {
			plain := trojanCarrierPolicySource(accountPolicyProfile, trial.stream)
			if _, err := servers.ParseLink(plain, "trojan-timer-control", nil); err != nil {
				t.Fatalf("profile without explicit policy must import: %v", err)
			}
			config := trojanCarrierPolicySource(accountPolicySource(trial.policy), trial.stream)
			if _, err := servers.ParseLink(config, "trojan-timer-control", nil); err == nil || !strings.Contains(err.Error(), trial.field) {
				t.Fatalf("expected refusal at %s, got %v", trial.field, err)
			}
		})
	}
}

func tlsProxyPolicySource(source, protocol, extraTLS string, authenticated bool) string {
	settings := `{"address":"127.0.0.1","port":11082,"level":7}`
	if authenticated {
		settings = `{"servers":[{"address":"127.0.0.1","port":11082,"users":[{"user":"fixture","pass":"fixture-password","level":7}]}]}`
	}
	return strings.Replace(source, `"tag":"vpn-b","protocol":"vless","settings":{"vnext":[{"address":"127.0.0.1","port":11082,"users":[{"id":"00000000-0000-4000-8000-000000000001","encryption":"none","level":8}]}]}`,
		`"tag":"vpn-b","protocol":"`+protocol+`","streamSettings":{"network":"raw","security":"tls","tlsSettings":{"serverName":"fixture.test"`+extraTLS+`}},"settings":`+settings, 1)
}

func TestProfileTLSProxyTimersSubscription(t *testing.T) {
	const directional = `{"levels":{"7":{"connIdle":1,"downlinkOnly":8,"uplinkOnly":1}}}`
	for _, trial := range []struct{ name, protocol, extraTLS string }{
		{"socks", "socks", ""},
		{"http-h1", "http", `,"alpn":["http/1.1"]`},
		{"http-h2", "http", `,"alpn":["h2"]`},
		{"http-default", "http", ""},
		{"http-mixed", "http", `,"alpn":["h2","http/1.1"]`},
	} {
		t.Run(trial.name, func(t *testing.T) {
			source := tlsProxyPolicySource(accountPolicySource(directional), trial.protocol, trial.extraTLS, true)
			checkProfileAccountDirectionalPolicySubscription(t, source, directional)
		})
	}
}

func TestProfileTLSProxyTimersRejectsUnverified(t *testing.T) {
	for _, trial := range []struct {
		name, extraTLS, policy, field string
		authenticated                 bool
	}{
		{"http-unsupported-alpn", `,"alpn":["h3"]`, `{"levels":{"7":{"connIdle":1}}}`, "policy.levels.7", true},
		{"http-no-proxy-account", `,"alpn":["http/1.1"]`, `{"levels":{"7":{"connIdle":1}}}`, "policy.levels.7", false},
	} {
		t.Run(trial.name, func(t *testing.T) {
			plain := tlsProxyPolicySource(accountPolicyProfile, "http", trial.extraTLS, trial.authenticated)
			if _, err := servers.ParseLink(plain, "tls-proxy-policy-control", nil); err != nil {
				t.Fatalf("profile without explicit timers must import: %v", err)
			}
			source := tlsProxyPolicySource(accountPolicySource(trial.policy), "http", trial.extraTLS, trial.authenticated)
			if _, err := servers.ParseLink(source, "tls-proxy-policy-control", nil); err == nil || !strings.Contains(err.Error(), trial.field) {
				t.Fatalf("expected refusal at %s, got %v", trial.field, err)
			}
		})
	}
}

func classicSSCarrierPolicySource(source, stream, method, password string) string {
	return strings.Replace(source, `"tag":"vpn-b","protocol":"vless","settings":{"vnext":[{"address":"127.0.0.1","port":11082,"users":[{"id":"00000000-0000-4000-8000-000000000001","encryption":"none","level":8}]}]}`,
		`"tag":"vpn-b","protocol":"shadowsocks","streamSettings":`+stream+`,"settings":{"servers":[{"address":"127.0.0.1","port":11082,"method":"`+method+`","password":"`+password+`","level":7}]}`, 1)
}

func TestProfileClassicSSCarrierTimersSubscription(t *testing.T) {
	const policy = `{"levels":{"7":{"connIdle":1,"downlinkOnly":8}}}`
	const tls = `"security":"tls","tlsSettings":{"serverName":"fixture.test","fingerprint":"firefox"}`
	for _, trial := range []struct{ name, stream, method string }{
		{"raw-tls", `{"network":"raw",` + tls + `}`, "aes-128-gcm"},
		{"ws-clear", `{"network":"ws","security":"none","wsSettings":{"path":"/owned"}}`, "aes-256-gcm"},
		{"ws-tls", `{"network":"ws","wsSettings":{"path":"/owned"},` + tls + `}`, "chacha20-ietf-poly1305"},
		{"upgrade-clear", `{"network":"httpupgrade","security":"none","httpupgradeSettings":{"path":"/owned"}}`, "xchacha20-poly1305"},
		{"upgrade-tls", `{"network":"httpupgrade","httpupgradeSettings":{"path":"/owned"},` + tls + `}`, "aes-128-gcm"},
	} {
		t.Run(trial.name, func(t *testing.T) {
			source := classicSSCarrierPolicySource(accountPolicySource(policy), trial.stream, trial.method, "fixture-password")
			checkProfileAccountDirectionalPolicySubscription(t, source, policy)
		})
	}
}

func TestProfileClassicSSCarrierTimersRejectsUnverified(t *testing.T) {
	const ws = `{"network":"ws","security":"none","wsSettings":{"path":"/owned"}}`
	for _, trial := range []struct{ name, stream, method, password, policy, field string }{
		{"ws-uplink", ws, "aes-128-gcm", "fixture-password",
			`{"levels":{"7":{"connIdle":1,"uplinkOnly":1}}}`, "policy.levels.7.uplinkOnly"},
		{"ws-shadowsocks-2022", ws, "2022-blake3-aes-128-gcm", "EREREREREREREREREREREQ==",
			`{"levels":{"7":{"connIdle":1}}}`, "policy.levels.7"},
		{"grpc-timer", `{"network":"grpc","security":"none","grpcSettings":{"serviceName":"TimerFixture"}}`, "aes-128-gcm", "fixture-password",
			`{"levels":{"7":{"connIdle":1}}}`, "policy.levels.7"},
	} {
		t.Run(trial.name, func(t *testing.T) {
			plain := classicSSCarrierPolicySource(accountPolicyProfile, trial.stream, trial.method, trial.password)
			if _, err := servers.ParseLink(plain, "classic-ss-timer-control", nil); err != nil {
				t.Fatalf("profile without explicit policy must import: %v", err)
			}
			source := classicSSCarrierPolicySource(accountPolicySource(trial.policy), trial.stream, trial.method, trial.password)
			if _, err := servers.ParseLink(source, "classic-ss-timer-control", nil); err == nil || !strings.Contains(err.Error(), trial.field) {
				t.Fatalf("expected refusal at %s, got %v", trial.field, err)
			}
		})
	}
}

func TestProfileWireUplinkTimersSubscription(t *testing.T) {
	const policy = `{"levels":{"7":{"connIdle":45,"downlinkOnly":9,"uplinkOnly":1}}}`
	const tls = `"security":"tls","tlsSettings":{"serverName":"fixture.test","fingerprint":"firefox"}`
	const reality = `"security":"reality","realitySettings":{"serverName":"fixture.test","fingerprint":"hellochrome_133","password":"IiIiIiIiIiIiIiIiIiIiIiIiIiIiIiIiIiIiIiIiIiI","shortId":"e701230123012301"}`
	for _, trial := range []struct{ name, stream, cipher string }{
		{"trojan-raw-reality", `{"network":"raw",` + reality + `}`, ""},
		{"trojan-upgrade-tls", `{"network":"httpupgrade","httpupgradeSettings":{"path":"/owned"},` + tls + `}`, ""},
		{"classic-raw-tls", `{"network":"raw",` + tls + `}`, "aes-128-gcm"},
		{"classic-upgrade-clear", `{"network":"httpupgrade","security":"none","httpupgradeSettings":{"path":"/owned"}}`, "chacha20-ietf-poly1305"},
		{"classic-upgrade-tls", `{"network":"httpupgrade","httpupgradeSettings":{"path":"/owned"},` + tls + `}`, "xchacha20-poly1305"},
	} {
		t.Run(trial.name, func(t *testing.T) {
			source := accountPolicySource(policy)
			if trial.cipher == "" {
				source = trojanCarrierPolicySource(source, trial.stream)
			} else {
				source = classicSSCarrierPolicySource(source, trial.stream, trial.cipher, "fixture-password")
			}
			checkProfileAccountDirectionalPolicySubscription(t, source, policy)
		})
	}
}

func TestProfileWireUplinkTimersRetainsWebSocketGuard(t *testing.T) {
	const ws = `{"network":"ws","security":"tls","wsSettings":{"path":"/owned"},"tlsSettings":{"serverName":"fixture.test"}}`
	const previous = `{"levels":{"7":{"connIdle":1,"downlinkOnly":8}}}`
	const directional = `{"levels":{"7":{"connIdle":1,"downlinkOnly":8,"uplinkOnly":1}}}`
	for _, name := range []string{"trojan", "classic-shadowsocks"} {
		t.Run(name, func(t *testing.T) {
			source := func(policy string) string {
				if name == "trojan" {
					return trojanCarrierPolicySource(accountPolicySource(policy), ws)
				}
				return classicSSCarrierPolicySource(accountPolicySource(policy), ws, "aes-128-gcm", "fixture-password")
			}
			if _, err := servers.ParseLink(source(previous), "wire-timer-ws-control", nil); err != nil {
				t.Fatalf("previously verified fields must be accepted: %v", err)
			}
			if _, err := servers.ParseLink(source(directional), "wire-timer-ws-boundary", nil); err == nil ||
				!strings.Contains(err.Error(), "policy.levels.7.uplinkOnly") {
				t.Fatalf("expected refusal at the WebSocket shared uplink field, got %v", err)
			}
		})
	}
}

func TestProfileVMessCarrierTimersSubscription(t *testing.T) {
	const policy = `{"levels":{"7":{"uplinkOnly":0,"downlinkOnly":9,"connIdle":45}}}`
	const stream = `{"network":"grpc","security":"tls","grpcSettings":{"serviceName":"TimerFixture"},"tlsSettings":{"alpn":["h2"],"serverName":"fixture.test","fingerprint":"firefox"}}`
	checkProfileAccountDirectionalPolicySubscription(t, vmessCarrierPolicySource(accountPolicySource(policy), stream), policy)
}

func TestProfileVMessExtendedTimersSubscription(t *testing.T) {
	const policy = `{"levels":{"7":{"uplinkOnly":0,"downlinkOnly":9,"connIdle":45}}}`
	for _, trial := range []struct{ name, stream string }{
		{"grpc-multi", `{"network":"grpc","security":"none","grpcSettings":{"serviceName":"TimerFixture","multiMode":true}}`},
		{"kcp-tls", `{"network":"kcp","security":"tls","kcpSettings":{"mtu":1350},"tlsSettings":{"serverName":"fixture.test"}}`},
		{"xhttp-h3", `{"network":"xhttp","security":"tls","xhttpSettings":{"path":"/owned","mode":"stream-one"},"tlsSettings":{"alpn":["h3"],"serverName":"fixture.test"}}`},
	} {
		t.Run(trial.name, func(t *testing.T) {
			checkProfileAccountDirectionalPolicySubscription(t, vmessCarrierPolicySource(accountPolicySource(policy), trial.stream), policy)
		})
	}
}

func TestProfileVMessXHTTPPolicyTimersSubscription(t *testing.T) {
	const policy = `{"levels":{"7":{"uplinkOnly":0,"downlinkOnly":9,"connIdle":45}}}`
	for _, trial := range []struct{ name, stream string }{
		{"clear", `{"network":"xhttp","security":"none","xhttpSettings":{"path":"/owned","mode":"stream-up"}}`},
		{"implicit-alpn", `{"network":"xhttp","security":"tls","xhttpSettings":{"path":"/owned","mode":"stream-one"},"tlsSettings":{"serverName":"fixture.test"}}`},
		{"split-h3", `{"network":"xhttp","security":"tls","xhttpSettings":{"path":"/owned","mode":"packet-up","extra":{"downloadSettings":{"address":"127.0.0.1","port":11085,"network":"xhttp","security":"tls","xhttpSettings":{"path":"/download"},"tlsSettings":{"alpn":["h3"],"serverName":"fixture.test"}}}},"tlsSettings":{"alpn":["h3"],"serverName":"fixture.test"}}`},
	} {
		t.Run(trial.name, func(t *testing.T) {
			checkProfileAccountDirectionalPolicySubscription(t, vmessCarrierPolicySource(accountPolicySource(policy), trial.stream), policy)
		})
	}
}

func TestProfileVMessXHTTPMixedPolicyTimersSubscription(t *testing.T) {
	const policy = `{"levels":{"7":{"uplinkOnly":0,"downlinkOnly":9,"connIdle":45}}}`
	for _, trial := range []struct{ name, stream string }{
		{"h2-to-h3", `{"network":"xhttp","security":"tls","xhttpSettings":{"path":"/owned","mode":"packet-up","extra":{"downloadSettings":{"address":"::1","port":11085,"network":"xhttp","security":"tls","xhttpSettings":{"path":"/download"},"tlsSettings":{"alpn":["h3"],"serverName":"fixture.test"}}}},"tlsSettings":{"alpn":["h2"],"serverName":"fixture.test"}}`},
		{"clear-to-h3", `{"network":"xhttp","security":"none","xhttpSettings":{"path":"/owned","mode":"stream-up","extra":{"downloadSettings":{"address":"::1","port":11085,"network":"xhttp","security":"tls","xhttpSettings":{"path":"/download"},"tlsSettings":{"alpn":["h3"],"serverName":"fixture.test"}}}}}`},
		{"both-implicit", `{"network":"xhttp","security":"tls","xhttpSettings":{"path":"/owned","mode":"auto","extra":{"downloadSettings":{"address":"::1","port":11085,"network":"xhttp","security":"tls","xhttpSettings":{"path":"/download"},"tlsSettings":{"serverName":"fixture.test"}}}},"tlsSettings":{"serverName":"fixture.test"}}`},
	} {
		t.Run(trial.name, func(t *testing.T) {
			checkProfileAccountDirectionalPolicySubscription(t, vmessCarrierPolicySource(accountPolicySource(policy), trial.stream), policy)
		})
	}
}

func TestProfileVMessXHTTPRealityALPNTimersSubscription(t *testing.T) {
	const policy = `{"levels":{"7":{"uplinkOnly":0,"downlinkOnly":9,"connIdle":45}}}`
	for _, trial := range []struct{ name, stream string }{
		{"reality-chrome", `{"network":"xhttp","security":"reality","xhttpSettings":{"path":"/owned","mode":"auto"},"realitySettings":{"serverName":"fixture.test","fingerprint":"chrome","password":"IiIiIiIiIiIiIiIiIiIiIiIiIiIiIiIiIiIiIiIiIiI","shortId":"e701230123012301"}}`},
		{"split-reality", `{"network":"xhttp","security":"reality","xhttpSettings":{"path":"/owned","mode":"stream-up","extra":{"downloadSettings":{"address":"::1","port":11085,"network":"xhttp","security":"reality","xhttpSettings":{"path":"/download"},"realitySettings":{"serverName":"fixture.test","fingerprint":"hellochrome_133","password":"IiIiIiIiIiIiIiIiIiIiIiIiIiIiIiIiIiIiIiIiIiI","shortId":"e701230123012301"}}}},"realitySettings":{"serverName":"fixture.test","fingerprint":"hellochrome_133","password":"IiIiIiIiIiIiIiIiIiIiIiIiIiIiIiIiIiIiIiIiIiI","shortId":"e701230123012301"}}`},
		{"split-alpn-offer", `{"network":"xhttp","security":"tls","xhttpSettings":{"path":"/owned","mode":"packet-up","extra":{"downloadSettings":{"address":"::1","port":11085,"network":"xhttp","security":"tls","xhttpSettings":{"path":"/download"},"tlsSettings":{"alpn":["h3","h2"],"serverName":"fixture.test"}}}},"tlsSettings":{"alpn":["http/1.1","h2"],"serverName":"fixture.test"}}`},
	} {
		t.Run(trial.name, func(t *testing.T) {
			checkProfileAccountDirectionalPolicySubscription(t, vmessCarrierPolicySource(accountPolicySource(policy), trial.stream), policy)
		})
	}
}

func TestProfileVMessMixedALPNTimersSubscription(t *testing.T) {
	const policy = `{"levels":{"7":{"uplinkOnly":0,"downlinkOnly":9,"connIdle":45}}}`
	for _, trial := range []struct{ name, stream string }{
		{"multi-to-h3", `{"network":"xhttp","security":"tls","xhttpSettings":{"path":"/owned","mode":"packet-up","extra":{"downloadSettings":{"address":"::1","port":11085,"network":"xhttp","security":"tls","xhttpSettings":{"path":"/download"},"tlsSettings":{"alpn":["h3"],"serverName":"fixture.test"}}}},"tlsSettings":{"alpn":["h2","h3"],"serverName":"fixture.test"}}`},
		{"clear-to-multi", `{"network":"xhttp","security":"none","xhttpSettings":{"path":"/owned","mode":"stream-up","extra":{"downloadSettings":{"address":"::1","port":11085,"network":"xhttp","security":"tls","xhttpSettings":{"path":"/download"},"tlsSettings":{"alpn":["h3","http/1.1","h2"],"serverName":"fixture.test"}}}}}`},
		{"multi-to-tls-h1", `{"network":"xhttp","security":"tls","xhttpSettings":{"path":"/owned","mode":"auto","extra":{"downloadSettings":{"address":"::1","port":11085,"network":"xhttp","security":"tls","xhttpSettings":{"path":"/download"},"tlsSettings":{"alpn":["http/1.1"],"serverName":"fixture.test"}}}},"tlsSettings":{"alpn":["http/1.1","h2"],"serverName":"fixture.test"}}`},
	} {
		t.Run(trial.name, func(t *testing.T) {
			checkProfileAccountDirectionalPolicySubscription(t, vmessCarrierPolicySource(accountPolicySource(policy), trial.stream), policy)
		})
	}
}

func TestProfileVMessMixedRealityTimersSubscription(t *testing.T) {
	const policy = `{"levels":{"7":{"uplinkOnly":0,"downlinkOnly":9,"connIdle":45}}}`
	for _, trial := range []struct{ name, stream string }{
		{"reality-to-h3", `{"network":"xhttp","security":"reality","xhttpSettings":{"path":"/owned","mode":"packet-up","extra":{"downloadSettings":{"address":"::1","port":11085,"network":"xhttp","security":"tls","xhttpSettings":{"path":"/download"},"tlsSettings":{"alpn":["h3"],"serverName":"fixture.test"}}}},"realitySettings":{"serverName":"fixture.test","fingerprint":"chrome","password":"IiIiIiIiIiIiIiIiIiIiIiIiIiIiIiIiIiIiIiIiIiI","shortId":"e701230123012301"}}`},
		{"h2-to-reality", `{"network":"xhttp","security":"tls","xhttpSettings":{"path":"/owned","mode":"stream-up","extra":{"downloadSettings":{"address":"::1","port":11085,"network":"xhttp","security":"reality","xhttpSettings":{"path":"/download"},"realitySettings":{"serverName":"fixture.test","fingerprint":"hellochrome_133","password":"IiIiIiIiIiIiIiIiIiIiIiIiIiIiIiIiIiIiIiIiIiI","shortId":"e701230123012301"}}}},"tlsSettings":{"alpn":["h3","http/1.1","h2"],"serverName":"fixture.test"}}`},
		{"reality-to-clear", `{"network":"xhttp","security":"reality","xhttpSettings":{"path":"/owned","mode":"auto","extra":{"downloadSettings":{"address":"::1","port":11085,"network":"xhttp","security":"none","xhttpSettings":{"path":"/download"}}}},"realitySettings":{"serverName":"fixture.test","fingerprint":"chrome","password":"IiIiIiIiIiIiIiIiIiIiIiIiIiIiIiIiIiIiIiIiIiI","shortId":"e701230123012301"}}`},
	} {
		t.Run(trial.name, func(t *testing.T) {
			checkProfileAccountDirectionalPolicySubscription(t, vmessCarrierPolicySource(accountPolicySource(policy), trial.stream), policy)
		})
	}
}

func TestProfileVMessCarrierTimersRejectsUnverifiedCarriers(t *testing.T) {
	const policy = `{"levels":{"7":{"uplinkOnly":1}}}`
	for _, trial := range []struct{ name, stream string }{
		{"xhttp-alpn-list-without-h2", `{"network":"xhttp","security":"tls","xhttpSettings":{"path":"/owned","mode":"packet-up"},"tlsSettings":{"alpn":["h3","http/1.1"],"serverName":"fixture.test"}}`},
		{"xhttp-split-alpn-list-without-h2", `{"network":"xhttp","security":"tls","xhttpSettings":{"path":"/owned","mode":"packet-up","extra":{"downloadSettings":{"address":"127.0.0.1","port":11085,"network":"xhttp","security":"tls","xhttpSettings":{"path":"/download"},"tlsSettings":{"alpn":["h3","http/1.1"],"serverName":"fixture.test"}}}},"tlsSettings":{"alpn":["h3"],"serverName":"fixture.test"}}`},
		{"xhttp-classic-reality", `{"network":"xhttp","security":"reality","xhttpSettings":{"path":"/owned","mode":"packet-up"},"realitySettings":{"serverName":"fixture.test","fingerprint":"hellochrome_120","password":"IiIiIiIiIiIiIiIiIiIiIiIiIiIiIiIiIiIiIiIiIiI","shortId":"e701230123012301"}}`},
		{"xhttp-tls-to-classic-reality", `{"network":"xhttp","security":"tls","xhttpSettings":{"path":"/owned","mode":"packet-up","extra":{"downloadSettings":{"address":"127.0.0.1","port":11085,"network":"xhttp","security":"reality","xhttpSettings":{"path":"/download"},"realitySettings":{"serverName":"fixture.test","fingerprint":"hellochrome_120","password":"IiIiIiIiIiIiIiIiIiIiIiIiIiIiIiIiIiIiIiIiIiI","shortId":"e701230123012301"}}}},"tlsSettings":{"alpn":["h2"],"serverName":"fixture.test"}}`},
	} {
		t.Run(trial.name, func(t *testing.T) {
			plain := vmessCarrierPolicySource(accountPolicyProfile, trial.stream)
			if _, err := servers.ParseLink(plain, "carrier-policy", nil); err != nil {
				t.Fatalf("profile without explicit policy must import: %v", err)
			}
			config := vmessCarrierPolicySource(accountPolicySource(policy), trial.stream)
			if _, err := servers.ParseLink(config, "carrier-policy", nil); err == nil || !strings.Contains(err.Error(), "policy.levels.7") {
				t.Fatalf("shared level must be rejected at its field: %v", err)
			}
		})
	}
}

func checkProfileAccountDirectionalPolicySubscription(t *testing.T, source, policy string) {
	t.Helper()
	extracted, extractErr := extractNodes([]byte("["+source+"]"), &metadata{})
	if extractErr != nil {
		t.Fatal(extractErr)
	}
	staged, stageErr := stageNodes("fixture", extracted, true, nil)
	if stageErr != nil || staged.Accepted != 1 || len(staged.Records) != 1 {
		t.Fatalf("directional timer import: %v", stageErr)
	}
	record := staged.Records[0]
	raw, err := servers.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	restored, err := servers.DecodeBackupRecord(raw, record["id"].(string))
	if err != nil {
		t.Fatal(err)
	}
	base, err := servers.XrayConfig(restored, servers.GenSettings{Listen: "127.0.0.1", SocksPort: 11080}, "directional timer fixture")
	if err != nil {
		t.Fatal(err)
	}
	protected := []routepolicy.Rule{{ID: "deny-test", Enabled: true, Action: routepolicy.Deny, Domains: []string{"full:deny.fixture.test"}}}
	rendered, err := routepolicy.Render(base, protected, geodata.Snapshot{}, geodata.AssetDirectory,
		routepolicy.OutboundTags{VPN: "proxy", Direct: "broray-direct", Deny: "broray-deny"}, []string{"socks"}, "")
	if err != nil {
		t.Fatal(err)
	}
	probe, err := reserve.AttachHealthInbound(rendered, netip.MustParseAddrPort("127.0.0.1:11084"))
	if err != nil {
		t.Fatal(err)
	}
	var want any
	if err := json.Unmarshal([]byte(policy), &want); err != nil {
		t.Fatal(err)
	}
	for _, config := range [][]byte{base, rendered, probe} {
		var decoded map[string]any
		if err := json.Unmarshal(config, &decoded); err != nil {
			t.Fatal(err)
		}
		if !jsonEqual(decoded["policy"], want) {
			t.Fatalf("directional timers changed across the managed pipeline: %v", decoded["policy"])
		}
		if _, ok := clashMapped357At(decoded, "inbounds.0.settings.userLevel"); ok {
			t.Fatal("account policy changed the managed listener level")
		}
	}
}

func TestProfileAccountDirectionalPolicyRejectsInvalidFields(t *testing.T) {
	for _, candidate := range []struct{ policy, field string }{
		{`{"levels":{"7":{"uplinkOnly":-1}}}`, "policy.levels.7.uplinkOnly"},
		{`{"levels":{"7":{"uplinkOnly":4294967296}}}`, "policy.levels.7.uplinkOnly"},
		{`{"levels":{"7":{"downlinkOnly":"1"}}}`, "policy.levels.7.downlinkOnly"},
		{`{"levels":{"7":{"downlinkOnly":1.5}}}`, "policy.levels.7.downlinkOnly"},
		{`{"levels":{"7":{"downlinkOnly":1,"bufferSize":64}}}`, "policy.levels.7.bufferSize"},
	} {
		_, err := servers.ParseLink(accountPolicySource(candidate.policy), "directional-policy-invalid", nil)
		if err == nil || !strings.Contains(err.Error(), candidate.field) {
			t.Errorf("expected refusal at %s, got %v", candidate.field, err)
		}
	}
}
