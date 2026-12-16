package subscriptions

import (
	"fmt"
	"testing"

	"github.com/BROadmin/broray/areas/servers"
	"github.com/BROadmin/broray/internal/clashschema"
)

func hy2DefaultsFixture() map[string]any {
	p := clashEquivalent357HY2()
	p["server"], p["port"] = "127.0.0.1", 39180
	p["password"], p["sni"], p["udp"] = "fixture-only-hy2", "vision.fixture.test", true
	p["fingerprint"] = "df5688673d0a2bac74a87c905999882a84c457e65410a57b35196d6ee3f8b529"
	return p
}

func TestMihomoHY2DefaultTransportParameters(t *testing.T) {
	baseline, _ := clashFull357Record(t, hy2DefaultsFixture())
	wantKey, err := servers.CanonicalKey(baseline)
	if err != nil {
		t.Fatal(err)
	}
	fields := []string{"handshake-timeout", "cwnd", "udp-mtu"}
	for _, timeout := range []int{-1, 0} {
		for _, window := range []int{-1, 0} {
			for _, mtu := range []int{-1, 0, 1197} {
				name := fmt.Sprintf("%d_%d_%d", timeout, window, mtu)
				t.Run(name, func(t *testing.T) {
					p := hy2DefaultsFixture()
					for i, value := range []int{timeout, window, mtu} {
						if value >= 0 {
							p[fields[i]] = value
						}
					}
					testMihomoCompatibleConfig(t, "hy2-default-"+name, p, map[string]any{
						"protocol": "hysteria", "streamSettings.network": "hysteria",
						"streamSettings.hysteriaSettings.auth": "fixture-only-hy2",
					}, "streamSettings.finalmask.quicParams")
					rec, _ := clashFull357Record(t, p)
					if key, err := servers.CanonicalKey(rec); err != nil || key != wantKey {
						t.Fatal("an explicit Hysteria2 default changed connection identity")
					}
				})
			}
		}
	}
}

func TestMihomoHY2NondefaultTransportParameters(t *testing.T) {
	for key, value := range map[string]int{"handshake-timeout": 1, "cwnd": 8, "udp-mtu": 600} {
		t.Run(key, func(t *testing.T) {
			p := hy2DefaultsFixture()
			p["handshake-timeout"], p["cwnd"], p["udp-mtu"] = 0, 0, 1197
			p[key] = value
			clashEquivalent357Unavailable(t, p)
		})
	}
}

func TestMihomoHY2LegacyDefaultTransportBackup(t *testing.T) {
	node := hy2DefaultsFixture()
	node["handshake-timeout"], node["cwnd"], node["udp-mtu"] = 0, 0, 1197
	record := servers.Record{
		"schemaVersion": 2, "id": "manual-legacy-hy2-defaults", "name": node["name"],
		"protocol": "hysteria2", "network": "unavailable", "security": "none",
		"address": node["server"], "port": node["port"], "source": map[string]any{"type": "manual"},
		"importProfile": map[string]any{"format": "clash", "sourceCommit": clashschema.SourceCommit, "node": node},
	}
	raw, err := servers.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	restored, err := servers.DecodeBackupRecord(raw, "synthetic-hy2-legacy")
	if err != nil || !jsonEqual(restored, record) {
		t.Fatalf("legacy backup changed or was refused: %v", err)
	}
	if out, err := servers.Outbound(restored); err == nil || out != nil {
		t.Fatal("legacy backup acquired a runnable outbound")
	}
}
