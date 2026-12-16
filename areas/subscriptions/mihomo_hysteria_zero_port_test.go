package subscriptions

import (
	"testing"

	"github.com/BROadmin/broray/areas/servers"
	"github.com/BROadmin/broray/internal/clashimport"
)

func TestMihomoHY2ZeroBasePort(t *testing.T) {
	const ports = "39180-39182,39185"
	for _, host := range []string{"127.0.0.1", "::1"} {
		t.Run(host, func(t *testing.T) {
			p := clashEquivalent357HY2()
			p["server"], p["ports"], p["hop-interval"] = host, ports, "5"
			delete(p, "port")
			want := map[string]any{
				"settings.port": 39180,
				"streamSettings.finalmask.udp.0.settings.remotePorts": ports,
				"streamSettings.finalmask.udp.0.settings.interval":    "5-5",
			}
			baseline := clashMapped357Roundtrip(t, p, want)
			baselineKey, err := servers.CanonicalKey(baseline)
			if err != nil {
				t.Fatal(err)
			}
			for _, spec := range []struct {
				port     int
				interval any
			}{{0, "5"}, {0, 5}, {39180, 5}} {
				p["port"], p["hop-interval"] = spec.port, spec.interval
				result := clashMapped357Roundtrip(t, p, want)
				key, err := servers.CanonicalKey(result)
				if err != nil || key != baselineKey {
					t.Fatalf("port %d, interval %v changed canonical identity", spec.port, spec.interval)
				}
			}
		})
	}
}

func TestMihomoHY2ZeroBasePortInvalidInput(t *testing.T) {
	for _, spec := range []struct {
		name, ports string
		port        int
		interval    any
	}{
		{"missing-pool", "", 0, "5"},
		{"zero-pool-member", "39180,0", 0, "5"},
		{"wildcard-without-base", "*", 0, "5"},
		{"negative-base", "39180,39181", -1, "5"},
		{"invalid-base", "39180,39181", 65536, "5"},
		{"fractional-interval", "39180,39181", 0, 5.5},
		{"negative-interval", "39180,39181", 0, -5},
		{"empty-brackets", "39180,39181", 0, "[]"},
		{"embedded-tab", "39180,39181", 0, "[5\t-9]"},
		{"bracketed-plus", "39180,39181", 0, "[+5]"},
		{"spaced-plus", "39180,39181", 0, " +5 "},
		{"above-xray-interval", "39180,39181", 0, "[2147483648]"},
	} {
		t.Run(spec.name, func(t *testing.T) {
			p := clashEquivalent357HY2()
			p["port"], p["hop-interval"] = spec.port, spec.interval
			if spec.ports != "" {
				p["ports"] = spec.ports
			}
			in, err := clashimport.ConvertNode(p, importChecks())
			if err == nil || in.Link != "" || in.NativeOutbound != nil {
				t.Fatal("invalid source acquired a runnable outbound")
			}
		})
	}
}

func TestMihomoHY2HopIntervalRange(t *testing.T) {
	const ports = "39180-39182,39185"
	for _, spec := range []struct {
		primary, alternate, want string
	}{
		{"5-12", "12-5", "5-12"},
		{"2-12", "12-2", "5-12"},
		{"0-12", "12-0", "30-30"},
		{"12", "12-12", "12-12"},
		{"[5]", "5", "5-5"},
		{"\r\n[5]\t", "5", "5-5"},
		{" [ 5 - 2 ] ", "5", "5-5"},
		{"\t[ 9 - 5 ]\t", "5-9", "5-9"},
		{" \t ", "0", "30-30"},
		{"[2147483647]", "2147483647", "2147483647-2147483647"},
		{"+5", "5", "5-5"},
	} {
		t.Run(spec.primary, func(t *testing.T) {
			node := clashEquivalent357HY2()
			node["port"], node["ports"], node["hop-interval"] = 0, ports, spec.primary
			want := map[string]any{
				"settings.port": 39180,
				"streamSettings.finalmask.udp.0.settings.remotePorts": ports,
				"streamSettings.finalmask.udp.0.settings.interval":    spec.want,
			}
			primary := clashMapped357Roundtrip(t, node, want)
			primaryKey, err := servers.CanonicalKey(primary)
			if err != nil {
				t.Fatal(err)
			}
			node["hop-interval"] = spec.alternate
			alternate := clashMapped357Roundtrip(t, node, want)
			alternateKey, err := servers.CanonicalKey(alternate)
			if err != nil || alternateKey != primaryKey {
				t.Fatalf("equivalent hop intervals %q and %q acquired different identities", spec.primary, spec.alternate)
			}
		})
	}
}

func TestMihomoHY2InactiveHopInterval(t *testing.T) {
	node := clashEquivalent357HY2()
	node["port"] = 39180
	want := map[string]any{"settings.port": 39180}
	fixed := clashMapped357Roundtrip(t, node, want)
	node["ports"], node["hop-interval"] = "*", "5,9"
	inert := clashMapped357Roundtrip(t, node, want)
	fixedKey, fixedErr := servers.CanonicalKey(fixed)
	inertKey, inertErr := servers.CanonicalKey(inert)
	if fixedErr != nil || inertErr != nil || fixedKey != inertKey {
		t.Fatal("an unused hop interval changed the fixed-port profile")
	}
}
