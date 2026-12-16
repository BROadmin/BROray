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

func TestRandomProfileImportAndProbe(t *testing.T) {
	for _, form := range []struct{ name, field string }{
		{"explicit", `,"strategy":{"type":"random"}`},
		{"omitted", ""},
		{"empty", `,"strategy":{}`},
		{"blank-type", `,"strategy":{"type":""}`},
		{"mixed-case", `,"strategy":{"type":"Random","settings":{}}`},
		{"null", `,"strategy":{"type":null,"settings":null}`},
	} {
		t.Run(form.name, func(t *testing.T) {
			source := strings.Replace(roundRobinProfile, `,"strategy":{"type":"roundRobin"}`, form.field, 1)
			source = strings.Replace(source, `,"users":[{"user":"test-user","pass":"test-password"}]`, "", 1)
			record, err := servers.ParseLink(source, "manual-random", nil)
			if err != nil {
				t.Fatal(err)
			}
			view, _ := servers.MaskRecord(record)["xrayProfile"].(map[string]any)
			if record["network"] != "random" || view["strategy"] != "random" {
				t.Fatalf("random strategy was lost in the summary: %v", view)
			}
			ex, extractErr := extractNodes([]byte("["+source+"]"), &metadata{})
			if extractErr != nil {
				t.Fatal(extractErr)
			}
			st, stageErr := stageNodes("fixture", ex, true, nil)
			if stageErr != nil || st.Accepted != 1 || st.Records[0]["protocol"] != "xray-profile" {
				t.Fatalf("subscription should accept one profile, got %d: %v", st.Accepted, stageErr)
			}
			base, err := servers.XrayConfig(record, servers.GenSettings{Listen: "127.0.0.1", SocksPort: 11080}, "random fixture")
			if err != nil {
				t.Fatal(err)
			}
			endpoint := netip.MustParseAddrPort("127.0.0.1:11084")
			probe, err := reserve.AttachHealthInbound(base, endpoint)
			if err != nil {
				t.Fatalf("failed to create a protected profile check: %v", err)
			}
			if got, ok := reserve.DiagnosticEndpoint(probe); !ok || got != endpoint {
				t.Fatal("diagnostic reconstruction did not recognise the random group")
			}
			protected := []routepolicy.Rule{{ID: "deny-test", Name: "Deny test", Enabled: true,
				Action: routepolicy.Deny, Domains: []string{"full:deny.fixture.test"}}}
			final, err := routepolicy.Render(base, protected, geodata.Snapshot{}, geodata.AssetDirectory,
				routepolicy.OutboundTags{VPN: "proxy", Direct: "broray-direct", Deny: "broray-deny"}, []string{"socks"}, "")
			if err != nil {
				t.Fatal(err)
			}
			var config struct {
				Routing struct{ Rules, Balancers []map[string]any }
			}
			if err := json.Unmarshal(final, &config); err != nil {
				t.Fatal(err)
			}
			if len(config.Routing.Balancers) != 1 || len(config.Routing.Rules) < 2 || config.Routing.Rules[0]["outboundTag"] != "broray-deny" {
				t.Fatal("managed deny lost precedence")
			}
			strategy, _ := config.Routing.Balancers[0]["strategy"].(map[string]any)
			if strategy["type"] != "random" {
				t.Fatalf("unexpected rendered strategy: %v", strategy)
			}
			if path := os.Getenv("BRORAY_TEST_ROUNDROBIN_CONFIG"); path != "" && form.name == "explicit" {
				if err := os.WriteFile(path, final, 0600); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestRandomProfileRejectsUnvalidatedStrategySettings(t *testing.T) {
	for _, field := range []string{`"strategy":false`, `"strategy":{"type":1}`, `"strategy":{"type":"random","settings":{"aliveOnly":true}}`} {
		source := strings.Replace(roundRobinProfile, `"strategy":{"type":"roundRobin"}`, field, 1)
		if _, err := servers.ParseLink(source, "manual-random", nil); err == nil || !strings.Contains(err.Error(), ".strategy") {
			t.Fatalf("invalid strategy should produce its field path for %s: %v", field, err)
		}
	}
}
