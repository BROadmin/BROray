package subscriptions

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"reflect"
	"testing"

	"github.com/BROadmin/broray/areas/servers"
	"github.com/BROadmin/broray/modules/geodata"
	"github.com/BROadmin/broray/modules/routepolicy"
)

func TestBalancedMuxPreservesMemberOptions(t *testing.T) {
	modes := []struct{ name, mux string }{
		{"off", ""},
		{"disabled", `{"enabled":false,"concurrency":4,"xudpConcurrency":4,"xudpProxyUDP443":"reject"}`},
		{"defaults", `{"enabled":true,"concurrency":0,"xudpConcurrency":0}`},
		{"tcp", `{"enabled":true,"concurrency":4,"xudpConcurrency":-1}`},
		{"xudp", `{"enabled":true,"concurrency":-1,"xudpConcurrency":4,"xudpProxyUDP443":"allow"}`},
		{"both", `{"enabled":true,"concurrency":4,"xudpConcurrency":4,"xudpProxyUDP443":"allow"}`},
		{"skip443", `{"enabled":true,"concurrency":4,"xudpConcurrency":4,"xudpProxyUDP443":"skip"}`},
		{"reject443", `{"enabled":true,"concurrency":4,"xudpConcurrency":4,"xudpProxyUDP443":"reject"}`},
	}
	for _, strategy := range []string{"roundRobin", "random", "leastPing", "leastLoad"} {
		for _, observer := range []struct{ name, field string }{
			{"observatory", profileObservatory}, {"burstObservatory", profileBurstObservatory},
		} {
			for _, mode := range modes {
				name := strategy + "-" + observer.name + "-" + mode.name
				t.Run(name, func(t *testing.T) {
					source := balancedMuxFixture(strategy, observer.field, mode.mux)
					ex, extractErr := extractNodes([]byte("["+source+"]"), &metadata{})
					if extractErr != nil {
						t.Fatal(extractErr)
					}
					staged, stageErr := stageNodes("fixture", ex, true, nil)
					if stageErr != nil || staged.Accepted != 1 || staged.Records[0]["protocol"] != "xray-profile" {
						t.Fatalf("managed profile import failed: %v", stageErr)
					}
					base, err := servers.XrayConfig(staged.Records[0], servers.GenSettings{Listen: "127.0.0.1", SocksPort: 11080}, "balanced mux fixture")
					if err != nil {
						t.Fatal(err)
					}
					block := []routepolicy.Rule{{ID: "deny", Enabled: true, Action: routepolicy.Deny, Domains: []string{"full:deny.localhost"}}}
					final, err := routepolicy.Render(base, block, geodata.Snapshot{}, geodata.AssetDirectory,
						routepolicy.OutboundTags{VPN: "proxy", Direct: "broray-direct", Deny: "broray-deny"}, []string{"socks"}, "")
					if err != nil {
						t.Fatal(err)
					}
					checkBalancedMemberMux(t, final, mode.mux)
					t.Logf("BR_BAL_MUX_%s=%s", name, base64.StdEncoding.EncodeToString(final))
				})
			}
		}
	}
}

func balancedMuxFixture(strategy, observer, mux string) string {
	field := ""
	if mux != "" {
		field = `,"mux":` + mux
	}
	member := func(tag string, port int) string {
		return fmt.Sprintf(`{"tag":%q,"protocol":"vless","settings":{"vnext":[{"address":"127.0.0.1","port":%d,
			"users":[{"id":"00000000-0000-4000-8000-000000000001","encryption":"none"}]}]},
			"streamSettings":{"network":"raw","security":"none"}%s}`, tag, port, field)
	}
	return fmt.Sprintf(`{%s,"outbounds":[{"tag":"drop","protocol":"blackhole"},%s,%s,%s],
		"routing":{"rules":[{"type":"field","inboundTag":["socks"],"balancerTag":"group"}],
		"balancers":[{"tag":"group","selector":["vpn-"],"fallbackTag":"reserve","strategy":{"type":%q}}]}}`,
		observer, member("vpn-a", 11081), member("vpn-b", 11082), member("reserve", 11086), strategy)
}

func checkBalancedMemberMux(t *testing.T, data []byte, source string) {
	t.Helper()
	var rendered struct {
		Outbounds []map[string]any
	}
	if err := json.Unmarshal(data, &rendered); err != nil {
		t.Fatal(err)
	}
	var expected any
	if source != "" {
		if err := json.Unmarshal([]byte(source), &expected); err != nil {
			t.Fatal(err)
		}
	}
	members := 0
	for _, outbound := range rendered.Outbounds {
		if outbound["protocol"] != "vless" {
			continue
		}
		members++
		actual, present := outbound["mux"]
		if present != (source != "") || !reflect.DeepEqual(actual, expected) {
			t.Fatalf("member changed mux fields: got %v, want %v", actual, expected)
		}
	}
	if members != 3 {
		t.Fatalf("rendered %d VLESS members, want 3", members)
	}
}
