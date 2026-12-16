package servers

import (
	"testing"

	"github.com/BROadmin/broray/internal/clashschema"
)

func TestLegacyMihomoHTTPUpgradeBackup(t *testing.T) {
	old := normalize(Record{
		"schemaVersion": 2, "id": "manual-legacy-upgrade", "name": "Legacy VLESS HTTPUpgrade",
		"protocol": "vless", "network": "unavailable", "security": "none",
		"address": "127.0.0.1", "port": 39180, "source": map[string]any{"type": "manual"},
		"importProfile": map[string]any{"format": "clash", "sourceCommit": clashschema.SourceCommit, "node": map[string]any{
			"type": "vless", "name": "Legacy VLESS HTTPUpgrade", "server": "127.0.0.1", "port": 39180,
			"uuid": "00000000-0000-4000-8000-000000000357", "network": "ws",
			"ws-opts": map[string]any{"path": "/upgrade?ed=0", "v2ray-http-upgrade": true, "max-early-data": 2048,
				"early-data-header-name": "Sec-WebSocket-Protocol"},
		}},
	})
	raw, err := Marshal(old)
	if err != nil {
		t.Fatal(err)
	}
	restored, err := DecodeBackupRecord(raw, "synthetic-legacy")
	if err != nil || !sameRecord(old, restored) {
		t.Fatalf("legacy backup changed or was rejected: %v", err)
	}
	if outbound, err := Outbound(restored); err == nil || outbound != nil {
		t.Fatal("legacy backup acquired a runnable outbound")
	}
	options := get(old, "importProfile", "node", "ws-opts").(map[string]any)
	options["max-early-data"] = 0
	raw, err = Marshal(old)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := DecodeBackupRecord(raw, "synthetic-forged"); err == nil {
		t.Fatal("accepted unavailable status for a previously supported source")
	}
}
