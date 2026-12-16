package subscriptions

import (
	"fmt"
	"testing"

	"github.com/BROadmin/broray/areas/servers"
	"github.com/BROadmin/broray/internal/clashimport"
	"github.com/BROadmin/broray/internal/clashschema"
)

func TestMihomoGRPCDefaultPool(t *testing.T) {
	const grpc = "streamSettings.grpcSettings."
	baseline, _ := clashFull357Record(t, mihomoGRPCPingProbe())
	wantKey, err := servers.CanonicalKey(baseline)
	if err != nil {
		t.Fatal(err)
	}
	fields := []string{"max-connections", "min-streams", "max-streams"}
	label := func(n int) string {
		if n == -1 {
			return "omit"
		}
		return fmt.Sprint(n)
	}
	for _, maximum := range []int{-1, 0, 1} {
		for _, minimum := range []int{-1, 0} {
			for _, streams := range []int{-1, 0} {
				name := fmt.Sprintf("%s-%s-%s", label(maximum), label(minimum), label(streams))
				t.Run(name, func(t *testing.T) {
					p := mihomoGRPCPingProbe()
					opts := p["grpc-opts"].(map[string]any)
					for i, value := range []int{maximum, minimum, streams} {
						if value != -1 {
							opts[fields[i]] = value
						}
					}
					want := map[string]any{grpc + "serviceName": "SyntheticGRPC", grpc + "user_agent": "broray-grpc-test"}
					testMihomoCompatibleConfig(t, "grpc-pool-"+name, p, want, grpc+"idle_timeout",
						grpc+"max-connections", grpc+"min-streams", grpc+"max-streams")
					rec, _ := clashFull357Record(t, p)
					key, err := servers.CanonicalKey(rec)
					if err != nil || key != wantKey {
						t.Fatal("an explicit default changed connection identity")
					}
				})
			}
		}
	}
	t.Run("with-zero-ping", func(t *testing.T) {
		p := mihomoGRPCPingProbe()
		opts := p["grpc-opts"].(map[string]any)
		opts["max-connections"], opts["min-streams"], opts["max-streams"], opts["ping-interval"] = 1, 0, 0, 0
		testMihomoCompatibleConfig(t, "grpc-pool-zero-ping", p, map[string]any{grpc + "idle_timeout": 0},
			grpc+"max-connections", grpc+"min-streams", grpc+"max-streams")
	})
}

func TestMihomoGRPCNondefaultPool(t *testing.T) {
	for _, options := range []map[string]any{
		{"max-connections": 2}, {"min-streams": 1}, {"max-streams": 1},
		{"max-connections": 1, "ping-interval": 10},
	} {
		t.Run(fmt.Sprint(options), func(t *testing.T) {
			p := mihomoGRPCPingProbe()
			opts := p["grpc-opts"].(map[string]any)
			for key, value := range options {
				opts[key] = value
			}
			clashEquivalent357Unavailable(t, p)
		})
	}
	for _, value := range []any{-1, "invalid", []int{1}, 0.5} {
		p := mihomoGRPCPingProbe()
		p["grpc-opts"].(map[string]any)["max-connections"] = value
		if input, err := clashimport.ConvertNode(p, importChecks()); err == nil || input.Link != "" {
			t.Fatalf("malformed pool setting %v acquired a runnable configuration", value)
		}
	}
}

func TestMihomoGRPCSinglePoolBounds(t *testing.T) {
	baseline, _ := clashFull357Record(t, mihomoGRPCPingProbe())
	wantKey, err := servers.CanonicalKey(baseline)
	if err != nil {
		t.Fatal(err)
	}
	for _, spec := range []struct {
		name        string
		fields      map[string]any
		unavailable bool
	}{
		{"min-only", map[string]any{"min-streams": 1}, false},
		{"max-only", map[string]any{"max-streams": 1}, false},
		{"bounds", map[string]any{"min-streams": 2, "max-streams": 4}, false},
		{"max-int-bounds", map[string]any{"min-streams": 2147483647, "max-streams": 2147483647}, false},
		{"positive-ping-with-bounds", map[string]any{"min-streams": 2, "max-streams": 4, "ping-interval": 10}, true},
	} {
		t.Run(spec.name, func(t *testing.T) {
			p := mihomoGRPCPingProbe()
			opts := p["grpc-opts"].(map[string]any)
			opts["max-connections"] = 1
			for key, value := range spec.fields {
				opts[key] = value
			}
			if spec.unavailable {
				clashEquivalent357Unavailable(t, p)
				return
			}
			const grpc = "streamSettings.grpcSettings."
			testMihomoCompatibleConfig(t, "grpc-single-pool-"+spec.name, p,
				map[string]any{grpc + "serviceName": "SyntheticGRPC", grpc + "user_agent": "broray-grpc-test"},
				grpc+"max-connections", grpc+"min-streams", grpc+"max-streams")
			rec, _ := clashFull357Record(t, p)
			key, err := servers.CanonicalKey(rec)
			if err != nil || key != wantKey {
				t.Fatal("inert stream limits changed connection identity")
			}
		})
	}
}

func TestMihomoVMessTrojanGRPCSinglePoolBounds(t *testing.T) {
	for _, protocol := range []string{"vmess", "trojan"} {
		t.Run(protocol, func(t *testing.T) {
			p := clashMapped357Base(protocol)
			p["server"], p["network"], p["udp"] = "192.0.2.1", "grpc", true
			if protocol == "vmess" {
				p["cipher"], p["alterId"], p["packet-encoding"] = "auto", 0, "xudp"
			}
			opts := map[string]any{"grpc-service-name": "Pool"}
			p["grpc-opts"] = opts
			baseline, _ := clashFull357Record(t, p)
			wantKey, err := servers.CanonicalKey(baseline)
			if err != nil {
				t.Fatal(err)
			}
			for _, spec := range []struct {
				name                        string
				cap, minStreams, maxStreams int
			}{
				{"min-only", 1, 1, 0},
				{"max-only", 1, 0, 1},
				{"both", 1, 2, 4},
				{"two-workers-with-bounds", 2, 1, 4},
				{"uncapped-with-bounds", 0, 1, 3},
			} {
				t.Run(spec.name, func(t *testing.T) {
					opts["max-connections"], opts["min-streams"], opts["max-streams"] = spec.cap, spec.minStreams, spec.maxStreams
					if spec.cap != 1 {
						clashEquivalent357Unavailable(t, p)
						return
					}
					const grpc = "streamSettings.grpcSettings."
					testMihomoCompatibleConfig(t, protocol+"-grpc-single-pool-"+spec.name, p,
						map[string]any{grpc + "serviceName": "Pool"}, grpc+"max-connections", grpc+"min-streams", grpc+"max-streams")
					record, _ := clashFull357Record(t, p)
					key, err := servers.CanonicalKey(record)
					if err != nil || key != wantKey {
						t.Fatal("inert gRPC bounds changed connection identity")
					}
				})
			}
		})
	}
}

func TestMihomoGRPCInertPoolVariants(t *testing.T) {
	const grpc = "streamSettings.grpcSettings."
	for _, protocol := range []string{"vless", "vmess", "trojan"} {
		t.Run(protocol, func(t *testing.T) {
			node := mihomoGRPCInertProbe(protocol)
			opts := node["grpc-opts"].(map[string]any)
			baseline, _ := clashFull357Record(t, node)
			wantKey, err := servers.CanonicalKey(baseline)
			if err != nil {
				t.Fatal(err)
			}
			check := func(t *testing.T, name string) {
				t.Helper()
				testMihomoCompatibleConfig(t, protocol+"-grpc-inert-"+name, node,
					map[string]any{grpc + "serviceName": "Pool"}, grpc+"max-connections", grpc+"min-streams", grpc+"max-streams")
				record, _ := clashFull357Record(t, node)
				key, err := servers.CanonicalKey(record)
				if err != nil || key != wantKey {
					t.Fatal("inert gRPC pool fields changed connection identity")
				}
			}
			if protocol != "vless" {
				zeroFields := []string{"max-connections", "min-streams", "max-streams"}
				for mask := 1; mask < 1<<len(zeroFields); mask++ {
					t.Run(fmt.Sprintf("explicit-zero-%03b", mask), func(t *testing.T) {
						for bit, field := range zeroFields {
							delete(opts, field)
							if mask&(1<<bit) != 0 {
								opts[field] = 0
							}
						}
						check(t, fmt.Sprintf("zero-%03b", mask))
					})
				}
			}
			opts["max-connections"], opts["min-streams"], opts["max-streams"] = 1, 4, 1
			check(t, "inverted-inert")
			for _, cap := range []int{0, 2} {
				opts["max-connections"] = cap
				input, err := clashimport.ConvertNode(node, importChecks())
				if err == nil || input.Link != "" || input.NativeOutbound != nil {
					t.Fatalf("inverted active bounds with cap %d acquired a runnable outbound", cap)
				}
			}
		})
	}
}

func TestMihomoGRPCInertLegacyBackup(t *testing.T) {
	for _, protocol := range []string{"vmess", "trojan"} {
		for _, spec := range []struct {
			name                        string
			cap, minStreams, maxStreams int
		}{
			{"single-pool", 1, 2, 4},
			{"explicit-zero", 0, 0, 0},
		} {
			t.Run(protocol+"/"+spec.name, func(t *testing.T) {
				node := mihomoGRPCInertProbe(protocol)
				opts := node["grpc-opts"].(map[string]any)
				opts["max-connections"], opts["min-streams"], opts["max-streams"] = spec.cap, spec.minStreams, spec.maxStreams
				id := "manual-legacy-" + protocol + "-grpc-pool"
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
					t.Fatalf("existing unavailable pool profile failed to restore: %v", err)
				}
				if out, err := servers.Outbound(restored); out != nil || err == nil {
					t.Fatal("restoring an unavailable pool profile activated its outbound")
				}
			})
		}
	}
}

func mihomoGRPCInertProbe(protocol string) map[string]any {
	node := clashMapped357Base(protocol)
	node["server"], node["network"], node["udp"] = "192.0.2.1", "grpc", true
	node["grpc-opts"] = map[string]any{"grpc-service-name": "Pool"}
	if protocol == "vmess" {
		node["cipher"], node["alterId"] = "auto", 0
	}
	if protocol != "trojan" {
		node["packet-encoding"] = "xudp"
	}
	return node
}
