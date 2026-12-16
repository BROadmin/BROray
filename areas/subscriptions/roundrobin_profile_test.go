package subscriptions

import (
	"bytes"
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

const roundRobinProfile = `{
 "remarks":"Test round robin",
 "inbounds":[{"tag":"fixture","protocol":"socks","listen":"127.0.0.1","port":11080,"settings":{"auth":"noauth","udp":false}}],
 "outbounds":[{"tag":"drop","protocol":"blackhole"},
  {"tag":"vpn-a","protocol":"socks","settings":{"servers":[{"address":"127.0.0.1","port":11081}]}},
  {"tag":"vpn-b","protocol":"socks","settings":{"servers":[{"address":"127.0.0.1","port":11082,"users":[{"user":"test-user","pass":"test-password"}]}]}}],
 "routing":{"domainStrategy":"AsIs","rules":[{"type":"field","inboundTag":["fixture"],"balancerTag":"rotation"}],
  "balancers":[{"tag":"rotation","selector":["vpn-"],"strategy":{"type":"roundRobin"}}]}}`

func TestRoundRobinProfileImport(t *testing.T) {
	manual, err := servers.ParseLink(roundRobinProfile, "manual-round-robin", nil)
	if err != nil {
		t.Fatalf("manual import should accept one profile: %v", err)
	}
	if manual["protocol"] != "xray-profile" {
		t.Fatalf("manual import protocol = %v", manual["protocol"])
	}
	ex, extractErr := extractNodes([]byte("["+roundRobinProfile+"]"), &metadata{})
	if extractErr != nil {
		t.Fatal(extractErr)
	}
	st, stageErr := stageNodes("fixture", ex, true, nil)
	if stageErr != nil || st.Accepted != 1 || st.Records[0]["protocol"] != "xray-profile" {
		t.Fatalf("subscription should accept one profile, got %d: %v", st.Accepted, stageErr)
	}
	view, err := json.Marshal(servers.MaskRecord(st.Records[0]))
	if err != nil || strings.Contains(string(view), "test-password") {
		t.Fatalf("profile credentials exposed: %v", err)
	}
	updatedProfile := strings.Replace(roundRobinProfile, "11082", "11092", 1)
	updated, err := servers.ParseLink(updatedProfile, "manual-round-robin-new", nil)
	if err != nil {
		t.Fatal(err)
	}
	firstKey, _ := servers.CanonicalKey(manual)
	secondKey, _ := servers.CanonicalKey(updated)
	firstIdentity, _ := servers.ContinuityKey(manual)
	secondIdentity, _ := servers.ContinuityKey(updated)
	if firstKey == secondKey || firstIdentity != secondIdentity || firstIdentity == "" {
		t.Fatal("an endpoint edit must change the revision while preserving profile identity")
	}
}

func TestRoundRobinProfileRejectsInvalidSource(t *testing.T) {
	for _, tc := range []struct{ old, value, field string }{
		{`["vpn-"]`, `["missing-"]`, "selector"},
		{`["vpn-"]`, `["drop"]`, "selector"},
		{`"roundRobin"`, `"leastLoad"`, "strategy"},
		{`"balancerTag":"rotation"`, `"balancerTag":"rotation","outboundTag":"vpn-a"`, "outboundTag"},
		{`["fixture"]`, `["missing-in"]`, "inboundTag"},
		{`"balancers"`, `"BALANCERS"`, "BALANCERS"},
	} {
		bad := strings.Replace(roundRobinProfile, tc.old, tc.value, 1)
		_, err := servers.ParseLink(bad, "manual-round-robin", nil)
		if err == nil || !strings.Contains(err.Error(), tc.field) {
			t.Errorf("invalid %s should produce its field path, got %v", tc.field, err)
		}
	}
}

func TestRoundRobinProfileKeepsWorkingRevision(t *testing.T) {
	e := newEnv(t)
	provider := newProvider(t, roundRobinProfile)
	sub := e.create(t, provider.URL+"/source", "")
	if err := e.refreshSync(t, sub); err != nil {
		t.Fatal(err)
	}
	saved := e.s.liveServers()
	if len(saved) != 1 || saved[0].rec["protocol"] != "xray-profile" {
		t.Fatalf("expected one stored profile, found %d records", len(saved))
	}
	profile := saved[0]
	if err := e.s.writeActive(profile.id); err != nil {
		t.Fatal(err)
	}
	provider.set(strings.Replace(roundRobinProfile, `"selector":["vpn-"]`, `"selector":["missing"]`, 1))
	if err := e.refreshSync(t, sub); err == nil {
		t.Fatal("an invalid profile must cause the refresh to fail")
	}
	provider.set("trojan://synthetic@other.example:443#Other\n")
	if err := e.refreshSync(t, sub); err != nil {
		t.Fatal(err)
	}
	after, err := os.ReadFile(profile.path)
	if err != nil || !bytes.Equal(profile.raw, after) || servers.ActiveID(e.d) != profile.id {
		t.Fatalf("working profile was replaced or rewritten: %v", err)
	}
}

func TestRoundRobinProfileMixedSubscriptionRefresh(t *testing.T) {
	const uriNode = `"trojan://synthetic@uri.example:443#URI"`
	const jsonNode = `{"protocol":"trojan","settings":{"address":"json.example","port":443,"password":"synthetic"},"streamSettings":{"security":"tls"}}`
	other := strings.NewReplacer("Test round robin", "Second profile", "11081", "11091", "11082", "11092").Replace(roundRobinProfile)
	bundle := func(items ...string) string { return "[" + strings.Join(items, ",") + "]" }
	identity := func(raw string) string {
		t.Helper()
		record, err := servers.ParseLink(raw, "manual-fixture", nil)
		if err != nil {
			t.Fatal(err)
		}
		key, err := servers.CanonicalKey(record)
		if err != nil || key == "" {
			t.Fatalf("no revision identity: %v", err)
		}
		return key
	}
	firstKey, secondKey := identity(roundRobinProfile), identity(other)
	e := newEnv(t)
	provider := newProvider(t, bundle(roundRobinProfile, uriNode, other, jsonNode, roundRobinProfile))
	sub := e.create(t, provider.URL+"/source", "")
	refresh := func() {
		t.Helper()
		if err := e.refreshSync(t, sub); err != nil {
			t.Fatal(err)
		}
	}
	refresh()
	initial := make(map[string]string)
	var active srvFile
	ordinary := map[string]bool{}
	for _, saved := range e.s.liveServers() {
		key := jqRaw(sourceOf(saved.rec)["importKey"])
		initial[key] = saved.id
		if saved.rec["protocol"] == "trojan" {
			ordinary[jqRaw(saved.rec["address"])] = true
		}
		if key == firstKey {
			active = saved
		}
	}
	if len(initial) != 4 || active.id == "" || initial[secondKey] == "" || !ordinary["uri.example"] || !ordinary["json.example"] {
		t.Fatalf("expected two separate profiles and two ordinary nodes after deduplication: %v", initial)
	}
	if err := e.s.writeActive(active.id); err != nil {
		t.Fatal(err)
	}
	provider.set(bundle(jsonNode, other, uriNode, roundRobinProfile))
	refresh()
	if got := e.s.liveServers(); len(got) != 4 {
		t.Fatalf("reordering changed the number of records: %d", len(got))
	} else {
		for _, saved := range got {
			key := jqRaw(sourceOf(saved.rec)["importKey"])
			if saved.id != initial[key] {
				t.Fatalf("reordering reassigned a saved record: %q", saved.id)
			}
		}
	}
	working, err := os.ReadFile(active.path)
	if err != nil {
		t.Fatal(err)
	}
	broken := strings.Replace(roundRobinProfile, `["vpn-"]`, `["vpn-b"]`, 1)
	broken = strings.Replace(broken, `"tag":"vpn-b"`, `"tag":"unreferenced"`, 1)
	provider.set(bundle(other, uriNode, broken, jsonNode))
	if err := e.refreshSync(t, sub); err == nil {
		t.Fatal("an absent exit referenced by the active profile must reject the refresh")
	}
	after, err := os.ReadFile(active.path)
	if err != nil || !bytes.Equal(working, after) || servers.ActiveID(e.d) != active.id {
		t.Fatalf("broken array replaced the working profile: %v", err)
	}
	renamed := strings.Replace(roundRobinProfile, "Test round robin", "New provider label", 1)
	renamedKey := identity(renamed)
	provider.set(bundle(other, uriNode, renamed, jsonNode))
	refresh()
	after, err = os.ReadFile(active.path)
	if err != nil || !bytes.Equal(working, after) || servers.ActiveID(e.d) != active.id {
		t.Fatalf("rename without a stable provider ID must preserve the working profile: %v", err)
	}
	for _, saved := range e.s.liveServers() {
		if jqRaw(sourceOf(saved.rec)["importKey"]) == renamedKey && saved.id != active.id {
			return
		}
	}
	t.Fatal("the renamed profile must be offered as a separate record")
}

func TestRoundRobinProfileRejectsAmbiguousUpdate(t *testing.T) {
	other := strings.Replace(roundRobinProfile, "11082", "11092", 1)
	ex, extractErr := extractNodes([]byte("["+roundRobinProfile+","+other+"]"), &metadata{})
	if extractErr != nil {
		t.Fatal(extractErr)
	}
	_, err := stageNodes("fixture", ex, true, nil)
	if err == nil || err.Code != "BALANCED_PROFILE_IDENTITY_AMBIGUOUS" {
		t.Fatalf("expected ambiguous profile identity, got %v", err)
	}
}

func TestRoundRobinProfilePreservesCoreTagOrder(t *testing.T) {
	// The default outbound stays first in the JSON irrespective of its tag.
	input := `{"outbounds":[{"tag":"vpn-m","protocol":"socks","settings":{"servers":[{"address":"127.0.0.1","port":11081}]}},
 {"tag":"vpn-z","protocol":"socks","settings":{"servers":[{"address":"127.0.0.1","port":11082}]}},
 {"tag":"vpn-a","protocol":"socks","settings":{"servers":[{"address":"127.0.0.1","port":11083}]}}],
 "routing":{"rules":[{"network":"tcp","balancerTag":"rotation"}],"balancers":[{"tag":"rotation","selector":["vpn-"],"strategy":{"type":"roundRobin"}}]}}`
	record, err := servers.ParseLink(input, "manual-round-robin", nil)
	if err != nil {
		t.Fatal(err)
	}
	base, err := servers.XrayConfig(record, servers.GenSettings{Listen: "127.0.0.1"}, "roundRobin order")
	if err != nil {
		t.Fatal(err)
	}
	var config struct{ Outbounds []struct{ Tag string } }
	if err := json.Unmarshal(base, &config); err != nil {
		t.Fatal(err)
	}
	def, last, first := config.Outbounds[0].Tag, config.Outbounds[1].Tag, config.Outbounds[2].Tag
	if def != "proxy" || !(first < def && def < last) {
		t.Fatalf("expected Xray lexical order a, m, z while m stays the default: %q, %q, %q", first, def, last)
	}
}

func TestRoundRobinProfileRendersTraffic(t *testing.T) {
	// This local SOCKS fixture does not need upstream authentication.
	profile := strings.Replace(roundRobinProfile, `,"users":[{"user":"test-user","pass":"test-password"}]`, "", 1)
	record, err := servers.ParseLink(profile, "manual-round-robin", nil)
	if err != nil {
		t.Fatal(err)
	}
	base, err := servers.XrayConfig(record, servers.GenSettings{Listen: "127.0.0.1", SocksPort: 11080}, "roundRobin fixture")
	if err != nil {
		t.Fatal(err)
	}
	protected := []routepolicy.Rule{{ID: "deny-test", Name: "Deny test", Enabled: true, Action: routepolicy.Deny, Domains: []string{"full:deny.fixture.test"}}}
	final, err := routepolicy.Render(base, protected, geodata.Snapshot{}, geodata.AssetDirectory, routepolicy.OutboundTags{VPN: "proxy", Direct: "broray-direct", Deny: "broray-deny"}, []string{"socks"}, "")
	if err != nil {
		t.Fatal(err)
	}
	var config struct {
		Routing struct {
			Rules []map[string]any
		}
	}
	if err := json.Unmarshal(final, &config); err != nil {
		t.Fatal(err)
	}
	if len(config.Routing.Rules) < 2 || config.Routing.Rules[0]["outboundTag"] != "broray-deny" {
		t.Fatal("BROray blocking rule must precede profile rules")
	}
	if path := os.Getenv("BRORAY_TEST_ROUNDROBIN_CONFIG"); path != "" {
		if err := os.WriteFile(path, final, 0600); err != nil {
			t.Fatal(err)
		}
		// Keep the target order and invert the source tag order.
		reversed := strings.NewReplacer(`"tag":"vpn-a"`, `"tag":"vpn-z"`, `"tag":"vpn-b"`, `"tag":"vpn-a"`).Replace(profile)
		other, err := servers.ParseLink(reversed, "manual-round-robin-reversed", nil)
		if err != nil {
			t.Fatal(err)
		}
		otherConfig, err := servers.XrayConfig(other, servers.GenSettings{Listen: "127.0.0.1", SocksPort: 11080}, "reversed roundRobin fixture")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path+".reversed", otherConfig, 0600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestRoundRobinProfileProtectedProbe(t *testing.T) {
	record, err := servers.ParseLink(roundRobinProfile, "manual-round-robin", nil)
	if err != nil {
		t.Fatal(err)
	}
	base, err := servers.XrayConfig(record, servers.GenSettings{Listen: "127.0.0.1", SocksPort: 11080}, "roundRobin fixture")
	if err != nil {
		t.Fatal(err)
	}
	endpoint := netip.MustParseAddrPort("127.0.0.1:11084")
	withProbe, err := reserve.AttachHealthInbound(base, endpoint)
	if err != nil {
		t.Fatalf("pending apply must be able to attach a protected probe for the group: %v", err)
	}
	if got, ok := reserve.DiagnosticEndpoint(withProbe); !ok || got != endpoint {
		t.Fatal("diagnostic reconstruction did not confirm the original group")
	}
	var config struct {
		Routing struct{ Rules []map[string]any }
	}
	if err := json.Unmarshal(withProbe, &config); err != nil {
		t.Fatal(err)
	}
	allow := config.Routing.Rules[0]
	if allow["balancerTag"] != routepolicy.ProfileBalancerPrefix+"00" || allow["outboundTag"] != nil || allow["port"] != "443" {
		t.Fatalf("protected probe did not use only the managed group: %v", allow)
	}
	tampered := bytes.Replace(withProbe, []byte(`"outboundTag":"broray-reserve-health-deny"`), []byte(`"outboundTag":"proxy"`), 1)
	if bytes.Equal(withProbe, tampered) {
		t.Fatal("did not exercise a modified proof")
	}
	if _, ok := reserve.DiagnosticEndpoint(tampered); ok {
		t.Fatal("accepted modified diagnostic guard")
	}
	badGroup := bytes.Replace(base, []byte(`"selector":["broray-profile-out-01","broray-profile-out-02"]`), []byte(`"selector":["proxy"]`), 1)
	if bytes.Equal(badGroup, base) {
		t.Fatal("did not exercise a modified group")
	}
	if _, err := reserve.AttachHealthInbound(badGroup, endpoint); err == nil {
		t.Fatal("accepted a group targeting a block outbound as a proof of VPN")
	}
}
