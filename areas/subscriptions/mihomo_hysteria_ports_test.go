package subscriptions

import (
	"strings"
	"testing"

	"github.com/BROadmin/broray/areas/servers"
	"github.com/BROadmin/broray/internal/clashimport"
	"github.com/BROadmin/broray/internal/clashschema"
)

func TestMihomoHY2OmittedBasePort(t *testing.T) {
	for _, tt := range []struct {
		name, host, ports string
		want              int
	}{
		{"ipv4-list", "127.0.0.1", "39180,39181", 39180},
		{"ipv6-range", "::1", "39180-39182,39185", 39180},
	} {
		t.Run(tt.name, func(t *testing.T) {
			p := clashEquivalent357HY2()
			p["server"], p["ports"], p["hop-interval"] = tt.host, tt.ports, "5"
			delete(p, "port")
			want := map[string]any{"settings.port": tt.want, "streamSettings.finalmask.udp.0.settings.remotePorts": tt.ports}
			implicit := clashMapped357Roundtrip(t, p, want)
			p["port"] = tt.want
			explicit := clashMapped357Roundtrip(t, p, want)
			implicitKey, implicitErr := servers.CanonicalKey(implicit)
			explicitKey, explicitErr := servers.CanonicalKey(explicit)
			if implicitErr != nil || explicitErr != nil || implicitKey != explicitKey {
				t.Fatal("omitting the base port changed canonical connection identity")
			}
			p["port"] = tt.want + 100
			clashMapped357Roundtrip(t, p, map[string]any{
				"settings.port": tt.want + 100, "streamSettings.finalmask.udp.0.settings.remotePorts": tt.ports,
			})
		})
	}
}

func TestMihomoHY2OmittedBasePortInvalidPool(t *testing.T) {
	for _, tt := range []struct{ name, ports string }{
		{"missing", ""}, {"broken-range", "39180--39182"}, {"out-of-range", "70000,39181"},
		{"zero-member", "39180,0"}, {"too-many", strings.Repeat("39180,", 28) + "39181"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			p := clashEquivalent357HY2()
			delete(p, "port")
			if tt.ports != "" {
				p["ports"] = tt.ports
			}
			in, err := clashimport.ConvertNode(p, importChecks())
			if err == nil || in.Link != "" || in.NativeOutbound != nil {
				t.Fatal("invalid port pool acquired a runnable outbound")
			}
		})
	}
}

func TestMihomoHY2PortPoolSyntax(t *testing.T) {
	for _, spec := range []struct {
		input, pool string
		base        int
	}{
		{"39182-39180", "39180-39182", 39180},
		{"[39188 - 39187] / 39181,39187", "39187-39188,39181,39187", 39187},
		{"39180,,39182", "39180,39182", 39180},
		{strings.Repeat("39180,", 27) + "39181", strings.Repeat("39180,", 27) + "39181", 39180},
	} {
		t.Run(spec.input, func(t *testing.T) {
			p := clashEquivalent357HY2()
			p["port"], p["ports"] = 0, spec.input
			want := map[string]any{
				"settings.port": spec.base,
				"streamSettings.finalmask.udp.0.settings.remotePorts": spec.pool,
			}
			record := clashMapped357Roundtrip(t, p, want)
			inputKey, err := servers.CanonicalKey(record)
			if err != nil {
				t.Fatal(err)
			}
			p["ports"] = spec.pool
			normalized := clashMapped357Roundtrip(t, p, want)
			normalKey, err := servers.CanonicalKey(normalized)
			if err != nil || normalKey != inputKey {
				t.Fatal("equivalent port pools acquired different identities")
			}
		})
	}

	t.Run("wildcard-with-base", func(t *testing.T) {
		p := clashEquivalent357HY2()
		p["port"] = 39180
		ordinary := clashMapped357Roundtrip(t, p, map[string]any{"settings.port": 39180})
		p["ports"] = "*"
		wildcard := clashMapped357Roundtrip(t, p, map[string]any{"settings.port": 39180})
		a, errA := servers.CanonicalKey(ordinary)
		b, errB := servers.CanonicalKey(wildcard)
		if errA != nil || errB != nil || a != b {
			t.Fatal("wildcard pool changed the fixed-port configuration")
		}
	})
}

func TestMihomoHY2LegacyLargePoolBackup(t *testing.T) {
	p := clashEquivalent357HY2()
	p["port"], p["ports"] = 39180, "39180,39181"
	record, _ := clashFull357Record(t, p)
	mask, ok := clashMapped357At(record, "hysteria.finalMask.udp.0.settings")
	settings, isObject := mask.(map[string]any)
	if !ok || !isObject {
		t.Fatal("expected a stored Hysteria2 hop mask")
	}
	legacyPool := strings.Repeat("39180,", 28) + "39181"
	settings["remotePorts"] = legacyPool
	raw, err := servers.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	restored, err := servers.DecodeBackupRecord(raw, record["id"].(string))
	if err != nil {
		t.Fatalf("previously saved port pool could not be restored: %v", err)
	}
	outbound, err := servers.Outbound(restored)
	if err != nil {
		t.Fatalf("previously saved port pool could not generate an outbound: %v", err)
	}
	if actual, exists := clashMapped357At(outbound, "streamSettings.finalmask.udp.0.settings.remotePorts"); !exists || actual != legacyPool {
		t.Fatal("previously saved port pool changed on restore")
	}
}

func TestMihomoHY2LegacyUnavailableLargePoolBackup(t *testing.T) {
	node := clashEquivalent357HY2()
	node["port"], node["ports"], node["cwnd"] = 39180, strings.Repeat("39180,", 28)+"39181", 8
	record := servers.Record{
		"schemaVersion": 2, "id": "manual-legacy-hy2-large-pool", "name": node["name"],
		"protocol": "hysteria2", "network": "unavailable", "security": "none",
		"address": node["server"], "port": node["port"], "source": map[string]any{"type": "manual"},
		"importProfile": map[string]any{"format": "clash", "sourceCommit": clashschema.SourceCommit, "node": node},
	}
	raw, err := servers.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	restored, err := servers.DecodeBackupRecord(raw, "synthetic-hy2-large-pool")
	if err != nil || !jsonEqual(restored, record) {
		t.Fatalf("previously saved unavailable port pool failed to restore: %v", err)
	}
	if out, err := servers.Outbound(restored); out != nil || err == nil {
		t.Fatal("an unavailable source acquired a runnable outbound")
	}
}

func TestMihomoHY2LiteralIPPreference(t *testing.T) {
	for _, host := range []string{"192.0.2.1", "2001:db8::1", "::ffff:192.0.2.1", "::ffff:c000:201"} {
		t.Run(host, func(t *testing.T) {
			node := clashEquivalent357HY2()
			node["server"], node["sni"], node["tfo"] = host, "peer.example.test", false
			original, _ := clashFull357Record(t, node)
			expected, err := servers.Outbound(original)
			if err != nil {
				t.Fatal(err)
			}
			for _, policy := range []string{"ipv4-prefer", "ipv6-prefer"} {
				node["ip-version"] = policy
				current := clashMapped357Roundtrip(t, node, map[string]any{"settings.address": host})
				got, err := servers.Outbound(current)
				if err != nil || !jsonEqual(got, expected) {
					t.Fatalf("%s changed the fixed-address outbound: %v", policy, err)
				}
				old := servers.Record{
					"schemaVersion": 2, "id": "manual-legacy-hy2-preference", "name": node["name"],
					"protocol": "hysteria2", "network": "unavailable", "security": "none",
					"address": host, "port": node["port"], "source": map[string]any{"type": "manual"},
					"importProfile": map[string]any{"format": "clash", "sourceCommit": clashschema.SourceCommit, "node": node},
				}
				raw, err := servers.Marshal(old)
				if err != nil {
					t.Fatal(err)
				}
				restored, err := servers.DecodeBackupRecord(raw, old["id"].(string))
				if err != nil || !jsonEqual(restored, old) {
					t.Fatalf("%s changed an unavailable backup profile: %v", policy, err)
				}
				if out, err := servers.Outbound(restored); out != nil || err == nil {
					t.Fatal("restoring an unavailable profile activated its outbound")
				}
			}
		})
	}
	node := clashEquivalent357HY2()
	node["ip-version"] = "ipv6-prefer"
	record, _ := clashFull357Record(t, node)
	if record["network"] != "unavailable" {
		t.Fatal("a named endpoint with preferred address family became runnable")
	}
}
