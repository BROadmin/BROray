package servers

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/BROadmin/broray/internal/clashschema"
	"github.com/BROadmin/broray/internal/compat"
)

func legacySSUOTBackupRecord(version int) Record {
	return normalize(Record{
		"schemaVersion": 2, "id": "manual-legacy-ss", "name": "Legacy Shadowsocks",
		"protocol": "ss", "network": "unavailable", "security": "none",
		"address": "127.0.0.1", "port": 39180,
		"source": map[string]any{"type": "manual"},
		"importProfile": map[string]any{
			"format": "clash", "sourceCommit": clashschema.SourceCommit,
			"node": map[string]any{
				"type": "ss", "name": "Legacy Shadowsocks", "server": "127.0.0.1", "port": 39180,
				"cipher": "aes-128-gcm", "password": "synthetic-private-old-ss", "udp": true,
				"udp-over-tcp": false, "udp-over-tcp-version": version,
			},
		},
	})
}

func TestLegacySSUOTBackupRestoresWithoutEnabling(t *testing.T) {
	for _, version := range []int{1, 2, 3} {
		t.Run(fmt.Sprint(version), func(t *testing.T) {
			env, active, originalConfig := backupUnavailable357Active(t)
			old := legacySSUOTBackupRecord(version)
			id := old["id"].(string)
			stage, err := compat.NewBackupStage(env.d, t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			if _, err := env.s.backupStage(env.d.Ctx, backupUnavailable357Payload(t, old, nil), stage); err != nil {
				t.Fatalf("legacy backup rejected: %v", err)
			}
			before := env.s.backupBefore()
			if _, err := compat.SwapBackupPaths(env.d.Root.Dir, stage.Dir, t.TempDir(), stage.Paths()); err != nil {
				t.Fatal(err)
			}
			if result := env.s.backupAfter(env.d.Ctx, before); len(result.FollowUps) != 0 {
				t.Fatal("inactive profile generated follow-up work for active Xray")
			}
			backupUnavailable357AssertActive(t, env, active, originalConfig)
			restored, err := ReadRecord(env.d, id)
			if err != nil || !sameRecord(old, restored) || connectionSupport(restored)["supported"] != false {
				t.Fatal("legacy private record or its unavailable status changed")
			}
			if out, err := Outbound(restored); err == nil || out != nil {
				t.Fatal("restored unavailable profile acquired a runnable outbound")
			}
			newStage, err := compat.NewBackupStage(env.d, t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			if _, err := env.s.backupStage(env.d.Ctx, backupUnavailable357Payload(t, old, &id), newStage); err == nil {
				t.Fatal("backup allowed selecting the unavailable legacy profile")
			}
			body, _ := json.Marshal(MaskRecord(restored))
			if strings.Contains(string(body), "synthetic-private") || strings.Contains(string(body), "importProfile") {
				t.Fatal("legacy private source appeared in public output")
			}
		})
	}
}

func TestLegacySSUOTBackupRejectsCorruptSource(t *testing.T) {
	for _, field := range []string{"password", "udp-over-tcp", "port"} {
		old := legacySSUOTBackupRecord(2)
		doc := get(old, "importProfile", "node").(map[string]any)
		doc[field] = []any{"invalid"}
		raw, err := Marshal(old)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := DecodeBackupRecord(raw, "synthetic-legacy"); err == nil {
			t.Fatalf("backup accepted invalid %s", field)
		}
	}
}
