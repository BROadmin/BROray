package routes

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/BROadmin/broray/internal/compat"
	"github.com/BROadmin/broray/internal/keenetic"
	"github.com/BROadmin/broray/modules/geodata"
)

func TestNativeDomainOwnPreviewUsesSavedMatchers(t *testing.T) {
	env := newEnv(t)
	env.d.Svc.ServersPreviewActiveConfig = func(context.Context) ([]byte, error) { return nil, nil }
	env.mustOK(policyPost(env, policyView(env)["revision"].(string), "upsert",
		`,"name":"Saved DNS list","domains":"Example.COM\nfull:one.example"`))
	result := env.callH("POST", "/api/routes/native-domain-preview.cgi", `{"id":"own"}`, policyHeaders)
	if result.status != http.StatusOK {
		t.Fatalf("own native preview failed: %s", result.raw)
	}
	var reply struct {
		Data nativeDomainPreview `json:"data"`
	}
	if err := json.Unmarshal([]byte(result.raw), &reply); err != nil {
		t.Fatal(err)
	}
	p := reply.Data
	if len(p.Domains) != 1 || p.Domains[0] != "example.com" || len(p.Skipped) != 1 ||
		p.Skipped[0].Value != "one.example" || p.Skipped[0].Reason != "keenetic-includes-subdomains" {
		t.Fatalf("matcher scope changed: %+v", p)
	}
}

func TestNativeDomainApplyJournalAndRollback(t *testing.T) {
	source := os.Getenv("BRORAY_NATIVE_DOMAIN_TEST_SOURCE")
	if source == "" {
		if core := os.Getenv("BRORAY_XRAY_BIN"); core != "" {
			source = filepath.Join(filepath.Dir(core), "dlc.dat")
		} else {
			t.Skip("BRORAY_XRAY_BIN and adjacent pinned data fixtures required")
		}
	}
	data, err := os.ReadFile(source)
	if err != nil {
		t.Fatal(err)
	}
	env := newEnv(t)
	const id = "telegram"
	const index = "38dab1834f6f9435395776ea9d6b02a1"
	target := compat.OwnedInterfaceTarget{Name: env.e.managedInterface()}
	if !keenetic.ValidProxyName(target.Name) {
		t.Fatal("fixture has no managed interface", target)
	}
	env.d.Svc.KeeneticVerifyInterfaceConfiguration = func(ctx context.Context, _ string) (compat.OwnedInterfaceTarget, error) {
		if !compat.FenceHeld(ctx) {
			t.Error("native interface proof outside fence")
		}
		return target, nil
	}
	trackedID := id
	env.e.geoFetch = func(_ context.Context, _ geodata.Source) ([]byte, error) { return data, nil }
	path := nativeDomainRecordPath(env.e.root, id)
	lists := map[string]any{}
	routes := []keenetic.DomainRouteBinding{}
	var reject, incompleteAfterRemoval bool
	const runningConfig = "/rci/show/running-config"
	const startupConfig = "/rci/more/startup-config"
	currentLines := []string{"! running metadata", "system"}
	startupLines := []string{"! saved metadata", "system"}
	var savedReadUnavailable, simulateSaveDelay bool
	var pendingGroup string
	var startupReads int
	rci := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && (r.URL.Path == runningConfig || r.URL.Path == startupConfig) {
			lines := currentLines
			attempt := startupReads + 1
			if r.URL.Path == startupConfig {
				if savedReadUnavailable {
					http.Error(w, "startup unavailable", http.StatusServiceUnavailable)
					return
				}
				startupReads++
				lines = startupLines
			}
			if simulateSaveDelay {
				switch {
				case attempt <= 2:
					lines = nil
				case attempt <= 4 || attempt == 5 && r.URL.Path == startupConfig:
					lines = append(slices.Clone(lines), "object-group fqdn "+pendingGroup)
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"message": lines})
			return
		}
		var requests []map[string]json.RawMessage
		if err := json.NewDecoder(r.Body).Decode(&requests); err != nil || len(requests) == 0 {
			http.Error(w, "invalid fixture request", http.StatusBadRequest)
			return
		}
		if requests[0]["show"] != nil {
			groupProjection := map[string]any{"object-group": map[string]any{"fqdn": lists}}
			if incompleteAfterRemoval && len(lists) == 0 {
				delete(groupProjection, "object-group")
			}
			_ = json.NewEncoder(w).Encode([]any{
				map[string]any{"show": map[string]any{"sc": groupProjection}},
				map[string]any{"show": map[string]any{"sc": map[string]any{"dns-proxy": map[string]any{"route": routes}}}},
			})
			return
		}
		if string(requests[0]["parse"]) == `"system configuration save"` {
			_, _ = w.Write([]byte(`[{"parse":{"status":[{"status":"message"}]}}]`))
			return
		}
		journal, err := readNativeDomainRecord(nativeDomainRecordPath(env.e.root, trackedID), trackedID)
		if err != nil || journal == nil || journal.Phase == "enabled" {
			t.Error("mutation reached router before durable intent", err)
			http.Error(w, "missing fixture journal", http.StatusBadRequest)
			return
		}
		if raw := requests[0]["parse"]; raw != nil {
			var command string
			_ = json.Unmarshal(raw, &command)
			switch command {
			case "dns-proxy route object-group " + journal.Group + " " + target.Name + " auto reject":
				routes = []keenetic.DomainRouteBinding{{Group: journal.Group, Interface: target.Name, Index: index, Auto: true, Reject: reject}}
			case "no dns-proxy route object-group " + journal.Group + " " + target.Name:
				routes = routes[:0]
			default:
				http.Error(w, "unknown fixture command", http.StatusBadRequest)
				return
			}
			_, _ = w.Write([]byte(`[{"parse":{"status":[{"status":"message"}]}}]`))
			return
		}
		replies := make([]any, len(requests))
		for i, request := range requests {
			replies[i] = map[string]any{}
			if raw := request["object-group"]; raw != nil {
				var op struct {
					FQDN json.RawMessage `json:"fqdn"`
				}
				_ = json.Unmarshal(raw, &op)
				var created map[string]any
				if json.Unmarshal(op.FQDN, &created) == nil {
					lists[journal.Group] = created[journal.Group]
				} else {
					delete(lists, journal.Group)
				}
			}
		}
		_ = json.NewEncoder(w).Encode(replies)
	}))
	defer rci.Close()
	env.e.T = keenetic.NewRCI(rci.URL)
	const endpoint = "/api/routes/native-domain-apply.cgi"
	preview, err := env.e.nativePresetPreview(t.Context(), id, strings.Repeat("a", 40))
	if err != nil {
		t.Fatal(err)
	}
	enable := `{"id":"telegram","action":"enable","sourceRevision":"` + preview.Revision + `","sourceSHA256":"` + preview.Hash + `"}`
	env.wantErr(env.callH("POST", endpoint, enable, nil), 403, "CSRF_REJECTED")
	if out := env.callH("POST", endpoint, enable, policyHeaders); out.status < 400 {
		t.Fatal("binding without exclusive routing was accepted", out.raw)
	}
	if len(lists) != 0 || len(routes) != 0 {
		t.Fatal("unconfirmed apply was not rolled back")
	}
	if record, err := readNativeDomainRecord(path, id); err != nil || record != nil {
		t.Fatal("verified rollback retained journal", record, err)
	}
	reject = true
	out := env.mustOK(env.callH("POST", endpoint, enable, policyHeaders))
	if out["phase"] != "enabled" || len(lists) != 1 || len(routes) != 1 {
		t.Fatal("list was not applied", out)
	}
	status := env.mustOK(env.callH("GET", endpoint, "", nil))
	if status["states"].(map[string]any)[id].(map[string]any)["phase"] != "enabled" {
		t.Fatal("router readback did not confirm enabled", status)
	}
	incompleteAfterRemoval = true
	env.wantErr(env.callH("POST", endpoint, `{"id":"telegram","action":"disable"}`, policyHeaders), 400, "KEENETIC_TRANSPORT_FAILED")
	status = env.mustOK(env.callH("GET", endpoint, "", nil))
	if status["states"].(map[string]any)[id].(map[string]any)["phase"] != "removing" {
		t.Fatal("incomplete readback did not keep removal pending", status)
	}
	incompleteAfterRemoval = false
	pending, err := readNativeDomainRecord(path, id)
	if err != nil || pending == nil {
		t.Fatal("removal journal unavailable", err)
	}
	pendingGroup = pending.Group
	savedReadUnavailable = true
	env.wantErr(env.callH("POST", endpoint, `{"id":"telegram","action":"recover"}`, policyHeaders), 409, "NATIVE_DOMAIN_SAVE_UNCONFIRMED")
	status = env.mustOK(env.callH("GET", endpoint, "", nil))
	if status["states"].(map[string]any)[id].(map[string]any)["phase"] != "removing" || len(lists) != 0 || len(routes) != 0 {
		t.Fatal("missing startup read must preserve the removal journal after native deletion", status)
	}
	savedReadUnavailable, simulateSaveDelay = false, true
	disabled := env.mustOK(env.callH("POST", endpoint, `{"id":"telegram","action":"recover"}`, policyHeaders))
	if disabled["phase"] != "disabled" || len(lists) != 0 || len(routes) != 0 || startupReads != 7 {
		t.Fatal("owned route removal did not await two valid, matching saved reads", disabled, startupReads)
	}
	simulateSaveDelay = false

	trackedID = "own"
	env.d.Svc.ServersPreviewActiveConfig = func(context.Context) ([]byte, error) { return nil, nil }
	view := env.mustOK(policyPost(env, policyView(env)["revision"].(string), "upsert",
		`,"name":"Личный список","domains":"example.com\nfull:one.example"`))
	ownPreview, _, err := env.e.nativeOwnPreview(t.Context(), trackedID)
	if err != nil {
		t.Fatal(err)
	}
	ownEnable := `{"id":"own","action":"enable","sourceRevision":"own","sourceSHA256":"` + ownPreview.Hash + `"}`
	env.wantErr(env.callH("POST", endpoint, strings.Replace(ownEnable, ownPreview.Hash, strings.Repeat("0", 64), 1), policyHeaders),
		409, "NATIVE_DOMAIN_PREVIEW_CHANGED")
	view = env.mustOK(policyPost(env, view["revision"].(string), "enabled", `,"enabled":true`))
	env.wantErr(env.callH("POST", endpoint, ownEnable, policyHeaders), 409, "NATIVE_DOMAIN_LEGACY_ACTIVE")
	view = env.mustOK(policyPost(env, view["revision"].(string), "enabled", `,"enabled":false`))
	env.mustOK(env.callH("POST", endpoint, ownEnable, policyHeaders))
	record, err := readNativeDomainRecord(nativeDomainRecordPath(env.e.root, trackedID), trackedID)
	if err != nil || record == nil || record.Description != "BROray - Личный список" || len(record.Preview.Domains) != 1 ||
		record.Preview.Domains[0] != "example.com" || len(record.Preview.Skipped) != 1 || len(lists) != 1 {
		t.Fatalf("unexpected own route: %+v, %v", record, err)
	}
	env.wantErr(policyPost(env, view["revision"].(string), "delete", ""), 409, "NATIVE_DOMAIN_IN_USE")
	applied := env.mustOK(env.callH("GET", endpoint, "", nil))
	if applied["states"].(map[string]any)["own"].(map[string]any)["phase"] != "enabled" {
		t.Fatal("own route was not confirmed by readback")
	}
	record.Phase, record.Binding = "creating", nil
	routes = routes[:0]
	if err := saveNativeDomainRecord(nativeDomainRecordPath(env.e.root, trackedID), record); err != nil {
		t.Fatal(err)
	}
	savedList := lists[record.Group]
	lists[record.Group] = map[string]any{"description": record.Description, "include": []map[string]string{{"address": "private-fixture.example"}}}
	conflict := env.callH("POST", endpoint, `{"id":"own","action":"recover"}`, policyHeaders)
	restarted := compat.NewCoordinator(env.d)
	failures := restarted.Journal().ReportEvents()["failures"].([]map[string]any)
	report, err := json.Marshal(failures[0])
	if err != nil || failures[0]["errorCode"] != "NATIVE_DOMAIN_ROUTER_MISMATCH" ||
		failures[0]["action"] != "routes:native-domain" || failures[0]["phase"] != "recovering" ||
		!strings.Contains(string(report), `"missingEntries":1`) || !strings.Contains(string(report), `"unexpectedEntries":1`) ||
		strings.Contains(string(report), "private-fixture.example") || strings.Contains(string(report), record.Description) {
		t.Fatalf("durable native route conflict evidence missing or unsafe: %s (%v)", report, err)
	}
	env.wantErr(conflict, 409, "NATIVE_DOMAIN_ROUTER_MISMATCH")
	if len(routes) != 0 || len(lists) != 1 {
		t.Fatal("conflicting recover changed router state")
	}
	lists[record.Group] = savedList
	recovered := env.mustOK(env.callH("POST", endpoint, `{"id":"own","action":"recover"}`, policyHeaders))
	if recovered["phase"] != "enabled" || len(lists) != 1 || len(routes) != 1 || routes[0].Group != record.Group {
		t.Fatal("partial apply must complete the original owned list", recovered)
	}
	savedRoute := routes[0]
	routes[0].Interface = "Proxy99"
	env.wantErr(env.callH("POST", endpoint, `{"id":"own","action":"disable"}`, policyHeaders), 409, "NATIVE_DOMAIN_ROUTER_MISMATCH")
	failures = compat.NewCoordinator(env.d).Journal().ReportEvents()["failures"].([]map[string]any)
	report, err = json.Marshal(failures[0])
	if err != nil || !strings.Contains(string(report), `"change":"disable"`) ||
		!strings.Contains(string(report), `"interfaceMatches":false`) || strings.Contains(string(report), "Proxy99") ||
		len(routes) != 1 || routes[0].Interface != "Proxy99" {
		t.Fatalf("binding conflict evidence missing or unsafe: %s (%v)", report, err)
	}
	routes[0] = savedRoute
	env.mustOK(env.callH("POST", endpoint, `{"id":"own","action":"recover"}`, policyHeaders))
	if len(lists) != 0 || len(routes) != 0 || policyState(t, env).Rules[0].Enabled {
		t.Fatal("own rollback modified the saved source or retained native state")
	}
	env.mustOK(policyPost(env, view["revision"].(string), "delete", ""))

	// Change delivery while the router keeps the same native apply machinery.
	published, _ := newPublicCatalogFixture(t)
	env.e.published, env.e.http = published.e.published, published.e.http
	setCurrent(env.e)
	trackedID = "youtube"
	publishedPreview := env.mustOK(env.callH("POST", "/api/routes/native-domain-preview.cgi", `{"id":"youtube"}`, policyHeaders))
	request, err := json.Marshal(obj{"id": trackedID, "action": "enable",
		"sourceRevision": publishedPreview["sourceRevision"], "sourceSHA256": publishedPreview["sourceSHA256"]})
	if err != nil {
		t.Fatal(err)
	}
	env.mustOK(env.callH("POST", endpoint, string(request), policyHeaders))
	active, err := readNativeDomainRecord(nativeDomainRecordPath(env.e.root, trackedID), trackedID)
	if err != nil || active == nil || !slices.Contains(active.Preview.Domains, "googlevideo.com") ||
		active.Phase != "enabled" || len(lists) != 1 || len(routes) != 1 {
		t.Fatalf("published native route was not saved and confirmed: %v", err)
	}
	env.mustOK(env.callH("POST", endpoint, `{"id":"youtube","action":"disable"}`, policyHeaders))
	if len(lists) != 0 || len(routes) != 0 || fileExists(nativeDomainRecordPath(env.e.root, trackedID)) {
		t.Fatal("published native route did not fully disappear on disable")
	}
}
