package subscriptions

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/BROadmin/broray/areas/servers"
)

func TestSubscriptionObserverSelectionPreservesWorkingProfile(t *testing.T) {
	e := newEnv(t)
	single := observedProfileFixture("leastPing", profileObservatory)
	provider := newProvider(t, single)
	id := e.create(t, provider.URL, "")
	if err := e.refreshSync(t, id); err != nil {
		t.Fatal(err)
	}
	snapshot := func() string {
		t.Helper()
		ids := liveIDs(t, e)
		if len(ids) != 1 {
			t.Fatalf("expected one profile, got %v", ids)
		}
		data, err := os.ReadFile(servers.RecordPath(e.d, ids[0]))
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	confirmed := func() map[string]any {
		t.Helper()
		r := call(t, "GET", "/api/subscriptions/details.cgi?id="+id, "", nil)
		result, _ := r.data()["lastUpdateResult"].(map[string]any)
		pending, _ := result["observerChoices"].([]any)
		if r.Status != 200 || result["errorCode"] != "PROFILE_OBSERVER_SELECTION_REQUIRED" || len(pending) != 1 {
			t.Fatalf("expected a subscription observer prompt with no changes applied: %v", result)
		}
		profile := pending[0].(map[string]any)
		options, _ := profile["options"].([]any)
		for _, raw := range options {
			option := raw.(map[string]any)
			if option["id"] == "burstObservatory" && option["available"] == true {
				return map[string]any{"profileKey": profile["profileKey"], "observer": option["id"], "revision": option["revision"]}
			}
		}
		t.Fatal("burst observer not offered")
		return nil
	}
	save := func(choice map[string]any) resp {
		t.Helper()
		body, err := json.Marshal(map[string]any{"profileObserverChoice": choice})
		if err != nil {
			t.Fatal(err)
		}
		return call(t, "POST", "/api/subscriptions/update.cgi?id="+id, string(body), nil)
	}
	dual := strings.Replace(single, `"outbounds":[`, profileBurstObservatory+`,"outbounds":[`, 1)
	before := snapshot()
	provider.set(dual)
	if err := e.refreshSync(t, id); err == nil || snapshot() != before {
		t.Fatal("refresh must pause for selection and preserve the working profile")
	}
	choice := confirmed()
	stale := clone(choice)
	stale["revision"] = strings.Repeat("a", 64)
	if r := save(stale); r.Status == 200 || snapshot() != before {
		t.Fatal("an unoffered revision must not authorize profile changes")
	}
	if r := save(choice); r.Status != 200 || snapshot() != before {
		t.Fatalf("saving observer choice must leave the working profile intact: %v", r.Status)
	}
	if err := e.refreshSync(t, id); err != nil {
		t.Fatal(err)
	}
	selected := snapshot()
	if !strings.Contains(selected, `"burstObservatory"`) || strings.Contains(selected, `"observatory"`) {
		t.Fatal("the subscription did not retain exactly the chosen observer")
	}
	provider.set(strings.Replace(dual, `"probeInterval":"10s"`, `"probeInterval":"20s"`, 1))
	if err := e.refreshSync(t, id); err != nil {
		t.Fatalf("unused observer changes must not invalidate an identical chosen observer: %v", err)
	}
	before = snapshot()
	provider.set(strings.Replace(dual, `"sampling":1`, `"sampling":2`, 1))
	if err := e.refreshSync(t, id); err == nil || snapshot() != before {
		t.Fatal("a change to the chosen observer must preserve the working profile")
	}
	newChoice := confirmed()
	if newChoice["revision"] == choice["revision"] {
		t.Fatal("the changed option must require a new confirmation")
	}
	if r := save(choice); r.Status == 200 || snapshot() != before {
		t.Fatal("a stale chooser must not apply after a later refresh")
	}
	provider.set(single)
	if err := e.refreshSync(t, id); err == nil || snapshot() != before {
		t.Fatal("removing the selected observer must not silently switch to another observer")
	}
	other := newProvider(t, dual)
	otherID := e.create(t, other.URL, "")
	if err := e.refreshSync(t, otherID); err == nil {
		t.Fatal("another subscription must require its own choice")
	}
	cross, err := json.Marshal(map[string]any{"profileObserverChoice": choice})
	if err != nil {
		t.Fatal(err)
	}
	if r := call(t, "POST", "/api/subscriptions/update.cgi?id="+otherID, string(cross), nil); r.errCode() != "PROFILE_OBSERVER_SELECTION_STALE" {
		t.Fatalf("choice replay across subscriptions could alter the second source: %v", r.Status)
	}
	newURL, err := json.Marshal(map[string]any{"url": other.URL})
	if err != nil {
		t.Fatal(err)
	}
	if r := call(t, "POST", "/api/subscriptions/update.cgi?id="+id, string(newURL), nil); r.Status != 200 {
		t.Fatalf("source URL change failed: %v", r.Status)
	}
	if rec := e.record(t, id); rec["profileObserverSelections"] != nil || rec["lastUpdateResult"].(map[string]any)["observerChoices"] != nil {
		t.Fatal("source URL change must retire both approvals and offered choices")
	}
}
