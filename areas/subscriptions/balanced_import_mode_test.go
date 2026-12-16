package subscriptions

import (
	"encoding/base64"
	"encoding/json"
	"os"
	"testing"

	"github.com/BROadmin/broray/areas/servers"
)

func TestBAL01SubscriptionChoosesImportMode(t *testing.T) {
	e := newEnv(t)
	profile := observedProfileFixture("leastPing", profileObservatory)
	provider := newProvider(t, base64.StdEncoding.EncodeToString([]byte(profile)))
	id := e.create(t, provider.URL, `,"profileImportMode":"review"`)
	choice := func(subscription, mode, revision string) resp {
		t.Helper()
		body, err := json.Marshal(map[string]any{"profileImportChoice": map[string]string{
			"mode": mode, "revision": revision,
		}})
		if err != nil {
			t.Fatal(err)
		}
		return call(t, "POST", "/api/subscriptions/update.cgi?id="+subscription, string(body), nil)
	}
	revision := func(subscription string) string {
		t.Helper()
		result, _ := e.record(t, subscription)["lastUpdateResult"].(map[string]any)
		value, _ := result[profileImportRevisionField].(string)
		if len(value) != 32 {
			t.Fatalf("no current import-mode offer: %v", result)
		}
		return value
	}
	if err := e.refreshSync(t, id); err == nil || len(liveIDs(t, e)) != 0 {
		t.Fatal("review must stop before publishing the profile")
	}
	if result, _ := e.record(t, id)["lastUpdateResult"].(map[string]any); result["errorCode"] != profileImportRequiredCode {
		t.Fatal("refresh must report that a mode is required")
	}
	offer := revision(id)
	other := e.create(t, provider.URL, `,"profileImportMode":"review"`)
	if err := e.refreshSync(t, other); err == nil || choice(other, "servers", offer).errCode() != "PROFILE_IMPORT_MODE_STALE" {
		t.Fatal("a review offer must not be usable on another source")
	}
	if got := choice(id, "profile", offer); got.Status != 200 || len(liveIDs(t, e)) != 0 {
		t.Fatalf("saving managed preference must not publish the catalog: %d", got.Status)
	}
	if choice(id, "servers", offer).errCode() != "PROFILE_IMPORT_MODE_STALE" {
		t.Fatal("replaying an old offer must not switch modes")
	}
	if err := e.refreshSync(t, id); err != nil {
		t.Fatal(err)
	}
	ids := liveIDs(t, e)
	if len(ids) != 1 {
		t.Fatalf("managed import should publish one profile: %v", ids)
	}
	active := ids[0]
	if err := e.s.writeActive(active); err != nil {
		t.Fatal(err)
	}
	path := servers.RecordPath(e.d, active)
	previous, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	before := pendingInputsOf(e.record(t, id))
	if got := choice(id, "servers", revision(id)); got.Status != 200 || len(liveIDs(t, e)) != 1 {
		t.Fatalf("saving standalone preference must not publish or remove a record: %d", got.Status)
	}
	after := pendingInputsOf(e.record(t, id))
	if before == after || after.ProfileImportMode != "servers" {
		t.Fatal("a new mode must invalidate old pending-source authority")
	}
	provider.set("[" + profile + ",\"socks://127.0.0.1:19099\"]")
	if err := e.refreshSync(t, id); err != nil {
		t.Fatal(err)
	}
	final, err := os.ReadFile(path)
	if err != nil || string(final) != string(previous) || servers.ActiveID(e.d) != active {
		t.Fatal("separate-server refresh modified the active managed profile")
	}
	got := liveIDs(t, e)
	if len(got) < 3 {
		t.Fatalf("expected standalone endpoints beside the working profile: %v", got)
	}
	for _, entry := range got {
		if entry == active {
			continue
		}
		data, err := os.ReadFile(servers.RecordPath(e.d, entry))
		rec, valid := decodeObject(data)
		if err != nil || !valid || rec["protocol"] != "socks" {
			t.Fatalf("published entry is not a standalone server: %s", entry)
		}
	}
	offer = revision(id)
	replacement := newProvider(t, profile)
	body, _ := json.Marshal(map[string]string{"url": replacement.URL})
	if got := call(t, "POST", "/api/subscriptions/update.cgi?id="+id, string(body), nil); got.Status != 200 {
		t.Fatalf("source URL change failed: %d", got.Status)
	}
	if choice(id, "servers", offer).errCode() != "PROFILE_IMPORT_MODE_STALE" ||
		e.record(t, id)[profileImportModeField] != profileImportModeReview {
		t.Fatal("a new URL must require its own mode selection")
	}
	if err := e.refreshSync(t, id); err == nil || servers.ActiveID(e.d) != active {
		t.Fatal("refresh of a replacement URL must pause with the previous active profile")
	}
}

func TestBAL01AlternateJSONPromptsBeforePublishingMixedExports(t *testing.T) {
	docs := []sourceDocument{
		{body: []byte("socks://127.0.0.1:19099")},
		{format: "json", body: []byte(observedProfileFixture("leastPing", profileObservatory))},
	}
	review, err := stageDocumentsWithProfileChoices("mixed-fixture", docs, newMetadata(), true, nil, nil, profileImportModeReview)
	if err == nil || err.Code != profileImportRequiredCode || !review.BalancedInput || len(review.Records) != 0 {
		t.Fatal("balanced alternate JSON must stop review before publication")
	}
	separate, err := stageDocumentsWithProfileChoices("mixed-fixture", docs, newMetadata(), true, nil, nil, profileImportModeServers)
	if err != nil || !separate.BalancedInput || len(separate.Records) < 3 {
		t.Fatalf("separate-server selection did not include both exports: %v", err)
	}
	for _, rec := range separate.Records {
		if rec["protocol"] == servers.BalancedProfileProtocol {
			t.Fatal("separate-server mode emitted a managed profile")
		}
	}
}
