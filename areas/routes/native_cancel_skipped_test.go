package routes

import "testing"

func TestNativeDomainPendingListWithNullSkippedEntries(t *testing.T) {
	env := newEnv(t)
	const id = "own-persisted-pending-legacy"
	record := &nativeDomainRecord{
		Group: "broray-00123456789abcdef012", Description: "BROray - Pending", Interface: "Proxy0", Phase: "creating",
		Preview: nativeDomainPreview{ID: id, Revision: "own", nativeDomainContent: nativeDomainContent{Domains: []string{"pending.qa.invalid"}}},
	}
	if err := saveNativeDomainRecord(nativeDomainRecordPath(env.e.root, id), record); err != nil {
		t.Fatal(err)
	}
	response := env.mustOK(env.get("/api/routes/native-domain-apply.cgi"))
	state := response["states"].(map[string]any)[id].(map[string]any)
	preview := state["preview"].(map[string]any)
	skipped, ok := preview["skipped"].([]any)
	if state["phase"] != "creating" || !ok || len(skipped) != 0 {
		t.Fatalf("pending card must be renderable with an empty skipped list: %v", state)
	}
}
