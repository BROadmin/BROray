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
	"sync/atomic"
	"testing"
	"time"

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

func TestNativeDomainOwnIPChecksExistingInterface(t *testing.T) {
	const group = "foreign"
	snapshot := keenetic.DomainRouteSnapshot{Lists: map[string]keenetic.DomainRouteList{}, Bindings: []keenetic.DomainRouteBinding{
		{Group: group, Interface: "Proxy2"},
	}}
	var list keenetic.DomainRouteList
	if err := json.Unmarshal([]byte(`{"include":[{"address":"198.51.100.0/24"},{"address":"2001:db8:1::/48"}]}`), &list); err != nil {
		t.Fatal(err)
	}
	snapshot.Lists[group] = list
	for _, address := range []string{"198.51.100.5", "2001:db8:1::5"} {
		preview := nativeDomainPreview{nativeDomainContent: nativeDomainContent{Domains: []string{address}}}
		if err := checkNativeDomainIPs(snapshot, "Proxy1", preview, false, false); err == nil {
			t.Fatalf("allowed %s via a second interface", address)
		}
		if err := checkNativeDomainIPs(snapshot, "Proxy2", preview, false, false); err != nil {
			t.Fatalf("same-interface overlap refused: %v", err)
		}
	}
	private := nativeDomainPreview{nativeDomainContent: nativeDomainContent{Domains: []string{"192.168.10.5"}}}
	if err := checkNativeDomainIPs(snapshot, "Proxy1", private, false, false); err != nil {
		t.Fatal("unrelated private destination changed semantics", err)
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
	verify := func(context.Context) (compat.OwnedInterfaceTarget, error) { return target, nil }
	env.d.Svc.KeeneticVerifyInterfaceConfiguration = func(ctx context.Context, _ string) (compat.OwnedInterfaceTarget, error) {
		if !compat.FenceHeld(ctx) {
			t.Error("native interface proof outside fence")
		}
		return verify(ctx)
	}
	trackedID := id
	env.e.geoFetch = func(_ context.Context, _ geodata.Source) ([]byte, error) { return data, nil }
	path := nativeDomainRecordPath(env.e.root, id)
	lists := map[string]any{}
	routes := []keenetic.DomainRouteBinding{}
	var reject, incompleteAfterRemoval, domainReadUnavailable bool
	const runningConfig = "/rci/show/running-config"
	const startupConfig = "/rci/more/startup-config"
	currentLines := []string{"! running metadata", "system"}
	startupLines := []string{"! saved metadata", "system"}
	var savedReadUnavailable, simulateSaveDelay bool
	var syncNativeConfig, failNextSave bool
	var recordGroupForFixture string
	var pendingGroup string
	var startupReads, bindingWrites, nativeCommands int
	var failRunningRead atomic.Bool
	syncRunning := func() {
		if !syncNativeConfig {
			return
		}
		lines := []string{"system", "ip route 203.0.113.0 255.255.255.0 ISP"}
		if _, exists := lists[recordGroupForFixture]; exists {
			lines = append(lines, "object-group fqdn "+recordGroupForFixture)
		}
		for _, route := range routes {
			if route.Group == recordGroupForFixture {
				lines = append(lines, "dns-proxy", "    route object-group "+route.Group+" "+route.Interface+" auto reject")
			}
		}
		currentLines = lines
	}
	rci := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && (r.URL.Path == runningConfig || r.URL.Path == startupConfig) {
			if r.URL.Path == runningConfig && failRunningRead.Swap(false) {
				http.Error(w, "running configuration temporarily unavailable", http.StatusServiceUnavailable)
				return
			}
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
			if domainReadUnavailable {
				http.Error(w, "domain read unavailable", http.StatusServiceUnavailable)
				return
			}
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
		nativeCommands++
		if string(requests[0]["parse"]) == `"system configuration save"` {
			if failNextSave {
				failNextSave = false
				http.Error(w, "save interrupted", http.StatusServiceUnavailable)
				return
			}
			if syncNativeConfig {
				startupLines = slices.Clone(currentLines)
			}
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
				bindingWrites++
				routes = []keenetic.DomainRouteBinding{{Group: journal.Group, Interface: target.Name, Index: index, Auto: true, Reject: reject}}
			case "no dns-proxy route object-group " + journal.Group + " " + target.Name:
				routes = slices.DeleteFunc(routes, func(route keenetic.DomainRouteBinding) bool {
					return route.Group == journal.Group && route.Interface == target.Name
				})
			default:
				http.Error(w, "unknown fixture command", http.StatusBadRequest)
				return
			}
			syncRunning()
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
		syncRunning()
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
	currentLines = append(currentLines, "ip route 203.0.113.0 255.255.255.0 ISP")
	env.wantErr(env.callH("POST", endpoint, enable, policyHeaders), 409, "NATIVE_DOMAIN_SAVE_UNCONFIRMED")
	if nativeCommands != 0 || fileExists(path) {
		t.Fatal("enable wrote with unrelated router changes")
	}
	currentLines = currentLines[:len(currentLines)-1]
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
	domainReadUnavailable = true
	status = env.mustOK(env.callH("GET", endpoint, "", nil))
	if status["states"].(map[string]any)[id].(map[string]any)["phase"] != "unknown" {
		t.Fatal("read failure was confused with a missing binding", status)
	}
	domainReadUnavailable = false
	installedBinding := routes[0]
	routes = routes[:0]
	status = env.mustOK(env.callH("GET", endpoint, "", nil))
	if status["states"].(map[string]any)[id].(map[string]any)["phase"] != "unconfirmed" {
		t.Fatal("successful read must report a known missing binding", status)
	}
	routes = append(routes, installedBinding)
	beforeDisable := nativeCommands
	currentLines = append(currentLines, "ip route 203.0.113.0 255.255.255.0 ISP")
	env.wantErr(env.callH("POST", endpoint, `{"id":"telegram","action":"disable"}`, policyHeaders), 409, "NATIVE_DOMAIN_SAVE_UNCONFIRMED")
	if nativeCommands != beforeDisable {
		t.Fatal("disable wrote with unrelated router changes")
	}
	currentLines = currentLines[:len(currentLines)-1]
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
	startupReads = 0
	disabled := env.mustOK(env.callH("POST", endpoint, `{"id":"telegram","action":"recover"}`, policyHeaders))
	if disabled["phase"] != "disabled" || len(lists) != 0 || len(routes) != 0 || startupReads < 7 {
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
	const finishOwn = `{"id":"own","action":"recover"}`
	verifyCalls := 0
	changed := target
	changed.Name = "Proxy99"
	bindingWritesBefore := bindingWrites
	verify = func(context.Context) (compat.OwnedInterfaceTarget, error) {
		verifyCalls++
		return changed, nil
	}
	env.wantErr(env.callH("POST", endpoint, finishOwn, policyHeaders), 409, "NATIVE_DOMAIN_INTERFACE_UNCONFIRMED")
	if verifyCalls != 1 || bindingWrites != bindingWritesBefore || len(routes) != 0 {
		t.Fatal("completion touched native bindings after the target changed before recovery")
	}

	withFailedReads := func(reads ...int) {
		verifyCalls = 0
		verify = func(ctx context.Context) (compat.OwnedInterfaceTarget, error) {
			verifyCalls++
			failRunningRead.Store(slices.Contains(reads, verifyCalls))
			if _, err := env.e.T.RunningConfig(ctx); err != nil {
				return compat.OwnedInterfaceTarget{}, compat.ErrOwnedInterfaceConfigRead
			}
			return target, nil
		}
	}
	withFailedReads(2)
	result := env.callH("POST", endpoint, finishOwn, policyHeaders)
	t.Logf("transient final running-config failure: HTTP %d, target reads %d, native binding writes %d, reply %s",
		result.status, verifyCalls, bindingWrites-bindingWritesBefore, result.raw)
	recovered := env.mustOK(result)
	if verifyCalls != 3 || bindingWrites != bindingWritesBefore+1 {
		t.Fatal("completion did not retry only the final ownership read")
	}
	if recovered["phase"] != "enabled" || len(lists) != 1 || len(routes) != 1 || routes[0].Group != record.Group {
		t.Fatal("partial apply must complete the original owned list", recovered)
	}
	savedRoute := routes[0]
	recordPath := nativeDomainRecordPath(env.e.root, trackedID)
	if err := saveNativeDomainRecord(recordPath, record); err != nil {
		t.Fatal(err)
	}
	assertPending := func(code string) {
		t.Helper()
		pending, err := readNativeDomainRecord(recordPath, trackedID)
		if err != nil || pending == nil || pending.Phase != "creating" || pending.Binding != nil ||
			len(lists) != 1 || !slices.Equal(routes, []keenetic.DomainRouteBinding{savedRoute}) ||
			bindingWrites != bindingWritesBefore+1 {
			t.Fatalf("unsafe state after final ownership failure: %+v (%v)", pending, err)
		}
		diagnostics := compat.NewCoordinator(env.d).Journal().ReportEvents()
		failures := diagnostics["failures"].([]map[string]any)
		if len(failures) == 0 || failures[0]["errorCode"] != code {
			t.Fatalf("missing durable error code %s: %v", code, failures)
		}
		native := diagnostics["nativeRouteFailures"].([]map[string]any)
		if len(native) == 0 {
			t.Fatal("missing domain failure outside the general event history")
		}
		details, _ := native[0]["nativeRouteDetails"].(map[string]any)
		if native[0]["errorCode"] != code || details["change"] != "recover" ||
			details["step"] != "confirm_interface" || details["routerOutcome"] != "running_present" {
			t.Fatalf("diagnosis should distinguish already applied binding and failed final confirmation: %v", native[0])
		}
	}
	withFailedReads(2, 3)
	unreadable := env.callH("POST", endpoint, finishOwn, policyHeaders)
	env.wantErr(unreadable, 409, compat.NativeDomainInterfaceUnconfirmedCode)
	if verifyCalls != 3 || strings.Contains(unreadable.raw, "изменился") {
		t.Fatal("persistent read error claimed the target changed or retried beyond its budget", unreadable.raw)
	}
	assertPending(compat.NativeDomainInterfaceUnconfirmedCode)

	verifyCalls = 0
	verify = func(context.Context) (compat.OwnedInterfaceTarget, error) {
		verifyCalls++
		if verifyCalls == 1 {
			return target, nil
		}
		return changed, nil
	}
	env.wantErr(env.callH("POST", endpoint, finishOwn, policyHeaders), 409, compat.NativeDomainInterfaceChangedCode)
	if verifyCalls != 2 {
		t.Fatal("confirmed target change was retried")
	}
	assertPending(compat.NativeDomainInterfaceChangedCode)

	withFailedReads()
	recovered = env.mustOK(env.callH("POST", endpoint, finishOwn, policyHeaders))
	if recovered["phase"] != "enabled" || verifyCalls != 2 || bindingWrites != bindingWritesBefore+1 {
		t.Fatal("next recovery did not recognize the existing owned binding", recovered)
	}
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
	withFailedReads(2)
	env.mustOK(env.callH("POST", endpoint, string(request), policyHeaders))
	if verifyCalls != 3 {
		t.Fatal("initial install did not recover from an unreadable final snapshot")
	}
	active, err := readNativeDomainRecord(nativeDomainRecordPath(env.e.root, trackedID), trackedID)
	if err != nil || active == nil || !slices.Contains(active.Preview.Domains, "googlevideo.com") ||
		active.Phase != "enabled" || len(lists) != 1 || len(routes) != 1 {
		t.Fatalf("published native route was not saved and confirmed: %v", err)
	}
	env.mustOK(env.callH("POST", endpoint, `{"id":"youtube","action":"disable"}`, policyHeaders))
	if len(lists) != 0 || len(routes) != 0 || fileExists(nativeDomainRecordPath(env.e.root, trackedID)) {
		t.Fatal("published native route did not fully disappear on disable")
	}
	trackedID = "own"
	const cancelOwn = `{"id":"own","action":"cancel"}`
	if err := saveNativeDomainRecord(recordPath, record); err != nil {
		t.Fatal(err)
	}
	verify = func(context.Context) (compat.OwnedInterfaceTarget, error) { return changed, nil }
	commandsBefore := nativeCommands
	env.wantErr(env.callH("POST", endpoint, finishOwn, policyHeaders), 409, compat.NativeDomainInterfaceUnconfirmedCode)
	stuck := env.mustOK(env.callH("GET", endpoint, "", nil))
	if stuck["states"].(map[string]any)["own"].(map[string]any)["phase"] != "creating" || !fileExists(recordPath) {
		t.Fatal("expected interrupted apply to remain after manual removal")
	}
	lists[record.Group] = map[string]any{"description": "Replaced list"}
	env.wantErr(env.callH("POST", endpoint, cancelOwn, policyHeaders), 409, compat.NativeDomainMismatchCode)
	delete(lists, record.Group)
	routes = []keenetic.DomainRouteBinding{savedRoute}
	env.wantErr(env.callH("POST", endpoint, cancelOwn, policyHeaders), 409, compat.NativeDomainMismatchCode)
	routes = nil
	env.wantErr(env.callH("POST", endpoint, cancelOwn, policyHeaders), 400, "KEENETIC_TRANSPORT_FAILED")
	routes = []keenetic.DomainRouteBinding{}
	savedReadUnavailable = true
	env.wantErr(env.callH("POST", endpoint, cancelOwn, policyHeaders), 409, "NATIVE_DOMAIN_SAVE_UNCONFIRMED")
	if !fileExists(recordPath) || nativeCommands != commandsBefore {
		t.Fatal("cancellation discarded unconfirmed state or wrote to Keenetic")
	}
	savedReadUnavailable = false
	canceled := env.mustOK(env.callH("POST", endpoint, cancelOwn, policyHeaders))
	if canceled["phase"] != "disabled" || fileExists(recordPath) || nativeCommands != commandsBefore {
		t.Fatal("manual removal was not reconciled without native writes", canceled)
	}

	t.Run("manual_removal_with_unrelated_unsaved_change", func(t *testing.T) {
		if err := saveNativeDomainRecord(recordPath, record); err != nil {
			t.Fatal(err)
		}
		currentLines = append(currentLines, "ip route 203.0.113.0 255.255.255.0 ISP")
		start := nativeCommands
		for i := 0; i < 2; i++ {
			env.wantErr(env.callH("POST", endpoint, finishOwn, policyHeaders), 409, compat.NativeDomainInterfaceUnconfirmedCode)
		}
		reply := env.callH("POST", endpoint, cancelOwn, policyHeaders)
		if reply.status != http.StatusOK || fileExists(recordPath) || nativeCommands != start {
			t.Fatalf("cancel should clear only the already-removed intent: HTTP %d %s", reply.status, reply.raw)
		}
	})

	t.Run("remove_owned_objects_from_old_interface", func(t *testing.T) {
		if err := saveNativeDomainRecord(recordPath, record); err != nil {
			t.Fatal(err)
		}
		recordGroupForFixture = record.Group
		syncNativeConfig = true
		lists[record.Group] = savedList
		lists["foreign"] = map[string]any{"description": "Foreign list"}
		foreign := keenetic.DomainRouteBinding{Group: "foreign", Interface: "Proxy99"}
		routes = []keenetic.DomainRouteBinding{savedRoute, foreign}
		currentLines = []string{"system", "ip route 203.0.113.0 255.255.255.0 ISP", "object-group fqdn " + record.Group,
			"dns-proxy", "    route object-group " + record.Group + " " + savedRoute.Interface + " auto reject"}
		start := nativeCommands
		startupLines = []string{"system"}
		env.wantErr(env.callH("POST", endpoint, cancelOwn, policyHeaders), 409, "NATIVE_DOMAIN_SAVE_UNCONFIRMED")
		currentLines = append(currentLines, "another-reference "+record.Group)
		startupLines = slices.Clone(currentLines)
		env.wantErr(env.callH("POST", endpoint, cancelOwn, policyHeaders), 409, "NATIVE_DOMAIN_SAVE_UNCONFIRMED")
		currentLines = currentLines[:len(currentLines)-1]
		startupLines = slices.Clone(currentLines)
		routes[0].Interface = "Proxy99"
		env.wantErr(env.callH("POST", endpoint, cancelOwn, policyHeaders), 409, compat.NativeDomainMismatchCode)
		if nativeCommands != start || !fileExists(recordPath) {
			t.Fatal("cancellation wrote to ambiguous configuration")
		}
		routes[0] = savedRoute
		failNextSave = true
		interrupted := env.callH("POST", endpoint, cancelOwn, policyHeaders)
		pending, err := readNativeDomainRecord(recordPath, trackedID)
		if interrupted.status < 400 || err != nil || pending == nil || pending.StartupHash == "" ||
			slices.Equal(currentLines, startupLines) || !slices.Equal(routes, []keenetic.DomainRouteBinding{foreign}) {
			t.Fatalf("interrupted cancellation did not retain the owned checkpoint: HTTP %d %s", interrupted.status, interrupted.raw)
		}
		start = nativeCommands
		currentLines = append(currentLines, "ip route 198.51.100.0 255.255.255.0 ISP")
		env.wantErr(env.callH("POST", endpoint, cancelOwn, policyHeaders), 409, "NATIVE_DOMAIN_SAVE_UNCONFIRMED")
		if nativeCommands != start {
			t.Fatal("retry wrote while unrelated changes were present")
		}
		currentLines = currentLines[:len(currentLines)-1]
		reply := env.callH("POST", endpoint, cancelOwn, policyHeaders)
		if reply.status != http.StatusOK || fileExists(recordPath) || lists[record.Group] != nil ||
			lists["foreign"] == nil || !slices.Equal(routes, []keenetic.DomainRouteBinding{foreign}) {
			t.Fatalf("cancel should remove only owned objects: HTTP %d %s", reply.status, reply.raw)
		}
	})

	t.Run("manual_removal_still_referenced_in_startup", func(t *testing.T) {
		if err := saveNativeDomainRecord(recordPath, record); err != nil {
			t.Fatal(err)
		}
		startupLines = append(slices.Clone(currentLines), "object-group fqdn "+record.Group)
		oldCtx := env.e.ctx
		ctx, cancel := context.WithTimeout(oldCtx, 1500*time.Millisecond)
		env.e.ctx = ctx
		t.Cleanup(func() { cancel(); env.e.ctx = oldCtx })
		start := nativeCommands
		env.wantErr(env.callH("POST", endpoint, cancelOwn, policyHeaders), 409, "NATIVE_DOMAIN_SAVE_UNCONFIRMED")
		if !fileExists(recordPath) || nativeCommands != start {
			t.Fatal("cancellation concealed a stored startup reference or wrote to Keenetic")
		}
	})
}
