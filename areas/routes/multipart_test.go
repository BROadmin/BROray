package routes

import (
	"encoding/json"
	"strings"
	"testing"
)

func multipartTestListing(t *testing.T, id string) []byte {
	t.Helper()
	var raw map[string]any
	if err := json.Unmarshal(publicCatalogSeed, &raw); err != nil {
		t.Fatal(err)
	}
	seed, err := decodePublicManifest(publicCatalogSeed)
	if err != nil {
		t.Fatal(err)
	}
	row := seed.service(id)
	stem := strings.TrimSuffix(row.Files.BAT.Path, ".bat")
	digest := strings.Repeat("a", 64)
	for _, value := range raw["services"].([]any) {
		entry := value.(map[string]any)
		if entry["id"] == id {
			entry["multipart"] = map[string]any{
				"routes": 65, "contentSha256": digest,
				"ip": map[string]any{"path": "multipart/" + row.Files.IP.Path, "bytes": 200, "sha256": digest},
				"parts": []any{
					map[string]any{"path": "multipart/" + stem + "_part1.bat", "bytes": 50, "sha256": digest, "routes": 64},
					map[string]any{"path": "multipart/" + stem + "_part2.bat", "bytes": 50, "sha256": digest, "routes": 1},
				},
			}
		}
	}
	out, err := json.Marshal(raw)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestMultipartDescriptorSelectsParts(t *testing.T) {
	manifest, err := validatePublicManifest(multipartTestListing(t, "service-github"))
	if err != nil {
		t.Fatal(err)
	}
	s := manifest.service("service-github").source()
	if len(s.Files) != 2 {
		t.Fatalf("multipart listing selected %d BAT files, wanted 2", len(s.Files))
	}
}
