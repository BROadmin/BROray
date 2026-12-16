package subscriptions

import (
	"strings"
	"testing"

	"github.com/BROadmin/broray/areas/servers"
)

func TestHysteriaPinStrictImport(t *testing.T) {
	pin := strings.Repeat("3a", 32)
	for _, row := range []struct {
		name, link string
		reject     bool
	}{
		{"explicit-zero", "hysteria2://fixture@server.example?pinSHA256=" + pin + "&insecure=0", true},
		{"explicit-false", "hy2://fixture@server.example?pinSHA256=" + pin + "&insecure=false", true},
		{"pin-only", "hy2://fixture@server.example?pinSHA256=" + pin + "&insecure=1", false},
		{"strict-without-pin", "hy2://fixture@server.example?insecure=0", false},
		{"legacy-pin-with-omitted-mode", "hy2://fixture@server.example?pinSHA256=" + pin, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			rec, err := servers.ParseLink(row.link, "fixture", nil)
			if row.reject {
				if err == nil || rec != nil || !strings.Contains(err.Error(), "pinSHA256") {
					t.Fatal("strict chain validation combined with a pin became a runnable profile")
				}
				return
			}
			if err != nil || rec == nil {
				t.Fatalf("supported profile could not be parsed: %v", err)
			}
		})
	}
}

func TestHysteriaPinStrictRefreshRetainsActive(t *testing.T) {
	e := newEnv(t)
	link := "hysteria2://fixture@server.example?pinSHA256=" + strings.Repeat("3a", 32)
	p := newProvider(t, link+"&insecure=1#Active\n")
	id := e.create(t, p.URL, "")
	if err := e.refreshSync(t, id); err != nil {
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

	p.mu.Lock()
	p.body = link + "&insecure=0#Rejected\ntrojan://fixture@independent.example:443#Independent\n"
	p.mu.Unlock()
	if err := e.refreshSync(t, id); err != nil {
		t.Fatal(err)
	}
	after, err := servers.ReadRecord(e.d, active)
	if err != nil || canonicalHash(before) != canonicalHash(after) || servers.ActiveID(e.d) != active || len(e.reapplied) != reapplyCount {
		t.Fatalf("partial refresh changed the active profile: %v", err)
	}
	ids = liveIDs(t, e)
	if len(ids) != 2 {
		t.Fatalf("partial refresh left %d profiles, want retained active and one independent profile", len(ids))
	}
	for _, serverID := range ids {
		if serverID == active {
			continue
		}
		record, err := servers.ReadRecord(e.d, serverID)
		if err != nil || record["address"] != "independent.example" {
			t.Fatalf("independent profile was not imported: %v", err)
		}
	}
}
