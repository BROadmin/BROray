package routes

import (
	"reflect"
	"slices"
	"strings"
	"testing"
)

const manualFixtureRoute = "ip route 192.0.2.0 255.255.255.0 Proxy0 1200"

func manualFixtureBundle(t *testing.T, env *testEnv) string {
	t.Helper()
	return ipv6TestBundle(t, env, "route ADD 192.0.2.0 MASK 255.255.255.0 0.0.0.0\n")
}

func TestManualRoutesAddedAfterBROrayArePreserved(t *testing.T) {
	env := newEnv(t)
	id := manualFixtureBundle(t, env)
	env.exportBundle(id)
	manual := []string{"ip route 198.51.100.0 255.255.255.0 Proxy0 104",
		"ip route 192.0.2.191 255.255.255.255 Proxy0 104"}
	env.r.routes = append(env.r.routes, manual...)
	env.r.startup = env.r.running()
	token := env.preflightToken(id, "delete")
	env.mustOK(env.post("/api/routes/delete.cgi?bundleId=" + id + "&preflightToken=" + token))
	got := env.r.snapshot()
	if slices.Contains(got, manualFixtureRoute) {
		t.Fatal("original managed route was not removed")
	}
	for _, route := range manual {
		if !slices.Contains(got, route) || !slices.Contains(env.r.startup, route) {
			t.Fatal("independent manual route did not survive deletion", route)
		}
	}
}

func TestManualIPv4FlagsBlockDeletionAndReplacement(t *testing.T) {
	for _, flags := range []string{"auto", "exclusive", "auto exclusive", "auto reject"} {
		t.Run(flags, func(t *testing.T) {
			env := newEnv(t)
			id := manualFixtureBundle(t, env)
			env.exportBundle(id)
			token := env.preflightToken(id, "delete")
			found := false
			for i, route := range env.r.routes {
				if route == manualFixtureRoute {
					env.r.routes[i] += " " + flags
					found = true
				}
			}
			if !found {
				t.Fatal("fixture's IPv4 route was not installed")
			}
			env.r.startup = env.r.running()
			before := env.r.snapshot()
			saves := env.r.saveCount
			p, err := env.e.runPlan(t.Context(), id)
			if err != nil {
				t.Fatal(err)
			}
			if p.CanApply {
				t.Error("updated flags were not detected in the synchronization plan")
			}
			reply := env.post("/api/routes/delete.cgi?bundleId=" + id + "&preflightToken=" + token)
			if reply.status < 400 || !reflect.DeepEqual(env.r.snapshot(), before) ||
				!slices.Contains(env.r.startup, manualFixtureRoute+" "+flags) || env.r.saveCount != saves {
				t.Fatalf("changed flags were treated as owned: HTTP %d, route %s", reply.status,
					strings.Join(env.r.snapshot(), " | "))
			}
		})
	}
}
