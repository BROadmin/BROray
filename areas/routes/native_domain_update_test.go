package routes

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/BROadmin/broray/internal/compat"
	"github.com/BROadmin/broray/internal/keenetic"
)

const nativeUpdateEndpoint = "/api/routes/native-domain-update.cgi"
const fixtureOldGroup = "broray-12345678901234567890"
const domainUpdateFixtureID = "telegram"

func TestNativeUpdateScheduleAPI(t *testing.T) {
	env := newEnv(t)
	result := env.get(nativeUpdateEndpoint)
	if result.status != 200 {
		t.Fatalf("schedule endpoint not available: %d %s", result.status, result.raw)
	}
	data := env.mustOK(result)
	if data["autoApply"] != false || data["intervalHours"] != float64(0) {
		t.Fatalf("automatic changes must be opt-in: %v", data)
	}
	body := fmt.Sprintf(`{"action":"settings","intervalHours":6,"autoApply":true,"expectedRevision":%q}`, data["revision"])
	env.wantErr(env.callH("POST", nativeUpdateEndpoint, body, nil), 403, "CSRF_REJECTED")
	settings := env.mustOK(env.callH("POST", nativeUpdateEndpoint, body, policyHeaders))
	if settings["intervalHours"] != float64(6) || settings["autoApply"] != true {
		t.Fatal(settings)
	}
	env.wantErr(env.callH("POST", nativeUpdateEndpoint, body, policyHeaders), 409, "DOMAIN_UPDATE_CHANGED")
	env.wantErr(env.callH("POST", nativeUpdateEndpoint,
		fmt.Sprintf(`{"action":"apply","id":"own","token":%q}`, strings.Repeat("a", 64)), policyHeaders), 400, "DOMAIN_UPDATE_REQUEST_INVALID")
}

type nativeUpdateRouterFixture struct {
	mu                                                    sync.Mutex
	iface                                                 string
	lists                                                 map[string]json.RawMessage
	bindings                                              []keenetic.DomainRouteBinding
	startup                                               []string
	failBind, failAfterRemovingOldBinding, failRestoreOld bool
	foreignDraft                                          bool
	writes                                                int
}

func (f *nativeUpdateRouterFixture) config() []string {
	lines := []string{"system", "ip route 192.0.2.0 255.255.255.0 ISP"}
	names := make([]string, 0, len(f.lists))
	for name := range f.lists {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		lines = append(lines, "object-group fqdn "+name, "    description managed")
	}
	if len(f.bindings) > 0 {
		lines = append(lines, "dns-proxy")
		for _, route := range f.bindings {
			lines = append(lines, "    route object-group "+route.Group+" "+route.Interface+" auto reject")
		}
	}
	return lines
}

func (f *nativeUpdateRouterFixture) serve(w http.ResponseWriter, req *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var response any
	switch req.URL.Path {
	case "/rci/show/running-config":
		lines := f.config()
		if f.foreignDraft {
			lines = append(lines, "ip route 198.51.100.0 255.255.255.0 ISP")
		}
		response = obj{"message": lines}
	case "/rci/more/startup-config":
		response = obj{"message": f.startup}
	default:
		var batch []map[string]json.RawMessage
		if err := json.NewDecoder(req.Body).Decode(&batch); err != nil || len(batch) == 0 {
			http.Error(w, "fixture request", 400)
			return
		}
		entry := batch[0]
		switch {
		case entry["show"] != nil:
			response = []any{obj{"show": obj{"sc": obj{"object-group": obj{"fqdn": f.lists}}}},
				obj{"show": obj{"sc": obj{"dns-proxy": obj{"route": f.bindings}}}}}
		case entry["parse"] != nil:
			f.writes++
			var command string
			_ = json.Unmarshal(entry["parse"], &command)
			args := strings.Fields(command)
			switch {
			case command == "system configuration save":
				f.startup = f.config()
			case len(args) == 7 && args[0] == "dns-proxy":
				if (args[3] != fixtureOldGroup && f.failBind) || (args[3] == fixtureOldGroup && f.failRestoreOld) {
					http.Error(w, "failed to bind", 503)
					return
				}
				f.bindings = append(f.bindings, nativeUpdateBinding(args[3], f.iface))
			case len(args) == 6 && args[0] == "no":
				f.bindings = slices.DeleteFunc(f.bindings, func(route keenetic.DomainRouteBinding) bool { return route.Group == args[4] })
				if args[4] == fixtureOldGroup && f.failAfterRemovingOldBinding {
					f.failAfterRemovingOldBinding = false
					http.Error(w, "response lost after removing binding", 503)
					return
				}
			default:
				http.Error(w, "fixture parse mismatch", 400)
				return
			}
			response = []any{obj{"parse": obj{"status": []obj{{"status": "message"}}}}}
		case entry["object-group"] != nil:
			f.writes++
			var payload struct{ FQDN json.RawMessage }
			if json.Unmarshal(entry["object-group"], &payload) != nil {
				http.Error(w, "malformed fixture group", 400)
				return
			}
			var added map[string]json.RawMessage
			if json.Unmarshal(payload.FQDN, &added) == nil {
				for name, value := range added {
					f.lists[name] = value
				}
			} else {
				var removed []struct {
					Name string
					No   bool
				}
				if json.Unmarshal(payload.FQDN, &removed) != nil || len(removed) != 1 || !removed[0].No {
					http.Error(w, "malformed fixture deletion", 400)
					return
				}
				delete(f.lists, removed[0].Name)
			}
			response = []any{obj{}}
		default:
			http.Error(w, "unsupported fixture operation", 400)
			return
		}
	}
	_ = json.NewEncoder(w).Encode(response)
}

func nativeUpdateBinding(group, iface string) keenetic.DomainRouteBinding {
	return keenetic.DomainRouteBinding{Group: group, Interface: iface, Index: sha256Hex([]byte(group))[:32],
		Auto: true, Reject: true}
}

func seedNativeUpdate(t *testing.T, env *testEnv) (*nativeUpdateRouterFixture, nativeDomainRecord) {
	t.Helper()
	id := domainUpdateFixtureID
	if !env.e.domainUpdatePreset(id) {
		t.Fatal("fixture preset missing", id)
	}
	iface := env.e.managedInterface()
	binding := nativeUpdateBinding(fixtureOldGroup, iface)
	before := nativeDomainRecord{Group: fixtureOldGroup, Interface: iface, Description: "BROray - Telegram", Phase: "enabled", Binding: &binding,
		Preview: nativeDomainPreview{ID: id, Revision: "catalog-old", Hash: strings.Repeat("a", 64),
			nativeDomainContent: nativeDomainContent{Domains: []string{"old.example.test"}, Skipped: []skippedDomainMatcher{}}}}
	domainList, _ := json.Marshal(obj{"description": before.Description, "include": []obj{{"address": "old.example.test"}}})
	fixture := &nativeUpdateRouterFixture{iface: iface, lists: map[string]json.RawMessage{before.Group: domainList},
		bindings: []keenetic.DomainRouteBinding{binding}}
	fixture.startup = fixture.config()
	server := httptest.NewServer(http.HandlerFunc(fixture.serve))
	t.Cleanup(server.Close)
	env.e.T = keenetic.NewRCI(server.URL)
	env.d.Svc.KeeneticVerifyInterfaceConfiguration = func(ctx context.Context, _ string) (compat.OwnedInterfaceTarget, error) {
		if !compat.FenceHeld(ctx) {
			t.Error("router write missing the global fence")
		}
		return compat.OwnedInterfaceTarget{Name: iface}, nil
	}
	if err := saveNativeDomainRecord(nativeDomainRecordPath(env.e.root, id), &before); err != nil {
		t.Fatal(err)
	}
	return fixture, before
}

func assertNativeUpdateWorking(t *testing.T, e *engine, f *nativeUpdateRouterFixture, before nativeDomainRecord) {
	t.Helper()
	got, err := readNativeDomainRecord(nativeDomainRecordPath(e.root, before.Preview.ID), before.Preview.ID)
	if err != nil || got == nil || got.Group != before.Group || !sameNativeDomainPreview(got.Preview, before.Preview) {
		t.Fatalf("working receipt changed: %+v %v", got, err)
	}
	snapshot, err := e.nativeDomainRCI().ReadDomainRoutes(t.Context())
	if err != nil || got.Binding == nil || !snapshot.ConfirmsDomainRoute(got.Description, got.Preview.Domains, *got.Binding) {
		t.Fatalf("working router list lost: %+v %v", snapshot, err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if !slices.Equal(f.startup, f.config()) {
		t.Fatal("rollback was not confirmed in startup config")
	}
}

func TestNativeUpdateTransaction(t *testing.T) {
	for _, name := range []string{"success", "cannot-bind", "late-failure", "restart-recovery", "foreign-draft"} {
		t.Run(name, func(t *testing.T) {
			env, _ := newPublicCatalogFixture(t)
			f, before := seedNativeUpdate(t, env)
			next := before.Preview
			next.Domains = []string{"new.example.test", "old.example.test"}
			next.Hash = strings.Repeat("b", 64)
			next.Revision = "catalog-new"
			f.failBind = name == "cannot-bind"
			f.failAfterRemovingOldBinding = name == "late-failure" || name == "restart-recovery"
			f.failRestoreOld = name == "restart-recovery"
			f.foreignDraft = name == "foreign-draft"
			release, ok := env.e.lock.TryAcquire("routes", nativeUpdateApply, before.Preview.ID)
			if !ok {
				t.Fatal("cannot obtain fixture fence")
			}
			defer release()
			ctx := compat.WithFence(t.Context())
			err := env.e.replaceNativeDomainList(ctx, &before, next)
			switch name {
			case "success":
				after, readErr := readNativeDomainRecord(nativeDomainRecordPath(env.e.root, before.Preview.ID), before.Preview.ID)
				if err != nil || readErr != nil || after == nil || after.Group == before.Group || !sameNativeDomainPreview(after.Preview, next) {
					t.Fatalf("update did not commit: %v %v %+v", err, readErr, after)
				}
				assertNativeUpdateWorking(t, env.e, f, *after)
			case "foreign-draft":
				if !errors.Is(err, errNativeUpdateUnconfirmed) || f.writes != 0 {
					t.Fatalf("unrelated draft exposed to writes: %v %d", err, f.writes)
				}
				f.foreignDraft = false
				assertNativeUpdateWorking(t, env.e, f, before)
			case "restart-recovery":
				if !errors.Is(err, errNativeUpdateRecovery) {
					t.Fatal("expected preserved recovery journal", err)
				}
				f.failRestoreOld = false
				restarted := newEngine(env.d)
				restarted.T, restarted.published = env.e.T, env.e.published
				tx, err := restarted.readNativeUpdateTransaction()
				if err != nil || tx == nil {
					t.Fatalf("journal lost: %v", err)
				}
				if err := restarted.rollbackNativeDomainUpdate(ctx, tx, compat.OwnedInterfaceTarget{Name: before.Interface}); err != nil {
					t.Fatal(err)
				}
				assertNativeUpdateWorking(t, restarted, f, before)
			default:
				if !errors.Is(err, errNativeUpdateRolledBack) {
					t.Fatal("failure did not confirm rollback", err)
				}
				assertNativeUpdateWorking(t, env.e, f, before)
			}
			if env.e.nativeUpdateRecoveryPending() || len(f.lists) != 1 || len(f.bindings) != 1 {
				t.Fatalf("unsettled transaction: pending %t, lists %d, routes %d", env.e.nativeUpdateRecoveryPending(), len(f.lists), len(f.bindings))
			}
		})
	}
}

func setNativeUpdateSource(t *testing.T, e *engine, source *publicCatalogFixture, id, name string) {
	t.Helper()
	source.mu.Lock()
	defer source.mu.Unlock()
	manifest := e.publicListing()
	for i := range manifest.Services {
		row := &manifest.Services[i]
		if row.ID != id {
			continue
		}
		domain := &row.Files.Domains
		ip := &row.Files.IP
		body := []byte("new.example.test\n")
		switch name {
		case "unchanged":
			body = []byte("old.example.test\n")
		case "empty":
			body = []byte("# Empty\n")
		case "damaged":
			body = []byte("broken host.\n")
		}
		source.files[domain.Path] = body
		if name != "hash-mismatch" {
			domain.Bytes, domain.SHA256 = len(body), sha256Hex(body)
		}
		ipBody := []byte("# No addresses\n")
		source.files[ip.Path] = ipBody
		ip.Bytes, ip.SHA256 = len(ipBody), sha256Hex(ipBody)
		if name == "missing" {
			delete(source.files, domain.Path)
		}
		break
	}
	manifest.Version = "1234567890abcdef"
	source.files["manifest.json"], _ = json.Marshal(manifest)
}

func TestNativeUpdateCatalogFailuresPreserveWorkingList(t *testing.T) {
	for _, name := range []string{"unchanged", "missing", "hash-mismatch", "empty", "damaged", "ready"} {
		t.Run(name, func(t *testing.T) {
			env, source := newPublicCatalogFixture(t)
			f, before := seedNativeUpdate(t, env)
			setNativeUpdateSource(t, env.e, source, before.Preview.ID, name)
			report := domainUpdateReport{Candidates: map[string]domainUpdateCandidate{}}
			if err := env.e.fillDomainUpdateReport(t.Context(), &report); err != nil {
				t.Fatal(err)
			}
			if name == "ready" {
				diff := report.Candidates[before.Preview.ID]
				if !slices.Equal(diff.Added, []string{"new.example.test"}) || !slices.Equal(diff.Removed, []string{"old.example.test"}) {
					t.Fatal("incorrect diff", diff)
				}
			} else if len(report.Candidates) != 0 || (name == "unchanged") != (report.Failed == 0) {
				t.Fatal("unexpected candidate state", report)
			}
			if f.writes != 0 {
				t.Fatal("checking the catalog wrote to Keenetic")
			}
			assertNativeUpdateWorking(t, env.e, f, before)
		})
	}
}

func TestNativeUpdateQueueRespectsPause(t *testing.T) {
	env, _ := newPublicCatalogFixture(t)
	env.e.defineDomainUpdateQueue()
	if err := writeDomainUpdateJSON(env.e.p("domain-update-settings.json"), domainUpdateSettings{IntervalHours: 6, AutoApply: true}); err != nil {
		t.Fatal(err)
	}
	if err := env.d.Queue.SetPaused(true); err != nil {
		t.Fatal(err)
	}
	env.e.enqueueDueDomainUpdate()
	if _, ok := env.d.Queue.FindLive(nativeUpdateCheck, "catalog"); ok {
		t.Fatal("scheduled work ignored pause")
	}
	if err := env.d.Queue.SetPaused(false); err != nil {
		t.Fatal(err)
	}
	env.e.enqueueDueDomainUpdate()
	if _, ok := env.d.Queue.FindLive(nativeUpdateCheck, "catalog"); !ok {
		t.Fatal("scheduled work missing")
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); env.d.Queue.Run(ctx) }()
	defer func() { cancel(); <-done }()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		report, err := env.e.domainUpdateReport()
		if err == nil && !report.CheckedAt.IsZero() {
			if report.Result != "unchanged" {
				t.Fatal(report)
			}
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("scheduled check did not run")
}

func TestNativeUpdateQueueAppliesOnlyReadyLists(t *testing.T) {
	for _, automatic := range []bool{false, true} {
		t.Run(fmt.Sprint(automatic), func(t *testing.T) {
			env, source := newPublicCatalogFixture(t)
			f, before := seedNativeUpdate(t, env)
			own := before
			own.Preview.ID = "own"
			own.Preview.Revision = "own"
			if err := saveNativeDomainRecord(nativeDomainRecordPath(env.e.root, "own"), &own); err != nil {
				t.Fatal(err)
			}
			setNativeUpdateSource(t, env.e, source, before.Preview.ID, "ready")
			env.e.defineDomainUpdateQueue()
			settings := env.mustOK(env.get(nativeUpdateEndpoint))
			env.mustOK(env.callH("POST", nativeUpdateEndpoint,
				fmt.Sprintf(`{"action":"settings","intervalHours":6,"autoApply":%t,"expectedRevision":%q}`, automatic, settings["revision"]), policyHeaders))
			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan struct{})
			go func() { defer close(done); env.d.Queue.Run(ctx) }()
			defer func() { cancel(); <-done }()
			if automatic {
				env.e.enqueueDueDomainUpdate()
			} else {
				env.mustOK(env.callH("POST", nativeUpdateEndpoint, `{"action":"check"}`, policyHeaders))
			}
			deadline := time.Now().Add(20 * time.Second)
			applied := false
			manualStarted := false
			for time.Now().Before(deadline) {
				report, err := env.e.domainUpdateReport()
				if err != nil {
					t.Fatal(err)
				}
				if _, exists := report.Candidates["own"]; exists {
					t.Fatal("custom list entered the update queue")
				}
				if !automatic && !manualStarted && report.Result == "ready" {
					candidate := report.Candidates[before.Preview.ID]
					token := domainUpdateFingerprint(candidate)
					body := func(token string) string {
						return fmt.Sprintf(`{"action":"apply","id":%q,"token":%q}`, before.Preview.ID, token)
					}
					env.wantErr(env.callH("POST", nativeUpdateEndpoint, body(strings.Repeat("x", 64)), policyHeaders), 409, "DOMAIN_UPDATE_CHANGED")
					env.mustOK(env.callH("POST", nativeUpdateEndpoint, body(token), policyHeaders))
					manualStarted = true
				}
				if report.Result == "applied" {
					applied = true
					break
				}
				time.Sleep(35 * time.Millisecond)
			}
			if !applied {
				t.Fatal("queued update did not apply")
			}
			after, err := readNativeDomainRecord(nativeDomainRecordPath(env.e.root, before.Preview.ID), before.Preview.ID)
			if err != nil || after == nil || !slices.Equal(after.Preview.Domains, []string{"new.example.test"}) {
				t.Fatalf("unexpected working contents: %+v %v", after, err)
			}
			assertNativeUpdateWorking(t, env.e, f, *after)
			custom, err := readNativeDomainRecord(nativeDomainRecordPath(env.e.root, "own"), "own")
			if err != nil || custom == nil || domainUpdateFingerprint(custom) != domainUpdateFingerprint(own) {
				t.Fatal("automatic update touched a custom list", err)
			}
		})
	}
}
