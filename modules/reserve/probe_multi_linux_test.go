package reserve

import (
	"context"
	"encoding/json"
	"net"
	"net/netip"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/BROadmin/broray/modules/health"
	"github.com/BROadmin/broray/modules/routepolicy"
)

func TestReserveMultiGroupHTTPS(t *testing.T) {
	f := localControlTLS(t)
	upA, upB := startLocalTLSUpstream(t, f.address), startLocalTLSUpstream(t, f.address)
	normal := healthFreeEndpoint(t, "tcp4", "127.0.0.1:0")
	diagnostic := healthFreeEndpoint(t, "tcp4", "127.0.0.1:0")
	const a, b = "broray-profile-out-00", "broray-profile-out-01"
	upstream := func(tag string, ep netip.AddrPort) map[string]any {
		return map[string]any{"tag": tag, "protocol": "socks", "settings": map[string]any{"address": ep.Addr().String(), "port": ep.Port()}}
	}
	var groups, routes []any
	for i, exit := range []string{a, b} {
		tag := routepolicy.ProfileBalancerPrefix + []string{"00", "01"}[i]
		groups = append(groups, map[string]any{"tag": tag, "strategy": map[string]any{"type": "roundRobin"}, "selector": []string{exit}})
		routes = append(routes, map[string]any{"type": "field", "inboundTag": []string{"socks"}, "port": []string{"80", "443"}[i], "balancerTag": tag})
	}
	cfg := map[string]any{"inbounds": []any{map[string]any{"tag": "socks", "listen": normal.Addr().String(), "port": normal.Port(), "protocol": "socks"}},
		"outbounds": []any{map[string]any{"tag": "proxy", "protocol": "blackhole"}, upstream(a, upA.Addr().(*net.TCPAddr).AddrPort()), upstream(b, upB.Addr().(*net.TCPAddr).AddrPort())},
		"routing":   map[string]any{"domainStrategy": "AsIs", "balancers": groups, "rules": routes}}
	target := startLocalProbeTarget(t, cfg, diagnostic)
	good := probeWithRoots(context.Background(), target, f.roots)
	if good.Verdict != "healthy" || good.Identity == "" || f.calls.Load() != 2 {
		t.Fatalf("both groups must reach the HTTPS control, got %+v and %d requests", good, f.calls.Load())
	}
	if err := upB.Close(); err != nil {
		t.Fatal(err)
	}
	partial := probeWithRoots(context.Background(), target, f.roots)
	if partial.Verdict != "unknown" || partial.Identity != good.Identity || f.calls.Load() != 3 {
		t.Fatalf("one failed group must be inconclusive for overall readiness and failover: %+v", partial)
	}
	f.status.Store(503)
	down := probeWithRoots(context.Background(), target, f.roots)
	if down.Verdict != "unhealthy" || down.Identity != good.Identity || len(down.Controls) != len(health.ActiveControls()) || f.calls.Load() != 7 {
		t.Fatalf("both failed groups and individual exits must confirm the outage: %+v, requests %d", down, f.calls.Load())
	}
	raw, err := os.ReadFile(target.ConfigPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, edit := range []struct{ old, changed string }{
		{`"user":["required-group-00"]`, `"user":["required-group-01"]`},
		{`"port":"443","type":"field","user"`, `"port":"444","type":"field","user"`},
	} {
		mutated := strings.Replace(string(raw), edit.old, edit.changed, 1)
		if mutated == string(raw) {
			t.Fatal("diagnostic tamper control did not edit the fixture")
		}
		if _, ok := DiagnosticEndpoint([]byte(mutated)); ok {
			t.Fatal("altered diagnostic path passed exact reconstruction")
		}
	}
	t.Log("two healthy groups, one failed group, whole-profile outage and tampered scope checked on traffic")
}

func TestReserveMultiGroupKeepsLiveMemberAndCancels(t *testing.T) {
	accounts := []probeAccount{{user: "required-group-00"}, {user: "required-group-01"}, {user: "witness-exit-00"}}
	negative := controlRun{controls: make([]health.ControlObservation, len(health.ActiveControls()))}
	var witness atomic.Int32
	verdict, _ := runProfileControls(context.Background(), accounts, func(account probeAccount) controlRun {
		if account == accounts[2] {
			witness.Add(1)
			return controlRun{healthy: true}
		}
		return negative
	})
	if verdict != "unknown" || witness.Load() != 1 {
		t.Fatalf("selection misses cannot cause failover while a possible exit works: %s", verdict)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	verdict, _ = runProfileControls(ctx, accounts, func(probeAccount) controlRun {
		t.Error("cancelled probe dispatched traffic")
		return negative
	})
	if verdict != "unknown" {
		t.Fatalf("cancelled outcome was treated as %s", verdict)
	}
}

func TestReserveMultiGroupSkipsUnreachableRoutes(t *testing.T) {
	const first, second = routepolicy.ProfileBalancerPrefix + "00", routepolicy.ProfileBalancerPrefix + "01"
	const used, hidden = "broray-profile-out-00", "broray-profile-out-01"
	for _, inbound := range []string{"socks", IsolatedProbeInboundTag} {
		t.Run(inbound, func(t *testing.T) {
			cfg := configObject(t, []byte(healthBase))
			cfg["inbounds"].([]any)[0].(map[string]any)["tag"] = inbound
			cfg["outbounds"] = []any{cfg["outbounds"].([]any)[0], map[string]any{"tag": used, "protocol": "vless"}, map[string]any{"tag": hidden, "protocol": "vless"}}
			cfg["routing"] = map[string]any{"domainStrategy": "AsIs", "balancers": []any{
				map[string]any{"tag": first, "selector": []string{used}, "strategy": map[string]any{"type": "roundRobin"}},
				map[string]any{"tag": second, "selector": []string{hidden}, "strategy": map[string]any{"type": "roundRobin"}},
			}, "rules": []any{
				map[string]any{"type": "field", "inboundTag": []string{"socks"}, "balancerTag": first},
				map[string]any{"type": "field", "inboundTag": []string{"socks"}, "port": "443", "balancerTag": second},
			}}
			raw, err := json.Marshal(cfg)
			if err != nil {
				t.Fatal(err)
			}
			endpoint := netip.MustParseAddrPort("127.0.0.1:32080")
			rendered, err := AttachHealthInbound(raw, endpoint)
			if err != nil {
				t.Fatal(err)
			}
			accounts := healthProbeAccounts(configObject(t, rendered))
			if len(accounts) != 2 || accounts[0].user != "required-group-00" || accounts[1].user != "witness-exit-00" {
				t.Fatal("an unused group or an unreachable default would affect the diagnostic verdict")
			}
			if got, ok := DiagnosticEndpoint(rendered); !ok || got != endpoint {
				t.Fatal("could not reconstruct the exact generated diagnostic route")
			}
		})
	}
}
