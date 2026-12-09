package routes

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestMultipartCatalogueLifecycle(t *testing.T) {
	// Exercise every consecutive download at the same timestamp.
	oldNow := nowFn
	defer func() { nowFn = oldNow }()
	stamp := time.Date(2026, time.December, 8, 12, 0, 0, 0, time.UTC)
	nowFn = func() time.Time { return stamp }
	z, err := zip.OpenReader("/payload/bro42-fixture.zip")
	if err != nil {
		t.Fatal(err)
	}
	defer z.Close()
	profiles := map[string]map[string][]byte{"before": {}, "after": {}}
	type candidate struct {
		Before  int    `json:"before"`
		After   int    `json:"after"`
		Limit   int    `json:"limit"`
		BATHash string `json:"bat_sha256"`
	}
	var planned map[string]candidate
	for _, file := range z.File {
		if file.Name == "plan.json" {
			stream, err := file.Open()
			if err != nil {
				t.Fatal(err)
			}
			err = json.NewDecoder(stream).Decode(&planned)
			stream.Close()
			if err != nil {
				t.Fatal(err)
			}
			continue
		}
		prefix, name, ok := strings.Cut(file.Name, "/")
		if !ok || profiles[prefix] == nil {
			t.Fatalf("unexpected fixture path %s", file.Name)
		}
		stream, err := file.Open()
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(stream)
		stream.Close()
		if err != nil {
			t.Fatal(err)
		}
		profiles[prefix][name] = data
	}
	if len(planned) == 0 || len(planned) > approvedBATCount {
		t.Fatal("unexpected candidate roster")
	}
	before, after := profiles["before"], profiles["after"]
	oldManifest, err := decodePublicManifest(before["manifest.json"])
	if err != nil {
		t.Fatal(err)
	}
	newManifest, err := decodePublicManifest(after["manifest.json"])
	if err != nil {
		t.Fatal(err)
	}
	if oldManifest.Version == newManifest.Version || len(oldManifest.Services) != approvedBATCount || len(newManifest.Services) != approvedBATCount {
		t.Fatal("unexpected manifest identities")
	}
	ctx := context.Background()
	for _, id := range strings.Fields(approvedInternationalBAT + " " + approvedRussianBAT) {
		t.Run(id, func(t *testing.T) {
			env, fixture := newPublicCatalogFixture(t)
			config, ok := env.e.routesConfig()
			if !ok {
				t.Fatal("missing route config")
			}
			config["maxStaticRoutes"] = 10000
			if err := writeObj(env.e.configFile(), config); err != nil {
				t.Fatal(err)
			}
			query := "?bundleId=" + id
			baseline := env.r.running()
			baselineSaved, err := env.r.StartupConfig(ctx)
			if err != nil {
				t.Fatal(err)
			}
			b, ok := findBuiltin(id)
			if !ok {
				t.Fatal("approved card is missing")
			}
			oldFile, newFile := oldManifest.service(id).Files.BAT, newManifest.service(id).Files.BAT
			if oldFile.Path != newFile.Path {
				t.Fatal("the approved BAT path changed")
			}
			oldBody, newBody := before[oldFile.Path], after[newFile.Path]
			oldRoutes := parseBat(oldBody, true, 0)
			oldNets, _ := filterBogons(sortedUnique(oldRoutes.Routes))
			newRow := newManifest.service(id)
			var nets []string
			newSource := newRow.source()
			for _, ref := range newSource.Files {
				data := after[newSource.publicFilePath(ref)]
				parsed := parseBat(data, true, 0)
				if parsed.ErrorCount != 0 || len(parsed.Routes) > b.MaxRoutes || len(parsed.Routes) > publicMaxBATLines ||
					sha256Hex(data) != ref.SHA256 || len(data) != ref.Size {
					t.Fatal("published BAT part fails its per-file contract")
				}
				nets = append(nets, parsed.Routes...)
			}
			newNets, _ := filterBogons(sortedUnique(nets))
			candidate, changed := planned[id]
			batChanged := changed
			if changed {
				if newRow.Multipart == nil || len(newSource.Files) < 2 ||
					len(oldNets) != candidate.Before || len(newNets) != candidate.After || b.MaxRoutes != candidate.Limit ||
					fmt.Sprintf("%x", sha256.Sum256(listBytes(newNets))) != candidate.BATHash ||
					newRow.Multipart.ContentSHA256 != candidate.BATHash {
					t.Fatalf("unexpected fixture routes %d -> %d (cap %d)", len(oldNets), len(newNets), b.MaxRoutes)
				}
			}
			if oldRoutes.ErrorCount != 0 || !slices.Equal(oldBody, newBody) {
				t.Fatal("legacy BAT changed")
			}
			ensure := func(want []string) {
				t.Helper()
				saved, err := env.r.StartupConfig(ctx)
				running := env.r.running()
				var got []string
				for _, route := range parseRunningConfig(running).Routes {
					if route.Interface == "Proxy0" && route.Known {
						got = append(got, route.Destination)
					}
				}
				if err != nil || !slices.Equal(running, saved) || len(got) != len(want) ||
					!slices.Equal(sortedUnique(got), sortedUnique(want)) {
					t.Fatalf("native running/startup prefixes mismatch, got %d want %d", len(got), len(want))
				}
			}
			publish := func(files map[string][]byte, version string, failPrimary bool) {
				t.Helper()
				fixture.mu.Lock()
				fixture.files = files
				for _, ref := range newSource.Files {
					fixture.siteFailures[newSource.publicFilePath(ref)] = failPrimary
				}
				fixture.mu.Unlock()
				env.e.published.siteRetry.Store(0)
				if _, _, _, err := env.e.refreshListings(ctx); err != nil {
					t.Fatal(err)
				}
				if env.e.publicListing().Version != version {
					t.Fatal("catalogue refresh version mismatch")
				}
			}
			testedFailures := false
			staleCheck := false
			apply := func(wanted, installed []string, changed bool) {
				t.Helper()
				original := env.r.running()
				check := env.mustOK(env.post("/api/routes/check.cgi" + query))
				if changed && check["status"] != "update_available" {
					t.Fatalf("expected available update, got %v", check["status"])
				}
				if !slices.Equal(env.r.running(), original) {
					t.Fatal("check mutated routes")
				}
				wantDigest := str(sub(check, "availableVersion"), "contentSha256")
				if wantDigest == "" {
					t.Fatal("missing checked digest")
				}
				special := id == "service-github" && changed && !testedFailures && len(wanted) > b.MaxRoutes
				if special {
					missing := newSource.publicFilePath(newSource.Files[len(newSource.Files)-1])
					beforeState := str(sub(env.state(id), "downloadedVersion"), "contentSha256")
					fixture.mu.Lock()
					body := fixture.files[missing]
					delete(fixture.files, missing)
					fixture.mu.Unlock()
					env.wantErr(env.post("/api/routes/download.cgi"+query), 502, "ROUTES_DOWNLOAD_FAILED")
					fixture.mu.Lock()
					fixture.files[missing] = body
					fixture.mu.Unlock()
					if str(sub(env.state(id), "downloadedVersion"), "contentSha256") != beforeState {
						t.Fatal("missing part replaced prior local catalog")
					}
					ensure(installed)
				}
				if staleCheck {
					state := env.state(id)
					sub(state, "availableVersion")["sourceCommit"] = strings.Repeat("a", 40)
					if err := writeObj(env.e.stateFile(id), state); err != nil {
						t.Fatal(err)
					}
				}
				download := env.mustOK(env.post("/api/routes/download.cgi" + query))
				if staleCheck {
					if got := str(sub(download, "downloadedVersion"), "contentSha256"); got != wantDigest {
						t.Fatalf("download after catalog rotation: got %s want %s", got, wantDigest)
					}
					ensure(installed)
					t.Logf("STALE_BAT_DOWNLOAD_PASS %s", id)
				}
				if special {
					beforeState := str(sub(env.state(id), "installedVersion"), "contentSha256")
					delete(config, "maxStaticRoutes")
					if err := writeObj(env.e.configFile(), config); err != nil {
						t.Fatal(err)
					}
					env.wantErr(env.post("/api/routes/verify.cgi"+query), 502, "ROUTES_VERIFY_ROUTER_FAILED")
					if str(sub(env.state(id), "verifyResult"), "failureReason") != "static_route_capacity" {
						t.Fatal("missing tested capacity did not gate the native plan")
					}
					config["maxStaticRoutes"] = 1
					if err := writeObj(env.e.configFile(), config); err != nil {
						t.Fatal(err)
					}
					env.wantErr(env.post("/api/routes/verify.cgi"+query), 502, "ROUTES_VERIFY_ROUTER_FAILED")
					ensure(installed)
					if str(sub(env.state(id), "installedVersion"), "contentSha256") != beforeState {
						t.Fatal("capacity refusal changed installed set")
					}
					config["maxStaticRoutes"] = 10000
					if err := writeObj(env.e.configFile(), config); err != nil {
						t.Fatal(err)
					}
				}
				verified := env.mustOK(env.post("/api/routes/verify.cgi" + query))
				if sub(verified, "verifyResult")["success"] != true {
					t.Fatal("downloaded BAT did not verify")
				}
				ensure(installed)
				if special {
					beforeState := str(sub(env.state(id), "installedVersion"), "contentSha256")
					adds := 0
					env.r.failCmd = func(cmd string, _ int) bool {
						if strings.HasPrefix(cmd, "ip route ") {
							adds++
							return adds == 20
						}
						return false
					}
					token := env.preflightToken(id, "export")
					env.wantErr(env.post("/api/routes/export.cgi"+query+"&preflightToken="+token), 502, "ROUTES_EXPORT_FAILED")
					env.r.failCmd = nil
					ensure(installed)
					if str(sub(env.state(id), "installedVersion"), "contentSha256") != beforeState {
						t.Fatal("native add failure changed installed bundle")
					}
					testedFailures = true
					t.Log("MULTIPART_NEGATIVE_PASS missing-part, aggregate-capacity, mid-apply-rollback")
				}
				applied := env.exportBundle(id)
				if str(sub(applied, "installedVersion"), "contentSha256") != wantDigest {
					t.Fatal("installed digest mismatch")
				}
				ensure(wanted)
			}
			publish(before, oldManifest.Version, false)
			apply(oldNets, nil, false)
			publish(after, newManifest.Version, changed)
			staleCheck = true
			apply(newNets, oldNets, batChanged)
			staleCheck = false
			if changed {
				fixture.mu.Lock()
				mirrorCalls := 0
				for _, ref := range newSource.Files {
					n := fixture.requests["mirror/"+newSource.publicFilePath(ref)]
					if n == 0 {
						t.Errorf("BAT part did not reach mirror: %s", ref.Name)
					}
					mirrorCalls += n
				}
				fixture.mu.Unlock()
				if mirrorCalls < len(newSource.Files) {
					t.Fatal("incomplete mirror fixture")
				}
				publish(before, oldManifest.Version, false)
				apply(oldNets, newNets, batChanged)
				publish(after, newManifest.Version, false)
				apply(newNets, oldNets, batChanged)
				t.Logf("APP_PROFILE_UPDATE %s %d->%d->%d->%d mirror=%d", id, candidate.Before, candidate.After, candidate.Before, candidate.After, mirrorCalls)
			}
			fresh := newManifest.service(id)
			ip := fresh.Files.IP
			if fresh.Multipart != nil {
				ip = fresh.Multipart.IP
			}
			fixture.mu.Lock()
			fixture.siteFailures[ip.Path] = true
			fixture.mu.Unlock()
			env.e.published.siteRetry.Store(0)
			request, err := json.Marshal(map[string]string{"id": id})
			if err != nil {
				t.Fatal(err)
			}
			preview := env.mustOK(env.callH("POST", "/api/routes/native-domain-preview.cgi", string(request), policyHeaders))
			wantTargets := nativePublishedContent(after[fresh.Files.Domains.Path], after[ip.Path])
			if !slices.Equal(strList(preview["domains"]), wantTargets.Domains) {
				t.Fatal("native IP/domain TXT preview differs from fixture")
			}
			fixture.mu.Lock()
			mirrorIP := fixture.requests["mirror/"+ip.Path]
			fixture.mu.Unlock()
			if mirrorIP < 1 {
				t.Fatal("corrupt primary IP TXT did not reach mirror")
			}
			ensure(newNets)
			token := env.preflightToken(id, "delete")
			removed := env.mustOK(env.post("/api/routes/delete.cgi" + query + "&preflightToken=" + token))
			saved, err := env.r.StartupConfig(ctx)
			if err != nil || sub(removed, "deleteResult")["result"] != "removed" || !slices.Equal(env.r.running(), baseline) || !slices.Equal(saved, baselineSaved) {
				t.Fatal("removing the BAT did not restore running and startup state")
			}
			t.Logf("MULTIPART_CARD_PASS %s %d %d files=%d", id, len(oldNets), len(newNets), len(newSource.Files))
		})
	}
}
