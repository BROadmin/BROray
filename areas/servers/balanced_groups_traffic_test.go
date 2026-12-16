package servers

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/BROadmin/broray/internal/compat"
	"github.com/BROadmin/broray/modules/geodata"
	"github.com/BROadmin/broray/modules/reserve"
	"github.com/BROadmin/broray/modules/routepolicy"
)

func TestBalancedRoutingGroups(t *testing.T) {
	bin := os.Getenv("BRORAY_XRAY_BIN")
	if bin == "" {
		t.Skip("BRORAY_XRAY_BIN is required for the routing traffic witness")
	}
	var directHits atomic.Int32
	direct := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		directHits.Add(1)
		_, _ = io.WriteString(w, "DIRECT")
	}))
	t.Cleanup(direct.Close)
	firstPort := uint16(direct.Listener.Addr().(*net.TCPAddr).Port)
	const widePort, explicitPort, unmatchedPort = 10082, 10083, 10084
	if firstPort == widePort || firstPort == explicitPort || firstPort == unmatchedPort {
		t.Fatal("direct witness port overlaps one of the synthetic destinations")
	}

	var outbounds []any
	for _, marker := range []string{"Z", "B", "A"} {
		var peer map[string]any
		if err := json.Unmarshal([]byte(balancedPendingSource(t, marker)), &peer); err != nil {
			t.Fatal(err)
		}
		out := peer["outbounds"].([]any)[1].(map[string]any)
		out["tag"] = "vpn-" + strings.ToLower(marker)
		outbounds = append(outbounds, out)
	}
	outboundJSON, err := Marshal(outbounds)
	if err != nil {
		t.Fatal(err)
	}
	profile := fmt.Sprintf(`{"remarks":"Two groups","outbounds":%s,"routing":{"domainStrategy":"AsIs","rules":[
		{"type":"field","network":"tcp","port":"%d","balancerTag":"narrow"},
		{"type":"field","network":"tcp","port":"%d,%d","balancerTag":"wide"},
		{"type":"field","network":"tcp","port":"%d","outboundTag":"vpn-a"}],
		"balancers":[{"tag":"narrow","selector":["vpn-a","vpn-b"],"strategy":{"type":"roundRobin"}},
		{"tag":"wide","selector":["vpn-","vpn-b"],"strategy":{"type":"roundRobin"}}]}}`, outboundJSON, firstPort, firstPort, widePort, explicitPort)
	record, err := ParseLink(profile, "two-groups", nil)
	if err != nil {
		t.Fatal(err)
	}
	port := freeTCP(t)
	base, err := XrayConfig(record, GenSettings{Listen: "127.0.0.1", SocksPort: port}, "two groups")
	if err != nil {
		t.Fatal(err)
	}
	deny := []routepolicy.Rule{{ID: "deny-test", Name: "Deny test", Enabled: true, Action: routepolicy.Deny, Domains: []string{"full:block.fixture.test"}}}
	rendered, err := routepolicy.Render(base, deny, geodata.Snapshot{}, geodata.AssetDirectory, routepolicy.OutboundTags{VPN: "proxy", Direct: "broray-direct", Deny: "broray-deny"}, []string{"socks"}, "")
	if err != nil {
		t.Fatal(err)
	}

	t.Run("traffic", func(t *testing.T) {
		var stock map[string]any
		if err := json.Unmarshal([]byte(profile), &stock); err != nil {
			t.Fatal(err)
		}
		delete(stock, "remarks")
		stockPort := freeTCP(t)
		stock["inbounds"] = []any{map[string]any{"listen": "127.0.0.1", "port": stockPort, "protocol": "socks"}}
		stockJSON, err := Marshal(stock)
		if err != nil {
			t.Fatal(err)
		}
		for _, cfg := range []struct {
			name string
			port int
			raw  []byte
		}{{"stock", stockPort, stockJSON}, {"BROray", port, rendered}} {
			t.Run(cfg.name, func(t *testing.T) {
				path := filepath.Join(t.TempDir(), "client.json")
				if err := os.WriteFile(path, cfg.raw, 0600); err != nil {
					t.Fatal(err)
				}
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				if output, err := exec.CommandContext(ctx, bin, "run", "-test", "-config", path).CombinedOutput(); err != nil {
					t.Fatalf("Xray config check: %v\n%s", err, output)
				}
				startXray(t, bin, path, cfg.raw, cfg.port, nil)
				endpoint := netip.AddrPortFrom(netip.MustParseAddr("127.0.0.1"), uint16(cfg.port))
				var observed []string
				for _, trial := range []struct {
					port uint16
					want string
				}{{firstPort, "A"}, {widePort, "A"}, {firstPort, "B"}, {widePort, "B"}, {firstPort, "A"}, {widePort, "Z"}, {explicitPort, "A"}, {unmatchedPort, "Z"}} {
					got, err := balancedGroupTCPMarker(t, endpoint, [4]byte{127, 0, 0, 28}, trial.port, "127.0.0.28")
					if err != nil || got != trial.want {
						t.Fatalf("route %d returned %q, want %q: %v", len(observed)+1, got, trial.want, err)
					}
					observed = append(observed, got)
				}
				t.Logf("Xray config SHA256 %s, exits %v", compat.SHA256Hex(cfg.raw), observed)
				if cfg.name == "BROray" {
					marker, err := balancedGroupTCPMarker(t, endpoint, [4]byte{127, 0, 0, 1}, firstPort, "block.fixture.test")
					if err == nil || marker != "" || directHits.Load() != 0 {
						t.Fatalf("protected route got %q, err=%v, direct calls=%d", marker, err, directHits.Load())
					}
					t.Log("protected request reached neither a profile exit nor the direct witness")
				}
			})
		}
	})

	t.Run("validation", func(t *testing.T) {
		for _, tc := range []struct{ name, old, changed, field string }{
			{"zero-match", `["vpn-","vpn-b"]`, `["vpn-","absent"]`, "routing.balancers.1.selector.1"},
			{"duplicate-outbound", `"tag":"vpn-b"`, `"tag":"vpn-a"`, "outbounds.2.tag"},
			{"duplicate-group", `"tag":"wide"`, `"tag":"narrow"`, "routing.balancers.1.tag"},
			{"unknown-strategy", `"type":"roundRobin"`, `"type":"invalid"`, "routing.balancers.0.strategy"},
			{"unknown-group", `"balancerTag":"wide"`, `"balancerTag":"bogus"`, "routing.rules.1.balancerTag"},
			{"unknown-outbound", `"outboundTag":"vpn-a"`, `"outboundTag":"bogus"`, "routing.rules.2.outboundTag"},
			{"both-tags", `"balancerTag":"wide"`, `"balancerTag":"wide","outboundTag":"vpn-a"`, "routing.rules.1.outboundTag"},
			{"unsupported-condition", `"balancerTag":"wide"`, `"balancerTag":"wide","user":["only-me"]`, "routing.rules.1.user"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				bad := strings.Replace(profile, tc.old, tc.changed, 1)
				if bad == profile {
					t.Fatal("validation fixture did not make its intended edit")
				}
				if _, err := ParseLink(bad, "two-groups-invalid", nil); err == nil || !strings.Contains(err.Error(), tc.field) {
					t.Fatalf("expected error for %s, got %v", tc.field, err)
				}
			})
		}
	})

	t.Run("authenticated-reserve-selector", func(t *testing.T) {
		witnessBalancedGroupSOCKSUser(t, bin, rendered)
	})
}

func balancedGroupTCPMarker(t *testing.T, endpoint netip.AddrPort, address [4]byte, port uint16, host string) (string, error) {
	t.Helper()
	destination := binary.BigEndian.AppendUint16(address[:], port)
	conn, _ := dialBalancedPendingSOCKS(t, endpoint, 1, destination)
	defer conn.Close()
	if _, err := fmt.Fprintf(conn, "GET / HTTP/1.1\r\nHost: %s\r\nConnection: close\r\n\r\n", host); err != nil {
		return "", err
	}
	response, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		return "", err
	}
	defer response.Body.Close()
	data, err := io.ReadAll(io.LimitReader(response.Body, 8))
	return string(data), err
}

func witnessBalancedGroupSOCKSUser(t *testing.T, bin string, rendered []byte) {
	t.Helper()
	port := freeTCP(t)
	endpoint := netip.AddrPortFrom(netip.MustParseAddr("127.0.0.1"), uint16(port))
	raw, err := reserve.AttachHealthInbound(rendered, endpoint)
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := reserve.DiagnosticEndpoint(raw); !ok || got != endpoint {
		t.Fatal("rendered diagnostic path failed exact reconstruction")
	}
	var cfg struct {
		Inbounds []struct {
			Settings struct{ Accounts []map[string]string }
		}
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatal(err)
	}
	accounts := cfg.Inbounds[len(cfg.Inbounds)-1].Settings.Accounts
	password := map[string]string{}
	for _, account := range accounts {
		password[account["user"]] = account["pass"]
	}
	startXray(t, bin, filepath.Join(t.TempDir(), "selector.json"), raw, port, nil)
	request := func(user, target string) (string, error) {
		proxy := &url.URL{Scheme: "socks5h", Host: endpoint.String(), User: url.UserPassword(user, password[user])}
		transport := &http.Transport{Proxy: http.ProxyURL(proxy), DisableKeepAlives: true}
		defer transport.CloseIdleConnections()
		client := &http.Client{Transport: transport, Timeout: 3 * time.Second}
		resp, err := client.Get(target)
		if err != nil {
			return "", err
		}
		defer resp.Body.Close()
		data, err := io.ReadAll(io.LimitReader(resp.Body, 8))
		return string(data), err
	}
	const control = "http://cp.cloudflare.com:443/"
	const narrow, wide = "required-group-00", "required-group-01"
	for _, trial := range []struct{ user, want string }{{narrow, "A"}, {wide, "A"}, {narrow, "B"}, {wide, "B"}, {narrow, "A"}, {wide, "Z"}} {
		if got, err := request(trial.user, control); err != nil || got != trial.want {
			t.Fatalf("authenticated group %q reached %q, want %q: %v", trial.user, got, trial.want, err)
		}
	}
	for _, target := range []string{"http://cp.cloudflare.com:444/", "http://out-of-scope.fixture.test:443/"} {
		if got, err := request(narrow, target); err == nil || got != "" {
			t.Fatalf("diagnostic scope allowed %q: %q, %v", target, got, err)
		}
	}
	if got, err := request("unknown", control); err == nil || got != "" {
		t.Fatalf("unknown diagnostic account reached %q: %v", got, err)
	}
	t.Logf("Xray selector config SHA256 %s; authenticated groups selected A,B,A and A,B,Z; wrong user, port and host refused", compat.SHA256Hex(raw))
}
