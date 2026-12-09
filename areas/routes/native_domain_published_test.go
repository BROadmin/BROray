package routes

import (
	"context"
	"slices"
	"strings"
	"testing"
)

func TestPublishedDomainCatalogPreviews(t *testing.T) {
	env, fixture := newPublicCatalogFixture(t)
	for _, id := range strings.Fields(approvedInternationalBAT + " " + approvedRussianBAT) {
		t.Run(id, func(t *testing.T) {
			row := env.e.publicListing().service(id)
			if row.ID == "" {
				t.Fatal("missing published service")
			}
			// A mismatched site payload must cause a GitHub lookup rather than
			// partially apply one of the files.
			fixture.mu.Lock()
			fixture.siteFailures[row.Files.IP.Path] = true
			fixture.mu.Unlock()
			env.e.published.siteRetry.Store(0)
			preview := env.mustOK(env.callH("POST", "/api/routes/native-domain-preview.cgi", `{"id":"`+id+`"}`, policyHeaders))
			want := nativePublishedContent(fixture.files[row.Files.Domains.Path], fixture.files[row.Files.IP.Path])
			domains := strList(preview["domains"])
			if len(domains) == 0 || !slices.Equal(domains, want.Domains) ||
				!strings.HasPrefix(str(preview, "sourceRevision"), "catalog-") ||
				!isHex64(str(preview, "sourceSHA256")) {
				t.Fatalf("unexpected published preview: %v", preview)
			}
			fixture.mu.Lock()
			site, mirror := fixture.requests["site/"+row.Files.IP.Path], fixture.requests["mirror/"+row.Files.IP.Path]
			fixture.mu.Unlock()
			if site != 1 || mirror != 1 {
				t.Fatalf("IP source did not use both delivery endpoints (%d/%d)", site, mirror)
			}
			if _, err := env.e.nativePresetPreview(context.Background(), id, "bundled-v1"); err == nil {
				t.Fatal("an old preview could be applied after changing source")
			}
		})
	}
}

func TestPublishedNativeContentDoesNotExpandNetworks(t *testing.T) {
	content := nativePublishedContent([]byte("foo.example\n*.bad.example\nfoo.example\n"),
		[]byte("8.8.8.8/32\n2001:4860:4860::8888/128\n8.8.4.0/24\n10.0.0.1/32\nnot-an-address\n"))
	want := []string{"2001:4860:4860::8888", "8.8.8.8", "foo.example"}
	if !slices.Equal(content.Domains, want) || len(content.Skipped) != 4 ||
		content.Skipped[1].Reason != "keenetic-host-ip-only" || content.Skipped[2].Reason != "non-public-ip" {
		t.Fatalf("unexpected native targets: %+v", content)
	}
}

