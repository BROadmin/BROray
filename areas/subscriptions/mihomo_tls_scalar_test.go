package subscriptions

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/BROadmin/broray/areas/servers"
	"github.com/BROadmin/broray/internal/clashimport"
)

func TestMihomoTLSScalarImport(t *testing.T) {
	pin := strings.Repeat("3a", 32)
	for _, row := range []struct {
		name, field, value string
	}{
		{"pin-list", "fingerprint", strings.Repeat("00", 32) + "," + pin},
		{"name-list", "name-cert-verify", "edge.example.test,other.example.test"},
		{"single-pin", "fingerprint", strings.TrimSuffix(strings.Repeat("3A:", 32), ":")},
		{"single-name", "name-cert-verify", "edge.example.test"},
	} {
		t.Run(row.name, func(t *testing.T) {
			for _, kind := range []string{"hysteria2", "vless", "vmess", "trojan"} {
				t.Run(kind, func(t *testing.T) {
					node := clashMapped357Base(kind)
					node["tls"] = true
					if kind == "hysteria2" {
						delete(node, "tls")
						node["password"] = "fixture-password"
					}
					node[row.field] = row.value
					input, err := clashimport.ConvertNode(node, importChecks())
					if strings.HasSuffix(row.name, "-list") {
						var rejected *clashimport.FieldError
						if !errors.As(err, &rejected) || rejected.Field != "tls."+row.field ||
							input.Link != "" || input.NativeOutbound != nil {
							t.Fatalf("list became a runnable client or lost the source field: %v", err)
						}
						return
					}
					if err != nil || input.Link == "" && input.NativeOutbound == nil {
						t.Fatalf("single TLS value was not imported: %v", err)
					}
				})
			}
		})
	}
}

func TestMihomoTLSScalarRefresh(t *testing.T) {
	e := newEnv(t)
	makeDocument := func(verifyName string, extra string) string {
		t.Helper()
		p := map[string]any{
			"type": "hysteria2", "name": "Working", "server": "active.example.test", "port": 443,
			"password": "fixture-password", "name-cert-verify": verifyName, "fingerprint": strings.Repeat("3a", 32),
		}
		raw, err := json.Marshal(p)
		if err != nil {
			t.Fatal(err)
		}
		return "proxies:\n  - " + string(raw) + "\n" + extra
	}
	provider := newProvider(t, makeDocument("active.example.test", ""))
	source := e.create(t, provider.URL, "")
	if err := e.refreshSync(t, source); err != nil {
		t.Fatal(err)
	}
	ids := liveIDs(t, e)
	if len(ids) != 1 {
		t.Fatalf("initial roster = %d, want one working profile", len(ids))
	}
	active := ids[0]
	if err := e.s.writeActive(active); err != nil {
		t.Fatal(err)
	}
	before, err := servers.ReadRecord(e.d, active)
	if err != nil {
		t.Fatal(err)
	}
	reapplyCount := len(e.reapplied)

	const independent = "  - {name: Independent, type: trojan, server: independent.example.test, port: 443, password: fixture}\n"
	provider.mu.Lock()
	provider.body = makeDocument("active.example.test,other.example.test", independent)
	provider.mu.Unlock()
	if err := e.refreshSync(t, source); err != nil {
		t.Fatal(err)
	}
	after, err := servers.ReadRecord(e.d, active)
	if err != nil || canonicalHash(before) != canonicalHash(after) ||
		servers.ActiveID(e.d) != active || len(e.reapplied) != reapplyCount {
		t.Fatalf("partial refresh changed the active profile: %v", err)
	}
	ids = liveIDs(t, e)
	if len(ids) != 2 {
		t.Fatalf("partial refresh left %d profiles, want retained active and one independent profile", len(ids))
	}
	for _, id := range ids {
		if id == active {
			continue
		}
		record, err := servers.ReadRecord(e.d, id)
		if err != nil || record["address"] != "independent.example.test" {
			t.Fatalf("independent profile was not imported: %v", err)
		}
	}
}
