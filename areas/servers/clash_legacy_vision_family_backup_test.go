package servers

import (
	"testing"

	"github.com/BROadmin/broray/internal/clashschema"
)

func TestLegacyMihomoVisionFamilyBackup(t *testing.T) {
	old := normalize(Record{
		"schemaVersion": 2, "id": "manual-legacy-vision-family", "name": "Legacy VLESS Vision",
		"protocol": "vless", "network": "unavailable", "security": "none",
		"address": "edge.fixture.test", "port": 39180, "source": map[string]any{"type": "manual"},
		"importProfile": map[string]any{"format": "clash", "sourceCommit": clashschema.SourceCommit, "node": map[string]any{
			"type": "vless", "name": "Legacy VLESS Vision", "server": "edge.fixture.test", "port": 39180,
			"uuid": "00000000-0000-4000-8000-000000000357", "network": "tcp", "tls": true, "udp": true,
			"flow": "xtls-rprx-vision-udp443", "ip-version": "ipv6-prefer", "packet-encoding": "xudp",
		}},
	})
	node := get(old, "importProfile", "node").(map[string]any)
	for _, policy := range []struct{ flow, version, server string }{
		{"xtls-rprx-vision-udp443", "ipv6-prefer", "edge.fixture.test"},
		{"xtls-rprx-vision-udp443", "ipv4", "edge.fixture.test"},
		{"xtls-rprx-vision-udp443", "ipv6", "edge.fixture.test"},
		{"xtls-rprx-vision-udp443", "dual", "192.0.2.1"},
		{"xtls-rprx-vision-udp443", "", "edge.fixture.test"},
		{"xtls-rprx-vision", "ipv6-prefer", "edge.fixture.test"},
		{"xtls-rprx-vision", "", "192.0.2.1"},
	} {
		if policy.version == "" {
			delete(node, "ip-version")
		} else {
			node["ip-version"] = policy.version
		}
		node["flow"], node["server"], old["address"] = policy.flow, policy.server, policy.server
		raw, err := Marshal(old)
		if err != nil {
			t.Fatal(err)
		}
		restored, err := DecodeBackupRecord(raw, "synthetic-legacy")
		if err != nil || !sameRecord(old, restored) {
			t.Fatalf("legacy backup with flow %q and family %q changed or was rejected: %v", policy.flow, policy.version, err)
		}
		if outbound, err := Outbound(restored); err == nil || outbound != nil {
			t.Fatalf("legacy backup with flow %q and family %q acquired a runnable outbound", policy.flow, policy.version)
		}
	}
	delete(node, "packet-encoding")
	node["xudp"] = true
	node["packet-addr"] = true
	raw, err := Marshal(old)
	if err != nil {
		t.Fatal(err)
	}
	restored, err := DecodeBackupRecord(raw, "synthetic-legacy-encoder")
	if err != nil || !sameRecord(old, restored) {
		t.Fatalf("legacy encoder backup changed or was rejected: %v", err)
	}
	if outbound, err := Outbound(restored); err == nil || outbound != nil {
		t.Fatal("legacy encoder backup acquired a runnable outbound")
	}
	delete(node, "xudp")
	delete(node, "packet-addr")
	raw, err = Marshal(old)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := DecodeBackupRecord(raw, "synthetic-forged"); err == nil {
		t.Fatal("accepted unavailable status for a previously supported source")
	}
}
