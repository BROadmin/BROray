package routes

import (
	"archive/zip"
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
)

//go:embed sources/public-catalog-test.zip
var publishedBATFixture []byte

type publicCatalogFixture struct {
	mu           sync.Mutex
	files        map[string][]byte
	siteFailures map[string]bool
	requests     map[string]int
}

func newPublicCatalogFixture(t *testing.T) (*testEnv, *publicCatalogFixture) {
	t.Helper()
	archive, err := zip.NewReader(bytes.NewReader(publishedBATFixture), int64(len(publishedBATFixture)))
	if err != nil {
		t.Fatal(err)
	}
	f := &publicCatalogFixture{files: map[string][]byte{}, siteFailures: map[string]bool{}, requests: map[string]int{}}
	for _, entry := range archive.File {
		r, err := entry.Open()
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(r)
		r.Close()
		if err != nil {
			t.Fatal(err)
		}
		f.files[entry.Name] = data
	}
	if !bytes.Equal(f.files["manifest.json"], publicCatalogSeed) {
		t.Fatal("fixture manifest differs from the seed")
	}
	host := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin, name, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
		f.mu.Lock()
		defer f.mu.Unlock()
		f.requests[origin+"/"+name]++
		data, ok := f.files[name]
		if !ok {
			http.NotFound(w, r)
			return
		}
		if origin == "site" && f.siteFailures[name] {
			data = []byte("out-of-date CDN body")
		}
		_, _ = w.Write(data)
	}))
	t.Cleanup(host.Close)
	env := newCatalogEnv(t, &publishedCatalog{site: host.URL + "/site", mirror: host.URL + "/mirror"})
	env.e.http = host.Client()
	return env, f
}

func TestUninstallRemovesWikipediaWithoutExportPlan(t *testing.T) {
	env, _ := newPublicCatalogFixture(t)
	ctx := context.Background()
	baseline := env.r.running()
	env.installBundle("wikipedia")
	if env.r.routeCount("Proxy0") == 0 {
		t.Fatal("Wikipedia must have installed routes before uninstall")
	}
	plan := filepath.Join(env.e.catalogDir("wikipedia"), "export-plan.json")
	if err := os.Remove(plan); err != nil {
		t.Fatal(err)
	}
	if err := env.e.uninstallRoutes(ctx); err != nil {
		t.Fatal(err)
	}
	running, runErr := env.r.RunningConfig(ctx)
	startup, startErr := env.r.StartupConfig(ctx)
	if runErr != nil || startErr != nil || !slices.Equal(running, baseline) || !slices.Equal(startup, baseline) {
		t.Fatalf("uninstall did not restore the original running and startup configurations: running=%v startup=%v errors=%v, %v", running, startup, runErr, startErr)
	}
	if installed := env.e.installedBundles(); len(installed) != 0 {
		t.Fatalf("uninstall left route ownership receipts: %v", installed)
	}
	if _, err := os.Lstat(plan); !os.IsNotExist(err) {
		t.Fatalf("uninstall unexpectedly recreated the missing plan: %v", err)
	}
}

func (f *publicCatalogFixture) update(t *testing.T, e *engine, id string) {
	t.Helper()
	f.mu.Lock()
	var manifest publicManifest
	if err := json.Unmarshal(f.files["manifest.json"], &manifest); err != nil {
		t.Fatal(err)
	}
	manifest.Version = "1234567890abcdef"
	for i, row := range manifest.Services {
		if row.ID != id {
			continue
		}
		file := row.Files.BAT
		if f.requests["site/"+file.Path] < 2 || f.requests["mirror/"+file.Path] != 0 {
			t.Errorf("%s: check and download must use the primary HTTPS endpoint", id)
		}
		body := f.files[file.Path]
		for addr := 58; addr < 70; addr++ {
			network := fmt.Sprintf("9.9.9.%d", addr)
			if !bytes.Contains(body, []byte(network)) {
				bundle, _ := findBuiltin(id)
				if bundle.MaxRoutes == 1 {
					body = nil
				}
				body = append(append([]byte(nil), body...), []byte("\r\nroute add "+network+" mask 255.255.255.255 0.0.0.0\r\n")...)
				break
			}
		}
		manifest.Services[i].Files.BAT.Bytes = len(body)
		manifest.Services[i].Files.BAT.SHA256 = sha256Hex(body)
		f.files[file.Path] = body
		f.siteFailures[file.Path] = true
		break
	}
	m, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	f.files["manifest.json"] = m
	f.mu.Unlock()
	if _, _, _, err := e.refreshListings(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func (f *publicCatalogFixture) requireFallback(t *testing.T, e *engine, id string) {
	t.Helper()
	source := e.publicListing().service(id).Files.BAT.Path
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.requests["site/"+source] < 3 || f.requests["mirror/"+source] < 2 {
		t.Fatalf("%s: update did not fall back for both check and download", id)
	}
}

func TestPublishedBATCatalogRejectsInvalidManifest(t *testing.T) {
	for _, change := range []struct {
		name   string
		mutate func(*publicManifest)
	}{
		{"missing-card", func(m *publicManifest) { m.Services = m.Services[1:] }},
		{"duplicate-card", func(m *publicManifest) { m.Services[1] = m.Services[0] }},
		{"foreign-path", func(m *publicManifest) { m.Services[0].Files.BAT.Path = "https://example.com/a.bat" }},
		{"one-provider", func(m *publicManifest) { m.Services[0].Sources = m.Services[0].Sources[:1] }},
		{"bad-digest", func(m *publicManifest) { m.Services[0].Files.BAT.SHA256 = "bad" }},
	} {
		t.Run(change.name, func(t *testing.T) {
			m, err := decodePublicManifest(publicCatalogSeed)
			if err != nil {
				t.Fatal(err)
			}
			change.mutate(&m)
			data, err := json.Marshal(m)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := validatePublicManifest(data); err == nil {
				t.Fatal("accepted invalid publication")
			}
		})
	}
}

func TestPublishedManifestProjectsApprovedCards(t *testing.T) {
	env, fixture := newPublicCatalogFixture(t)
	var full struct {
		Schema   int
		Version  string
		Services []json.RawMessage
	}
	if err := json.Unmarshal(publicCatalogSeed, &full); err != nil {
		t.Fatal(err)
	}
	full.Version = "1234567890abcdef"
	padding := strings.Repeat("x", 1800)
	for i := len(full.Services); i < 1826; i++ {
		full.Services = append(full.Services, json.RawMessage(fmt.Sprintf(
			`{"id":"feed-%d","description":"%s","region":"foreign"}`, i, padding)))
	}
	body, err := json.Marshal(full)
	if err != nil || len(body) < 3<<20 {
		t.Fatalf("expanded publication fixture was not large enough: %d bytes, %v", len(body), err)
	}
	fixture.mu.Lock()
	fixture.files["manifest.json"] = body
	fixture.mu.Unlock()
	head, _, _, err := env.e.refreshListings(context.Background())
	if err != nil || head != full.Version || len(env.e.publicListing().Services) != approvedBATCount {
		t.Fatalf("expanded catalogue did not retain the approved roster: %s, %v", head, err)
	}
	cached, err := os.ReadFile(env.e.publishedManifestFile())
	if err != nil || len(cached) >= 512<<10 || bytes.Contains(cached, []byte("feed-")) {
		t.Fatalf("the persisted catalogue was not reduced to approved cards: %d bytes, %v", len(cached), err)
	}
	if manifest, err := validatePublicManifest(cached); err != nil || len(manifest.Services) != approvedBATCount {
		t.Fatalf("cached roster did not pass reload: %v", err)
	}
	full.Services = append(full.Services, full.Services[0])
	body, err = json.Marshal(full)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := validatePublicManifest(body); err == nil {
		t.Fatal("an expanded publication with a repeated approved card was accepted")
	}
}
