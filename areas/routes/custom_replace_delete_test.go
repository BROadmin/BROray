package routes

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDeleteCustomBundleWithUnappliedReplacement(t *testing.T) {
	env := newEnv(t)
	commit := func(name string, id any, bat string) string {
		t.Helper()
		preview := env.mustOK(env.call("POST", "/api/routes/custom-preview.cgi",
			previewBody(name, [2]string{"routes.bat", bat})))
		result := env.mustOK(env.call("POST", "/api/routes/custom-commit.cgi", map[string]any{
			"token": preview["token"], "name": name, "bundleId": id,
		}))
		return result["bundleId"].(string)
	}
	const shared = "route add 198.51.100.10 mask 255.255.255.255 0.0.0.0"
	const old = "route add 198.51.100.20 mask 255.255.255.255 0.0.0.0"
	const replacement = "route add 198.51.100.30 mask 255.255.255.255 0.0.0.0"
	keepID := commit("Keep", nil, shared)
	env.exportBundle(keepID)
	id := commit("Replace", nil, shared+"\n"+old)
	env.exportBundle(id)
	if got := env.r.routeCount("Proxy0"); got != 2 {
		t.Fatalf("installed %d routes, want 2", got)
	}
	commit("Replace", id, replacement)
	if _, err := os.Lstat(filepath.Join(env.e.catalogDir(id), "export-plan.json")); !os.IsNotExist(err) {
		t.Fatalf("replacing BAT files should leave no export plan, got %v", err)
	}

	token := env.preflightToken(id, "delete")
	deleted := env.mustOK(env.post("/api/routes/delete.cgi?bundleId=" + id + "&preflightToken=" + token))
	if deleted["installedVersion"] != nil {
		t.Fatalf("old version remains registered: %v", deleted["installedVersion"])
	}
	config := strings.Join(env.r.running(), "\n")
	if !strings.Contains(config, "ip route 198.51.100.10 Proxy0 1200") ||
		strings.Contains(config, "198.51.100.20") || strings.Contains(config, "198.51.100.30") {
		t.Fatalf("unexpected router routes after deletion: %s", config)
	}
	env.mustOK(env.post("/api/routes/custom-remove.cgi?bundleId=" + id))
	if env.e.bundleInList(id) || !env.e.bundleInList(keepID) {
		t.Fatal("only the chosen local bundle must be removed")
	}
}
