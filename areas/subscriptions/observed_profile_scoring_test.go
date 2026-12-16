package subscriptions

import (
	"encoding/base64"
	"encoding/json"
	"net/netip"
	"strings"
	"testing"

	"github.com/BROadmin/broray/areas/servers"
	"github.com/BROadmin/broray/modules/reserve"
)

func observedScoringProfile(observer, settings string) string {
	return strings.Replace(observedProfileFixture("leastLoad", observer), `"type":"leastLoad"`,
		`"type":"leastLoad","settings":{`+settings+`}`, 1)
}

func TestObservedProfileScoring(t *testing.T) {
	for _, candidate := range []struct{ name, observer, settings string }{
		{"EXPECTED", profileObservatory, `"expected":2`},
		{"MAX-RTT", profileObservatory, `"maxRTT":"100ms"`},
		{"BASELINE", profileObservatory, `"baselines":["1ms"]`},
		{"COST-LITERAL", profileObservatory, `"costs":[{"match":"vpn-a","value":512},{"regexp":true,"match":"a$","value":1}]`},
		{"COST-REGEXP", profileObservatory, `"costs":[{"regexp":true,"match":"^vpn-a$","value":512}]`},
		{"TOLERANCE", strings.Replace(profileBurstObservatory, `"sampling":1`, `"sampling":2`, 1), `"expected":2,"tolerance":0.1`},
	} {
		t.Run(candidate.name, func(t *testing.T) {
			source := observedScoringProfile(candidate.observer, candidate.settings)
			record, err := servers.ParseLink(source, "manual-observed-score", nil)
			if err != nil {
				t.Fatal(err)
			}
			config, err := servers.XrayConfig(record, servers.GenSettings{Listen: "127.0.0.1", SocksPort: 11080}, "scoring fixture")
			if err != nil {
				t.Fatal(err)
			}
			endpoint := netip.MustParseAddrPort("127.0.0.1:11084")
			diagnostic, err := reserve.AttachHealthInbound(config, endpoint)
			if err != nil {
				t.Fatal(err)
			}
			if got, ok := reserve.DiagnosticEndpoint(diagnostic); !ok || got != endpoint {
				t.Fatal("diagnostic reconstruction did not recognise scoped settings")
			}
			var decoded map[string]any
			if err := json.Unmarshal(config, &decoded); err != nil {
				t.Fatal(err)
			}
			value, _ := clashMapped357At(decoded, "routing.balancers.0.strategy.settings")
			settings, _ := value.(map[string]any)
			var want map[string]any
			if err := json.Unmarshal([]byte("{"+candidate.settings+"}"), &want); err != nil {
				t.Fatal(err)
			}
			if _, cost := want["costs"]; cost {
				members := stringSliceAt(t, decoded, "routing.balancers.0.selector")
				costs, _ := settings["costs"].([]any)
				if len(members) != 2 || len(costs) != 1 || !jsonEqual(costs[0], map[string]any{
					"regexp": true, "match": "^" + members[0] + "$", "value": 512,
				}) {
					t.Fatalf("first matching cost must use only the rewritten exit tag: %v", costs)
				}
			} else if !jsonEqual(settings, want) {
				t.Fatalf("strategy settings changed: got %v, want %v", settings, want)
			}
			t.Logf("BR_SCORE_%s=%s", candidate.name, base64.StdEncoding.EncodeToString(config))
		})
	}
}

func TestObservedProfileScoringRejectsInvalidSettings(t *testing.T) {
	for _, candidate := range []struct{ settings, field string }{
		{`"expected":2.5`, "expected"}, {`"maxRTT":"soon"`, "maxRTT"}, {`"baselines":[10]`, "baselines.0"},
		{`"tolerance":"0.1"`, "tolerance"},
		{`"costs":[{"regexp":true,"match":"(","value":5}]`, "costs.0.match"},
		{`"costs":[{"match":"vpn-a","value":"0"}]`, "costs.0.value"},
	} {
		_, err := servers.ParseLink(observedScoringProfile(profileObservatory, candidate.settings), "manual-observed-score", nil)
		if err == nil || !strings.Contains(err.Error(), candidate.field) {
			t.Errorf("invalid %s should produce its field path, got %v", candidate.field, err)
		}
	}
}

func derivedScoringSource(tag, costs string) string {
	return strings.Replace(observedScoringProfile(profileObservatory, `"costs":`+costs), `"tag":"vpn-a"`, `"tag":"`+tag+`"`, 1)
}

func TestObservedProfileDerivedCost(t *testing.T) {
	for _, candidate := range []struct {
		name, tag, costs string
		weight           float64
	}{
		{"AUTO-OMITTED", "vpn-a-512", `[{"match":"512"}]`, 512},
		{"AUTO-ZERO", "vpn-a-512", `[{"match":"512","value":0}]`, 512},
		{"AUTO-NEGATIVE-REGEXP", "vpn-a-512.5-q9", `[{"regexp":true,"match":"512\\.5-q9","value":-1}]`, 512.5},
		{"AUTO-NODIGITS", "vpn-a-512", `[{"match":"vpn-a"},{"match":"vpn-a","value":512}]`, 1},
		{"AUTO-NARROW-MATCH", "vpn-a-512-q4", `[{"regexp":true,"match":"q4"}]`, 4},
	} {
		t.Run(candidate.name, func(t *testing.T) {
			record, err := servers.ParseLink(derivedScoringSource(candidate.tag, candidate.costs), "manual-derived-score", nil)
			if err != nil {
				t.Fatal(err)
			}
			config, err := servers.XrayConfig(record, servers.GenSettings{Listen: "127.0.0.1", SocksPort: 11080}, "scoring fixture")
			if err != nil {
				t.Fatal(err)
			}
			var decoded map[string]any
			if err := json.Unmarshal(config, &decoded); err != nil {
				t.Fatal(err)
			}
			const path = "routing.balancers.0.strategy.settings.costs"
			value, _ := clashMapped357At(decoded, path)
			members := stringSliceAt(t, decoded, "routing.balancers.0.selector")
			want := []any{map[string]any{"regexp": true, "match": "^" + members[0] + "$", "value": candidate.weight}}
			if !jsonEqual(value, want) {
				t.Fatalf("costs = %v, want %v", value, want)
			}
			t.Logf("BR_AUTO_%s=%s", candidate.name, base64.StdEncoding.EncodeToString(config))
		})
	}
}

func TestObservedProfileDerivedCostRejectsUnrepresentable(t *testing.T) {
	for _, tag := range []string{"vpn-a-0-q512", "vpn-a-16777217"} {
		_, err := servers.ParseLink(derivedScoringSource(tag, `[{"regexp":true,"match":"[0-9]+"}]`), "manual-derived-score", nil)
		if err == nil || !strings.Contains(err.Error(), "costs.0.value") {
			t.Errorf("unsupported derived weight should produce its field path, got %v", err)
		}
	}
}
