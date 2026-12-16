package servers

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/BROadmin/broray/internal/clashschema"
	"github.com/BROadmin/broray/internal/compat"
)

func legacyVLESSGRPCRecord(opts map[string]any) Record {
	return normalize(Record{
		"schemaVersion": 2, "id": "manual-legacy-grpc", "name": "Legacy VLESS gRPC",
		"protocol": "vless", "network": "unavailable", "security": "none",
		"address": "127.0.0.1", "port": 39180,
		"source": map[string]any{"type": "manual"},
		"importProfile": map[string]any{
			"format": "clash", "sourceCommit": clashschema.SourceCommit,
			"node": map[string]any{
				"type": "vless", "name": "Legacy VLESS gRPC", "server": "127.0.0.1", "port": 39180,
				"uuid": "00000000-0000-4000-8000-000000000357", "network": "grpc",
				"udp": true, "grpc-opts": opts,
			},
		},
	})
}

func TestLegacyVLESSGRPCBackupDefaultPool(t *testing.T) {
	check := func(t *testing.T, old Record) {
		t.Helper()
		raw, err := Marshal(old)
		if err != nil {
			t.Fatal(err)
		}
		restored, err := DecodeBackupRecord(raw, "synthetic-legacy")
		if err != nil || !sameRecord(old, restored) {
			t.Fatalf("legacy backup changed or was rejected: %v", err)
		}
		if out, err := Outbound(restored); err == nil || out != nil {
			t.Fatal("legacy backup acquired a runnable outbound")
		}
	}
	fields := []string{"max-connections", "min-streams", "max-streams"}
	for _, maximum := range []int{-1, 0, 1} {
		for _, minimum := range []int{-1, 0} {
			for _, streams := range []int{-1, 0} {
				if maximum < 0 && minimum < 0 && streams < 0 {
					continue
				}
				name := fmt.Sprintf("%d_%d_%d", maximum, minimum, streams)
				t.Run(name, func(t *testing.T) {
					opts := map[string]any{"grpc-service-name": "SyntheticLegacyGRPC"}
					for i, value := range []int{maximum, minimum, streams} {
						if value >= 0 {
							opts[fields[i]] = value
						}
					}
					check(t, legacyVLESSGRPCRecord(opts))
				})
			}
		}
	}
	t.Run("with-zero-ping-and-subscription-metadata", func(t *testing.T) {
		old := legacyVLESSGRPCRecord(map[string]any{"max-connections": 1, "ping-interval": 0})
		old["source"] = map[string]any{"type": "subscription", "subscriptionId": "synthetic-subscription"}
		check(t, old)
	})
}

func TestLegacyVLESSGRPCBackupRestoresWithoutEnabling(t *testing.T) {
	env, active, config := backupUnavailable357Active(t)
	old := legacyVLESSGRPCRecord(map[string]any{"max-connections": 1, "min-streams": 0, "max-streams": 0})
	stage, err := compat.NewBackupStage(env.d, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.s.backupStage(env.d.Ctx, backupUnavailable357Payload(t, old, nil), stage); err != nil {
		t.Fatalf("legacy gRPC record rejected: %v", err)
	}
	before := env.s.backupBefore()
	if _, err := compat.SwapBackupPaths(env.d.Root.Dir, stage.Dir, t.TempDir(), stage.Paths()); err != nil {
		t.Fatal(err)
	}
	if result := env.s.backupAfter(env.d.Ctx, before); len(result.FollowUps) != 0 {
		t.Fatal("inactive profile generated follow-up work for active Xray")
	}
	backupUnavailable357AssertActive(t, env, active, config)
	id := old["id"].(string)
	restored, err := ReadRecord(env.d, id)
	if err != nil || !sameRecord(old, restored) || connectionSupport(restored)["supported"] != false {
		t.Fatal("legacy private record or its unavailable status changed")
	}
	activeStage, err := compat.NewBackupStage(env.d, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.s.backupStage(env.d.Ctx, backupUnavailable357Payload(t, old, &id), activeStage); err == nil {
		t.Fatal("backup allowed selecting the unavailable legacy profile")
	}
	backupUnavailable357AssertActive(t, env, active, config)
	body, _ := json.Marshal(MaskRecord(restored))
	if strings.Contains(string(body), "importProfile") || strings.Contains(string(body), "SyntheticLegacyGRPC") {
		t.Fatal("legacy private source appeared in public output")
	}
}

func TestLegacyVLESSGRPCBackupGuards(t *testing.T) {
	for _, tc := range []struct {
		name string
		opts map[string]any
		edit func(Record)
		ok   bool
	}{
		{"nondefault-remains-unavailable", map[string]any{"max-connections": 2}, nil, true},
		{"positive-ping-remains-unavailable", map[string]any{"max-connections": 1, "ping-interval": 30}, nil, true},
		{"no-former-pool-fields", map[string]any{}, nil, false},
		{"malformed-pool", map[string]any{"max-connections": []int{1}}, nil, false},
		{"malformed-version", map[string]any{"max-connections": -1}, nil, false},
		{"malformed-uuid", map[string]any{"max-connections": 1}, func(r Record) {
			get(r, "importProfile", "node").(map[string]any)["uuid"] = []any{"invalid"}
		}, false},
		{"outer-endpoint-mismatch", map[string]any{"max-connections": 1}, func(r Record) {
			r["address"] = "127.0.0.2"
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			old := legacyVLESSGRPCRecord(tc.opts)
			if tc.edit != nil {
				tc.edit(old)
			}
			raw, err := Marshal(old)
			if err != nil {
				t.Fatal(err)
			}
			restored, err := DecodeBackupRecord(raw, "synthetic-legacy")
			if (err == nil) != tc.ok || (tc.ok && !sameRecord(old, restored)) {
				t.Fatalf("unexpected backup status: %v", err)
			}
		})
	}
}
