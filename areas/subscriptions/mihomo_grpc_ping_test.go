package subscriptions

import (
	"fmt"
	"testing"

	"github.com/BROadmin/broray/areas/servers"
	"github.com/BROadmin/broray/internal/clashschema"
)

func mihomoGRPCPingProbe() map[string]any {
	p := mihomoCompatibleVLESS("grpc")
	p["grpc-opts"] = map[string]any{
		"grpc-service-name": "SyntheticGRPC",
		"grpc-user-agent":   "broray-grpc-test",
	}
	return p
}

func TestMihomoGRPCPingImport(t *testing.T) {
	p := mihomoGRPCPingProbe()
	opts := p["grpc-opts"].(map[string]any)
	opts["ping-interval"] = 0
	const prefix = "streamSettings.grpcSettings."
	want := map[string]any{
		prefix + "idle_timeout": 0,
		prefix + "serviceName":  "SyntheticGRPC",
		prefix + "user_agent":   "broray-grpc-test",
	}
	clashEquivalent357Run(t, p, want, func(p map[string]any) {
		delete(p["grpc-opts"].(map[string]any), "ping-interval")
	})
	testMihomoCompatibleConfig(t, "grpc-ping-0", p, want, prefix+"health_check_timeout", prefix+"permit_without_stream")
	delete(opts, "ping-interval")
	testMihomoCompatibleConfig(t, "grpc-ping-absent", p, nil, prefix+"idle_timeout")
}

func TestMihomoGRPCPingBoundaries(t *testing.T) {
	for _, seconds := range []int{1, 2, 9, 10, 12, 30, 60} {
		t.Run(fmt.Sprint(seconds), func(t *testing.T) {
			p := mihomoGRPCPingProbe()
			p["grpc-opts"].(map[string]any)["ping-interval"] = seconds
			clashEquivalent357Unavailable(t, p)
		})
	}
	p := mihomoGRPCPingProbe()
	p["grpc-opts"].(map[string]any)["ping-interval"] = 0
	p["grpc-opts"].(map[string]any)["max-streams"] = 1
	clashEquivalent357Unavailable(t, p)
}

func TestMihomoVMessTrojanGRPCZeroPing(t *testing.T) {
	const grpc = "streamSettings.grpcSettings."
	for _, protocol := range []string{"vmess", "trojan"} {
		t.Run(protocol, func(t *testing.T) {
			node := mihomoGRPCInertProbe(protocol)
			baseline, _ := clashFull357Record(t, node)
			wantKey, err := servers.CanonicalKey(baseline)
			if err != nil {
				t.Fatal(err)
			}
			node["grpc-opts"].(map[string]any)["ping-interval"] = 0
			testMihomoCompatibleConfig(t, "grpc-zero-"+protocol, node, map[string]any{grpc + "serviceName": "Pool"},
				grpc+"idle_timeout", grpc+"health_check_timeout", grpc+"permit_without_stream")
			record, _ := clashFull357Record(t, node)
			key, err := servers.CanonicalKey(record)
			if err != nil || key != wantKey {
				t.Fatalf("disabled keepalive changed connection identity: %v", err)
			}
		})
	}
}

func TestMihomoVMessTrojanGRPCZeroPingLegacyBackup(t *testing.T) {
	for _, protocol := range []string{"vmess", "trojan"} {
		t.Run(protocol, func(t *testing.T) {
			node := mihomoGRPCInertProbe(protocol)
			node["grpc-opts"].(map[string]any)["ping-interval"] = 0
			id := "manual-legacy-" + protocol + "-grpc-ping"
			record := servers.Record{
				"schemaVersion": 2, "id": id, "name": node["name"],
				"protocol": protocol, "network": "unavailable", "security": "none",
				"address": node["server"], "port": node["port"], "source": map[string]any{"type": "manual"},
				"importProfile": map[string]any{"format": "clash", "sourceCommit": clashschema.SourceCommit, "node": node},
			}
			raw, err := servers.Marshal(record)
			if err != nil {
				t.Fatalf("unavailable envelope: %v", err)
			}
			restored, err := servers.DecodeBackupRecord(raw, id)
			if err != nil || !jsonEqual(restored, record) {
				t.Fatalf("unavailable gRPC keepalive profile failed to restore: %v", err)
			}
			if out, err := servers.Outbound(restored); out != nil || err == nil {
				t.Fatal("restoring an unavailable gRPC keepalive profile activated its outbound")
			}
		})
	}
}
