package routes

import (
	"context"
	"strings"
	"testing"
)

func TestTutaMailBuiltInTwoSourcesKeepExactIPv4Coverage(t *testing.T) {
	env := newEnv(t)
	const id = "service-tuta"
	summary := env.mustOK(env.get("/api/routes/catalog-summary.cgi"))
	ready := false
	for _, raw := range anyList(summary["additionalServices"]) {
		service := raw.(map[string]any)
		if service["id"] == id {
			ready = service["available"] == true && service["domainAvailable"] == true && service["source"] == tutaIPv4URL
		}
	}
	if !ready {
		t.Fatal("existing Tuta card did not become installable")
	}
	state := env.mustOK(env.post("/api/routes/check.cgi?bundleId=" + id))
	files := anyList(sub(state, "availableVersion")["sourceFiles"])
	if len(files) != 2 || state["routeCount"] != float64(1) ||
		str(files[0].(map[string]any), "htmlUrl") != tutaIPv4URL || str(files[1].(map[string]any), "htmlUrl") != "https://impdomain.com/services/tuta.io" {
		t.Fatalf("expected one IPv4 route corroborated by the two BAT sources: %v", files)
	}
	env.mustOK(env.post("/api/routes/download.cgi?bundleId=" + id))
	state = env.exportBundle(id)
	route := "ip route 185.205.69.0 255.255.255.0 Proxy0"
	startup, err := env.r.StartupConfig(context.Background())
	if state["status"] != "installed" || env.r.routeCount("Proxy0") != 1 ||
		err != nil || !strings.Contains(strings.Join(env.r.running(), "\n"), route) || !strings.Contains(strings.Join(startup, "\n"), route) {
		t.Fatal("expected the same single route in the running and saved router configuration")
	}
	token := env.preflightToken(id, "delete")
	env.mustOK(env.post("/api/routes/delete.cgi?bundleId=" + id + "&preflightToken=" + token))
	if env.r.routeCount("Proxy0") != 0 || !strings.Contains(strings.Join(env.r.running(), "\n"), "ip route 8.8.8.0 255.255.255.0 Wireguard0 auto") {
		t.Fatal("deleting the Tuta bundle changed unrelated routes or left its own route installed")
	}
}
