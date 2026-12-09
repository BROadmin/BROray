package routes

import (
	"context"
	"slices"
	"strings"
	"testing"
)

func TestAllBuiltinBundlesUseTwoSourceFiles(t *testing.T) {
	env := newEnv(t)
	for _, b := range builtins {
		t.Run(b.ID, func(t *testing.T) {
			primary := []byte(b.EmbeddedBAT)
			if b.EmbeddedBAT == "" {
				var err error
				primary, err = readCloneFile(b.Directory, b.Files[0].Name)
				if err != nil {
					t.Skipf("pinned BAT fixture unavailable: %v", err)
				}
			}
			want, _ := filterBogons(sortedUnique(parseBat(primary, true, 0).Routes))
			state := env.mustOK(env.post("/api/routes/check.cgi?bundleId=" + b.ID))
			version := sub(state, "availableVersion")
			files := anyList(version["sourceFiles"])
			if len(files) != 2 {
				t.Fatalf("expected two source files, got %v", files)
			}
			second := files[1].(map[string]any)
			if !strings.HasPrefix(str(second, "htmlUrl"), "https://impdomain.com/") || intOr(second["routeCount"], 0) < 1 {
				t.Fatalf("expected a matching impDomain source, got %v", second)
			}
			if got := str(version, "contentSha256"); got != sha256Hex(listBytes(want)) {
				t.Fatalf("secondary changes the checked route content: %v", got)
			}
			// Old checked versions still download using only their recorded primary.
			src := b.pinnedSource()
			oldFiles, oldRoutes, err := env.e.fetchSources(context.Background(), b, src, []string{b.Files[0].Name}, "download")
			if err != nil || len(oldFiles) != 1 || !slices.Equal(oldRoutes, want) {
				t.Fatalf("primary-only version changed: %d files, error %v", len(oldFiles), err)
			}
			state = env.mustOK(env.post("/api/routes/download.cgi?bundleId=" + b.ID))
			downloaded := sub(state, "downloadedVersion")
			if !sameJSON(downloaded["sourceFiles"], files) || str(downloaded, "contentSha256") != str(version, "contentSha256") {
				t.Fatalf("downloaded source evidence differs from check: %v", downloaded)
			}
		})
	}
}
