package servers

import (
	"testing"

	"github.com/BROadmin/broray/internal/clashschema"
)

func TestLegacyMihomoCarrierXUDPBackup(t *testing.T) {
	for _, test := range []struct {
		name, network, service string
		oldField               string
		value                  any
	}{
		{"grpc", "grpc", "CarrierCompat", "packet-encoding", "xudp"},
		{"grpc-default-service", "grpc", "", "packet-encoding", "xudp"},
		{"grpc-absolute-service", "grpc", "/compat.v1/Gun/Tunnel", "packet-encoding", "xudp"},
		{"grpc-relative-service", "grpc", "compat.v1/Gun", "packet-encoding", "xudp"},
		{"grpc-relative-plus", "grpc", "compat/Service+Tag", "packet-encoding", "xudp"},
		{"grpc-absolute-plus", "grpc", "/compat/Method+Name", "packet-encoding", "xudp"},
		{"grpc-literal-dual", "grpc", "CarrierCompat", "packet-encoding", "xudp"},
		{"grpc-empty-encoder", "grpc", "", "packet-encoding", ""},
		{"grpc-xudp-false", "grpc", "", "xudp", false},
		{"ws", "ws", "", "packet-encoding", "xudp"},
		{"ws-packet-addr-false", "ws", "", "packet-addr", false},
		{"ws-address-preference", "ws", "", "ip-version", "ipv6-prefer"},
	} {
		t.Run(test.name, func(t *testing.T) {
			node := map[string]any{
				"type": "vless", "name": "Carrier", "server": "192.0.2.1", "port": 39180,
				"uuid": "00000000-0000-4000-8000-000000000357", "network": test.network, "udp": true,
				test.oldField: test.value,
			}
			if test.network == "ws" {
				node["ws-opts"] = map[string]any{"v2ray-http-upgrade": true, "path": "/carrier-compat"}
			} else if test.service != "" {
				node["grpc-opts"] = map[string]any{"grpc-service-name": test.service}
			}
			if test.name == "grpc-literal-dual" {
				node["ip-version"] = "dual"
			}
			old := normalize(Record{
				"schemaVersion": 2, "id": "manual-legacy-carrier-xudp", "name": "Carrier",
				"protocol": "vless", "network": "unavailable", "security": "none",
				"address": "192.0.2.1", "port": 39180, "source": map[string]any{"type": "manual"},
				"importProfile": map[string]any{"format": "clash", "sourceCommit": clashschema.SourceCommit, "node": node},
			})
			raw, err := Marshal(old)
			if err != nil {
				t.Fatal(err)
			}
			restored, err := DecodeBackupRecord(raw, "synthetic-carrier-backup")
			if err != nil || !sameRecord(old, restored) {
				t.Fatalf("legacy carrier backup changed or was rejected: %v", err)
			}
			if outbound, err := Outbound(restored); err == nil || outbound != nil {
				t.Fatal("legacy carrier backup acquired a runnable outbound")
			}
			delete(get(old, "importProfile", "node").(map[string]any), test.oldField)
			raw, err = Marshal(old)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := DecodeBackupRecord(raw, "synthetic-forged"); err == nil {
				t.Fatal("accepted unavailable status for a previously supported carrier")
			}
		})
	}
}

func TestMihomoCarrierGRPCContinuity(t *testing.T) {
	const base = "vless://00000000-0000-4000-8000-000000000357@192.0.2.1:39180?encryption=none&security=tls&sni=edge.fixture.test&type=grpc&mode=gun"
	key := func(format, service string) string {
		t.Helper()
		record, err := ParseLink(base+service, "manual-continuity", nil)
		if err != nil {
			t.Fatal(err)
		}
		if format != "" {
			record["sourceFormat"] = format
		}
		result, keyErr := ContinuityKey(record)
		if keyErr != nil {
			t.Fatal(keyErr)
		}
		return result
	}
	if key("clash-yaml", "") != key("clash-yaml", "&serviceName=GunService") {
		t.Fatal("equivalent Mihomo names have different continuity")
	}
	if key("", "") == key("", "&serviceName=GunService") {
		t.Fatal("native names acquired the same continuity")
	}
	if key("clash-yaml", "&serviceName=%2Fcompat.v1%2FGun%2FTun") == key("clash-yaml", "&serviceName=%2Fcompat.v1%2FGun%2FTunnel") {
		t.Fatal("different methods acquired the same continuity")
	}
}
