package servers

import (
	"context"
	"encoding/pem"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/BROadmin/broray/internal/app"
	"github.com/BROadmin/broray/internal/compat"
	"github.com/BROadmin/broray/internal/platform"
	"github.com/BROadmin/broray/modules/geodata"
	"github.com/BROadmin/broray/modules/routepolicy"
	"github.com/BROadmin/broray/modules/xray"
)

func TestBalancedOrdinaryHealthUsesAllGroups(t *testing.T) {
	const child = "BRORAY_TEST_ORDINARY_GROUPS_CHILD"
	if os.Getenv(child) != "1" {
		exe, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 85*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, exe, "-test.run=^"+t.Name()+"$", "-test.v")
		cmd.Env = append(os.Environ(), child+"=1")
		output, err := cmd.CombinedOutput()
		t.Logf("fresh system trust fixture:\n%s", output)
		if err != nil {
			t.Fatal(err)
		}
		return
	}

	core := os.Getenv("BRORAY_XRAY_BIN")
	template, _ := dpiProposalControl(t)
	caFile := filepath.Join(t.TempDir(), "control.pem")
	if err := os.WriteFile(caFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: template.TLS.Certificates[0].Certificate[0]}), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SSL_CERT_FILE", caFile)
	t.Setenv("SSL_CERT_DIR", t.TempDir())
	var statusA, statusB, statusBackup, hitsA, hitsB, hitsBackup atomic.Int32
	startPeer := func(status, hits *atomic.Int32) int {
		t.Helper()
		control := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/generate_204" || (r.Host != "cp.cloudflare.com" && r.Host != "www.gstatic.com") {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			hits.Add(1)
			w.WriteHeader(int(status.Load()))
		}))
		control.TLS = template.TLS.Clone()
		control.StartTLS()
		t.Cleanup(control.Close)
		port := freeTCP(t)
		config, err := Marshal(map[string]any{
			"inbounds":  []any{map[string]any{"listen": "127.0.0.1", "port": port, "protocol": "socks"}},
			"outbounds": []any{balancedPendingRedirect("tcp", control.Listener.Addr().(*net.TCPAddr).AddrPort())},
		})
		if err != nil {
			t.Fatal(err)
		}
		startXray(t, core, filepath.Join(t.TempDir(), "peer.json"), config, port, nil)
		return port
	}
	portA, portB := startPeer(&statusA, &hitsA), startPeer(&statusB, &hitsB)
	statusBackup.Store(204)
	backupPort := startPeer(&statusBackup, &hitsBackup)
	source := fmt.Sprintf(`{"remarks":"Ordinary group fixture","outbounds":[{"protocol":"blackhole","tag":"drop"},
	{"tag":"vpn-a","protocol":"socks","settings":{"address":"127.0.0.1","port":%d}},
	{"tag":"vpn-b","protocol":"socks","settings":{"address":"127.0.0.1","port":%d}}],"routing":{"domainStrategy":"AsIs",
	"rules":[{"network":"tcp","port":"443","balancerTag":"first"},{"network":"tcp","port":"8443","balancerTag":"second"}],
	"balancers":[{"tag":"first","selector":["vpn-a"],"strategy":{"type":"roundRobin"}},
	{"tag":"second","selector":["vpn-b"],"strategy":{"type":"roundRobin"}}]}}`, portA, portB)
	e := newEnv(t)
	id := e.addServer(t, source)
	backup := e.addServer(t, fmt.Sprintf("socks://127.0.0.1:%d#Backup", backupPort))
	writeBalancedAutomation(t, e, true, backup)
	if err := os.Link(core, e.d.Root.XrayBinary()); err != nil {
		t.Fatal(err)
	}
	mainPort := freeTCP(t)
	if err := compat.WriteJSON(settingsFile(e.d), map[string]any{"listenAddress": "127.0.0.1", "socksPort": mainPort, "logLevel": "none"}); err != nil {
		t.Fatal(err)
	}
	process := xray.NewProcess(e.d.Root)
	e.d.App = &app.App{Root: e.d.Root, Xray: process}
	e.s.activeProbe = e.s.socksProbe
	e.s.measure = e.s.isolatedProbe
	e.s.xrayTest = e.s.execXrayTest
	e.s.xrayProcess = e.s.findXray
	e.s.socksListening = procSocksListening
	e.s.readWANOutage = func(context.Context) bool { return false }
	e.d.Svc.XrayRunning = process.Running
	e.d.Svc.XrayApplyConfig = func(ctx context.Context, data []byte) error {
		_, err := process.ReplaceIfCurrent(ctx, process.RuntimeSnapshot(), func() error {
			return platform.WriteFileAtomic(e.d.Root.XrayConfig(), data, 0600)
		})
		if err == nil && !waitPendingSourceReady(ctx, process.Running, func() bool { return procSocksListening("127.0.0.1", mainPort) }) {
			return fmt.Errorf("active fixture listener was not restored")
		}
		return err
	}
	deny := []routepolicy.Rule{{ID: "deny-control", Name: "Protected control", Enabled: true, Action: routepolicy.Deny, Domains: []string{"full:cp.cloudflare.com"}}}
	e.d.Svc.RoutesConfigureXray = func(_ context.Context, cfg []byte) ([]byte, error) {
		return routepolicy.Render(cfg, deny, geodata.Snapshot{}, geodata.AssetDirectory, routepolicy.OutboundTags{VPN: "proxy", Direct: "broray-direct", Deny: "broray-deny"}, []string{"socks"}, "")
	}
	record, err := ReadRecord(e.d, id)
	if err != nil {
		t.Fatal(err)
	}
	base, err := XrayConfig(record, e.s.genSettings(e.d.Ctx), RecordPath(e.d, id))
	if err != nil {
		t.Fatal(err)
	}
	applied, err := e.d.Svc.ConfigureRouting(e.d.Ctx, base)
	if err != nil {
		t.Fatal(err)
	}
	if err := platform.WriteFileAtomic(e.d.Root.XrayConfig(), applied, 0600); err != nil {
		t.Fatal(err)
	}
	if err := setActiveID(e.d, id); err != nil {
		t.Fatal(err)
	}
	if err := process.Start(e.d.Ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = process.Stop(context.Background()) })
	if !waitPendingSourceReady(e.d.Ctx, func() bool { return process.RuntimeSnapshot().Running }, func() bool {
		return procSocksListening("127.0.0.1", mainPort) && e.s.runtimeContext(id) != ""
	}) {
		t.Fatal("active ordinary Xray not ready")
	}
	pid, started, _ := e.s.findXray()
	path, hash := e.d.Root.XrayConfig(), compat.SHA256Hex(applied)
	legacyContext := compat.SHA256Hex([]byte(fmt.Sprintf("%s\n%d:%s\n%s\n%s  %s\n", id, pid, started, path, hash, path)))
	if legacyContext == e.s.runtimeContext(id) {
		t.Fatal("old single-path health samples still share the active context")
	}
	for _, trial := range []struct {
		name, want string
		a, b       int32
	}{{"partial", "unknown", 204, 503}, {"healthy", "true", 204, 204}, {"outage", "false", 503, 503}, {"restored", "true", 204, 204}} {
		t.Run(trial.name, func(t *testing.T) {
			statusA.Store(trial.a)
			statusB.Store(trial.b)
			a, b := hitsA.Load(), hitsB.Load()
			got, result, bound := e.s.activeMeasure(e.d.Ctx, id)
			if got != trial.want || bound != e.s.runtimeContext(id) || hitsA.Load() <= a || hitsB.Load() <= b {
				t.Fatalf("got %s, expected %s, controls A=%d B=%d, code=%v", got, trial.want, hitsA.Load()-a, hitsB.Load()-b, result["errorCode"])
			}
			a, b = hitsA.Load(), hitsB.Load()
			candidate := e.s.isolatedProbe(e.d.Ctx, record, base)
			if candidate.Success != (trial.want == "true") || hitsA.Load() <= a || hitsB.Load() <= b {
				t.Fatalf("candidate readiness=%t, want %t, controls A=%d B=%d", candidate.Success, trial.want == "true", hitsA.Load()-a, hitsB.Load()-b)
			}
		})
	}
	t.Run("partial-supersedes-queued-failure", func(t *testing.T) {
		bound := e.s.runtimeContext(id)
		now := e.s.now().Unix()
		prior := map[string]any{"method": "current-socks-https", "serverId": id, "context": bound, "status": "unhealthy", "checkedEpoch": now}
		if got := freshHealth(now, id, bound, prior); got == nil {
			t.Fatal("failure control fixture did not publish an eligible sample")
		}
		partial := map[string]any{"method": "current-socks-https", "serverId": id, "context": bound, "status": "unknown", "scope": "routing-profile", "checkedEpoch": now}
		if got := freshHealth(now, id, bound, prior, partial); got != nil {
			t.Fatal("an earlier complete failure could trigger switching after a partial probe")
		}
	})
	t.Run("queued-substitution", func(t *testing.T) {
		runReserveQueue(t, e)
		check := func() {
			t.Helper()
			request, err := e.d.Queue.Enqueue(actionHealth, id, "AUTO_SWITCH", e.s.runtimeContext(id))
			if err != nil {
				t.Fatal(err)
			}
			waitReq(t, e, request.RequestID, "completed")
		}
		statusB.Store(503)
		check()
		state, ok := e.s.readState()
		if _, queued := e.d.Queue.FindLive(actionFailover, id); !ok || queued || state["status"] != "paused" || ActiveID(e.d) != id {
			t.Fatal("an incomplete profile switched the ordinary selection")
		}
		statusA.Store(503)
		check()
		deadline := time.Now().Add(20 * time.Second)
		for time.Now().Before(deadline) {
			if state, ok := e.s.readState(); ok && state["status"] == "switched" && ActiveID(e.d) == backup {
				endpoint := fmt.Sprintf("127.0.0.1:%d", mainPort)
				denied, denyErr := socksGet(e.d.Ctx, endpoint, "https://cp.cloudflare.com/generate_204", time.Second, 3*time.Second, false, 0)
				allowed, allowErr := socksGet(e.d.Ctx, endpoint, "https://www.gstatic.com/generate_204", time.Second, 3*time.Second, false, 0)
				if denied != 0 || denyErr == nil || allowed != 204 || allowErr != nil {
					t.Fatalf("switch lost the managed deny: protected=%d %v allowed=%d %v", denied, denyErr, allowed, allowErr)
				}
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
		state, _ = e.s.readState()
		t.Fatalf("full outage did not switch: status=%v failover=%v", state["status"], get(state, "failover", "status"))
	})
}
