package subscriptions

import (
	"encoding/json"
	"net/netip"
	"os"
	"strings"
	"testing"

	"github.com/BROadmin/broray/areas/servers"
	"github.com/BROadmin/broray/modules/geodata"
	"github.com/BROadmin/broray/modules/reserve"
	"github.com/BROadmin/broray/modules/routepolicy"
)

const profileObservatory = `"observatory":{"subjectSelector":["vpn-"],"probeURL":"https://www.gstatic.com/generate_204","probeInterval":"10s","enableConcurrency":true}`
const profileBurstObservatory = `"burstObservatory":{"subjectSelector":["vpn-"],"pingConfig":{"destination":"https://www.gstatic.com/generate_204","interval":"10s","sampling":1,"timeout":"5s"}}`

func observedProfileFixture(strategy, observer string) string {
	profile := strings.Replace(roundRobinProfile, `,"users":[{"user":"test-user","pass":"test-password"}]`, "", 1)
	profile = strings.Replace(profile, `"strategy":{"type":"roundRobin"}`, `"fallbackTag":"reserve","strategy":{"type":"`+strategy+`"}`, 1)
	profile = strings.Replace(profile, `"outbounds":[`, observer+`,"outbounds":[`, 1)
	return strings.Replace(profile, `"tag":"vpn-b"`, `"tag":"reserve","protocol":"socks","settings":{"servers":[{"address":"127.0.0.1","port":11086}]}},{"tag":"vpn-b"`, 1)
}

func TestObservedProfileImport(t *testing.T) {
	for _, strategy := range []string{"leastPing", "leastLoad"} {
		for _, observer := range []struct{ name, field string }{
			{"observatory", profileObservatory}, {"burstObservatory", profileBurstObservatory},
		} {
			t.Run(strategy+"/"+observer.name, func(t *testing.T) {
				profile := observedProfileFixture(strategy, observer.field)
				record, err := servers.ParseLink(profile, "manual-observed-profile", nil)
				if err != nil {
					t.Fatal(err)
				}
				ex, extractErr := extractNodes([]byte("["+profile+"]"), &metadata{})
				if extractErr != nil {
					t.Fatal(extractErr)
				}
				st, stageErr := stageNodes("fixture", ex, true, nil)
				if stageErr != nil || st.Accepted != 1 || st.Records[0]["protocol"] != "xray-profile" {
					t.Fatalf("expected one accepted profile: %v", stageErr)
				}
				base, err := servers.XrayConfig(record, servers.GenSettings{Listen: "127.0.0.1", SocksPort: 11080}, "observed fixture")
				if err != nil {
					t.Fatal(err)
				}
				endpoint := netip.MustParseAddrPort("127.0.0.1:11084")
				probe, err := reserve.AttachHealthInbound(base, endpoint)
				if err != nil {
					t.Fatal(err)
				}
				if got, ok := reserve.DiagnosticEndpoint(probe); !ok || got != endpoint {
					t.Fatal("protected observer diagnostic could not be reconstructed")
				}
				protected := []routepolicy.Rule{{ID: "deny-test", Enabled: true, Action: routepolicy.Deny, Domains: []string{"full:deny.fixture.test"}}}
				final, err := routepolicy.Render(base, protected, geodata.Snapshot{}, geodata.AssetDirectory,
					routepolicy.OutboundTags{VPN: "proxy", Direct: "broray-direct", Deny: "broray-deny"}, []string{"socks"}, "")
				if err != nil {
					t.Fatal(err)
				}
				var config map[string]any
				if err := json.Unmarshal(final, &config); err != nil {
					t.Fatal(err)
				}
				selectors := stringSliceAt(t, config, observer.name+".subjectSelector")
				groups := stringSliceAt(t, config, "routing.balancers.0.selector")
				if len(selectors) != 2 || strings.Join(selectors, ",") != strings.Join(groups, ",") || selectors[0] == "vpn-" {
					t.Fatalf("observer subjects do not match exact rendered VPN tags: %v %v", selectors, groups)
				}
				fallback, _ := clashMapped357At(config, "routing.balancers.0.fallbackTag")
				if fallback == "" || fallback == "reserve" || fallback == selectors[0] || fallback == selectors[1] {
					t.Fatalf("invalid rewritten fallback tag: %v", fallback)
				}
				if path := os.Getenv("BRORAY_TEST_ROUNDROBIN_CONFIG"); path != "" {
					if strategy == "leastPing" && observer.name == "observatory" {
						if err := os.WriteFile(path, final, 0600); err != nil {
							t.Fatal(err)
						}
					}
					if strategy == "leastLoad" && observer.name == "burstObservatory" {
						if err := os.WriteFile(path+".reversed", final, 0600); err != nil {
							t.Fatal(err)
						}
					}
				}
			})
		}
	}
}

func stringSliceAt(t *testing.T, root map[string]any, path string) []string {
	t.Helper()
	value, _ := clashMapped357At(root, path)
	items, ok := value.([]any)
	if !ok {
		t.Fatalf("%s is not a slice: %v", path, value)
	}
	stringsList := make([]string, 0, len(items))
	for _, value := range items {
		item, ok := value.(string)
		if !ok {
			t.Fatalf("%s contains a non-string value: %v", path, value)
		}
		stringsList = append(stringsList, item)
	}
	return stringsList
}

func TestObservedProfileRejectsUnsafeScope(t *testing.T) {
	valid := observedProfileFixture("leastPing", profileObservatory)
	for _, change := range []struct{ old, value, field string }{
		{"https://www.gstatic.com/generate_204", "http://127.0.0.1:80/", "probeURL"},
		{"https://www.gstatic.com/generate_204", "https://www.gstatic.com.example.test/generate_204", "probeURL"},
		{`"probeInterval":"10s"`, `"probeInterval":"400ms"`, "probeInterval"},
		{`"subjectSelector":["vpn-"]`, `"subjectSelector":["drop"]`, "subjectSelector"},
		{`"subjectSelector":["vpn-"]`, `"subjectSelector":["missing"]`, "subjectSelector"},
		{`"fallbackTag":"reserve"`, `"fallbackTag":"missing"`, "fallbackTag"},
		{profileObservatory + `,`, "", "strategy"},
		{profileObservatory, profileObservatory + "," + profileBurstObservatory, "observatory.selection"},
		{profileObservatory, strings.Replace(profileBurstObservatory, `"sampling":1`, `"sampling":11`, 1), "sampling"},
		{profileObservatory, strings.Replace(profileBurstObservatory, `"sampling":1`, `"sampling":1,"connectivity":"https://www.gstatic.com/generate_204"`, 1), "connectivity"},
	} {
		_, err := servers.ParseLink(strings.Replace(valid, change.old, change.value, 1), "manual-observed-profile", nil)
		if err == nil || !strings.Contains(err.Error(), change.field) {
			t.Errorf("unsupported %s should produce its field path, got %v", change.field, err)
		}
	}
}
