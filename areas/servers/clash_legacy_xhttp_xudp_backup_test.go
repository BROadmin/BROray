package servers

import (
	"testing"

	"github.com/BROadmin/broray/internal/clashschema"
)

func TestLegacyMihomoXHTTPDefaultXUDPBackup(t *testing.T) {
	for _, trial := range []struct {
		field string
		value any
	}{
		{"packet-encoding", ""},
		{"xudp", false},
		{"packet-addr", false},
		{"alpn", []any{"http/1.1"}},
	} {
		t.Run(trial.field, func(t *testing.T) {
			node := map[string]any{
				"type": "vless", "name": "Carrier", "server": "192.0.2.1", "port": 39180,
				"uuid": "00000000-0000-4000-8000-000000000357", "network": "xhttp", "udp": true,
				"xhttp-opts": map[string]any{"path": "/xudp-refresh/", "mode": "packet-up"},
				trial.field:  trial.value,
			}
			old := normalize(Record{
				"schemaVersion": 2, "id": "manual-xhttp-legacy-xudp", "name": "Carrier", "protocol": "vless",
				"network": "unavailable", "security": "none", "address": "192.0.2.1", "port": 39180,
				"source":        map[string]any{"type": "manual"},
				"importProfile": map[string]any{"format": "clash", "sourceCommit": clashschema.SourceCommit, "node": node},
			})
			raw, err := Marshal(old)
			if err != nil {
				t.Fatal(err)
			}
			restored, err := DecodeBackupRecord(raw, "synthetic-xhttp-backup")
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
				t.Fatal("accepted unavailable status for a previously supported XHTTP profile")
			}
		})
	}
}

func TestLegacyMihomoXHTTPStrictMixedQUICBackup(t *testing.T) {
	for _, direction := range []struct{ up, down string }{{"h2", "h3"}, {"h3", "h2"}} {
		t.Run(direction.up, func(t *testing.T) {
			up, down := "quic-up.fixture.test", "127.0.0.1"
			if direction.up == "h3" {
				up, down = "127.0.0.1", "quic-down.fixture.test"
			}
			backup := func(up, down string) Record {
				node := map[string]any{
					"type": "vless", "name": "Carrier", "server": up, "port": 39180,
					"uuid": "00000000-0000-4000-8000-000000000357", "network": "xhttp", "udp": true,
					"tls": true, "alpn": []any{direction.up}, "ip-version": "ipv4", "packet-encoding": "xudp",
					"xhttp-opts": map[string]any{"path": "/xudp/", "mode": "packet-up",
						"download-settings": map[string]any{"server": down, "port": 39182, "alpn": []any{direction.down}}},
				}
				return normalize(Record{
					"schemaVersion": 2, "id": "manual-xhttp-quic-legacy", "name": "Carrier", "protocol": "vless",
					"network": "unavailable", "security": "none", "address": up, "port": 39180,
					"source":        map[string]any{"type": "manual"},
					"importProfile": map[string]any{"format": "clash", "sourceCommit": clashschema.SourceCommit, "node": node},
				})
			}
			staticECH := backup(up, down)
			node := staticECH["importProfile"].(map[string]any)["node"].(map[string]any)
			node["client-fingerprint"] = "chrome"
			node["ech-opts"] = map[string]any{
				"enable": true,
				"config": "AGj+DQBkAQAgACCN51gsS4PT331EM8CuKOow0XlWAUnN1cks+XYT4rAiGAAkAAEAAQABAAIAAQADAAIAAgACAAIAAwADAAIAAwADABV1cC1jb3Zlci5maXh0dXJlLnRlc3QAAA==",
			}
			for _, old := range []Record{backup(up, down), staticECH} {
				raw, err := Marshal(old)
				if err != nil {
					t.Fatal(err)
				}
				restored, err := DecodeBackupRecord(raw, "synthetic-xhttp-mixed-quic-backup")
				if err != nil || !sameRecord(old, restored) {
					t.Fatalf("old unavailable backup changed or was rejected: %v", err)
				}
				if outbound, err := Outbound(restored); err == nil || outbound != nil {
					t.Fatal("old backup acquired a runnable outbound")
				}
			}
			raw, err := Marshal(backup("127.0.0.1", "127.0.0.1"))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := DecodeBackupRecord(raw, "synthetic-forged-quic-backup"); err == nil {
				t.Fatal("accepted unavailable status for a previously supported numeric profile")
			}
		})
	}
}
