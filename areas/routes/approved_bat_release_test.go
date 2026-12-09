package routes

import (
	"context"
	"net/netip"
	"slices"
	"strings"
	"testing"
)

// This list is the approved product scope. Keep it independent of the runtime
// catalog so a missing entry cannot reduce the required coverage.
const approvedInternationalBAT = `service-warehouse service-adobe service-anydesk service-autodesk service-binance chatgpt claude service-discord service-element service-envato facebook service-figma service-gemini service-github service-grok service-hetzner instagram service-jetbrains service-linkedin service-manus meta netflix service-patreon service-pinterest service-protonmail service-qoder service-roblox service-signal service-snapchat service-soundcloud speedtest service-spotify telegram tiktok service-tor service-trae service-tuta service-twitch service-viber service-wechat whatsapp wikipedia service-windsurf service-x youtube service-zoom`
const approvedRussianBAT = `service-aeroflot service-vk service-gosuslugi service-dzen service-ivi service-kinopoisk service-mvd service-mos service-ok service-mail service-rzd service-rosreestr service-smotrim service-sfr service-nalog service-yandex service-keenetic service-kion service-okko service-premier service-rockblack service-rutube service-viju service-wink`
const approvedBATCount = 70

func TestApprovedBATCatalogLifecycle(t *testing.T) {
	groups := []struct {
		ids     []string
		russian bool
	}{
		{strings.Fields(approvedInternationalBAT), false},
		{strings.Fields(approvedRussianBAT), true},
	}
	summaryEnv, _ := newPublicCatalogFixture(t)
	summary := summaryEnv.mustOK(summaryEnv.get("/api/routes/catalog-summary.cgi"))
	ready := map[string]int{}
	for _, entry := range anyList(summary["bundles"]) {
		card := entry.(obj)
		id := str(card, "id")
		ready[id]++
		if n := intOr(sub(card, "metadata")["sourceProviderCount"], 0); n < 2 || card["downloadedVersion"] != nil {
			t.Errorf("%s: fresh catalogue needs two configured sources and no downloaded version, got %d", id, n)
		}
	}
	serviceRows := map[string]obj{}
	for _, entry := range anyList(summary["additionalServices"]) {
		row := entry.(obj)
		id := str(row, "id")
		if serviceRows[id] != nil {
			t.Errorf("duplicate catalog service: %s", id)
		}
		serviceRows[id] = row
	}
	if len(ready) != approvedBATCount || len(anyList(summary["retiredBundles"])) != 0 {
		t.Errorf("fresh catalog has %d ready IDs and %d retired sets, want %d and 0", len(ready), len(anyList(summary["retiredBundles"])), approvedBATCount)
	}
	for _, group := range groups {
		for _, id := range group.ids {
			t.Run(id, func(t *testing.T) {
				if ready[id] != 1 {
					t.Fatalf("expected one installable card, found %d", ready[id])
				}
				if strings.HasPrefix(id, "service-") {
					row := serviceRows[id]
					if row["available"] != true || row["russian"] != group.russian {
						t.Fatalf("wrong availability or category: %v", row)
					}
				}
				env, fixture := newPublicCatalogFixture(t)
				exerciseBATCard(t, id, env, fixture)
			})
		}
	}
}

func TestScopedBATSourceCoverage(t *testing.T) {
	for _, tc := range []struct {
		id      string
		routes  int
		confirm int
	}{
		{"service-ivi", 2, 2},
		{"service-zoom", 50, 8},
		{"service-wechat", 5, 5},
		{"service-ok", 5, 5},
		{"service-rosreestr", 1, 1},
	} {
		t.Run(tc.id, func(t *testing.T) {
			env := newEnv(t)
			state := env.mustOK(env.post("/api/routes/check.cgi?bundleId=" + tc.id))
			files := anyList(sub(state, "availableVersion")["sourceFiles"])
			if intOr(state["routeCount"], 0) != tc.routes || len(files) != 2 || intOr(files[1].(obj)["routeCount"], 0) != tc.confirm {
				t.Fatalf("unexpected scoped BAT coverage: %v", files)
			}
			exerciseApprovedBATCard(t, tc.id)
		})
	}
}

func TestWebBATSnapshotUpdate(t *testing.T) {
	for index, old := range builtins {
		snapshot, ok := webBATSnapshots[old.ID]
		if !ok {
			continue
		}
		t.Run(old.ID, func(t *testing.T) {
			env := newEnv(t)
			ctx := context.Background()
			baseline := env.r.running()
			saved, err := env.r.StartupConfig(ctx)
			if err != nil {
				t.Fatal(err)
			}
			initial := env.installBundle(old.ID)
			before := env.r.running()
			oldDigest := str(sub(initial, "installedVersion"), "contentSha256")
			// Simulate shipping a new snapshot on the isolated router. No
			// network traffic is sent to this fixture-only destination.
			added := netip.MustParseAddr("9.9.9.9")
			if slices.Contains(snapshot.IPv4, added) {
				t.Fatal("fixture update address is already in the source")
			}
			next := snapshot
			next.IPv4 = append(slices.Clone(snapshot.IPv4), added)
			next.RockBlack.SHA256 = sha256Hex([]byte("new primary fixture"))
			next.ImpDomain.SHA256 = sha256Hex([]byte("new secondary fixture"))
			updated := old
			updated.EmbeddedBAT = next.bat("RockBlack", next.RockBlack)
			updated.Files = []pinnedFile{{Name: old.Files[0].Name, Size: len(updated.EmbeddedBAT), SHA256: sha256Hex([]byte(updated.EmbeddedBAT))}}
			webBATSnapshots[old.ID], builtins[index] = next, updated
			t.Cleanup(func() { webBATSnapshots[old.ID], builtins[index] = snapshot, old })

			query := "?bundleId=" + old.ID
			checked := env.mustOK(env.post("/api/routes/check.cgi" + query))
			newDigest := str(sub(checked, "availableVersion"), "contentSha256")
			if checked["status"] != "update_available" || newDigest == oldDigest || !slices.Equal(before, env.r.running()) {
				t.Fatalf("expected a new version while retaining installed routes: %v", checked["checkResult"])
			}
			env.mustOK(env.post("/api/routes/download.cgi" + query))
			if !slices.Equal(before, env.r.running()) {
				t.Fatal("downloading a new revision changed router routes")
			}
			if result := sub(env.mustOK(env.post("/api/routes/verify.cgi"+query)), "verifyResult"); result["success"] != true {
				t.Fatalf("new BAT version did not verify: %v", result)
			}
			state := env.exportBundle(old.ID)
			current, err := env.r.StartupConfig(ctx)
			if err != nil || sub(state, "exportResult")["operation"] != "update" ||
				str(sub(state, "installedVersion"), "contentSha256") != newDigest ||
				env.r.routeCount("Proxy0") != len(next.IPv4) || !slices.Equal(current, env.r.running()) {
				t.Fatalf("new version was not saved to Keenetic: %v", state["exportResult"])
			}
			token := env.preflightToken(old.ID, "delete")
			env.mustOK(env.post("/api/routes/delete.cgi" + query + "&preflightToken=" + token))
			after, err := env.r.StartupConfig(ctx)
			if err != nil || !slices.Equal(after, saved) || !slices.Equal(baseline, env.r.running()) {
				t.Fatal("deleting the updated version did not restore the exact native baseline")
			}
		})
	}
}

func TestWebBATCatalogMigratesExistingInstalledSet(t *testing.T) {
	full := builtins
	t.Cleanup(func() { builtins = full })
	builtins = slices.DeleteFunc(slices.Clone(full), func(b builtin) bool {
		_, added := webBATSnapshots[b.ID]
		return added
	})
	env := newEnv(t)
	initial := env.installBundle("telegram")
	before := env.r.running()
	saved, err := env.r.StartupConfig(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	builtins = full
	if err := env.e.prepare(); err != nil {
		t.Fatal(err)
	}
	summary := env.mustOK(env.get("/api/routes/catalog-summary.cgi"))
	if len(anyList(summary["bundles"])) != approvedBATCount {
		t.Fatal("existing catalog did not acquire every approved card")
	}
	state := env.mustOK(env.get("/api/routes/status.cgi?bundleId=telegram"))
	current, err := env.r.StartupConfig(context.Background())
	if err != nil || !sameJSON(initial["installedVersion"], state["installedVersion"]) ||
		!slices.Equal(saved, current) || !slices.Equal(before, env.r.running()) {
		t.Fatal("catalog migration changed the previously installed set")
	}
}

func TestRetiredBATSetsRemainRemovableAfterUpgrade(t *testing.T) {
	active, retired := builtins, retiredBATIDs
	for _, id := range retired {
		t.Run(id, func(t *testing.T) {
			t.Cleanup(func() { builtins, retiredBATIDs = active, retired })
			snapshot := webBATSnapshots[id]
			body := snapshot.bat("RockBlack", snapshot.RockBlack)
			old := builtin{ID: id, Name: id, MaxSourceBytes: 65536, MaxRoutes: maxWebBATRoutes,
				EmbeddedBAT: body, EmbeddedDate: verifiedBATDate, EmbeddedProvider: "rockblack-vpn",
				EmbeddedURL: snapshot.RockBlack.URL, WebIPv4Only: true,
				Files: []pinnedFile{{Name: "rockblack-" + id + "-ipv4.bat", SHA256: sha256Hex([]byte(body)), Size: len(body)}}}
			builtins, retiredBATIDs = append(slices.Clone(active), old), [2]string{}
			env := newEnv(t)
			baseline := env.r.running()
			env.installBundle(id)
			installed := env.r.running()
			builtins, retiredBATIDs = active, retired
			if err := env.e.prepare(); err != nil {
				t.Fatal(err)
			}
			summary := env.mustOK(env.get("/api/routes/catalog-summary.cgi"))
			legacy := anyList(summary["retiredBundles"])
			if len(anyList(summary["bundles"])) != approvedBATCount || len(legacy) != 1 || str(legacy[0].(obj), "id") != id || !slices.Equal(installed, env.r.running()) {
				t.Fatalf("upgrade must retain the installed retired set outside the active catalog: %v", legacy)
			}
			query := "?bundleId=" + id
			for _, endpoint := range []string{"check.cgi", "download.cgi", "verify.cgi", "preflight.cgi", "export.cgi"} {
				path := "/api/routes/" + endpoint + query
				if endpoint == "preflight.cgi" {
					path += "&action=export"
				}
				env.wantErr(env.post(path), 404, "ROUTES_BUNDLE_NOT_FOUND")
			}
			token := env.preflightToken(id, "delete")
			env.mustOK(env.post("/api/routes/delete.cgi" + query + "&preflightToken=" + token))
			saved, err := env.r.StartupConfig(context.Background())
			if err != nil || !slices.Equal(saved, baseline) || !slices.Equal(env.r.running(), baseline) {
				t.Fatal("retired BAT removal did not restore the native baseline", err)
			}
			if after := env.mustOK(env.get("/api/routes/catalog-summary.cgi")); len(anyList(after["retiredBundles"])) != 0 {
				t.Fatal("deleted retired set remains visible")
			}
		})
	}
}

func exerciseApprovedBATCard(t *testing.T, id string) {
	t.Helper()
	exerciseBATCard(t, id, newEnv(t), nil)
}

func exerciseBATCard(t *testing.T, id string, env *testEnv, published *publicCatalogFixture) {
	t.Helper()
	ctx := context.Background()
	baseline := env.r.running()
	saved, err := env.r.StartupConfig(ctx)
	if err != nil {
		t.Fatal(err)
	}
	query := "?bundleId=" + id
	post := func(action string) obj {
		return env.mustOK(env.post("/api/routes/" + action + ".cgi" + query))
	}
	checked := post("check")
	available := sub(checked, "availableVersion")
	files := anyList(available["sourceFiles"])
	wantFiles := 2
	if published != nil {
		wantFiles = 1
	}
	if len(files) != wantFiles || intOr(checked["routeCount"], 0) <= 0 {
		t.Fatalf("missing BAT sources or routes: %v", available)
	}
	origins := map[string]bool{}
	for _, file := range files {
		entry := file.(obj)
		url := str(entry, "htmlUrl")
		digest := str(entry, "sha256")
		if !strings.HasPrefix(url, "https://") || intOr(entry["routeCount"], 0) <= 0 || len(digest) != 64 || !isHexN(digest) {
			t.Fatalf("unusable BAT source: %v", entry)
		}
		origins[strings.SplitN(strings.TrimPrefix(url, "https://"), "/", 2)[0]] = true
	}
	if len(origins) != wantFiles {
		t.Fatalf("two independent BAT origins required: %v", origins)
	}
	downloaded := sub(post("download"), "downloadedVersion")
	digest := str(available, "contentSha256")
	if !sameJSON(downloaded["sourceFiles"], files) || len(digest) != 64 || !isHexN(digest) || str(downloaded, "contentSha256") != digest {
		t.Fatal("download does not match the checked BAT sources and routes")
	}
	if state := env.exportBundle(id); state["status"] != "installed" {
		t.Fatalf("install failed: %v", state["exportResult"])
	}
	current := env.r.running()
	installed, err := env.r.StartupConfig(ctx)
	if err != nil || env.r.routeCount("Proxy0") != intOr(checked["routeCount"], 0) || !slices.Equal(current, installed) {
		t.Fatal("checked routes are missing from the running or saved configuration")
	}
	if result := sub(post("verify"), "verifyResult"); result["success"] != true {
		t.Fatalf("verify failed: %v", result)
	}
	if result := sub(post("check"), "checkResult"); result["result"] != "no_changes" {
		t.Fatalf("recheck of the same version failed: %v", result)
	}
	if state := env.exportBundle(id); sub(state, "exportResult")["operation"] != "none" {
		t.Fatalf("reapplying unchanged BAT routes was not idempotent: %v", state["exportResult"])
	}
	if published != nil {
		published.update(t, env.e, id)
		updated := post("check")
		digest := str(sub(updated, "availableVersion"), "contentSha256")
		if updated["status"] != "update_available" || digest == str(available, "contentSha256") ||
			!slices.Equal(current, env.r.running()) {
			t.Fatalf("update did not detect a new BAT while preserving installed state: %v", updated["checkResult"])
		}
		post("download")
		if result := sub(post("verify"), "verifyResult"); result["success"] != true {
			t.Fatalf("new BAT did not verify: %v", result)
		}
		if state := env.exportBundle(id); sub(state, "exportResult")["operation"] != "update" ||
			str(sub(state, "installedVersion"), "contentSha256") != digest ||
			env.r.routeCount("Proxy0") != intOr(updated["routeCount"], 0) {
			t.Fatalf("canonical BAT update failed: %v", state["exportResult"])
		}
		active, err := env.r.StartupConfig(ctx)
		if err != nil || !slices.Equal(env.r.running(), active) {
			t.Fatal("the updated BAT routes were not saved")
		}
		published.requireFallback(t, env.e, id)
	}
	token := env.preflightToken(id, "delete")
	removed := env.mustOK(env.post("/api/routes/delete.cgi" + query + "&preflightToken=" + token))
	after, err := env.r.StartupConfig(ctx)
	if err != nil || sub(removed, "deleteResult")["result"] != "removed" ||
		!slices.Equal(env.r.running(), baseline) || !slices.Equal(after, saved) {
		t.Fatal("removing the BAT did not restore the running and saved configuration")
	}
}
