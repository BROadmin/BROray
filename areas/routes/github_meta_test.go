package routes

import (
	"strings"
	"testing"
)

func TestGitHubMetaStaticBundleUsesOfflineLifecycle(t *testing.T) {
	env := newEnv(t)
	const id = "service-github"
	summary := env.mustOK(env.get("/api/routes/catalog-summary.cgi"))
	var githubCards int
	for _, raw := range summary["additionalServices"].([]any) {
		service := raw.(map[string]any)
		if service["id"] == id {
			githubCards++
			if service["available"] != true || service["domainAvailable"] != true || service["source"] != "https://api.github.com/meta" {
				t.Fatalf("GitHub needs its official IPv4 source: %v", service)
			}
		}
	}
	if githubCards != 1 {
		t.Fatalf("got %d GitHub cards", githubCards)
	}
	state := env.mustOK(env.post("/api/routes/check.cgi?bundleId=" + id))
	if state["status"] != "available" || state["routeCount"] != float64(1) {
		t.Fatalf("expected one verified IPv4 range, got %v", state)
	}
	version := state["availableVersion"].(map[string]any)
	files := version["sourceFiles"].([]any)
	if len(files) != 2 || !strings.HasPrefix(files[1].(map[string]any)["htmlUrl"].(string), "https://impdomain.com/") {
		t.Fatalf("expected two verified inputs with the same single route: %v", files)
	}
	env.mustOK(env.post("/api/routes/download.cgi?bundleId=" + id))
	summary = env.mustOK(env.get("/api/routes/catalog-summary.cgi"))
	totals := summary["totals"].(map[string]any)
	if totals["installedCount"] != float64(0) || totals["attentionCount"] != float64(0) {
		t.Fatalf("a downloaded, optional bundle must not require attention: %v", totals)
	}
	if catalog := env.mustOK(env.get("/api/routes/overview.cgi"))["catalog"].(map[string]any); catalog["total"] != float64(approvedBATCount) || catalog["pending"] != float64(0) {
		t.Fatalf("available and planned catalog counters must be separate: %v", catalog)
	}
	if state := env.exportBundle(id); state["status"] != "installed" || env.r.routeCount("Proxy0") != 1 {
		t.Fatalf("GitHub IPv4 route is missing: %v", state)
	}
}
