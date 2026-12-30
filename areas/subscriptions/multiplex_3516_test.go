package subscriptions

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/BROadmin/broray/areas/servers"
)

func TestMultiplex3516Subscription(t *testing.T) {
	for _, proto := range []string{"vmess", "tls"} {
		t.Run(proto, func(t *testing.T) {
			o := parserCoverageBase(proto)
			parserCoverageSet(o, "settings.multiplex", map[string]any{"maxInnerConns": 24, "xudpMaxInnerConns": 2, "xudpProxyUDP443": "allow"})
			_, rendered := parserCoverageStage(t, o, true)
			parserCoverageAssert(t, rendered, "mux.concurrency", 24, false)
			parserCoverageAssert(t, rendered, "mux.xudpConcurrency", 2, false)
			parserCoverageAssert(t, rendered, "mux.xudpProxyUDP443", "allow", false)
		})
	}
}

func TestMultiplex3516Refresh(t *testing.T) {
	for _, policy := range []string{"replace", "retain-unmatched"} {
		t.Run(policy, func(t *testing.T) {
			e := newEnv(t)
			settings := map[string]any{"address": "provider.example.invalid", "port": 443, "id": parserCoverageID, "encryption": "mlkem768x25519plus.native.0rtt." + strings.Repeat("A", 43), "level": 8}
			o := map[string]any{"protocol": "vless", "tag": "Drive", "settings": settings, "mux": map[string]any{"enabled": true, "concurrency": 128}, "streamSettings": map[string]any{"network": "xdrive", "security": "none", "xdriveSettings": map[string]any{"service": "google-drive", "remoteFolder": "synthetic-folder", "secrets": []any{"synthetic-client", "synthetic-secret", "synthetic-refresh"}}}}
			stage := func() servers.Record {
				t.Helper()
				b, _ := json.Marshal(map[string]any{"outbounds": []any{o}})
				ex, issue := extractNodes(b, newMetadata())
				if issue != nil {
					t.Fatal("extract", issue)
				}
				st, problem := stageNodes(subX, ex, true, nil)
				if problem != nil || st.Accepted != 1 || st.Rejected != 0 || st.Records[0]["network"] != "xdrive" {
					t.Fatal("subscription rejected XDrive")
				}
				return st.Records[0]
			}
			projection := stage()
			settings["multiplex"] = map[string]any{"maxInnerConns": 128}
			prev, err := servers.WrapUnavailableXray(projection, o)
			if err != nil {
				t.Fatal(err)
			}
			key, err := servers.CanonicalKey(prev)
			if err != nil {
				t.Fatal(err)
			}
			id := "subscription-" + subX + "-" + key[:16]
			prev["id"] = id
			sourceOf(prev)["importKey"] = key
			if err := servers.WriteRecord(e.d, prev); err != nil {
				t.Fatal(err)
			}
			if files := e.s.liveServers(); len(files) != 1 || files[0].rec["network"] != "xdrive" {
				t.Fatal("stored catalog still blocked")
			}
			fresh := stage()
			if fresh["id"] == id {
				t.Fatal("expected historical key to differ")
			}
			res, err := e.s.syncCatalog(sourceRefreshContext(), subX, []servers.Record{fresh}, true, "u1", policy)
			if err != nil || res.Added != 0 || res.Removed != 0 || res.Total != 1 || len(liveIDs(t, e)) != 1 {
				t.Fatal("identity changed", err)
			}
			b, err := os.ReadFile(servers.RecordPath(e.d, id))
			rec, ok := decodeObject(b)
			if err != nil || !ok || rec["id"] != id || rec["network"] != "xdrive" || rec["importProfile"] != nil || sourceOf(rec)["importKey"] != sourceOf(fresh)["importKey"] || !belongsTo(rec, subX) || servers.ActiveID(e.d) != "" {
				t.Fatal("refresh did not persist safely")
			}
		})
	}
}
