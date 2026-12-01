package routes

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"sync/atomic"
	"testing"

	"github.com/BROadmin/broray/internal/keenetic"
	"github.com/BROadmin/broray/internal/platform"
)

func TestPremiumRoutingNormalizesHostAndAddress(t *testing.T) {
	tests := []struct {
		target, entry string
		exact, want   bool
	}{
		{"sub.example.com", "Example.COM.", false, true},
		{"sub.example.com", "example.com", true, false},
		{"notexample.com", "example.com", false, false},
		{"example.com", "sub.example.com", false, false},
		{"8.8.8.8", "::ffff:8.8.8.8", false, true},
		{"2606:4700:4700::1111", "2606:4700:4700:0:0:0:0:1111/128", false, true},
		{"8.8.8.8", "8.8.8.0/24", false, false},
		{"example.8.8.8.8", "8.8.8.8", false, false},
	}
	for _, tt := range tests {
		if got := matchesPremiumTarget(tt.target, tt.entry, tt.exact); got != tt.want {
			t.Errorf("match %q against %q (exact %v): got %v, want %v", tt.target, tt.entry, tt.exact, got, tt.want)
		}
	}
}

func TestPremiumRoutingAppearsOnIPCheckWithoutReachabilityEvidence(t *testing.T) {
	env := newEnv(t)
	env.e.directInterface = func() (string, error) { return "", errors.New("fixture has no network probe") }
	result := env.callH("POST", "/api/routes/premium-ip.cgi",
		`{"action":"check","address":"8.8.8.8"}`, policyHeaders)
	var response struct {
		Data premiumCheck `json:"data"`
	}
	if result.status != http.StatusOK || json.Unmarshal([]byte(result.raw), &response) != nil ||
		response.Data.Routing == nil || response.Data.Routing.Partial ||
		len(response.Data.Routing.Lists) != 0 || response.Data.Token != "" {
		t.Fatalf("unexpected check result: %d %s", result.status, result.raw)
	}
}

func TestPremiumRoutingReadOnlyAndReportsDrift(t *testing.T) {
	e := newEnv(t).e
	const target = "www.example.com"
	preview := nativeDomainPreview{ID: "own-active", Name: "Активный список",
		nativeDomainContent: nativeDomainContent{Domains: []string{"example.com"}}}
	binding := keenetic.DomainRouteBinding{Group: "broray-example", Interface: e.managedInterface(),
		Index: "38dab1834f6f9435395776ea9d6b02a1", Auto: true, Reject: true}
	record := nativeDomainRecord{Group: binding.Group, Description: nativeOwnDescription(preview.Name),
		Interface: binding.Interface, Phase: "enabled", Preview: preview, Binding: &binding}
	activePath := nativeDomainRecordPath(e.root, preview.ID)
	if err := saveNativeDomainRecord(activePath, &record); err != nil {
		t.Fatal(err)
	}
	draft := nativeDomainPreview{ID: "own-draft", Name: "Выключенный список", Revision: "own",
		nativeDomainContent: nativeDomainContent{Domains: []string{target}}}
	draft.Hash = dnsDraftHash(draft.Name, draft.Domains)
	draftPath := e.dnsDraftPath(draft.ID)
	raw, err := json.Marshal(draft)
	if err != nil {
		t.Fatal(err)
	}
	if err := platform.WriteFileAtomicNoFollow(draftPath, raw, 0600); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(activePath)
	if err != nil {
		t.Fatal(err)
	}

	var mode, calls atomic.Int32
	router := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		calls.Add(1)
		var commands []map[string]json.RawMessage
		if err := json.NewDecoder(req.Body).Decode(&commands); err != nil || len(commands) != 2 ||
			commands[0]["show"] == nil || commands[1]["show"] == nil ||
			len(commands[0]) != 1 || len(commands[1]) != 1 {
			t.Error("unexpected router command in read-only inspection")
			http.Error(w, "show only", http.StatusBadRequest)
			return
		}
		if mode.Load() == 2 {
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
			return
		}
		address := "example.com"
		if mode.Load() == 1 {
			address = "different.example.com"
		}
		list := map[string]any{"description": record.Description, "include": []map[string]string{{"address": address}}}
		_ = json.NewEncoder(w).Encode([]any{
			map[string]any{"show": map[string]any{"sc": map[string]any{"object-group": map[string]any{
				"fqdn": map[string]any{record.Group: list}}}}},
			map[string]any{"show": map[string]any{"sc": map[string]any{"dns-proxy": map[string]any{
				"route": []keenetic.DomainRouteBinding{binding}}}}},
		})
	}))
	defer router.Close()
	e.T = keenetic.NewRCI(router.URL)
	for _, tt := range []struct {
		mode    int32
		router  string
		partial bool
	}{{0, "confirmed", false}, {1, "unconfirmed", true}, {2, "unconfirmed", true}} {
		mode.Store(tt.mode)
		callsBefore := calls.Load()
		read := &premiumRouteRead{}
		read.observe(t.Context(), e)
		got := e.inspectPremiumRouting(t.Context(), target, read)
		if len(got.Lists) != 2 || got.Partial != tt.partial || got.Lists[0] != (premiumRouteMatch{
			ID: preview.ID, Name: preview.Name, State: "enabled", Keenetic: tt.router,
		}) || got.Lists[1] != (premiumRouteMatch{
			ID: draft.ID, Name: draft.Name, State: "disabled", Keenetic: "not-applicable",
		}) {
			t.Fatalf("mode %d: unexpected route findings: %+v", tt.mode, got)
		}
		if calls.Load() != callsBefore+1 {
			t.Fatal("inspection did not reuse the existing router read")
		}
	}
	callsBefore := calls.Load()
	empty := e.inspectPremiumRouting(t.Context(), "notexample.com", &premiumRouteRead{})
	if len(empty.Lists) != 0 || empty.Partial || calls.Load() != callsBefore {
		t.Fatalf("unexpected result for a nonmatching target: %+v", empty)
	}
	for path, want := range map[string][]byte{activePath: before, draftPath: raw} {
		after, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(after, want) {
			t.Errorf("inspection changed %s: %v", path, err)
		}
	}
}
