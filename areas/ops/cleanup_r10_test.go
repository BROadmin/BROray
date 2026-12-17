package ops

import (
	"context"
	"github.com/BROadmin/broray/modules/geodata"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestR10Cleanup(t *testing.T) {
	a := testArea(t)
	root := filepath.Join(a.d.Root.Runtime(), geodata.AssetDirectory)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.MkdirAll(root, 0700))
	store, err := geodata.Open(root)
	must(err)
	defer store.Close()
	ctx := context.Background()
	var versions []geodata.Snapshot
	rev := ""
	for _, v := range []byte{1, 1, 2, 3} {
		asset := []byte{10, 14, 10, 2, 'F', 'I', 18, 8, 10, 4, v, 2, 3, 0, 16, 24}
		c, e := store.Prepare(ctx, geodata.Selection{CountryCodes: []string{"fi"}}, geodata.Revisions{GeoIP: strings.Repeat("a", 40)}, func(context.Context, geodata.Source) ([]byte, error) { return asset, nil }, func(context.Context, geodata.Snapshot) error { return nil })
		must(e)
		snap, e := store.Commit(ctx, c, rev)
		must(e)
		versions = append(versions, snap)
		rev = snap.Revision
	}
	body := "{\"temp\":false,\"backups\":false,\"routeBackups\":false,\"logs\":false,\"geoHistory\":true}"
	plan := func() string {
		r := call(t, "POST", "/api/broray/cleanup-plan.cgi", body, brorayHdr)
		if r.Code != 200 || !strings.Contains(r.Raw, "geoHistory") || data(r)["estimatedBytes"] != float64(16) {
			t.Fatalf("expected old shared asset once: %s", r.Raw)
		}
		return data(r)["token"].(string)
	}
	apply := func(token string) int {
		return call(t, "POST", "/api/broray/cleanup.cgi", "{\"token\":\""+token+"\"}", brorayHdr).Code
	}
	old := plan()
	path := filepath.Join(root, versions[0].Assets[0].Path)
	must(os.Link(path, path+".foreign"))
	if apply(old) != 409 {
		t.Fatal("stale plan accepted")
	}
	must(os.Remove(path + ".foreign"))
	if apply(plan()) != 200 {
		t.Fatal("cleanup failed")
	}
	for i, v := range versions {
		_, err := os.Stat(filepath.Join(root, v.Assets[0].Path))
		if i < 2 && !os.IsNotExist(err) || i >= 2 && err != nil {
			t.Fatalf("generation %d: %v", i, err)
		}
	}
	if _, err := store.DuplicatePlan(ctx); err != nil {
		t.Fatal(err)
	}
	prev, err := store.Rollback(ctx, rev)
	must(err)
	if prev.Revision != versions[2].Revision {
		t.Fatal("rollback lost")
	}
}

func TestR10Service(t *testing.T) {
	a := testArea(t)
	save := func(path, body string) string {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		older := a.now().Add(-48 * time.Hour)
		if err := os.Chtimes(path, older, older); err != nil {
			t.Fatal(err)
		}
		return path
	}
	cache := save(a.snapshotPath("dns"), "{\"schemaVersion\":1,\"module\":\"dns\",\"capturedEpoch\":1,\"data\":{}}")
	bad := save(a.snapshotPath("servers"), "foreign")
	update := func(id string, ok string) string {
		return save(a.d.Path("state", "update", id+".jsonl"), "{\"event\":\"result\",\"source\":\"launcher\",\"state\":\"committed\",\"ok\":"+ok+"}\n")
	}
	done := update("update-20260101000000-42", "true")
	unfinished := update("reinstall-20260101000001-43", "false")
	owner := save(a.d.RunPath("global-operation.checkpoint"), "keep")
	r := call(t, "POST", "/api/broray/cleanup-plan.cgi", "{\"temp\":false,\"backups\":false,\"routeBackups\":false,\"logs\":false,\"service\":true,\"updates\":true}", brorayHdr)
	if r.Code != 200 || data(r)["candidateCount"] != float64(2) {
		t.Fatalf("bad preview: %s", r.Raw)
	}
	r = call(t, "POST", "/api/broray/cleanup.cgi", "{\"token\":\""+data(r)["token"].(string)+"\"}", brorayHdr)
	if r.Code != 200 {
		t.Fatal(r.Raw)
	}
	for _, path := range []string{done, cache} {
		if _, e := os.Stat(path); !os.IsNotExist(e) {
			t.Fatal("not removed", path)
		}
	}
	for _, path := range []string{bad, unfinished, owner} {
		if _, e := os.Stat(path); e != nil {
			t.Fatal(e)
		}
	}
}
