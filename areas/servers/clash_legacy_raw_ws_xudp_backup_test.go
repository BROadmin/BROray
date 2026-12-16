package servers

import (
	"testing"

	"github.com/BROadmin/broray/internal/clashschema"
)

func TestLegacyMihomoRawWSDefaultXUDPBackup(t *testing.T) {
	for _, trial := range []struct {
		network, field, policy string
		value                  any
	}{
		{"tcp", "packet-encoding", "", ""},
		{"tcp", "xudp", "ipv6-prefer", false},
		{"ws", "packet-addr", "ipv4", false},
	} {
		t.Run(trial.network+"/"+trial.field, func(t *testing.T) {
			node := map[string]any{
				"type": "vless", "name": "Carrier", "server": "192.0.2.1", "port": 39180,
				"uuid": "00000000-0000-4000-8000-000000000357", "network": trial.network, "udp": true,
				trial.field: trial.value,
			}
			if trial.network == "ws" {
				node["ws-opts"] = map[string]any{"path": "/carrier-compat"}
			}
			if trial.policy != "" {
				node["ip-version"] = trial.policy
			}
			old := normalize(Record{
				"schemaVersion": 2, "id": "manual-legacy-plain-xudp", "name": "Carrier",
				"protocol": "vless", "network": "unavailable", "security": "none",
				"address": "192.0.2.1", "port": 39180, "source": map[string]any{"type": "manual"},
				"importProfile": map[string]any{"format": "clash", "sourceCommit": clashschema.SourceCommit, "node": node},
			})
			raw, err := Marshal(old)
			if err != nil {
				t.Fatal(err)
			}
			restored, err := DecodeBackupRecord(raw, "synthetic-plain-xudp-backup")
			if err != nil || !sameRecord(old, restored) {
				t.Fatalf("legacy backup changed or was rejected: %v", err)
			}
			if outbound, err := Outbound(restored); err == nil || outbound != nil {
				t.Fatal("legacy backup acquired a runnable outbound")
			}
			delete(get(old, "importProfile", "node").(map[string]any), trial.field)
			raw, err = Marshal(old)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := DecodeBackupRecord(raw, "synthetic-forged"); err == nil {
				t.Fatal("accepted unavailable status for a previously supported profile")
			}
		})
	}
}
