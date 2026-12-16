package subscriptions

import (
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"

	"github.com/BROadmin/broray/areas/servers"
	"github.com/BROadmin/broray/modules/geodata"
	"github.com/BROadmin/broray/modules/routepolicy"
)

func managedDNSSource(t *testing.T, dns map[string]any) string {
	t.Helper()
	var profile map[string]any
	if err := json.Unmarshal([]byte(accountPolicyProfile), &profile); err != nil {
		t.Fatal(err)
	}
	if dns != nil {
		profile["dns"] = dns
	}
	primary, _ := clashMapped357At(profile, "outbounds.1.settings.vnext.0")
	primary.(map[string]any)["address"] = "localhost"
	stream := map[string]any{"sockopt": map[string]any{"domainStrategy": "ForceIP",
		"happyEyeballs": map[string]any{"tryDelayMs": 150, "interleave": 1, "maxConcurrentTry": 2}}}
	profile["outbounds"].([]any)[1].(map[string]any)["streamSettings"] = stream
	routing := profile["routing"].(map[string]any)
	routing["domainStrategy"] = routepolicy.DomainStrategy
	routing["rules"] = []any{
		map[string]any{"type": "field", "inboundTag": []string{"fixture"}, "ip": []string{"127.0.0.1/32"}, "outboundTag": "vpn-a"},
		map[string]any{"type": "field", "inboundTag": []string{"fixture"}, "balancerTag": "rotation"},
	}
	raw, err := json.Marshal(profile)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestProfileDNSStrategy(t *testing.T) {
	generation := "gen-" + strings.Repeat("b", 32)
	plan, err := geodata.SourcePlan(geodata.Selection{CountryCodes: []string{"fi"}}, geodata.Revisions{GeoIP: strings.Repeat("a", 40)})
	if err != nil {
		t.Fatal(err)
	}
	snapshot := geodata.Snapshot{Generation: generation}
	for _, source := range plan {
		snapshot.Assets = append(snapshot.Assets, geodata.Asset{Source: source, Path: generation + "/" + source.Name, SHA256: strings.Repeat("c", 64), Bytes: 1})
	}
	for _, strategy := range []string{"default", "UseIP", "UseIPv4", "UseIPv6", "UseSystem"} {
		t.Run(strategy, func(t *testing.T) {
			var dns map[string]any
			if strategy != "default" {
				dns = map[string]any{"queryStrategy": strategy}
			}
			source := managedDNSSource(t, dns)
			record, err := servers.ParseLink(source, "manual-profile-dns", nil)
			if err != nil {
				t.Fatal(err)
			}
			config, err := servers.XrayConfig(record, servers.GenSettings{Listen: "127.0.0.1", SocksPort: 11080}, "dns fixture")
			if err != nil {
				t.Fatal(err)
			}
			tags := routepolicy.OutboundTags{VPN: "proxy", Direct: "broray-direct", Deny: "broray-deny"}
			protected := []routepolicy.Rule{{ID: "deny-test", Enabled: true, Action: routepolicy.Deny, Domains: []string{"full:deny.fixture.test"}}}
			compiled, err := routepolicy.Render(config, protected, geodata.Snapshot{}, geodata.AssetDirectory, tags, []string{"socks"}, "")
			if err != nil {
				t.Fatal(err)
			}
			var decoded map[string]any
			if err := json.Unmarshal(compiled, &decoded); err != nil {
				t.Fatal(err)
			}
			got, present := decoded["dns"]
			if present != (dns != nil) || present && !jsonEqual(got, dns) {
				t.Fatalf("DNS configuration = %v, want %v", got, dns)
			}
			rule, _ := clashMapped357At(decoded, "routing.rules.0.outboundTag")
			if rule != tags.Deny {
				t.Fatalf("protected deny was reordered: %v", rule)
			}
			for _, conflict := range []routepolicy.Rule{
				{ID: "direct-test", Enabled: true, Action: routepolicy.Direct, Domains: []string{"full:direct.fixture.test"}},
				{ID: "ip-test", Enabled: true, Action: routepolicy.Deny, CountryCodes: []string{"fi"}},
			} {
				_, err := routepolicy.Render(config, []routepolicy.Rule{conflict}, snapshot, geodata.AssetDirectory, tags, []string{"socks"}, "fixture0")
				if strategy != "default" && strategy != "UseIP" {
					if err == nil || !strings.Contains(err.Error(), "PROFILE_DNS_QUERY_STRATEGY_CONFLICT") {
						t.Fatalf("%s can conflict with restricted DNS: %v", conflict.ID, err)
					}
				} else if err != nil {
					t.Fatalf("default DNS policy unexpectedly conflicts with %s: %v", conflict.ID, err)
				}
			}
			t.Logf("BR_DNS_%s=%s", strategy, base64.StdEncoding.EncodeToString(compiled))
		})
	}
}

func TestProfileDNSStrategyRejectsForeignResolvers(t *testing.T) {
	for _, candidate := range []struct {
		dns   map[string]any
		field string
	}{
		{map[string]any{"queryStrategy": "UseIPv4", "servers": []string{"192.0.2.53"}}, "dns.servers"},
		{map[string]any{"hosts": map[string]string{"fixture.test": "192.0.2.1"}}, "dns.hosts"},
		{map[string]any{"queryStrategy": "unexpected"}, "dns.queryStrategy"},
	} {
		source := managedDNSSource(t, candidate.dns)
		_, err := servers.ParseLink(source, "manual-profile-dns", nil)
		if err == nil || !strings.Contains(err.Error(), candidate.field) {
			t.Errorf("invalid %s should produce its field path, got %v", candidate.field, err)
		}
	}
}
